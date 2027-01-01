//go:build unix

package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/subagent"
	"github.com/keyute/kopi/internal/tool"
)

// taskCommand holds a child shell on input. EOF on alive proves the child
// has exited, including when StopAll kills its process group.
func taskCommand(t *testing.T) (command string, input *os.File, started, dead <-chan struct{}) {
	t.Helper()
	dir := t.TempDir()
	in, alive := filepath.Join(dir, "input"), filepath.Join(dir, "alive")
	require.NoError(t, syscall.Mkfifo(in, 0o600))
	require.NoError(t, syscall.Mkfifo(alive, 0o600))
	f, err := os.OpenFile(in, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	startedCh, deadCh := make(chan struct{}), make(chan struct{})
	go func() {
		r, err := os.Open(alive)
		if err != nil {
			t.Errorf("failed to open task liveness pipe: %v", err)
			return
		}
		defer r.Close()
		close(startedCh)
		_, _ = io.Copy(io.Discard, r)
		close(deadCh)
	}()
	return "(exec 3>'" + alive + "'; read x <'" + in + "'; echo old-task-output) & wait", f, startedCh, deadCh
}

func TestRealTasksDrainCompletionDuringSessionTeardown(t *testing.T) {
	for _, operation := range []string{"close", "new-command", "new-session"} {
		t.Run(operation, func(t *testing.T) {
			sb := pigruntimetest.NewSandbox(t)
			tasks := tool.NewTasks()
			sh := tool.NewShell(sb.Workspace, nil)
			bash := tool.NewBash(sh, sh, tasks, true, true)
			rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.Specs([]tool.Tool{bash}), policy.Source{Name: "test", Allow: []string{"Bash"}})
			require.NoError(t, err)
			h := newHarness(t, sb, Config{Tasks: tasks, Tools: []tool.Tool{bash}, Rules: rules, Mode: policy.Execute})
			require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
			oldID := h.c.Status().SessionID
			changes := subscribeTo[event.SessionChanged](h.c)

			completing, input, completingStarted, completingDead := taskCommand(t)
			holding, _, holdingStarted, holdingDead := taskCommand(t)
			h.faux.SetResponses([]ai.FauxResponseStep{
				pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Bash", ID: "complete", Args: map[string]any{"command": completing, "run_in_background": true}}),
				pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Bash", ID: "hold", Args: map[string]any{"command": holding, "run_in_background": true}}),
				pigruntimetest.Text("started"),
			})
			h.turn(t, "start commands")
			wait(t, completingStarted)
			wait(t, holdingStarted)
			require.Len(t, tasks.List(), 2)

			entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			// Pause an actual watch callback before it re-enters the controller.
			// The other command's death proves teardown has reached StopAll.
			tasks.OnChange(func(info tool.TaskInfo) {
				if info.Status == tool.TaskCompleted {
					close(entered)
					<-release
					h.c.taskChanged(info)
					close(returned)
					return
				}
				h.c.taskChanged(info)
			})
			_, err = input.WriteString("finish\n")
			require.NoError(t, err)
			wait(t, completingDead)
			wait(t, entered)

			result := make(chan error, 1)
			go func() {
				switch operation {
				case "close":
					result <- h.c.Close(context.Background())
				case "new-command":
					_, err := h.c.Submit(context.Background(), Main, "/new")
					if err == nil {
						select {
						case <-changes:
						case <-time.After(waitLimit):
							t.Error("timed out waiting for replacement session")
						}
						assertSwitchDone(t, h)
					}
					result <- err
				case "new-session":
					result <- h.c.NewSession(context.Background())
				}
			}()
			wait(t, holdingDead)
			select {
			case err := <-result:
				require.NoError(t, err)
				t.Fatal("teardown returned before its task callback drained")
			default:
			}
			unblock.Do(func() { close(release) })
			select {
			case err := <-result:
				require.NoError(t, err)
			case <-time.After(waitLimit):
				t.Fatal("timed out draining task callback during teardown")
			}
			wait(t, returned)
			assert.Empty(t, tasks.List())
			assert.Empty(t, h.queuedNotices())
			if operation == "close" {
				assert.Empty(t, h.c.Status().SessionID)
				return
			}
			assert.NotEqual(t, oldID, h.c.Status().SessionID)
			requests := make(chan pigruntimetest.Request, 1)
			h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "fresh")})
			h.turn(t, "after replacement")
			req := receive(t, requests)
			assert.Equal(t, []string{"after replacement"}, req.UserTexts)
			assert.NotContains(t, req.Raw, "old-task-output")
			assert.Empty(t, ofType[event.TaskEnded](h.rec.all()))
		})
	}
}

