package tool

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/policy"
)

func TestTaskWaitDescribesItself(t *testing.T) {
	tool := NewTaskWait(func(context.Context) bool { return true })

	assert.Equal(t, "TaskWait", tool.Name)
	assert.Equal(t, "TaskWait", tool.Label)
	assert.Equal(t, "Ends your turn while background tasks run; you are resumed when one ends or the user sends a message.", tool.Description)
	assert.Empty(t, tool.Parameters["properties"])
	assert.Equal(t, false, tool.Parameters["additionalProperties"])
	assert.Equal(t, policy.Read, tool.Capability)
	assert.False(t, tool.Deferred)
	assert.Equal(t, Phrase{Verb{"Pause", "Paused"}, "for tasks"}, tool.Display.Phrase(nil))
	assert.Equal(t, Action{Verb: Verb{"Pause", "Paused"}, One: "for tasks"}, tool.Display.Action)
	assert.Equal(t, Outcome{}, tool.Display.Outcome(nil, "Waiting."))
	assert.Empty(t, tool.Display.Summary("Waiting."))
	assert.Equal(t, Outcome{Nothing: true}, tool.Display.Outcome(nil, "No running task would resume you."))
	assert.Equal(t, "nothing to wait for", tool.Display.Summary("No running task would resume you."))
	assert.Empty(t, tool.Display.Body("Waiting."))
}

func TestTaskWaitEndsTheTurnWhileATaskWouldWakeTheModel(t *testing.T) {
	out, err := NewTaskWait(func(context.Context) bool { return true }).Run(t.Context(), json.RawMessage(`{}`), allowTarget)

	require.NoError(t, err)
	assert.Equal(t, Result{Text: "Waiting.", EndTurn: true}, out)
}

func TestTaskWaitContinuesTheTurnWithNoWakingTask(t *testing.T) {
	out, err := NewTaskWait(func(context.Context) bool { return false }).Run(t.Context(), json.RawMessage(`{}`), allowTarget)

	require.NoError(t, err)
	assert.Equal(t, Result{Text: "No running task would resume you."}, out)
}

func TestTaskWaitIsAdmitted(t *testing.T) {
	var admitted int
	admit := func(target policy.Target) (policy.Mode, error) {
		admitted++
		assert.Equal(t, policy.Target{}, target)
		return policy.Execute, nil
	}

	_, err := NewTaskWait(func(context.Context) bool { return true }).Run(t.Context(), json.RawMessage(`{}`), admit)

	require.NoError(t, err)
	assert.Equal(t, 1, admitted)
}

func TestTaskWaitRefusedCallDoesNotEndTheTurn(t *testing.T) {
	refused := func(policy.Target) (policy.Mode, error) { return 0, policy.ErrUnknownTool }

	out, err := NewTaskWait(func(context.Context) bool { return true }).Run(t.Context(), json.RawMessage(`{}`), refused)

	require.ErrorIs(t, err, policy.ErrUnknownTool)
	assert.Equal(t, Result{}, out)
}
