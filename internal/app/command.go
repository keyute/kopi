package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/pigruntime"
)

type Command struct {
	Name, Summary string
	// Argument reports that the command's argument is chosen from Arguments.
	Argument bool
	// Typed reports that the candidates depend on the argument typed so far:
	// Arguments is asked again whenever it changes and returns the candidates
	// already filtered and ordered. Otherwise it returns every candidate once
	// and the frontend filters them. Arguments runs it without the lifecycle
	// lock held, so it must not touch the runtime.
	Typed bool
	// Optional reports that the command also runs without that argument.
	Optional bool
	// Text reports that the command's argument is free text, so a frontend fills
	// the command in and does not run it without one.
	Text bool
	// Skill reports that the command is a skill, which loads with the prompt it
	// is typed in.
	Skill bool
}

type command struct {
	Command
	run func(c *Controller, ctx context.Context, args string) error
	// args lists the argument's candidates; typed is the text typed so far, which
	// only a Typed command reads.
	args func(c *Controller, typed string) ([]Candidate, error)
}

func commandTable() []command {
	return []command{
		{Command: Command{Name: "plan", Summary: "switch to plan mode (workspace read-only)", Optional: true}, run: (*Controller).planCommand, args: (*Controller).planCandidates},
		{Command: Command{Name: "execute", Summary: "switch to execute mode"}, run: func(c *Controller, _ context.Context, _ string) error {
			c.enterExecute()
			return nil
		}},
		{Command: Command{Name: "effort", Summary: "set the reasoning effort until kopi exits"}, run: (*Controller).effortCommand, args: (*Controller).effortCandidates},
		{Command: Command{Name: "model", Summary: "switch the model until kopi exits"}, run: (*Controller).modelCommand, args: (*Controller).modelCandidates},
		{Command: Command{Name: "add-dir", Summary: "add a directory to the workspace until kopi exits", Typed: true}, run: func(c *Controller, _ context.Context, arg string) error {
			return c.addDir(arg)
		}, args: (*Controller).dirCandidates},
		{Command: Command{Name: "remove-dir", Summary: "remove an added directory from the workspace"}, run: func(c *Controller, _ context.Context, arg string) error {
			return c.removeDir(arg)
		}, args: (*Controller).removeDirCandidates},
		{Command: Command{Name: "new", Summary: "start a new session"}, run: func(c *Controller, ctx context.Context, _ string) error {
			return c.switchTo(ctx, OpenRequest{})
		}},
		{Command: Command{Name: "resume", Summary: "resume a session"}, run: (*Controller).resumeCommand, args: (*Controller).sessionCandidates},
		{Command: Command{Name: "login", Summary: "log in to a model provider"}, run: (*Controller).loginCommand, args: (*Controller).loginCandidates},
		{Command: Command{Name: "logout", Summary: "remove a model provider's stored credential"}, run: (*Controller).logoutCommand, args: (*Controller).logoutCandidates},
		{Command: Command{Name: "btw", Summary: "ask about the session so far without adding to it", Text: true}, run: (*Controller).btwCommand},
		{Command: Command{Name: "compact", Summary: "summarise the conversation to free context"}, run: (*Controller).compactCommand},
		{Command: Command{Name: "tasks", Summary: "list and stop background tasks"}, run: func(*Controller, context.Context, string) error {
			return ErrShowTasks
		}},
		{Command: Command{Name: "usage", Summary: "show context, plan limits and cost"}, run: func(*Controller, context.Context, string) error {
			return ErrShowUsage
		}},
		{Command: Command{Name: "copy", Summary: "copy the last reply or one of its code blocks"}, run: func(*Controller, context.Context, string) error {
			return ErrCopy
		}},
		{Command: Command{Name: "quit", Summary: "exit kopi"}, run: func(*Controller, context.Context, string) error {
			return ErrQuit
		}},
	}
}

// parse reports whether line is a control command. A "//" prefix is the
// escape for a prompt that starts with "/", so it is not a command.
func parse(line string) (name, args string, isCommand bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "/") || strings.HasPrefix(line, "//") {
		return "", "", false
	}
	name, args, _ = strings.Cut(line[1:], " ")
	return name, strings.TrimSpace(args), true
}

