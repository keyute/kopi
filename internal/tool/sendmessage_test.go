package tool

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/policy"
)

func TestSendMessageDescribesItself(t *testing.T) {
	tool := NewSendMessage(nil)

	assert.Equal(t, "SendMessage", tool.Name)
	assert.Equal(t, "SendMessage", tool.Label)
	assert.Equal(t, "Sends a message to a subagent by its task id. A running subagent reads it when its current step ends; one that has ended starts again with its earlier context and reports again when it ends.", tool.Description)
	assert.Equal(t, []string{"to", "message"}, tool.Parameters["required"])
	assert.Equal(t, false, tool.Parameters["additionalProperties"])
	assert.Contains(t, tool.Parameters["properties"], "to")
	assert.Contains(t, tool.Parameters["properties"], "message")
	assert.Equal(t, policy.Read, tool.Capability)
	assert.Nil(t, tool.Target)
	assert.False(t, tool.Deferred)
	assert.Equal(t, Action{Verb: Verb{"Message", "Messaged"}, One: "agent", Many: "agents"}, tool.Display.Action)
}

func TestSendMessageQueuesResumesAndRefusesAnEndedAgent(t *testing.T) {
	to := TaskInfo{ID: "t3", Agent: "explore", Command: "look"}
	for _, tc := range []struct {
		outcome MessageOutcome
		text    string
	}{
		{MessageQueued, "Message queued for t3. [named task]\nAgent: explore › look"},
		{MessageResumed, "Agent t3 continued. [named task]\nAgent: explore › look"},
		{MessageEnded, "Agent t3 has ended; this message was not delivered. Its report follows. [named task]\nAgent: explore › look"},
	} {
		agents := &fakeAgents{outcome: tc.outcome, to: to}
		admit := func(target policy.Target) (policy.Mode, error) {
			assert.Equal(t, policy.Target{}, target)
			assert.Empty(t, agents.messages)
			return policy.Execute, nil
		}

		out, err := NewSendMessage(agents).Run(t.Context(), json.RawMessage(`{"to":"t3","message":"hi"}`), admit)

		require.NoError(t, err)
		assert.Equal(t, tc.text, out.Text)
		assert.Equal(t, [][2]string{{"t3", "hi"}}, agents.messages)
	}
}

func TestSendMessageRejectsInvalidArgsBeforeAdmission(t *testing.T) {
	agents := &fakeAgents{}
	tool := NewSendMessage(agents)
	for _, raw := range []string{`{`, `{"to":"t3"}`, `{"to":" ","message":"hi"}`, `{"to":"t3","message":""}`, `{"to":"t3","message":"hi","extra":1}`} {
		_, err := tool.Run(t.Context(), json.RawMessage(raw), func(policy.Target) (policy.Mode, error) {
			t.Error("admit called")
			return policy.Execute, nil
		})
		assert.ErrorIs(t, err, ErrInvalidArgs, raw)
	}
	assert.Empty(t, agents.messages)
}

func TestSendMessageDoesNotSendWithoutAdmission(t *testing.T) {
	agents := &fakeAgents{}
	refused := errors.New("refused")

	_, err := NewSendMessage(agents).Run(t.Context(), json.RawMessage(`{"to":"t3","message":"hi"}`), func(policy.Target) (policy.Mode, error) {
		return policy.Execute, refused
	})

	require.ErrorIs(t, err, refused)
	assert.Empty(t, agents.messages)
}

func TestSendMessageReturnsMessageError(t *testing.T) {
	_, err := NewSendMessage(&fakeAgents{err: ErrUnknownTask}).Run(t.Context(), json.RawMessage(`{"to":"t9","message":"hi"}`), allowTarget)

	assert.ErrorIs(t, err, ErrUnknownTask)
}

func TestSendMessageDisplay(t *testing.T) {
	tool := NewSendMessage(nil)

	assert.Equal(t, "Message t3", tool.Display.Phrase(json.RawMessage(`{"to":"t3","message":"hi"}`)).Title())
	assert.Equal(t, "Message agent", tool.Display.Phrase(json.RawMessage(`{}`)).Title())
	assert.Equal(t, "Messaged t3", tool.Display.Phrase(json.RawMessage(`{"to":"t3","message":"hi"}`)).Done())
	assert.Nil(t, tool.Display.Body)
	assert.Equal(t, "queued", tool.Display.Summary("Message queued for t3. [named task]\nAgent: explore › look"))
	assert.Equal(t, "continued", tool.Display.Summary("Agent t3 continued. [named task]\nAgent: explore › look"))
	assert.Equal(t, "agent ended", tool.Display.Summary("Agent t3 has ended; this message was not delivered. Its report follows. [named task]\nAgent: explore › look"))
	assert.Equal(t, "queued", tool.Display.Summary("Message queued for t3."))
	assert.Equal(t, "continued", tool.Display.Summary("Agent t3 continued."))

	_, lines := tool.Display.Change(json.RawMessage(`{"to":"t3","message":"a\nb"}`))
	assert.Equal(t, []PreviewLine{{Kind: Context, Text: "a"}, {Kind: Context, Text: "b"}}, lines)
}

func TestSendMessageOutcome(t *testing.T) {
	tool := NewSendMessage(nil)
	args := json.RawMessage(`{"to":"t3","message":"hi"}`)

	got := tool.Display.Outcome(args, "Agent t3 continued. [named task]\nAgent: explore › look")
	assert.Equal(t, "Messaged explore › look", got.Phrase.Done())
	assert.Equal(t, Action{Verb: Verb{"Message", "Messaged"}, One: "agent", Many: "agents"}, got.Action)
	assert.False(t, got.Nothing)
	assert.Equal(t, "t3", tool.Display.Subject(args, "Agent t3 continued. [named task]\nAgent: explore › look"))

	ended := "Agent t3 has ended; this message was not delivered. Its report follows. [named task]\nAgent: explore › look"
	got = tool.Display.Outcome(args, ended)
	assert.Equal(t, "Message explore › look", got.Phrase.Title())
	assert.True(t, got.Nothing, "nothing was delivered")
	assert.Equal(t, "t3", tool.Display.Subject(args, ended))

	assert.Equal(t, Outcome{Nothing: true}, tool.Display.Outcome(args, "Agent t3 has ended; this message was not delivered. Its report follows."))
	assert.Equal(t, Outcome{}, tool.Display.Outcome(args, "Message queued for t3."))
}

func TestSendMessageOmitsTheNameLineWhenTheLookupFailed(t *testing.T) {
	out, err := NewSendMessage(&fakeAgents{}).Run(t.Context(), json.RawMessage(`{"to":"t3","message":"hi"}`), allowTarget)

	require.NoError(t, err)
	assert.Equal(t, "Message queued for t3.", out.Text)
}
