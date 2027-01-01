package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/keyute/kopi/internal/policy"
)

const (
	defaultBashTimeoutMS = 120000
	maxBashTimeoutMS     = 600000
	maxBashTitleRunes    = 80
)

type bashArgs struct {
	Command string `json:"command"`
	// Timeout is a pointer so a missing timeout is told apart from 0.
	Timeout         *int `json:"timeout"`
	RunInBackground bool `json:"run_in_background"`
	Unsandboxed     bool `json:"unsandboxed"`
}

// A background result is one of these, then BackgroundTail.
const (
	startedFormat = "Background task %s started"
	movedFormat   = "Background task %s: the user moved this command to the background, where it keeps running"
	timeoutFormat = "Background task %s: this command did not finish within its %v timeout and keeps running in the background"

	backgroundFile = ", writing its output to %s"
	backgroundRead = "; use Read to read it"
	backgroundTold = ". You are told when it ends."
	backgroundPoll = ". You are told when it ends: do not poll the file."
)

var (
	startedResult = resultPattern(startedFormat)
	movedResult   = resultPattern(movedFormat)
	timeoutResult = resultPattern(timeoutFormat, `((?:\d+ms|(?:\d+m)?\d+(?:\.\d+)?s))`)
)

// resultPattern matches the text format produces, with the task id as the
// first group and any further verbs matching args, then one of BackgroundTail's
// tails, including the no-wake one that says to use Read; a result saved before
// those existed ends like the shortest of them.
func resultPattern(format string, args ...string) *regexp.Regexp {
	verbs := append([]any{`(t\d+)`}, make([]any, len(args))...)
	for i, a := range args {
		verbs[i+1] = a
	}
	tail := "(?:" + fmt.Sprintf(regexp.QuoteMeta(backgroundFile), `[^\n]+`) + "(?:" + regexp.QuoteMeta(backgroundRead) + ")?)?" +
		`(?:\.|` + regexp.QuoteMeta(backgroundTold) + "|" + regexp.QuoteMeta(backgroundPoll) + ")"
	return regexp.MustCompile("^" + fmt.Sprintf(regexp.QuoteMeta(format), verbs...) + tail + "$")
}

// BackgroundTail ends a background result with where the command's output is
// saved, when it is, and, when the command's end reaches the model whatever
// its turn does, that it need not read the file to wait; when it does not, that
// the file is read with Read.
func BackgroundTail(file string, wakes bool) string {
	var tail string
	if file != "" {
		tail = fmt.Sprintf(backgroundFile, file)
	}
	switch {
	case !wakes:
		if file != "" {
			tail += backgroundRead
		}
		return tail + "."
	case file == "":
		return tail + backgroundTold
	}
	return tail + backgroundPoll
}

// waitText is the time a call waited before its command moved, as a row shows
// it: "1s", "500ms", "2m", "1m 30s".
func waitText(d time.Duration) string {
	if d < time.Minute {
		return d.String()
	}
	m, s := d/time.Minute, d%time.Minute
	if s == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm %s", m, s)
}

// backgroundTask reports whether output is one of the background results, and
// whether the task was started rather than moved.
func backgroundTask(output string) (started, ok bool) {
	if startedResult.MatchString(output) {
		return true, true
	}
	for _, re := range []*regexp.Regexp{movedResult, timeoutResult} {
		if re.MatchString(output) {
			return false, true
		}
	}
	return false, false
}

// NewBash runs execute-mode calls in sh and plan-mode calls in plan, which
// must keep commands from writing the workspace; with plan unsandboxed,
// plan-mode calls run in sh. Commands run through tasks, which keeps those moved
// to the background; with nil tasks they run in the foreground only and one
// still running at its timeout is stopped. The unsandboxed parameter is
// offered only when sh is sandboxed and allowUnsandboxed is true. wakes says
// that a background command's end starts a turn when none runs; without it a
// background result promises no report of the end.
func NewBash(sh, plan *Shell, tasks *Tasks, allowUnsandboxed, wakes bool) Tool {
	var start func(context.Context, *Shell, string) (TaskInfo, error)
	if tasks != nil {
		start = tasks.Start
	}
	return newBash(sh, plan, tasks, start, allowUnsandboxed, wakes)
}