// leadingWord is the input's first whitespace-delimited word without its "/".
func leadingWord(text string) string {
	word, _, _ := strings.Cut(strings.Join(strings.Fields(text), " "), " ")
	return strings.TrimPrefix(word, "/")
}

func isControl(name string) bool {
	return slices.ContainsFunc(commandTable(), func(c command) bool { return c.Name == name })
}

// planCommand enters plan mode; "open" asks the frontend to open the plan file.
func (c *Controller) planCommand(_ context.Context, arg string) error {
	switch arg {
	case "":
		c.enterPlan()
		return nil
	case "open":
		_, err := os.Stat(c.cfg.Plans.Path())
		if err == nil {
			return ErrOpenPlan
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		c.relay.emit(event.Notice{Text: "This session has no plan file yet."})
		return nil
	}
	return argError(ErrUnknownArgument, "/plan takes no argument or open, got %q", arg)
}

func (c *Controller) planCandidates(_ string) ([]Candidate, error) {
	return []Candidate{{Value: "open", Description: "edit the plan file"}}, nil
}

func (c *Controller) resumeCommand(ctx context.Context, id string) error {
	if id == "" {
		return argError(ErrMissingArgument, "/resume needs a session id")
	}
	return c.switchTo(ctx, OpenRequest{ResumeID: id})
}

func (c *Controller) effortCommand(_ context.Context, arg string) error {
	if arg == "" {
		return argError(ErrMissingArgument, "/effort needs a level")
	}
	e, err := pigruntime.ParseEffort(arg)
	if err != nil {
		return argError(ErrUnknownArgument, "/effort: %w", err)
	}
	// Checked before life, which a switch holds while it joins old work: the TUI
	// submits on its event loop.
	c.mu.Lock()
	switch {
	case c.closed:
		c.mu.Unlock()
		return ErrNoSession
	case c.busyLocked():
		c.mu.Unlock()
		return ErrBusy
	}
	c.mu.Unlock()
	// Held so that it cannot touch the runtime after Close.
	c.life.Lock()
	defer c.life.Unlock()
	c.mu.Lock()
	closed, sess := c.closed, c.main.sess
	c.mu.Unlock()
	if closed || sess == nil {
		return ErrNoSession
	}
	if sess.Effort() == "" {
		c.relay.emit(event.Notice{Text: "This model does not reason."})
		return nil
	}
	err = sess.SetEffort(e)
	c.effort = e
	c.relay.emit(event.EffortChanged{})
	if err != nil {
		return err
	}
	level := sess.Effort()
	notice := fmt.Sprintf("Effort set to %s until kopi exits.", arg)
	if level != arg {
		notice += fmt.Sprintf(" This model uses %s.", level)
	}
	c.relay.emit(event.Notice{Text: notice})
	return nil
}

func (c *Controller) effortCandidates(_ string) ([]Candidate, error) {
	c.mu.Lock()
	sess := c.main.sess
	c.mu.Unlock()
	if sess == nil {
		return nil, nil
	}
	current := sess.Effort()
	if current == "" {
		return nil, nil
	}
	var out []Candidate
	for _, name := range sess.Efforts() {
		cand := Candidate{Value: name}
		if name == current {
			cand.Description = "current"
		}
		out = append(out, cand)
	}
	return out, nil
}

// modelCommand switches the main session to ref in the background; a failure
// after the checks arrives as an Error event. Later sessions and work that
// names no model follow it, among them a running workflow's later agent() calls
// and the WebFetch, WebSearch and classifier calls of running agents; running
// subagents keep their model. It marks the change before returning, so no turn
// starts, and no switch or login begins, until the model has changed. The
// goroutine is not in wg, for the reason switchTo's is not.
func (c *Controller) modelCommand(ctx context.Context, ref string) error {
	if ref == "" {
		return argError(ErrMissingArgument, "/model needs a provider/id")
	}
	provider, _, err := config.ParseModelRef(ref)
	if err != nil {
		return argError(ErrUnknownArgument, "/model: %w", err)
	}
	sess, err := c.beginModelChange()
	if err != nil {
		return err
	}
	go func() {
		// Held so that it cannot touch the runtime after Close.
		c.life.Lock()
		defer c.life.Unlock()
		defer c.endModelChange()
		if c.isClosed() {
			return
		}
		if err := c.changeModel(ctx, sess, provider, ref); err != nil {
			c.relay.emit(event.Error{Err: err})
		}
	}()
	return nil
}

func (c *Controller) changeModel(ctx context.Context, sess *pigruntime.Session, provider, ref string) error {
	saveErr := c.rt.SetModel(ctx, sess, ref)
	if saveErr != nil && !errors.Is(saveErr, pigruntime.ErrModelNotSaved) {
		if errors.Is(saveErr, pigruntime.ErrNoCredential) {
			return loginHint(saveErr, provider)
		}
		return saveErr
	}
	c.mu.Lock()
	c.model = ref
	c.mu.Unlock()
	c.offerSearch(sess)
	c.limits.force()
	c.relay.emit(event.ModelChanged{Model: ref})
	if saveErr != nil {
		return saveErr
	}
	c.relay.emit(event.Notice{Text: fmt.Sprintf("Using %s until kopi exits.", ref)})
	return nil
}

// beginModelChange returns the main session once nothing prevents changing its
// model, and marks the change in the same section that checked for work, so a
// wake cannot start a turn before endModelChange.
func (c *Controller) beginModelChange() (*pigruntime.Session, error) {
	c.queue.Lock()
	defer c.queue.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.closed:
		return nil, ErrNoSession
	case c.login != nil:
		return nil, ErrLoggingIn
	case c.busyLocked():
		return nil, ErrBusy
	case c.main.work != nil:
		return nil, fmt.Errorf("failed to change model: %w", ErrWorkStillRunning)
	case c.main.sess == nil:
		return nil, ErrNoSession
	}
	c.changingModel = true
	return c.main.sess, nil
}

