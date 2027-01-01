//go:build unix

package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/sandbox"
)

type bashResult struct {
	out string
	err error
}

func runBashAsync(ctx context.Context, tool Tool, args string) <-chan bashResult {
	ch := make(chan bashResult, 1)
	go func() {
		out, err := tool.Run(ctx, json.RawMessage(args), allowTarget)
		ch <- bashResult{out.Text, err}
	}()
	return ch
}

func waitBash(t *testing.T, ch <-chan bashResult) bashResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for Bash to return")
		return bashResult{}
	}
}

// taskChanges delivers what tasks reports to OnChange.
func taskChanges(tasks *Tasks) <-chan TaskInfo {
	ch := make(chan TaskInfo, 8)
	tasks.OnChange(func(info TaskInfo) { ch <- info })
	return ch
}

func waitChange(t *testing.T, ch <-chan TaskInfo) TaskInfo {
	t.Helper()
	select {
	case info := <-ch:
		return info
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for a task change")
		return TaskInfo{}
	}
}

func newTaskBash(t *testing.T, dir string) (Tool, *Tasks) {
	t.Helper()
	tasks := NewTasks()
	t.Cleanup(tasks.StopAll)
	return NewBash(NewShell(dir, nil), NewShell(dir, nil), tasks, true, true), tasks
}

func TestBashRunInBackgroundStartsTask(t *testing.T) {
	dir := t.TempDir()
	tool, tasks := newTaskBash(t, dir)
	command, started, _ := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": command, "run_in_background": true})
	require.NoError(t, err)

	out, err := tool.Run(t.Context(), args, allowTarget)

	require.NoError(t, err)
	assert.Equal(t, "Background task t1 started. You are told when it ends.", out.Text)
	waitFor(t, started, "the command to start")
	list := tasks.List()
	require.Len(t, list, 1)
	assert.Equal(t, "t1", list[0].ID)
	assert.Equal(t, TaskRunning, list[0].Status)
}

func TestAgentBashStartsOwnedBackgroundTaskUnderTheAdmittedMode(t *testing.T) {
	execDir, planDir := t.TempDir(), t.TempDir()
	tasks, events := newTasks(t)
	var owner string
	base := NewBash(NewShell(execDir, &sandbox.Sandbox{}), NewShell(planDir, &sandbox.Sandbox{}), nil, false, false)
	worker := AgentBash(base, tasks, func() string { return owner })
	assert.NotContains(t, base.Parameters["properties"], "run_in_background")
	assert.Contains(t, worker.Parameters["properties"], "run_in_background")
	assert.Nil(t, worker.Backgroundable)
	assert.Nil(t, worker.Unsandboxed)
	args := json.RawMessage(`{"command":"touch plan","run_in_background":true}`)
	refused := errors.New("refused")
	_, err := worker.Run(t.Context(), args, func(policy.Target) (policy.Mode, error) { return policy.Plan, refused })
	require.ErrorIs(t, err, refused)
	_, err = worker.Run(t.Context(), args, allowTarget)
	require.ErrorIs(t, err, ErrUnknownTask)
	require.Empty(t, tasks.List())
	owner = startAgent(tasks, "review").ID()

	out, err := worker.Stream(t.Context(), args, func(policy.Target) (policy.Mode, error) { return policy.Plan, nil }, nil)

	require.NoError(t, err)
	assert.Equal(t, "Background task t2 started. You are told when it ends.", out.Text)
	running, ended := nextEvent(t, events), nextEvent(t, events)
	assert.Equal(t, TaskRunning, running.Status)
	assert.Equal(t, owner, running.Owner)
	assert.Equal(t, TaskCompleted, ended.Status)
	assert.Equal(t, owner, ended.Owner)
	assert.False(t, ended.StoppedByOwner)
	assert.Equal(t, owner, tasks.List()[1].Owner)
	assert.Equal(t, []string{"plan"}, listDir(t, planDir))
	assert.Empty(t, listDir(t, execDir))
}

