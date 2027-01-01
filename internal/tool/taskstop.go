package tool

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/keyute/kopi/internal/policy"
)

type taskIDArgs struct {
	TaskID string `json:"task_id"`
}

// NewTaskStop returns the tool that stops a background task.
func NewTaskStop(tasks *Tasks) Tool {
	return newTaskStop(tasks.Stop, "Stops a running background task, a command or a subagent; a command is killed with the processes it started.")
}

type ownedTaskStopper interface {
	StopOwned(id, owner string) (TaskInfo, bool, error)
}

// NewAgentTaskStop returns the tool that stops only the subagent's commands.
func NewAgentTaskStop(tasks ownedTaskStopper, owner func() string) Tool {
	return newTaskStop(func(id string) (TaskInfo, bool, error) {
		return tasks.StopOwned(id, owner())
	}, "Stops one of your managed background commands, killing it with the processes it started.")
}

func newTaskStop(stop func(string) (TaskInfo, bool, error), description string) Tool {
	return Tool{
		Name:        "TaskStop",
		Label:       "TaskStop",
		Description: description,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"task_id": map[string]any{
					"type":        "string",
					"description": "The task id, such as t1.",
				},
			},
			"required":             []string{"task_id"},
			"additionalProperties": false,
		},
		Capability: policy.Read,
		Run: func(_ context.Context, raw json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			args, err := decodeArgs[taskIDArgs](raw)
			if err != nil {
				return Result{}, err
			}
			if strings.TrimSpace(args.TaskID) == "" {
				return Result{}, fmt.Errorf("%w: task_id is required", ErrInvalidArgs)
			}
			if _, err := admit(policy.Target{}); err != nil {
				return Result{}, err
			}
			info, stopped, err := stop(args.TaskID)
			if err != nil {
				return Result{}, err
			}
			status := "stopped"
			if !stopped {
				status = "already " + info.StatusText()
			}
			return Result{Text: fmt.Sprintf("Task %s %s.%s\n%s", info.ID, status, namedTaskResult, TaskName(info))}, nil
		},
		Display: Display{
			Phrase: func(raw json.RawMessage) Phrase {
				return Phrase{stopVerb, taskObject(raw)}
			},
			Body:    func(string) string { return "" },
			Summary: taskStopSummary,
			Action:  Action{Verb: stopVerb, One: "task", Many: "tasks"},
			Outcome: func(_ json.RawMessage, output string) Outcome {
				o := taskOutcome(stopVerb, output)
				o.Nothing = taskStopSummary(output) != ""
				return o
			},
			Subject: func(raw json.RawMessage, _ string) string {
				var args taskIDArgs
				_ = json.Unmarshal(raw, &args)
				return args.TaskID
			},
		},
	}
}

var stopVerb = Verb{"Stop", "Stopped"}

// taskStopSummary is "" for a task this call stopped, which the title says.
func taskStopSummary(output string) string {
	if summary := taskSummary(output); summary != "stopped" {
		return summary
	}
	return ""
}

// taskObject runs before the arguments are validated, so it decodes leniently.
func taskObject(raw json.RawMessage) string {
	var args taskIDArgs
	_ = json.Unmarshal(raw, &args)
	return cmp.Or(args.TaskID, "task")
}

// taskSummary relies on the result's first line reading "Task <id> <status>.",
// optionally followed by the named-result discriminator.
func taskSummary(output string) string {
	first, _, _ := strings.Cut(output, "\n")
	parts := strings.SplitN(strings.TrimSuffix(first, namedTaskResult), " ", 3)
	if len(parts) < 3 {
		return ""
	}
	return strings.TrimSuffix(parts[2], ".")
}

// namedTaskResult distinguishes metadata from legacy output beginning with a
// name-like line. Unmarked results must keep that line as output.
const namedTaskResult = " [named task]"

// Kinds of the name line a task result carries after its first line.
const (
	nameAgent    = "Agent"
	nameCommand  = "Command"
	nameWorkflow = "Workflow"
)

// TaskName is the line that names a task by what it is: "Agent: explore › look",
// "Command: make test" or "Workflow: audit", each on one line. Only a command is
// cut like a Bash title; a description keeps its first line.
func TaskName(info TaskInfo) string {
	if info.Agent == "" {
		return nameCommand + ": " + titleLine(info.Command)
	}
	description, _, _ := strings.Cut(strings.TrimSpace(info.Command), "\n")
	if info.Agent == WorkflowAgent {
		return nameWorkflow + ": " + description
	}
	return nameAgent + ": " + info.Agent + " › " + description
}

// readTaskName returns the kind and name of the name line on output's second
// line; ok is false for a result without one.
func readTaskName(output string) (kind, name string, ok bool) {
	first, rest, _ := strings.Cut(output, "\n")
	if !strings.HasSuffix(first, namedTaskResult) {
		return "", "", false
	}
	line, _, _ := strings.Cut(rest, "\n")
	for _, k := range []string{nameAgent, nameCommand, nameWorkflow} {
		if name, ok := strings.CutPrefix(line, k+": "); ok {
			return k, name, true
		}
	}
	return "", "", false
}

// taskSubject names the task in output for a row, and gives its noun:
// "explore › look" and "agent", "shell make test" and "shell".
func taskSubject(output string) (subject, noun string, ok bool) {
	kind, name, ok := readTaskName(output)
	switch {
	case !ok:
		return "", "", false
	case kind == nameAgent:
		return name, "agent", true
	case kind == nameCommand:
		return "shell " + name, "shell", true
	}
	return "workflow › " + name, "workflow", true
}

// taskOutcome names the task in output, as in "Stopped explore › look", and
// counts it by its kind. Without a name line it is zero.
func taskOutcome(verb Verb, output string) Outcome {
	subject, noun, ok := taskSubject(output)
	if !ok {
		return Outcome{}
	}
	return Outcome{Phrase: Phrase{verb, subject}, Action: Action{Verb: verb, One: noun, Many: noun + "s"}}
}