type lateStartTasks struct {
	Tasks
	afterFirstSweep func()
}

func (s lateStartTasks) StopAll() {
	s.Tasks.StopAll()
	s.afterFirstSweep()
}

func TestSessionTeardownStopsLateOwnedCommand(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	tasks := tool.NewTasks()
	sh := tool.NewShell(sb.Workspace, nil)
	command, _, started, dead := taskCommand(t)
	owner := tasks.StartAgent("explorer", "run job", nil)
	owner.End(tool.TaskCompleted, "", "")

	// Model a command adopted after replacement has swept the old tasks.
	wrapped := lateStartTasks{Tasks: tasks, afterFirstSweep: sync.OnceFunc(func() {
		_, err := tasks.StartOwned(t.Context(), sh, command, owner.ID())
		if !assert.NoError(t, err) {
			return
		}
		select {
		case <-started:
		case <-time.After(waitLimit):
			t.Error("timed out waiting for the late command to start")
		}
	})}
	h := newHarness(t, sb, Config{Tasks: wrapped})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	oldID := h.c.Status().SessionID

	require.NoError(t, h.c.NewSession(t.Context()))
	assert.NotEqual(t, oldID, h.c.Status().SessionID)
	require.Empty(t, h.c.Tasks())
	wait(t, dead)
}

func workerBash(t *testing.T, sb pigruntimetest.Sandbox, cfg Config, def subagent.Definition) *agentHarness {
	t.Helper()
	sh := tool.NewShell(sb.Workspace, nil)
	bash := tool.NewBash(sh, sh, nil, false, false)
	tasks := tool.NewTasks()
	stop := tool.NewTaskStop(tasks)
	rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.RuleSpecs([]tool.Tool{bash, stop}), policy.Source{Name: "test", Allow: []string{"Bash"}})
	require.NoError(t, err)
	cfg.AgentTools, cfg.Tools, cfg.Tasks, cfg.Rules = []tool.Tool{bash}, []tool.Tool{stop}, tasks, rules
	return newAgentHarness(t, sb, cfg, def)
}

func managedCommand(command string) pigruntimetest.Call {
	return pigruntimetest.Call{Name: "Bash", ID: "start", Args: map[string]any{"command": command, "run_in_background": true}}
}

func stopCommandCall(id string) pigruntimetest.Call {
	return pigruntimetest.Call{Name: "TaskStop", ID: "stop", Args: map[string]any{"task_id": id}}
}

func (a *agentHarness) waitForTaskWait(t *testing.T, id string) *Work {
	t.Helper()
	q := a.c.FollowWork()
	defer q.Close()
	for {
		_, live, changed := q.Next()
		a.c.queue.Lock()
		a.c.mu.Lock()
		w := a.c.children[id].work
		parked := w != nil && w.taskWake != nil
		a.c.mu.Unlock()
		a.c.queue.Unlock()
		if parked {
			require.True(t, live, "a waiting worker keeps print mode live")
			return w
		}
		require.NotNil(t, w, "the worker must not report before yielding")
		wait(t, changed)
	}
}