func TestAgentBashForegroundDoesNotDetachOrMoveAtTimeout(t *testing.T) {
	dir := t.TempDir()
	tasks, _ := newTasks(t)
	sh := NewShell(dir, nil)
	worker := AgentBash(NewBash(sh, sh, nil, false, false), tasks, func() string {
		t.Error("foreground command resolved an owner")
		return ""
	})
	command, started, _ := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": command})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := runBashAsync(ctx, worker, string(args))
	waitFor(t, started, "the command to start")
	assert.False(t, tasks.Detach())
	cancel()
	require.ErrorIs(t, waitBash(t, result).err, context.Canceled)

	gate := mkfifo(t, dir, "timeout")
	args, err = json.Marshal(map[string]any{"command": "read line <'" + gate + "'", "timeout": 1, "run_in_background": false})
	require.NoError(t, err)
	_, err = worker.Run(t.Context(), args, allowTarget)
	require.ErrorIs(t, err, ErrCommandTimeout)
	assert.Empty(t, tasks.List())
}

func TestBashRunInBackgroundUsesTheShellOfTheAdmittedMode(t *testing.T) {
	execDir, planDir := t.TempDir(), t.TempDir()
	tasks := NewTasks()
	t.Cleanup(tasks.StopAll)
	changes := taskChanges(tasks)
	tool := NewBash(NewShell(execDir, &sandbox.Sandbox{}), NewShell(planDir, &sandbox.Sandbox{}), tasks, true, true)

	out, err := tool.Run(t.Context(), json.RawMessage(`{"command":"touch plan","run_in_background":true}`), func(policy.Target) (policy.Mode, error) {
		return policy.Plan, nil
	})

	require.NoError(t, err)
	assert.Equal(t, "Background task t1 started. You are told when it ends.", out.Text)
	assert.Equal(t, TaskRunning, waitChange(t, changes).Status)
	assert.Equal(t, TaskCompleted, waitChange(t, changes).Status)
	assert.Equal(t, []string{"plan"}, listDir(t, planDir))
	assert.Empty(t, listDir(t, execDir))
}

func TestBashUnsandboxedBackgroundUsesTheUnsandboxedShell(t *testing.T) {
	dir := t.TempDir()
	tasks := NewTasks()
	t.Cleanup(tasks.StopAll)
	changes := taskChanges(tasks)
	sh := NewShell(dir, &sandbox.Sandbox{})
	sh.shell = filepath.Join(dir, "missing-shell")
	tool := NewBash(sh, NewShell(dir, &sandbox.Sandbox{}), tasks, true, true)

	out, err := tool.Run(t.Context(), json.RawMessage(`{"command":"touch outside","unsandboxed":true,"run_in_background":true}`), func(policy.Target) (policy.Mode, error) {
		return policy.Execute, nil
	})

	require.NoError(t, err)
	assert.Equal(t, "Background task t1 started. You are told when it ends.", out.Text)
	assert.Equal(t, TaskRunning, waitChange(t, changes).Status)
	assert.Equal(t, TaskCompleted, waitChange(t, changes).Status)
	assert.Equal(t, []string{"outside"}, listDir(t, dir))
}

func TestBashUnsandboxedTimeoutMovesCommandToBackground(t *testing.T) {
	dir := t.TempDir()
	tasks := NewTasks()
	t.Cleanup(tasks.StopAll)
	changes := taskChanges(tasks)
	sh := NewShell(dir, &sandbox.Sandbox{})
	sh.shell = filepath.Join(dir, "missing-shell")
	tool := NewBash(sh, NewShell(dir, &sandbox.Sandbox{}), tasks, true, true)
	gate := mkfifo(t, dir, "gate")
	args, err := json.Marshal(map[string]any{"command": "read x <'" + gate + "'; touch outside", "timeout": 1, "unsandboxed": true})
	require.NoError(t, err)

	out, err := tool.Run(t.Context(), args, func(policy.Target) (policy.Mode, error) { return policy.Execute, nil })

	require.NoError(t, err)
	assert.Equal(t, "Background task t1: this command did not finish within its 1ms timeout and keeps running in the background. You are told when it ends.", out.Text)
	assert.Equal(t, TaskRunning, waitChange(t, changes).Status)
	require.NoError(t, os.WriteFile(gate, []byte("go\n"), 0o600))
	assert.Equal(t, TaskCompleted, waitChange(t, changes).Status)
	assert.FileExists(t, filepath.Join(dir, "outside"))
}

