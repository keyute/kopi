package tool

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/policy"
)

func TestRunningTasks(t *testing.T) {
	infos := []TaskInfo{
		{ID: "t1", Agent: "explore", Command: "inspect\nmore", Status: TaskRunning},
		{ID: "t2", Command: "main", Status: TaskRunning},
		{ID: "t3", Command: "make\nmore", Owner: "t1", Status: TaskRunning, OutputFile: "/out/t3"},
		{ID: "t4", Agent: WorkflowAgent, Command: "audit", Status: TaskRunning},
		{ID: "t5", Command: "done", Owner: "t1", Status: TaskCompleted},
		{ID: "t6", Command: "test", Owner: "t7", Status: TaskRunning},
	}
	assert.Equal(t, "t1 Agent: explore › inspect\nt2 Command: main\nt3 Command: make … [owner: t1] [output: /out/t3]\nt4 Workflow: audit\nt6 Command: test [owner: t7]", RunningTasks(infos, ""))
	assert.Equal(t, "t3 Command: make … [owner: t1] [output: /out/t3]", RunningTasks(infos, "t1"))
	assert.Empty(t, RunningTasks(infos, "t4"))
	assert.Empty(t, RunningTasks(nil, ""))
}

type listTasksFunc func() []TaskInfo

func (f listTasksFunc) List() []TaskInfo { return f() }

func TestTaskListRequiresAdmissionBeforeListing(t *testing.T) {
	listed := false
	tasks := listTasksFunc(func() []TaskInfo {
		listed = true
		return []TaskInfo{
			{ID: "t1", Command: "build", Owner: "t2", Status: TaskRunning},
			{ID: "t3", Command: "test", Status: TaskRunning},
		}
	})
	var owner string
	resolved := false
	list := NewTaskList(tasks, func() string {
		resolved = true
		return owner
	})
	assert.Equal(t, policy.Read, list.Capability)
	assert.Nil(t, list.Target)
	refused := errors.New("refused")

	_, err := list.Run(t.Context(), json.RawMessage(`{}`), func(target policy.Target) (policy.Mode, error) {
		assert.Equal(t, policy.Target{}, target)
		return policy.Plan, refused
	})
	require.ErrorIs(t, err, refused)
	assert.False(t, resolved)
	assert.False(t, listed)

	out, err := list.Run(t.Context(), json.RawMessage(`{}`), allowTarget)
	require.NoError(t, err)
	assert.True(t, resolved)
	assert.False(t, listed)
	assert.Equal(t, "No running tasks.", out.Text)
	assert.False(t, out.EndTurn)

	owner = "t2"
	out, err = list.Run(t.Context(), json.RawMessage(`{}`), allowTarget)
	require.NoError(t, err)
	assert.True(t, listed)
	assert.Equal(t, "t1 Command: build [owner: t2]", out.Text)

	out, err = NewTaskList(tasks, nil).Run(t.Context(), json.RawMessage(`{}`), allowTarget)
	require.NoError(t, err)
	assert.Equal(t, "t1 Command: build [owner: t2]\nt3 Command: test", out.Text)
}
