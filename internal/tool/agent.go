package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/subagent"
)

// Agents starts and messages subagents.
type Agents interface {
	// Launch starts agent on prompt in the background and returns its task id.
	Launch(ctx context.Context, agent, description, prompt string) (id string, err error)
	// Message delivers message to the subagent task id; to is that task, zero when it cannot be read,
	// and outcome says what became of the message.
	Message(ctx context.Context, id, message string) (to TaskInfo, outcome MessageOutcome, err error)
}

// MessageOutcome is what became of a message to a subagent.
type MessageOutcome int

const (
	// MessageQueued: the subagent was running and reads it at its next step.
	MessageQueued MessageOutcome = iota
	// MessageResumed: the subagent had ended and runs again with it.
	MessageResumed
	// MessageEnded: the subagent ended and its end notice has not been read yet;
	// the message was not delivered.
	MessageEnded
)

type agentArgs struct {
	Description  string `json:"description"`
	Prompt       string `json:"prompt"`
	SubagentType string `json:"subagent_type"`
}

// NewAgent returns the tool that starts a subagent defined in defs. waitOffered
// says TaskWait is offered, which the launch result then names.
func NewAgent(defs []subagent.Definition, agents Agents, waitOffered bool) Tool {
	names := make([]string, len(defs))
	for i, d := range defs {
		names[i] = d.Name
	}
	return Tool{
		Name:        "Agent",
		Label:       "Agent",
		Description: agentDescription(defs),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"description": map[string]any{
					"type":        "string",
					"description": "Task title: ≤6 words; 36 display columns visible.",
				},
				"prompt": map[string]any{
					"type":        "string",
					"description": "Include relevant context. The subagent cannot see this conversation or read the session's plan file.",
				},
				"subagent_type": map[string]any{
					"type":        "string",
					"enum":        names,
					"description": "Name of the subagent to run.",
				},
			},
			"required":             []string{"description", "prompt", "subagent_type"},
			"additionalProperties": false,
		},
		Capability: policy.Read,
		Run: func(ctx context.Context, raw json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			args, err := decodeArgs[agentArgs](raw)
			if err != nil {
				return Result{}, err
			}
			if strings.TrimSpace(args.Description) == "" {
				return Result{}, fmt.Errorf("%w: description is required", ErrInvalidArgs)
			}
			if strings.TrimSpace(args.Prompt) == "" {
				return Result{}, fmt.Errorf("%w: prompt is required", ErrInvalidArgs)
			}
			if !slices.Contains(names, args.SubagentType) {
				return Result{}, fmt.Errorf("%w: %s", ErrUnknownAgent, args.SubagentType)
			}
			if _, err := admit(policy.Target{}); err != nil {
				return Result{}, err
			}
			id, err := agents.Launch(ctx, args.SubagentType, args.Description, args.Prompt)
			if err != nil {
				return Result{}, err
			}
			return Result{Text: fmt.Sprintf("Agent %s started.", id) + launchTail(waitOffered)}, nil
		},
		Display: Display{
			Phrase: func(raw json.RawMessage) Phrase {
				var args agentArgs
				_ = json.Unmarshal(raw, &args)
				if args.SubagentType == "" || args.Description == "" {
					return Phrase{launchVerb, "agent"}
				}
				return Phrase{launchVerb, args.SubagentType + " › " + args.Description}
			},
			Change: func(raw json.RawMessage) (string, []PreviewLine) {
				var args agentArgs
				_ = json.Unmarshal(raw, &args)
				return "", previewLines(Context, args.Prompt)
			},
			Action: Action{Verb: launchVerb, One: "agent", Many: "agents"},
		},
	}
}

// launchTail ends the result of a launch with how the task's end arrives and,
// when TaskWait is offered, that it waits for it.
func launchTail(waitOffered bool) string {
	if waitOffered {
		return " Its end is reported to you; TaskWait waits for it."
	}
	return " Its end is reported to you."
}

var launchVerb = Verb{"Launch", "Launched"}

// agentDescription lists the subagents in the order given.
func agentDescription(defs []subagent.Definition) string {
	desc := "A subagent is another agent with its own context, instructions and tools. " +
		"A call returns at once with a task id while the subagent runs in the background; its end is reported to you with its final message. " +
		"TaskStop stops it, and SendMessage sends it a further message."
	if len(defs) == 0 {
		return desc
	}
	var b strings.Builder
	b.WriteString(desc + " Subagents:")
	writeDefinitions(&b, defs)
	return b.String()
}

// writeDefinitions writes one "name: description" line per definition, in the order given.
func writeDefinitions(b *strings.Builder, defs []subagent.Definition) {
	for _, d := range defs {
		b.WriteString("\n" + d.Name + ": " + d.Description)
	}
}