func TestBashTimeoutMovesCommandToBackground(t *testing.T) {
	dir := t.TempDir()
	tool, tasks := newTaskBash(t, dir)
	changes := taskChanges(tasks)
	gate := mkfifo(t, dir, "gate")
	args, err := json.Marshal(map[string]any{"command": "read x <'" + gate + "'", "timeout": 1})
	require.NoError(t, err)

	out, err := tool.Run(t.Context(), args, allowTarget)

	require.NoError(t, err)
	assert.Equal(t, "Background task t1: this command did not finish within its 1ms timeout and keeps running in the background. You are told when it ends.", out.Text)
	running := waitChange(t, changes)
	assert.Equal(t, "t1", running.ID)
	assert.Equal(t, TaskRunning, running.Status)
	// Opening blocks until the shell reads the FIFO.
	require.NoError(t, os.WriteFile(gate, []byte("go\n"), 0o600))
	ended := waitChange(t, changes)
	assert.Equal(t, "t1", ended.ID)
	assert.Equal(t, TaskCompleted, ended.Status)
}

func TestBashBackgroundResultNamesTheOutputFile(t *testing.T) {
	outputs, saved := newSavedOutputs(t)
	dir := t.TempDir()
	tasks := NewTasks()
	t.Cleanup(tasks.StopAll)
	changes := taskChanges(tasks)
	sh := NewShell(dir, nil).WithOutputs(outputs)
	tool := NewBash(sh, sh, tasks, true, true)
	gate := mkfifo(t, dir, "gate")
	wait := "echo before; read x <'" + gate + "'; echo after"

	for _, tc := range []struct {
		name, lead string
		args       map[string]any
	}{
		{"started", "Background task t1 started", map[string]any{"command": wait, "run_in_background": true}},
		{"moved at its timeout", "Background task t2: this command did not finish within its 1ms timeout and keeps running in the background", map[string]any{"command": wait, "timeout": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := json.Marshal(tc.args)
			require.NoError(t, err)

			out, err := tool.Run(t.Context(), args, allowTarget)

			require.NoError(t, err)
			running := waitChange(t, changes)
			assert.Equal(t, saved, filepath.Dir(running.OutputFile))
			assert.Equal(t, tc.lead+", writing its output to "+running.OutputFile+". You are told when it ends: do not poll the file.", out.Text)
			assert.Empty(t, tool.Display.Body(out.Text), "the row reads it as a background result")
			// Opening blocks until the shell reads the FIFO.
			require.NoError(t, os.WriteFile(gate, []byte("go\n"), 0o600))
			ended := waitChange(t, changes)
			assert.Equal(t, running.OutputFile, ended.OutputFile)
			data, err := os.ReadFile(ended.OutputFile)
			require.NoError(t, err)
			assert.Equal(t, "before\nafter\n", string(data))
		})
	}
}

func TestBashBackgroundResultWithoutWakePromisesNoReport(t *testing.T) {
	outputs, _ := newSavedOutputs(t)
	dir := t.TempDir()
	tasks := NewTasks()
	t.Cleanup(tasks.StopAll)
	changes := taskChanges(tasks)
	sh := NewShell(dir, nil).WithOutputs(outputs)
	tool := NewBash(sh, sh, tasks, true, false)
	command, started, _ := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": command, "run_in_background": true})
	require.NoError(t, err)

	out, err := tool.Run(t.Context(), args, allowTarget)

	require.NoError(t, err)
	running := waitChange(t, changes)
	assert.Equal(t, "Background task t1 started, writing its output to "+running.OutputFile+"; use Read to read it.", out.Text)
	waitFor(t, started, "the command to start")
}

