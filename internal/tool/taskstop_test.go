package tool

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/policy"
)

func TestTaskStopDescribesItself(t *testing.T) {
	tool := NewTaskStop(NewTasks())

	assert.Equal(t, "TaskStop", tool.Name)
	assert.Equal(t, "TaskStop", tool.Label)
	assert.Equal(t, "Stops a running background task, a command or a subagent; a command is killed with the processes it started.", tool.Description)
	assert.Equal(t, []string{"task_id"}, tool.Parameters["required"])
	assert.Equal(t, false, tool.Parameters["additionalProperties"])
	assert.Contains(t, tool.Parameters["properties"], "task_id")
	assert.Equal(t, policy.Read, tool.Capability)
	assert.False(t, tool.Ask)
	assert.Nil(t, tool.Target)
	assert.False(t, tool.Sandboxed)
	assert.False(t, tool.PlanSandboxed)
	assert.False(t, tool.Deferred)
	assert.Equal(t, Action{Verb: Verb{"Stop", "Stopped"}, One: "task", Many: "tasks"}, tool.Display.Action)
}

func TestTaskStopStopsRunningTask(t *testing.T) {
	tasks, events := newTasks(t)
	_, err := tasks.Start(t.Context(), NewShell(t.TempDir(), nil), "sleep 600")
	require.NoError(t, err)
	assert.Equal(t, TaskRunning, nextEvent(t, events).Status)
	tool := NewTaskStop(tasks)

	out, err := tool.Run(t.Context(), json.RawMessage(`{"task_id":"t1"}`), allowTarget)
	require.NoError(t, err)
	assert.Equal(t, "Task t1 stopped. [named task]\nCommand: sleep 600", out.Text)
	ended := nextEvent(t, events)
	assert.Equal(t, "t1", ended.ID)
	assert.Equal(t, TaskStopped, ended.Status)

	out, err = tool.Run(t.Context(), json.RawMessage(`{"task_id":"t1"}`), allowTarget)
	require.NoError(t, err)
	assert.Equal(t, "Task t1 already stopped. [named task]\nCommand: sleep 600", out.Text)
}

func TestTaskStopReportsEndedTask(t *testing.T) {
	tasks, events := newTasks(t)
	_, err := tasks.Start(t.Context(), NewShell(t.TempDir(), nil), "true")
	require.NoError(t, err)
	assert.Equal(t, TaskRunning, nextEvent(t, events).Status)
	assert.Equal(t, TaskCompleted, nextEvent(t, events).Status)

	out, err := NewTaskStop(tasks).Run(t.Context(), json.RawMessage(`{"task_id":"t1"}`), allowTarget)

	require.NoError(t, err)
	assert.Equal(t, "Task t1 already completed (exit code 0). [named task]\nCommand: true", out.Text)
}

func TestTaskStopStopsAgentTask(t *testing.T) {
	tasks, _ := newTasks(t)
	var agent *AgentTask
	agent = tasks.StartAgent("explore", "find it", func() { agent.End(TaskCompleted, "", "late") })
	tool := NewTaskStop(tasks)

	out, err := tool.Run(t.Context(), json.RawMessage(`{"task_id":"t1"}`), allowTarget)
	require.NoError(t, err)
	assert.Equal(t, "Task t1 stopped. [named task]\nAgent: explore › find it", out.Text)

	out, err = tool.Run(t.Context(), json.RawMessage(`{"task_id":"t1"}`), allowTarget)
	require.NoError(t, err)
	assert.Equal(t, "Task t1 already stopped. [named task]\nAgent: explore › find it", out.Text)

	done := startAgent(tasks, "again")
	_, ok := done.End(TaskFailed, "boom", "")
	require.True(t, ok)
	out, err = tool.Run(t.Context(), json.RawMessage(`{"task_id":"t2"}`), allowTarget)
	require.NoError(t, err)
	assert.Equal(t, "Task t2 already failed (boom). [named task]\nAgent: explore › again", out.Text)
}

func TestTaskStopRefusesUnknownTask(t *testing.T) {
	tasks, _ := newTasks(t)

	_, err := NewTaskStop(tasks).Run(t.Context(), json.RawMessage(`{"task_id":"t9"}`), allowTarget)

	require.ErrorIs(t, err, ErrUnknownTask)
	assert.Equal(t, `failed to find task "t9": unknown task`, err.Error())
}

func TestTaskStopDoesNotStopWithoutAdmission(t *testing.T) {
	tasks, _ := newTasks(t)
	_, err := tasks.Start(t.Context(), NewShell(t.TempDir(), nil), "sleep 600")
	require.NoError(t, err)
	refused := errors.New("refused")

	out, err := NewTaskStop(tasks).Run(t.Context(), json.RawMessage(`{"task_id":"t1"}`), func(target policy.Target) (policy.Mode, error) {
		assert.Equal(t, policy.Target{}, target)
		return policy.Execute, refused
	})

	require.ErrorIs(t, err, refused)
	assert.Empty(t, out.Text)
	info, err := tasks.Output("t1")
	require.NoError(t, err)
	assert.Equal(t, TaskRunning, info.Status)
}