func TestWorkerTaskWaitWakesOnlyItsOwner(t *testing.T) {
	for _, action := range []string{"complete", "fail", "driver stop", "human stop", "message"} {
		t.Run(action, func(t *testing.T) {
			a := workerBash(t, pigruntimetest.NewSandbox(t), Config{Unattended: true}, agentDef("explorer"))
			command, input, started, dead := taskCommand(t)
			if action == "fail" {
				command += "; exit 7"
			}
			requests := make(chan pigruntimetest.Request, 1)
			a.child.SetResponses([]ai.FauxResponseStep{
				pigruntimetest.ToolCalls(managedCommand(command)), taskWaitCall(),
				pigruntimetest.Capture(t, requests, "worker report"),
			})
			root := make(chan pigruntimetest.Request, 2)
			steps := []ai.FauxResponseStep{pigruntimetest.Capture(t, root, "ack worker")}
			if action == "driver stop" {
				steps = append([]ai.FauxResponseStep{pigruntimetest.ToolCalls(stopCommandCall("t2"))}, steps...)
				steps = append(steps, pigruntimetest.Capture(t, root, "ack again"))
			}
			a.faux.SetResponses(steps)

			id := a.launch(t, "explorer", "run job", "go")
			wait(t, started)
			w := a.waitForTaskWait(t, id)
			assert.Equal(t, id, a.info(t, "t2").Owner)
			assert.Equal(t, tool.TaskRunning, a.info(t, id).Status)
			assert.Zero(t, a.faux.CallCount(), "yield publishes no worker report")

			var want string
			switch action {
			case "complete", "fail":
				_, err := input.WriteString("finish\n")
				require.NoError(t, err)
				want = "Background task t2 completed (exit code 0)"
				if action == "fail" {
					want = "Background task t2 failed (exit code 7)"
				}
			case "driver stop":
				a.turn(t, "stop the command")
				want = "Background task t2 stopped:"
			case "human stop":
				require.NoError(t, a.c.StopTask("t2"))
				want = "Background task t2 stopped:"
			case "message":
				outcome, err := a.c.message(t.Context(), id, "new input")
				require.NoError(t, err)
				assert.Equal(t, tool.MessageQueued, outcome)
				want = "new input"
			}
			req := receive(t, requests)
			assert.Contains(t, strings.Join(req.UserTexts, "\n"), want)
			assert.Contains(t, req.ToolResults, "Waiting.")
			wait(t, w.Done())
			assert.Equal(t, "worker report", w.Reply())
			for _, text := range receive(t, root).UserTexts {
				assert.NotContains(t, text, "Background task t2", "command notices are private to the worker")
			}
			if action == "message" {
				assert.Equal(t, tool.TaskRunning, a.info(t, "t2").Status, "the command survives its owner's completion")
				require.NoError(t, a.c.StopTask("t2"))
			}
			wait(t, dead)
		})
	}
}

func TestStoppingWorkerDoesNotStopItsJobAndItCanWaitAgain(t *testing.T) {
	a := workerBash(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	command, input, started, dead := taskCommand(t)
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(managedCommand(command)), taskWaitCall(), taskWaitCall(),
		pigruntimetest.Capture(t, requests, "finished"),
	})
	a.rootAcks(2)
	id := a.launch(t, "explorer", "run job", "go")
	wait(t, started)
	first := a.waitForTaskWait(t, id)
	stopping := time.Now()
	require.NoError(t, a.c.StopTask(id))
	wait(t, first.Done())
	assert.Equal(t, event.Interrupted, first.Outcome().Status)
	ends := ofType[event.TurnEnd](sessionOf(a.rec.all(), id))
	require.Len(t, ends, 1)
	assert.Equal(t, first.ID(), ends[0].WorkID)
	assert.False(t, ends[0].Ended.Before(stopping), "worker turn ended at %v, before stop at %v", ends[0].Ended, stopping)
	assert.Equal(t, tool.TaskRunning, a.info(t, "t2").Status)

	outcome, err := a.c.message(t.Context(), id, "resume")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
	resumed := a.waitForTaskWait(t, id)
	assert.NotSame(t, first, resumed)
	_, err = input.WriteString("finish\n")
	require.NoError(t, err)
	wait(t, dead)
	assert.Contains(t, strings.Join(receive(t, requests).UserTexts, "\n"), "Background task t2 completed")
	wait(t, resumed.Done())
}

func TestSessionTeardownStopsAWaitingWorkerAndItsJob(t *testing.T) {
	for _, closeSession := range []bool{false, true} {
		t.Run(fmt.Sprintf("close=%t", closeSession), func(t *testing.T) {
			a := workerBash(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
			command, _, started, dead := taskCommand(t)
			a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(managedCommand(command)), taskWaitCall()})
			id := a.launch(t, "explorer", "run job", "go")
			wait(t, started)
			w := a.waitForTaskWait(t, id)
			if closeSession {
				require.NoError(t, a.c.Close(t.Context()))
			} else {
				require.NoError(t, a.c.NewSession(t.Context()))
			}
			wait(t, w.Done())
			wait(t, dead)
			assert.Empty(t, a.c.Tasks())
			assert.Zero(t, a.faux.CallCount())
		})
	}
}