func TestBashDetachMovesCommandToBackground(t *testing.T) {
	dir := t.TempDir()
	tool, tasks := newTaskBash(t, dir)
	command, started, _ := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": command})
	require.NoError(t, err)

	result := runBashAsync(t.Context(), tool, string(args))
	waitFor(t, started, "the command to start")
	require.True(t, tasks.Detach())

	r := waitBash(t, result)
	require.NoError(t, r.err)
	assert.Equal(t, "Background task t1: the user moved this command to the background, where it keeps running. You are told when it ends.", r.out)
	list := tasks.List()
	require.Len(t, list, 1)
	assert.Equal(t, TaskRunning, list[0].Status)
}

func TestBashCancelKillsForegroundCommand(t *testing.T) {
	dir := t.TempDir()
	tool, tasks := newTaskBash(t, dir)
	command, started, dead := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": command})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	result := runBashAsync(ctx, tool, string(args))
	waitFor(t, started, "the command to start")
	cancel()

	r := waitBash(t, result)
	require.ErrorIs(t, r.err, context.Canceled)
	assert.Equal(t, context.Canceled.Error(), r.err.Error())
	waitFor(t, dead, "the grandchild to die")
	assert.Empty(t, tasks.List())
}

func TestBashCancelKeepsOutput(t *testing.T) {
	for name, newTool := range map[string]func(dir string) Tool{
		"tasks": func(dir string) Tool {
			tool, _ := newTaskBash(t, dir)
			return tool
		},
		"foreground": func(dir string) Tool {
			return NewBash(NewShell(dir, nil), NewShell(dir, nil), nil, true, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			tool := newTool(dir)
			command, started, _ := holdFIFO(t, dir)
			args, err := json.Marshal(map[string]any{"command": "echo partial; " + command})
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			result := runBashAsync(ctx, tool, string(args))
			waitFor(t, started, "the command to start")
			cancel()

			r := waitBash(t, result)
			require.ErrorIs(t, r.err, context.Canceled)
			assert.Equal(t, "partial\n\n"+context.Canceled.Error(), r.err.Error())
		})
	}
}

func TestBashCancelKeepsOutputThatReadsAsTheNoOutputNotice(t *testing.T) {
	dir := t.TempDir()
	tool := NewBash(NewShell(dir, nil), NewShell(dir, nil), nil, true, true)
	command, started, _ := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": "printf '" + noOutputNotice + "'; " + command})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	result := runBashAsync(ctx, tool, string(args))
	waitFor(t, started, "the command to start")
	cancel()

	r := waitBash(t, result)
	require.ErrorIs(t, r.err, context.Canceled)
	assert.Equal(t, noOutputNotice+"\n"+context.Canceled.Error(), r.err.Error())
}

// streamed delivers what a Stream call reports to output, and fails the test
// if output is called once the call has returned.
func streamed(t *testing.T) (output func(Update), texts <-chan string, returned func()) {
	t.Helper()
	ch := make(chan string, 64)
	var done atomic.Bool
	return func(u Update) {
			if done.Load() {
				t.Errorf("update called after Stream returned: %+v", u)
				return
			}
			assert.Empty(t, u.Progress)
			ch <- u.Output
		}, ch, func() {
			done.Store(true)
		}
}

func waitOutput(t *testing.T, texts <-chan string, want string) {
	t.Helper()
	for {
		select {
		case got := <-texts:
			if got == want {
				return
			}
		case <-time.After(waitLimit):
			t.Fatalf("timed out waiting for output %q", want)
		}
	}
}