type ownedTaskStarter interface {
	StartOwned(ctx context.Context, sh *Shell, command, owner string) (TaskInfo, error)
}

// AgentBash enables explicit managed background commands on a foreground-only
// Bash. The owner is resolved when starting a background command. Foreground
// commands still time out without moving to the background.
func AgentBash(t Tool, tasks ownedTaskStarter, owner func() string) Tool {
	if t.agentBash == nil || owner == nil {
		return t
	}
	return t.agentBash(tasks, owner)
}

func newBash(sh, plan *Shell, tasks *Tasks, start func(context.Context, *Shell, string) (TaskInfo, error), allowUnsandboxed, wakes bool) Tool {
	description := "Runs a shell command (bash, else sh) in the workspace and returns its combined stdout and stderr. " +
		"Every call starts a fresh shell with no input: cd and variables do not carry over. "
	timeoutText := "Milliseconds before the command is stopped; default 120000, at most 600000."
	properties := map[string]any{
		"command": map[string]any{
			"type":        "string",
			"description": "The command line to run.",
		},
	}
	if tasks == nil {
		description += "A command still running at its timeout is stopped; the error then holds the output so far."
	} else {
		description += "A command still running at its timeout, or one the user moves to the background, keeps running as a background task, which TaskStop stops."
		timeoutText = "Milliseconds to wait for the command before it moves to the background; default 120000, at most 600000. " +
			"Set it only for a command that needs longer than the default."
	}
	if start != nil {
		backgroundText := "Start the command as a background task and return its id at once; timeout does not apply."
		if tasks == nil {
			backgroundText = "Start a managed background task and return its id at once; timeout does not apply. Use this instead of shell `&` to keep the command tracked."
		}
		properties["run_in_background"] = map[string]any{
			"type":        "boolean",
			"description": backgroundText,
		}
	}
	properties["timeout"] = map[string]any{
		"type":        "integer",
		"minimum":     1,
		"maximum":     maxBashTimeoutMS,
		"description": timeoutText,
	}
	var open *Shell
	var unsandboxedHook func(json.RawMessage) bool
	if sh.Sandboxed() {
		description += " Commands run in an OS sandbox that allows writing only in temporary directories, paths the user allowed " +
			"and, in execute mode, the workspace; it may block reading some paths and the network. " +
			"A blocked operation fails, typically with \"Operation not permitted\" or \"Read-only file system\", " +
			"and a directory it blocks reading may appear empty."
		if sh.FiltersNetwork() {
			description += " An HTTP proxy for hosts the user listed is named in HTTP_PROXY and HTTPS_PROXY; " +
				"the command's output ends with the hosts the proxy refused."
		}
		if allowUnsandboxed {
			properties["unsandboxed"] = map[string]any{
				"type":        "boolean",
				"description": "Run this command outside the OS sandbox, to rerun one it blocked.",
			}
			open = NewShell(sh.dir, nil).WithOutputs(sh.outputs)
			unsandboxedHook = bashUnsandboxed
		}
	}
	planSandboxed := plan.Sandboxed()
	stream := func(ctx context.Context, raw json.RawMessage, admit func(policy.Target) (policy.Mode, error), update func(Update)) (Result, error) {
		args, err := decodeBashArgs(raw)
		if err != nil {
			return Result{}, err
		}
		if args.RunInBackground && start == nil {
			return Result{}, fmt.Errorf("%w: run_in_background is not available", ErrInvalidArgs)
		}
		if args.Unsandboxed && unsandboxedHook == nil {
			return Result{}, fmt.Errorf("%w: unsandboxed is not available", ErrInvalidArgs)
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		mode, err := admit(policy.Target{})
		if err != nil {
			return Result{}, err
		}
		// The shell is chosen from the admitted mode only: a later read of
		// the mode could run a plan-admitted call with a writable workspace.
		run := sh
		switch {
		case args.Unsandboxed:
			run = open
		case mode != policy.Execute && planSandboxed:
			run = plan
		}
		if args.RunInBackground {
			info, err := start(ctx, run, args.Command)
			if err != nil {
				return Result{}, err
			}
			return Result{Text: fmt.Sprintf(startedFormat, info.ID) + BackgroundTail(info.OutputFile, wakes)}, nil
		}
		timeout := defaultBashTimeoutMS
		if args.Timeout != nil {
			timeout = *args.Timeout
		}
		d := time.Duration(timeout) * time.Millisecond
		var output func(string)
		if update != nil {
			output = func(text string) { update(Update{Output: text}) }
		}
		if tasks == nil {
			out, err := runForeground(ctx, run, args.Command, d, output)
			return Result{Text: out}, err
		}
		out, moved, err := tasks.Run(ctx, run, args.Command, d, output)
		switch {
		case moved.ID == "":
			return Result{Text: out}, err
		case moved.TimedOut:
			return Result{Text: fmt.Sprintf(timeoutFormat, moved.ID, d) + BackgroundTail(moved.OutputFile, wakes)}, nil
		default:
			return Result{Text: fmt.Sprintf(movedFormat, moved.ID) + BackgroundTail(moved.OutputFile, wakes)}, nil
		}
	}
	var backgroundable func(json.RawMessage) bool
	if tasks != nil {
		backgroundable = bashForeground
	}
	t := Tool{
		Name:        "Bash",
		Label:       "Bash",
		Description: description,
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           properties,
			"required":             []string{"command"},
			"additionalProperties": false,
		},
		Capability:     policy.Exec,
		Command:        bashCommand,
		Sandboxed:      sh.Sandboxed(),
		PlanSandboxed:  planSandboxed,
		PlanAdmitted:   true,
		Unsandboxed:    unsandboxedHook,
		Backgroundable: backgroundable,
		Stream:         stream,
		Run: func(ctx context.Context, raw json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			return stream(ctx, raw, admit, nil)
		},
		Display: Display{
			Phrase: func(raw json.RawMessage) Phrase { return bashPhrase(raw, unsandboxedHook != nil) },
			Approval: func(raw json.RawMessage) string {
				return bashTitle(raw, unsandboxedHook != nil)
			},
			Outcome: func(raw json.RawMessage, output string) Outcome {
				if _, ok := backgroundTask(output); !ok {
					return Outcome{}
				}
				phrase := bashPhrase(raw, unsandboxedHook != nil)
				phrase.Verb = startVerb
				return Outcome{Phrase: phrase, Action: Action{Verb: startVerb, One: "shell", Many: "shells"}}
			},
			Summary: func(output string) string {
				if m := timeoutResult.FindStringSubmatch(output); m != nil {
					if d, err := time.ParseDuration(m[2]); err == nil {
						return movedSummary + " after " + waitText(d)
					}
				}
				switch started, ok := backgroundTask(output); {
				case started:
					return ""
				case ok:
					return movedSummary
				case output == noOutputNotice:
					return "no output"
				}
				return lineCount(countLines(output))
			},
			Body: func(output string) string {
				if _, ok := backgroundTask(output); ok || output == noOutputNotice {
					return ""
				}
				return output
			},
			Failure: bashFailure,
			Command: bashFullCommand,
			Preview: bashPreview,
			Action:  Action{Verb: runVerb, One: "command", Many: "commands"},
		},
	}
	if start == nil {
		t.agentBash = func(tasks ownedTaskStarter, owner func() string) Tool {
			start := func(ctx context.Context, sh *Shell, command string) (TaskInfo, error) {
				id := owner()
				if id == "" {
					return TaskInfo{}, fmt.Errorf("failed to start background task without a subagent task id: %w", ErrUnknownTask)
				}
				return tasks.StartOwned(ctx, sh, command, id)
			}
			return newBash(sh, plan, nil, start, allowUnsandboxed, true)
		}
	}
	return t
}