func TestWorkerCommandsRemainScopedAcrossConcurrentOwnersAndContinuation(t *testing.T) {
	a := workerBash(t, pigruntimetest.NewSandbox(t), Config{Wake: true}, agentDef("explorer"))
	first, input, firstStarted, firstDead := taskCommand(t)
	second, _, secondStarted, secondDead := taskCommand(t)
	peer, resumed := make(chan pigruntimetest.Request, 1), make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(managedCommand(first)), pigruntimetest.Text("first report"),
		pigruntimetest.ToolCalls(managedCommand(second)),
		pigruntimetest.ToolCalls(call("TaskList", "list"), stopCommandCall("t2")),
		pigruntimetest.Capture(t, peer, "second report"),
		pigruntimetest.Capture(t, resumed, "first continued"),
	})
	a.rootAcks(3)
	id := a.launch(t, "explorer", "first", "first job")
	wait(t, firstStarted)
	a.untilStatus(t, id, tool.TaskCompleted)
	wait(t, a.delivered)
	peerID := a.launch(t, "explorer", "second", "second job")
	wait(t, secondStarted)
	req := receive(t, peer)
	require.Len(t, req.ToolResults, 3)
	assert.Contains(t, req.ToolResults[1], "t4 Command:")
	assert.NotContains(t, req.ToolResults[1], "t2 Command:")
	assert.Contains(t, req.ToolResults[2], "unknown task")
	assert.Equal(t, tool.TaskRunning, a.info(t, "t2").Status)
	a.untilStatus(t, peerID, tool.TaskCompleted)
	wait(t, a.delivered)

	routed := make(chan struct{})
	a.tasks.OnChange(func(info tool.TaskInfo) {
		a.c.taskChanged(info)
		if info.ID == "t2" && info.Status == tool.TaskCompleted {
			close(routed)
		}
	})
	_, err := input.WriteString("finish\n")
	require.NoError(t, err)
	wait(t, firstDead)
	wait(t, routed)
	assert.Equal(t, tool.TaskCompleted, a.info(t, id).Status)
	assert.Equal(t, 5, a.child.CallCount(), "completion does not revive the owner or the peer")
	assert.Empty(t, a.queuedNotices())

	outcome, err := a.c.message(t.Context(), id, "continue first")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
	got := strings.Join(receive(t, resumed).UserTexts, "\n")
	assert.Contains(t, got, "continue first")
	assert.Contains(t, got, "Background task t2 completed")
	assert.NotContains(t, got, "Background task t4")
	require.NoError(t, a.c.StopTask("t4"))
	wait(t, secondDead)
}

func TestWorkerTaskWaitWakesWhenCompletionRacesEligibility(t *testing.T) {
	a := workerBash(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	command, input, started, dead := taskCommand(t)
	var armed atomic.Bool
	routed := make(chan struct{})
	a.tasks.OnChange(func(info tool.TaskInfo) {
		a.c.taskChanged(info)
		if info.Owner != "" && info.Status == tool.TaskCompleted {
			close(routed)
		}
	})
	a.c.cfg.Tasks = endingTasks{Tasks: a.c.cfg.Tasks, end: func() {
		if armed.CompareAndSwap(true, false) {
			_, err := input.WriteString("finish\n")
			assert.NoError(t, err)
			select {
			case <-routed:
			case <-time.After(waitLimit):
				t.Error("timed out waiting for the command's completion callback")
			}
		}
	}}
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(managedCommand(command)),
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			armed.Store(true)
			return ai.FauxAssistantMessage(
				ai.FauxContentBlocks{ai.FauxToolCall("TaskWait", map[string]any{}, &ai.FauxToolCallOptions{ID: "wait"})},
				ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
			), nil
		}),
		pigruntimetest.Capture(t, requests, "finished"),
	})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "run job", "go")
	wait(t, started)

	req := receive(t, requests)
	assert.Contains(t, req.ToolResults, "Waiting.")
	assert.Contains(t, strings.Join(req.UserTexts, "\n"), "Background task t2 completed")
	wait(t, dead)
	a.untilStatus(t, id, tool.TaskCompleted)
}