func TestBashStreamReportsOutputWhileRunning(t *testing.T) {
	dir := t.TempDir()
	tool, _ := newTaskBash(t, dir)
	gate := mkfifo(t, dir, "gate")
	args, err := json.Marshal(map[string]any{"command": "echo first; read x <'" + gate + "'; echo second"})
	require.NoError(t, err)
	output, texts, returned := streamed(t)
	type result struct {
		res Result
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := tool.Stream(t.Context(), args, allowTarget, output)
		returned()
		done <- result{res, err}
	}()

	waitOutput(t, texts, "first\n")
	writeLine(t, openWriter(t, gate), "go\n")

	select {
	case r := <-done:
		require.NoError(t, r.err)
		assert.Equal(t, "first\nsecond\n", r.res.Text)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for Bash to return")
	}
}

func TestBashStreamStopsReportingWhenCommandLeavesTheForeground(t *testing.T) {
	for name, move := range map[string]func(tasks *Tasks, args map[string]any){
		"timeout": func(_ *Tasks, args map[string]any) { args["timeout"] = 1 },
		"detach":  func(tasks *Tasks, _ map[string]any) { require.True(t, tasks.Detach()) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			tool, tasks := newTaskBash(t, dir)
			command, started, _ := holdFIFO(t, dir)
			params := map[string]any{"command": "echo first; " + command}
			if name == "timeout" {
				move(tasks, params)
			}
			args, err := json.Marshal(params)
			require.NoError(t, err)
			output, texts, returned := streamed(t)
			done := make(chan error, 1)
			go func() {
				_, err := tool.Stream(t.Context(), args, allowTarget, output)
				returned()
				done <- err
			}()

			waitFor(t, started, "the command to start")
			if name == "detach" {
				waitOutput(t, texts, "first\n")
				move(tasks, nil)
			}

			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(waitLimit):
				t.Fatal("timed out waiting for Bash to return")
			}
		})
	}
}

func TestForegroundBashStopsCommandAtTimeout(t *testing.T) {
	dir := t.TempDir()
	tool := NewBash(NewShell(dir, nil), NewShell(dir, nil), nil, true, true)
	command, started, dead := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": "echo partial; " + command, "timeout": 500})
	require.NoError(t, err)

	result := runBashAsync(t.Context(), tool, string(args))
	waitFor(t, started, "the command to start")

	r := waitBash(t, result)
	require.ErrorIs(t, r.err, ErrCommandTimeout)
	assert.Contains(t, r.err.Error(), "partial")
	waitFor(t, dead, "the grandchild to die")
}

func TestForegroundBashCancelKillsCommand(t *testing.T) {
	dir := t.TempDir()
	tool := NewBash(NewShell(dir, nil), NewShell(dir, nil), nil, true, true)
	command, started, dead := holdFIFO(t, dir)
	args, err := json.Marshal(map[string]any{"command": command})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	result := runBashAsync(ctx, tool, string(args))
	waitFor(t, started, "the command to start")
	cancel()

	r := waitBash(t, result)
	require.ErrorIs(t, r.err, context.Canceled)
	assert.Equal(t, context.Canceled.Error(), r.err.Error())
	waitFor(t, dead, "the grandchild to die")
}

func TestBashDescriptionProxy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		localBinding bool
	}{
		{"proxy only", false},
		{"proxy and local binding", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe, err := os.Executable()
			require.NoError(t, err)
			proxy, err := sandbox.NewProxy([]string{"allowed.test"}, nil, []string{exe})
			require.NoError(t, err)
			sbs, err := sandbox.New(t.Context(), t.TempDir(), sandbox.Policy{Write: []string{dir}, Proxy: proxy, LocalBinding: tc.localBinding})
			if errors.Is(err, sandbox.ErrUnavailable) {
				t.Skip(err)
			}
			require.NoError(t, err)
			sh := NewShell(dir, sbs[0])

			tool := NewBash(sh, sh, nil, false, true)

			assert.Contains(t, tool.Description, "An HTTP proxy for hosts the user listed is named in HTTP_PROXY and HTTPS_PROXY; "+
				"the command's output ends with the hosts the proxy refused.")
			assert.NotContains(t, tool.Description, "network is reachable only")
		})
	}
}