// endModelChange ends the mark and starts the turn a notice that arrived
// meanwhile asks for.
func (c *Controller) endModelChange() {
	c.queue.Lock()
	defer c.queue.Unlock()
	c.mu.Lock()
	c.changingModel = false
	c.main.advanceLocked(true)
}

// compactCommand compacts the main session in a turn of its own.
func (c *Controller) compactCommand(ctx context.Context, instructions string) error {
	return c.main.startCompact(ctx, instructions)
}

// Arguments returns the candidates for command name's argument, given the text
// typed so far, which only a Typed command reads; nil when it takes none. It may
// read every session file, so frontends call it off their event loop.
func (c *Controller) Arguments(name, typed string) ([]Candidate, error) {
	cmds := commandTable()
	i := slices.IndexFunc(cmds, func(cmd command) bool { return cmd.Name == name })
	if i < 0 || cmds[i].args == nil {
		return nil, nil
	}
	if !cmds[i].Typed {
		// Held so that it cannot touch the runtime after Close.
		c.life.Lock()
		defer c.life.Unlock()
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil, nil
	}
	return cmds[i].args(c, typed)
}

func (c *Controller) modelCandidates(_ string) ([]Candidate, error) {
	models, err := c.rt.Models(context.Background())
	if err != nil {
		return nil, err
	}
	current := c.Model()
	out := make([]Candidate, 0, len(models))
	for _, m := range models {
		desc := m.Name
		if m.Ref == current {
			desc += " (current)"
		}
		out = append(out, Candidate{Value: m.Ref, Description: desc})
	}
	return out, nil
}

func (c *Controller) sessionCandidates(_ string) ([]Candidate, error) {
	sessions, err := c.Sessions()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	active := c.sessID
	c.mu.Unlock()
	out := make([]Candidate, 0, len(sessions))
	for _, s := range sessions {
		if s.ID == active {
			continue
		}
		label := s.Title
		if label == "" {
			label, _, _ = strings.Cut(s.FirstMessage, "\n")
		}
		out = append(out, Candidate{Value: s.ID, Label: label, Modified: s.Modified})
	}
	return out, nil
}
