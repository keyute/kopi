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
func NewTaskWait(waking func(context.Context) bool) Tool {
	pause := Verb{"Pause", "Paused"}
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
		Run: func(ctx context.Context, _ json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			if _, err := admit(policy.Target{}); err != nil {
				return Result{}, err
			}
			if !waking(ctx) {
				return Result{Text: "No running task would resume you."}, nil
			}
			return Result{Text: taskWaiting, EndTurn: true}, nil
		},
		Display: Display{
			Phrase: func(json.RawMessage) Phrase { return Phrase{pause, "for tasks"} },
			Body:   func(string) string { return "" },
			Summary: func(output string) string {
				if output == taskWaiting {
					return ""
				}
				return "nothing to wait for"
			},
			Action: Action{Verb: pause, One: "for tasks"},
			Outcome: func(_ json.RawMessage, output string) Outcome {
				return Outcome{Nothing: output != taskWaiting}
			},
		},
	}
}