func TestTaskStopRejectsInvalidArgs(t *testing.T) {
	tool := NewTaskStop(NewTasks())
	for _, raw := range []string{`{}`, `{"task_id":""}`, `{"task_id":" "}`, `{"task_id":"t1","extra":1}`, `{`} {
		_, err := tool.Run(t.Context(), json.RawMessage(raw), allowTarget)
		assert.ErrorIs(t, err, ErrInvalidArgs, raw)
	}
}

func TestTaskStopDisplay(t *testing.T) {
	tool := NewTaskStop(NewTasks())

	assert.Equal(t, "Stop t1", tool.Display.Phrase(json.RawMessage(`{"task_id":"t1"}`)).Title())
	assert.Equal(t, "Stop task", tool.Display.Phrase(json.RawMessage(`{}`)).Title())
	assert.Equal(t, "Stopped t1", tool.Display.Phrase(json.RawMessage(`{"task_id":"t1"}`)).Done())
	assert.Empty(t, tool.Display.Body("Task t1 stopped."))
	assert.Empty(t, tool.Display.Summary("Task t1 stopped."))
	assert.Equal(t, "already completed (exit code 0)", tool.Display.Summary("Task t1 already completed (exit code 0)."))
}

func TestTaskStopOutcome(t *testing.T) {
	tool := NewTaskStop(NewTasks())
	args := json.RawMessage(`{"task_id":"t1"}`)
	stop := Verb{"Stop", "Stopped"}
	named := func(object, noun string, nothing bool) Outcome {
		return Outcome{Phrase: Phrase{stop, object}, Action: Action{Verb: Verb{"Stop", "Stopped"}, One: noun, Many: noun + "s"}, Nothing: nothing}
	}
	for _, tc := range []struct {
		name, output string
		want         Outcome
	}{
		{"stopped agent", "Task t1 stopped. [named task]\nAgent: explore › look", named("explore › look", "agent", false)},
		{"stopped shell", "Task t1 stopped. [named task]\nCommand: make", named("shell make", "shell", false)},
		{"stopped workflow", "Task t1 stopped. [named task]\nWorkflow: audit", named("workflow › audit", "workflow", false)},
		{"stopped without name", "Task t1 stopped.", Outcome{}},
		{"over agent", "Task t1 already failed (boom). [named task]\nAgent: explore › look", named("explore › look", "agent", true)},
		{"over shell", "Task t1 already completed (exit code 0). [named task]\nCommand: make", named("shell make", "shell", true)},
		{"over workflow", "Task t1 already completed. [named task]\nWorkflow: audit", named("workflow › audit", "workflow", true)},
		{"over without name", "Task t1 already completed.", Outcome{Nothing: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tool.Display.Outcome(args, tc.output))
		})
	}
	assert.Equal(t, "t1", tool.Display.Subject(args, "Task t1 stopped. [named task]\nCommand: make"), "two tasks may share a name")
}

func TestTaskNameLine(t *testing.T) {
	long := strings.Repeat("a", maxBashTitleRunes+5)
	for _, tc := range []struct {
		name       string
		info       TaskInfo
		line, kind string
		read       string
	}{
		{"agent", TaskInfo{Agent: "explore", Command: "look"}, "Agent: explore › look", "Agent", "explore › look"},
		{"shell", TaskInfo{Command: "make test"}, "Command: make test", "Command", "make test"},
		{"multi-line shell", TaskInfo{Command: "cd a\nls"}, "Command: cd a …", "Command", "cd a …"},
		{"long shell", TaskInfo{Command: long}, "Command: " + long[:maxBashTitleRunes] + " …", "Command", long[:maxBashTitleRunes] + " …"},
		{"workflow", TaskInfo{Agent: WorkflowAgent, Command: "audit\nmore"}, "Workflow: audit", "Workflow", "audit"},
		{"multi-line agent", TaskInfo{Agent: "explore", Command: "look\nmore"}, "Agent: explore › look", "Agent", "explore › look"},
		{"agent with leading newline", TaskInfo{Agent: "explore", Command: "\nsurvey"}, "Agent: explore › survey", "Agent", "explore › survey"},
		{"long agent", TaskInfo{Agent: "explore", Command: long}, "Agent: explore › " + long, "Agent", "explore › " + long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.line, TaskName(tc.info))

			kind, name, ok := readTaskName("Task t1 completed. [named task]\n" + tc.line + "\nout")
			assert.True(t, ok)
			assert.Equal(t, tc.kind, kind)
			assert.Equal(t, tc.read, name)
		})
	}
	_, _, ok := readTaskName("Task t1 completed.\nhi\n")
	assert.False(t, ok)
	_, _, ok = readTaskName("Task t1 completed.")
	assert.False(t, ok)
}
