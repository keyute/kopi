//go:build unix

package tool

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/policy"
)

func TestAgentTaskStopOnlyStopsTheOwnersCommands(t *testing.T) {
	tasks, events := newTasks(t)
	agent := startAgent(tasks, "review")
	other := startAgent(tasks, "build")
	dir := t.TempDir()
	sh := NewShell(dir, nil)
	command := "read line <'" + mkfifo(t, dir, "gate") + "'"
	main, err := tasks.Start(t.Context(), sh, command)
	require.NoError(t, err)
	foreign, err := tasks.StartOwned(t.Context(), sh, command, other.ID())
	require.NoError(t, err)
	own, err := tasks.StartOwned(t.Context(), sh, command, agent.ID())
	require.NoError(t, err)
	for _, info := range []TaskInfo{main, foreign, own} {
		assert.Equal(t, info, nextEvent(t, events))
	}

	var owner string
	stop := NewAgentTaskStop(tasks, func() string { return owner })
	args := json.RawMessage(`{"task_id":"` + own.ID + `"}`)
	_, err = stop.Run(t.Context(), args, allowTarget)
	require.ErrorIs(t, err, ErrUnknownTask)
	owner = agent.ID()
	for _, id := range []string{agent.ID(), other.ID(), main.ID, foreign.ID, "t99"} {
		out, err := stop.Run(t.Context(), json.RawMessage(`{"task_id":"`+id+`"}`), allowTarget)
		require.ErrorIs(t, err, ErrUnknownTask)
		assert.Equal(t, `failed to find task "`+id+`": unknown task`, err.Error())
		assert.Empty(t, out.Text)
	}
	for _, id := range []string{agent.ID(), other.ID(), main.ID, foreign.ID} {
		info, err := tasks.Output(id)
		require.NoError(t, err)
		assert.Equal(t, TaskRunning, info.Status)
	}

	refused := errors.New("refused")
	_, err = stop.Run(t.Context(), args, func(policy.Target) (policy.Mode, error) { return policy.Plan, refused })
	require.ErrorIs(t, err, refused)
	info, err := tasks.Output(own.ID)
	require.NoError(t, err)
	assert.Equal(t, TaskRunning, info.Status)

	out, err := stop.Run(t.Context(), args, allowTarget)
	require.NoError(t, err)
	assert.Contains(t, out.Text, "Task "+own.ID+" stopped.")
	ended := nextEvent(t, events)
	assert.Equal(t, own.ID, ended.ID)
	assert.Equal(t, agent.ID(), ended.Owner)
	assert.Equal(t, TaskStopped, ended.Status)
	assert.True(t, ended.StoppedByOwner)

	out, err = NewTaskStop(tasks).Run(t.Context(), json.RawMessage(`{"task_id":"`+foreign.ID+`"}`), allowTarget)
	require.NoError(t, err)
	assert.Contains(t, out.Text, "Task "+foreign.ID+" stopped.")
	ended = nextEvent(t, events)
	assert.Equal(t, foreign.ID, ended.ID)
	assert.Equal(t, other.ID(), ended.Owner)
	assert.Equal(t, TaskStopped, ended.Status)
	assert.False(t, ended.StoppedByOwner)

	info, stopped, err := tasks.StopOwned(foreign.ID, other.ID())
	require.NoError(t, err)
	assert.False(t, stopped)
	assert.False(t, info.StoppedByOwner)
}