func TestWorkerMixedTaskWaitAndOwnStopContinueWithoutAStopNotice(t *testing.T) {
	a := workerBash(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	command, _, started, dead := taskCommand(t)
	requests := make(chan pigruntimetest.Request, 2)
	a.child.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(managedCommand(command)),
		pigruntimetest.ToolCalls(call("TaskWait", "wait"), call("TaskList", "list")),
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			// Stopping before the shell opens the liveness pipe would strand its reader.
			select {
			case <-started:
			case <-t.Context().Done():
				return ai.AssistantMessage{}, t.Context().Err()
			}
			stop := stopCommandCall("t2")
			return ai.FauxAssistantMessage(
				ai.FauxContentBlocks{ai.FauxToolCall(stop.Name, stop.Args, &ai.FauxToolCallOptions{ID: stop.ID})},
				ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
			), nil
		}),
		pigruntimetest.Capture(t, requests, "finished"),
	})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "run job", "go")
	wait(t, started)
	wait(t, dead)
	req := receive(t, requests)
	assert.Contains(t, req.ToolResults, "Waiting.")
	assert.Contains(t, strings.Join(req.ToolResults, "\n"), "Task t2 stopped.")
	assert.NotContains(t, strings.Join(req.UserTexts, "\n"), "Background task t2 stopped")
	a.untilStatus(t, id, tool.TaskCompleted)
}

type reportProbeTasks struct {
	Tasks
	awaiting chan string
}

func (p reportProbeTasks) AwaitOwnedReports(ctx context.Context, owner string) {
	p.awaiting <- owner
	p.Tasks.AwaitOwnedReports(ctx, owner)
}

func TestWorkerTaskWaitJoinsAnOwnedCompletionNotYetQueued(t *testing.T) {
	a := workerBash(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	command, input, started, _ := taskCommand(t)
	callback, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	a.tasks.OnChange(func(info tool.TaskInfo) {
		if info.Owner != "" && info.Status == tool.TaskCompleted {
			close(callback)
			<-release
		}
		a.c.taskChanged(info)
	})
	awaiting := make(chan string, 1)
	a.c.cfg.Tasks = reportProbeTasks{Tasks: a.c.cfg.Tasks, awaiting: awaiting}
	allowWait := make(chan struct{})
	permitWait := sync.OnceFunc(func() { close(allowWait) })
	defer permitWait()
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(managedCommand(command)),
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			<-allowWait
			return ai.FauxAssistantMessage(
				ai.FauxContentBlocks{ai.FauxToolCall("TaskWait", map[string]any{}, &ai.FauxToolCallOptions{ID: "wait"})},
				ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
			), nil
		}),
		pigruntimetest.Capture(t, requests, "finished"),
	})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "run job", "go")
	wait(t, started)
	_, err := input.WriteString("finish\n")
	require.NoError(t, err)
	wait(t, callback)
	require.Equal(t, tool.TaskCompleted, a.info(t, "t2").Status)
	permitWait()

	select {
	case owner := <-awaiting:
		assert.Equal(t, id, owner)
	case req := <-requests:
		t.Fatalf("worker continued without waiting for the callback: %v", req.ToolResults)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for TaskWait eligibility")
	}
	unblock()

	req := receive(t, requests)
	assert.Contains(t, req.ToolResults, "Waiting.")
	assert.Contains(t, strings.Join(req.UserTexts, "\n"), "Background task t2 completed")
	a.untilStatus(t, id, tool.TaskCompleted)
}

func TestWorkerTaskWaitSendNowWhoseInputIsTakenBackReportsAStop(t *testing.T) {
	a := workerBash(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	command, _, started, _ := taskCommand(t)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(managedCommand(command)), taskWaitCall()})
	id := a.launch(t, "explorer", "run job", "go")
	wait(t, started)
	w := a.waitForTaskWait(t, id)
	r := a.childOf(id)

	// Perform SendNow and TakeQueued before the waiter can reacquire queue.
	a.c.queue.Lock()
	_, err := r.submitLocked(t.Context(), pigruntime.Prompt{Text: "instead, check b"}, true)
	taken := a.c.inputs(r.takeHuman(r.emit))
	a.c.queue.Unlock()
	require.NoError(t, err)
	require.Equal(t, []event.Input{{Text: "instead, check b"}}, taken)
	wait(t, w.Done())

	assert.Equal(t, event.Interrupted, w.Outcome().Status)
	assert.Equal(t, tool.TaskStopped, a.info(t, id).Status)
	assert.Equal(t, tool.TaskRunning, a.info(t, "t2").Status)
	notices := a.queuedNotices()
	require.Len(t, notices, 1)
	assert.Equal(t, fmt.Sprintf("Agent %s (explorer) stopped by the user: run job", id), notices[0].Text)
	assert.Zero(t, a.faux.CallCount())
}