// bashFailure relies on process.result's error shape: the output, a newline
// and a last line naming the exit status, the timeout or the stop.
func bashFailure(output string) (summary, body string) {
	text, last := "", output
	if i := strings.LastIndex(output, "\n"); i >= 0 {
		text, last = output[:i], output[i+1:]
	}
	switch {
	case strings.HasPrefix(last, ErrExitStatus.Error()+": "):
		summary = strings.TrimPrefix(last, ErrExitStatus.Error()+": ")
	case last == ErrCommandTimeout.Error():
		summary = "timed out"
	case last == ErrStopped.Error():
		summary = "stopped"
	default:
		if line := strings.TrimRight(output, "\n"); line != "" && !strings.Contains(line, "\n") {
			return line, ""
		}
		return "failed", output
	}
	if text == "" || text == noOutputNotice {
		return summary, ""
	}
	return summary + " · " + lineCount(countLines(text)), text
}

// runForeground runs command without the registry: at the timeout or when ctx
// ends it stops the command.
func runForeground(ctx context.Context, sh *Shell, command string, timeout time.Duration, output func(string)) (string, error) {
	p, err := sh.start(ctx, command)
	if err != nil {
		return "", err
	}
	defer p.out.follow(output)()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		p.stop(ErrCommandTimeout)
	case <-ctx.Done():
		p.stop(ctx.Err())
	}
	<-p.done
	return p.result()
}

