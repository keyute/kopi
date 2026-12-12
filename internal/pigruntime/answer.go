package pigruntime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Pi-in-Go/PiG/agent"
	"github.com/Pi-in-Go/PiG/ai"
)

// Effort is how much the model reasons before it answers.
type Effort int

const (
	DefaultEffort Effort = iota // the model's own default
	LowestEffort                // the lowest level the model supports
	MediumEffort
	OffEffort // no reasoning
	LowEffort
	HighEffort
	XHighEffort
	MaxEffort
)

var effortNames = map[string]Effort{
	"off": OffEffort, "minimal": LowestEffort, "low": LowEffort, "medium": MediumEffort,
	"high": HighEffort, "xhigh": XHighEffort, "max": MaxEffort,
}

// ParseEffort returns the Effort named off, minimal, low, medium, high, xhigh or max.
func ParseEffort(name string) (Effort, error) {
	e, ok := effortNames[name]
	if !ok {
		return DefaultEffort, fmt.Errorf("effort %q: %w", name, ErrUnknownEffort)
	}
	return e, nil
}

// thinkingLevel is PiG's level for e, "" for DefaultEffort. PiG clamps a level
// the model does not support to the nearest one it does.
func (e Effort) thinkingLevel() ai.ModelThinkingLevel {
	switch e {
	case OffEffort:
		return ai.ThinkingOff
	case LowestEffort:
		return ai.ThinkingMinimal
	case LowEffort:
		return ai.ThinkingLow
	case MediumEffort:
		return ai.ThinkingMedium
	case HighEffort:
		return ai.ThinkingHigh
	case XHighEffort:
		return ai.ThinkingXHigh
	case MaxEffort:
		return ai.ThinkingMax
	}
	return ""
}

// Answer has model ("provider/id") reply once to prompt under system,
// outside any session. What the request used is recorded in the log of
// total's session, whose usage it belongs to, as made for purpose; nil records
// nothing.
func (r *Runtime) Answer(ctx context.Context, total *Session, model string, effort Effort, purpose, system, prompt string) (string, error) {
	m, err := r.usableModel(ctx, model)
	if err != nil {
		return "", fmt.Errorf("failed to answer with model %q: %w", model, err)
	}
	opts := ai.StreamOptions{Thinking: effort.thinkingLevel().ReasoningOption()}
	text, err := r.complete(ctx, total, m, plainContext(system, prompt), purpose, func(content []ai.AssistantContentBlock) string {
		return ai.ContentText(content, "\n")
	}, opts)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("failed to answer with model %q: %w", model, err)
	}
	return text, nil
}

// AnswerFrom has sess's own model, at its current effort, reply once to prompt
// after the session so far, and returns the reply's text. The prompt and the
// reply are not added to the session's messages, a tool call in the reply is
// ignored and never runs, and the session's turn, if one is running, is not
// disturbed. What the request used is recorded in the session's log, as made
// for purpose. A reply of no text fails with ErrNoAnswer.
func (r *Runtime) AnswerFrom(ctx context.Context, sess *Session, purpose, prompt string) (string, error) {
	// PiG writes the system message, which carries the prompt sections and the
	// tool declarations, into the session's messages before each of its loop's
	// requests, so they go out as of the last one: none before the first prompt,
	// and a change since is not in them yet. PiG's loop also runs per-request
	// steps it keeps unexported (re-projecting the session, hiding the
	// declarations a loadout hook hides, which Kopi installs none of, and the
	// per-request image limit); this request skips them.
	c := ai.Context{Messages: append(agent.ConvertToLLM(sess.inner.Messages()),
		ai.UserMessage{Content: ai.UserText(prompt), Timestamp: time.Now().UnixMilli()})}
	// The session's id routes the provider's prompt cache as the loop's own
	// requests do. DisableContinuation keeps this request from using or
	// replacing the session's server-side continuation state (Anthropic message
	// threads), as PiG's cache warming sets it for a replay. The request goes
	// over SSE because PiG's Codex websocket transport keeps per-session
	// connection and fallback state under that id, which the loop owns.
	// RepairToolFlow repairs tool results as the loop's requests do.
	opts := ai.StreamOptions{
		Thinking:            sess.inner.ThinkingLevel().ReasoningOption(),
		RepairToolFlow:      true,
		SessionID:           sess.inner.ID(),
		DisableContinuation: true,
		Transport:           ai.TransportSSE,
	}
	text, err := r.complete(ctx, sess, sess.inner.Model(), c, purpose, func(content []ai.AssistantContentBlock) string {
		return ai.ContentText(content, "\n")
	}, opts)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("failed to answer the side question: %w", err)
	}
	return text, nil
}

func plainContext(system, prompt string) ai.Context {
	return ai.Context{
		SystemPrompt: system,
		Messages:     []ai.Message{ai.UserMessage{Content: ai.UserText(prompt), Timestamp: time.Now().UnixMilli()}},
	}
}

// complete asks m once and returns the text join makes of its content. The
// request's usage is recorded in total's log as made for purpose, also when it
// fails; nil records nothing. Without text it fails with ErrNoAnswer.
func (r *Runtime) complete(ctx context.Context, total *Session, m *ai.Model, c ai.Context, purpose string, join func([]ai.AssistantContentBlock) string, opts ...ai.StreamOptions) (string, error) {
	msg := r.svcs.ModelRuntime().CompleteSimple(ctx, m, c, opts...)
	if msg != nil && total != nil {
		// The key PiG's accounting gives an assistant message, so the row merges
		// with the session's own.
		total.recordUsage("side", cmp.Or(msg.Provider, m.ProviderMeta.ProviderID), cmp.Or(msg.ResponseModel, msg.Model, m.ID), purpose, msg.Usage)
	}
	// PiG reports a failed request only on the message, never as a Go error.
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if msg == nil {
		return "", ErrNoAnswer
	}
	if msg.StopReason == ai.StopReasonError || msg.StopReason == ai.StopReasonAborted {
		return "", errors.New(pigTexts.Replace(msg.ErrorMessage))
	}
	text := strings.TrimSpace(join(msg.Content))
	if text == "" {
		return "", ErrNoAnswer
	}
	return text, nil
}
