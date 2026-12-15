package tool

import (
	"context"
	"encoding/json"

	"github.com/keyute/kopi/internal/policy"
)

// taskWaiting is the result of a TaskWait call that ends the turn.
const taskWaiting = "Waiting."

// NewTaskWait returns the tool that ends the turn while background tasks run.
// waking reports whether the end of a running task would resume the model; with
// none that would, the call does not end the turn.
func NewTaskWait(waking func() bool) Tool {
	return Tool{
		Name:        "TaskWait",
		Label:       "TaskWait",
		Description: "Ends your turn while background tasks run; you are resumed when one ends or the user sends a message.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
		Capability: policy.Read,
		Run: func(_ context.Context, _ json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			if _, err := admit(policy.Target{}); err != nil {
				return Result{}, err
			}
			if !waking() {
				return Result{Text: "No running task would resume you."}, nil
			}
			return Result{Text: taskWaiting, EndTurn: true}, nil
		},
		Display: Display{
			Title: func(json.RawMessage) string { return "TaskWait" },
			Done:  func(json.RawMessage) string { return "Paused to wait for tasks" },
			Body:  func(string) string { return "" },
			Summary: func(output string) string {
				if output == taskWaiting {
					return ""
				}
				return "nothing to wait for"
			},
			Action: Action{Verb: "Paused", One: "to wait for tasks"},
			Outcome: func(_ json.RawMessage, output string) (string, Action) {
				if output == taskWaiting {
					return "", Action{}
				}
				// Nothing was waited for, so the row keeps the call's title.
				return "TaskWait", Action{Verb: "Found", One: "no task to wait for"}
			},
		},
	}
}