func decodeBashArgs(raw json.RawMessage) (bashArgs, error) {
	args, err := decodeArgs[bashArgs](raw)
	if err != nil {
		return args, err
	}
	if args.Command == "" {
		return args, fmt.Errorf("%w: command is required", ErrInvalidArgs)
	}
	if args.Timeout != nil && (*args.Timeout < 1 || *args.Timeout > maxBashTimeoutMS) {
		return args, fmt.Errorf("%w: timeout must be between 1 and %d", ErrInvalidArgs, maxBashTimeoutMS)
	}
	return args, nil
}

// bashCommand runs before the arguments are validated, so it decodes leniently.
func bashCommand(raw json.RawMessage) string {
	var args struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(raw, &args)
	return args.Command
}

// bashUnsandboxed decodes leniently for the same reason as bashCommand.
func bashUnsandboxed(raw json.RawMessage) bool {
	var args struct {
		Unsandboxed bool `json:"unsandboxed"`
	}
	_ = json.Unmarshal(raw, &args)
	return args.Unsandboxed
}

// bashForeground decodes leniently for the same reason as bashCommand.
func bashForeground(raw json.RawMessage) bool {
	var args struct {
		RunInBackground bool `json:"run_in_background"`
	}
	_ = json.Unmarshal(raw, &args)
	return !args.RunInBackground
}

var (
	runVerb   = Verb{"Run", "Ran"}
	startVerb = Verb{"Start", "Started"}
)

// movedSummary is the line under a command that moved to the background.
const movedSummary = "moved to background"

// bashPhrase runs before the arguments are validated, so it decodes leniently.
func bashPhrase(raw json.RawMessage, unsandboxedOffered bool) Phrase {
	var args bashArgs
	_ = json.Unmarshal(raw, &args)
	verb := runVerb
	if args.RunInBackground {
		verb = startVerb
	}
	object := titleLine(args.Command)
	if object == "" {
		object = "command"
	}
	if unsandboxedOffered && args.Unsandboxed {
		object = "(unsandboxed) " + object
	}
	return Phrase{verb, object}
}

// bashTitle is the approval prompt's title, which names the tool as rules do.
func bashTitle(raw json.RawMessage, unsandboxedOffered bool) string {
	name := "Bash"
	if unsandboxedOffered && bashUnsandboxed(raw) {
		name = "Bash (unsandboxed)"
	}
	command := bashCommand(raw)
	if command == "" {
		return name
	}
	return name + " " + titleLine(command)
}

// titleLine is bashTitleLine's line, marked with " …" when cut.
func titleLine(s string) string {
	line, whole := bashTitleLine(s)
	if !whole {
		line += " …"
	}
	return line
}

// bashTitleLine returns the command's first line cut to maxBashTitleRunes
// runes, and whether that shows the whole command.
func bashTitleLine(command string) (line string, whole bool) {
	first, rest, _ := strings.Cut(strings.TrimRight(command, "\n"), "\n")
	if cut := cutRunes(first, maxBashTitleRunes); cut != first {
		return cut, false
	}
	return first, rest == ""
}

// bashFullCommand is the command, without trailing newlines, when the title
// does not show all of it, else "".
func bashFullCommand(raw json.RawMessage) string {
	command := strings.TrimRight(bashCommand(raw), "\n")
	if _, whole := bashTitleLine(command); whole {
		return ""
	}
	return command
}

func bashPreview(raw json.RawMessage) []PreviewLine {
	command := bashFullCommand(raw)
	if command == "" {
		return nil
	}
	return previewLines(Context, command)
}
