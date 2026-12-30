package tool

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/keyute/kopi/internal/policy"
)

type sendMessageArgs struct {
	To      string `json:"to"`
	Message string `json:"message"`
}

// NewSendMessage returns the tool that sends a message to a subagent.
func NewSendMessage(agents Agents) Tool {
	return Tool{
		Name:        "SendMessage",
		Label:       "SendMessage",
		Description: "Sends a message to a subagent by its task id. A running subagent reads it when its current step ends; one that has ended starts again with its earlier context and reports again when it ends.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"to": map[string]any{
					"type":        "string",
					"description": "The subagent's task id, such as t3.",
				},
				"message": map[string]any{
					"type":        "string",
					"description": "The message to send.",
				},
			},
			"required":             []string{"to", "message"},
			"additionalProperties": false,
		},
		Capability: policy.Read,
		Run: func(ctx context.Context, raw json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			args, err := decodeArgs[sendMessageArgs](raw)
			if err != nil {
				return Result{}, err
			}
			if strings.TrimSpace(args.To) == "" {
				return Result{}, fmt.Errorf("%w: to is required", ErrInvalidArgs)
			}
			if strings.TrimSpace(args.Message) == "" {
				return Result{}, fmt.Errorf("%w: message is required", ErrInvalidArgs)
			}
			if _, err := admit(policy.Target{}); err != nil {
				return Result{}, err
			}
			to, outcome, err := agents.Message(ctx, args.To, args.Message)
			if err != nil {
				return Result{}, err
			}
			text := fmt.Sprintf("Message queued for %s.", args.To)
			switch outcome {
			case MessageResumed:
				text = fmt.Sprintf("Agent %s continued.", args.To)
			case MessageEnded:
				text = fmt.Sprintf("Agent %s has ended; this message was not delivered. Its report follows.", args.To)
			}
			if to.ID != "" {
				text += namedTaskResult + "\n" + TaskName(to)
			}
			return Result{Text: text}, nil
		},
		Display: Display{
			Phrase: func(raw json.RawMessage) Phrase {
				return Phrase{messageVerb, sendMessageObject(raw)}
			},
			Summary: func(output string) string {
				switch sendMessageOutcome(output) {
				case MessageResumed:
					return "continued"
				case MessageEnded:
					return "agent ended"
				}
				return "queued"
			},
			Change: func(raw json.RawMessage) (string, []PreviewLine) {
				var args sendMessageArgs
				_ = json.Unmarshal(raw, &args)
				return "", previewLines(Context, args.Message)
			},
			Action: Action{Verb: messageVerb, One: "agent", Many: "agents"},
			Outcome: func(_ json.RawMessage, output string) Outcome {
				o := taskOutcome(messageVerb, output)
				// An agent that has ended is not delivered to.
				o.Nothing = sendMessageOutcome(output) == MessageEnded
				return o
			},
			Subject: func(raw json.RawMessage, _ string) string {
				var args sendMessageArgs
				_ = json.Unmarshal(raw, &args)
				return args.To
			},
		},
	}
}

// sendMessageOutcome reads which result the first line of output is.
func sendMessageOutcome(output string) MessageOutcome {
	first, _, _ := strings.Cut(output, "\n")
	first = strings.TrimSuffix(first, namedTaskResult)
	switch {
	case strings.HasSuffix(first, " continued."):
		return MessageResumed
	case strings.HasSuffix(first, " Its report follows."):
		return MessageEnded
	}
	return MessageQueued
}

var messageVerb = Verb{"Message", "Messaged"}

// sendMessageObject runs before the arguments are validated, so it decodes leniently.
func sendMessageObject(raw json.RawMessage) string {
	var args sendMessageArgs
	_ = json.Unmarshal(raw, &args)
	return cmp.Or(args.To, "agent")
}
