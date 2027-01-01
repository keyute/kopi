package tool

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/keyute/kopi/internal/policy"
)

type taskLister interface {
	List() []TaskInfo
}

// NewTaskList lists all running tasks when owner is nil, or only running
// commands of the subagent that owner identifies at call time.
func NewTaskList(tasks taskLister, owner func() string) Tool {
	description := "Lists running background tasks."
	if owner != nil {
		description = "Lists your running managed background commands."
	}
	list := Verb{"List", "Listed"}
	return Tool{
		Name:        "TaskList",
		Label:       "TaskList",
		Description: description,
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
		Capability: policy.Read,
		Run: func(_ context.Context, raw json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			if _, err := decodeArgs[struct{}](raw); err != nil {
				return Result{}, err
			}
			if _, err := admit(policy.Target{}); err != nil {
				return Result{}, err
			}
			var text string
			if owner == nil {
				text = RunningTasks(tasks.List(), "")
			} else if id := owner(); id != "" {
				text = RunningTasks(tasks.List(), id)
			}
			if text == "" {
				text = "No running tasks."
			}
			return Result{Text: text}, nil
		},
		Display: Display{
			Phrase: func(json.RawMessage) Phrase { return Phrase{list, "running tasks"} },
			Action: Action{Verb: list, One: "running tasks"},
		},
	}
}

// RunningTasks formats a roster in task order. An empty owner sees all
// running tasks; otherwise the roster only includes that subagent's commands.
func RunningTasks(infos []TaskInfo, owner string) string {
	var running []string
	for _, info := range infos {
		if info.Status != TaskRunning || (owner != "" && (info.Owner != owner || info.Agent != "")) {
			continue
		}
		line := info.ID + " " + TaskName(info)
		if info.Owner != "" {
			line += " [owner: " + info.Owner + "]"
		}
		if info.OutputFile != "" {
			line += " [output: " + info.OutputFile + "]"
		}
		running = append(running, line)
	}
	return strings.Join(running, "\n")
}
