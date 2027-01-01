//go:build unix

package headless

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

func TestBackgroundShellNeitherHoldsNorWakesTheRun(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	in := filepath.Join(t.TempDir(), "input")
	require.NoError(t, syscall.Mkfifo(in, 0o600))
	f, err := os.OpenFile(in, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	tasks := tool.NewTasks()
	spawn := spawnTool(tasks, tool.NewShell(sb.Workspace, nil), "read x <'"+in+"'")
	steps := []ai.FauxResponseStep{pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Spawn", ID: "c1"}), pigruntimetest.Text("final")}

	h := startRun(t, sb, app.Config{Tools: []tool.Tool{spawn}, Tasks: tasks}, policy.Plan, "spawn", steps)

	require.NoError(t, h.wait(t))
	assert.Equal(t, "final\n", h.out.String())
	require.Len(t, tasks.List(), 1)
	assert.Equal(t, tool.TaskRunning, tasks.List()[0].Status)
	assert.Equal(t, 2, h.faux.CallCount())
}

func TestPrintWaitsForSubagentWaitingOnOwnedCommand(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	in := filepath.Join(sb.Workspace, "input")
	require.NoError(t, syscall.Mkfifo(in, 0o600))
	f, err := os.OpenFile(in, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, f.Close()) })

	cfg := agentConfig()
	sh := tool.NewShell(sb.Workspace, nil)
	cfg.AgentTools = []tool.Tool{tool.NewBash(sh, sh, nil, false, false)}
	cfg.Rules, err = policy.NewRules(sb.Workspace, sb.Home, tool.Specs(cfg.AgentTools), policy.Source{Name: "test", Allow: []string{"Bash"}})
	require.NoError(t, err)
	workerRequests := make(chan pigruntimetest.Request, 1)
	driverRequests := make(chan pigruntimetest.Request, 1)
	waitGate := make(chan struct{})
	waitCall := pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "TaskWait", ID: "wait"}).(ai.AssistantMessage)
	steps := []ai.FauxResponseStep{
		pigruntimetest.ToolCalls(launchCall("launch", "run command")),
		pigruntimetest.Text("launched"),
		pigruntimetest.Capture(t, driverRequests, "driver reply"),
	}
	childSteps := []ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Bash", ID: "bash", Args: map[string]any{
			"command": `IFS= read -r line < input && printf '%s\n' "$line"`, "run_in_background": true,
		}}),
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			<-waitGate
			return waitCall, nil
		}),
		pigruntimetest.Capture(t, workerRequests, "worker final reply"),
	}

	h := startWith(t, sb, cfg, policy.Execute, "delegate", steps, childSteps)
	waited := make(chan event.ToolEnd, 1)
	unsubscribe := h.c.Subscribe(func(ev event.Event) {
		if child, ok := ev.(event.Session); ok {
			if end, ok := child.Event.(event.ToolEnd); ok && end.Name == "TaskWait" {
				waited <- end
			}
		}
	})
	defer unsubscribe()
	close(waitGate)
	select {
	case end := <-waited:
		require.False(t, end.IsError, end.Output)
		require.Equal(t, "Waiting.", end.Output)
	case err := <-h.result:
		t.Fatalf("print run ended before the subagent yielded: %v", err)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for the subagent to yield")
	}
	q := h.c.FollowWork()
	defer q.Close()
	live, _ := settled(t, q)
	require.True(t, live, "the subagent stays live after yielding")
	tasks := h.c.Tasks()
	require.Len(t, tasks, 2)
	assert.Equal(t, tool.TaskRunning, tasks[0].Status)
	assert.Equal(t, tool.TaskRunning, tasks[1].Status)
	assert.Equal(t, tasks[0].ID, tasks[1].Owner)
	assert.Empty(t, workerRequests, "the subagent has not resumed")
	assert.Equal(t, 2, h.faux.CallCount(), "only the initial driver turn ran")

	const commandOutput = "owned command output"
	_, err = f.WriteString(commandOutput + "\n")
	require.NoError(t, err)

	require.NoError(t, h.wait(t))
	assert.Equal(t, "driver reply\n", h.out.String())
	assert.Equal(t, 3, h.faux.CallCount())
	require.Len(t, workerRequests, 1)
	require.Len(t, driverRequests, 1)
	worker, driver := <-workerRequests, <-driverRequests
	commandNotice := "Background task " + tasks[1].ID
	assert.Contains(t, worker.Raw, commandNotice+" completed")
	assert.Contains(t, worker.Raw, commandOutput)
	assert.Contains(t, driver.Raw, "worker final reply")
	assert.NotContains(t, driver.Raw, commandOutput)
	assert.NotContains(t, driver.Raw, commandNotice)
}
