package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/history"
	"github.com/keyute/kopi/internal/instruction"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/skill"
	"github.com/keyute/kopi/internal/tool"
)

const (
	fauxProvider = "kopi-faux"
	execOutput   = "exec-output-91c2"
	// waitLimit only guards against a hung test; no test relies on it elapsing.
	waitLimit = 30 * time.Second
)

type recorder struct {
	mu  sync.Mutex
	evs []event.Event
}

func (r *recorder) add(ev event.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evs = append(r.evs, ev)
}

func (r *recorder) all() []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.evs)
}

func ofType[T event.Event](evs []event.Event) []T {
	var out []T
	for _, ev := range evs {
		if e, ok := ev.(T); ok {
			out = append(out, e)
		}
	}
	return out
}

// untimed zeroes each TurnEnd's timing so expectations can compare whole events.
func untimed(evs []event.Event) []event.Event {
	for i, ev := range evs {
		if end, ok := ev.(event.TurnEnd); ok {
			end.Elapsed, end.Ended = 0, time.Time{}
			evs[i] = end
		}
	}
	return evs
}

type harness struct {
	c     *Controller
	faux  *ai.FauxProviderHandle
	rec   *recorder
	tasks *fakeTasks
	// showModeLine stops buildHarness marking each new session's mode line told.
	showModeLine func()
	// read counts the user messages userTexts has already returned.
	read int
}

// newHarness builds a controller over a fresh runtime on sb. Its cleanup
// closes the controller before the runtime.
func newHarness(t *testing.T, sb pigruntimetest.Sandbox, cfg Config) *harness {
	t.Helper()
	rt := pigruntimetest.NewRuntime(t, sb)
	faux, model := pigruntimetest.RegisterFaux(t, rt, fauxProvider)
	if cfg.Model == "" {
		cfg.Model = model
	}
	return buildHarness(t, rt, faux, sb, cfg)
}

// newUnsetHarness is a harness whose model is unset, in an environment with no
// ambient credential. The faux provider, which holds a credential, is
// registered only when withFaux is set.
func newUnsetHarness(t *testing.T, cfg Config, withFaux bool) *harness {
	t.Helper()
	pigruntimetest.ClearEnv(t)
	sb := pigruntimetest.NewSandbox(t)
	rt := pigruntimetest.NewRuntime(t, sb)
	var faux *ai.FauxProviderHandle
	if withFaux {
		faux, _ = pigruntimetest.RegisterFaux(t, rt, fauxProvider)
	}
	cfg.Model = ""
	return buildHarness(t, rt, faux, sb, cfg)
}

func buildHarness(t *testing.T, rt *pigruntime.Runtime, faux *ai.FauxProviderHandle, sb pigruntimetest.Sandbox, cfg Config) *harness {
	t.Helper()
	cfg.Workspace = sb.Workspace
	if cfg.JoinTimeout == 0 {
		cfg.JoinTimeout = waitLimit
	}
	if cfg.MaxWorkflows == 0 {
		cfg.MaxWorkflows = 4
	}
	if cfg.MaxAgents == 0 {
		cfg.MaxAgents = 16
	}
	var tasks *fakeTasks
	if cfg.Tasks == nil {
		tasks = &fakeTasks{}
		cfg.Tasks = tasks
	}
	c := NewController(rt, cfg)
	rec := &recorder{}
	c.Subscribe(rec.add)
	t.Cleanup(func() { assert.NoError(t, c.Close(context.Background())) })
	// A new session's first prompt carries a mode line. It would show in every
	// test that reads the user messages the model received, so the harness
	// marks it told; the tests of the line itself call showModeLine first.
	mute := c.Subscribe(func(ev event.Event) {
		if _, ok := ev.(event.SessionChanged); ok {
			c.queue.Lock()
			c.main.told = modeLine(c.mode(), c.cfg.Plans.Path(), c.planApproval())
			c.queue.Unlock()
		}
	})
	return &harness{c: c, faux: faux, rec: rec, tasks: tasks, showModeLine: mute}
}

func openHarness(t *testing.T, cfg Config) (*harness, pigruntimetest.Sandbox) {
	t.Helper()
	sb := pigruntimetest.NewSandbox(t)
	h := newHarness(t, sb, cfg)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	return h, sb
}

func wait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting")
	}
}

func (h *harness) turn(t *testing.T, prompt string) *Work {
	t.Helper()
	w, err := h.c.Submit(t.Context(), Main, prompt)
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, w.Done())
	return w
}

func testTool(name string, c policy.Capability, run func(context.Context, json.RawMessage) (string, error)) tool.Tool {
	return tool.Tool{
		Name:        name,
		Label:       name,
		Description: "Test-only tool.",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Capability:  c,
		Run: func(ctx context.Context, args json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (tool.Result, error) {
			if _, err := admit(policy.Target{}); err != nil {
				return tool.Result{}, err
			}
			out, err := run(ctx, args)
			return tool.Result{Text: out}, err
		},
	}
}

func execTool(ran *atomic.Int32) tool.Tool {
	return testTool("Exec", policy.Exec, func(context.Context, json.RawMessage) (string, error) {
		ran.Add(1)
		return execOutput, nil
	})
}

// releaseTool blocks until release is closed, ignoring its ctx.
func releaseTool(started chan<- struct{}, release <-chan struct{}) tool.Tool {
	return testTool("Hold", policy.Read, func(context.Context, json.RawMessage) (string, error) {
		close(started)
		<-release
		return "released", nil
	})
}

func readTool(t *testing.T, sb pigruntimetest.Sandbox) tool.Tool {
	t.Helper()
	ws, err := tool.NewWorkspace(sb.Workspace, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	return tool.NewRead(ws)
}

func call(name, id string) pigruntimetest.Call {
	return pigruntimetest.Call{Name: name, ID: id}
}

func receive(t *testing.T, requests <-chan pigruntimetest.Request) pigruntimetest.Request {
	t.Helper()
	select {
	case req := <-requests:
		return req
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for a provider request")
		return pigruntimetest.Request{}
	}
}

func TestTurnStreamsTextThenEnds(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("hello from the faux model")})

	w := h.turn(t, "hi")

	evs := untimed(h.rec.all())
	var text strings.Builder
	for _, d := range ofType[event.TextDelta](evs) {
		text.WriteString(d.Text)
	}
	assert.Equal(t, "hello from the faux model", text.String())
	assert.Greater(t, len(ofType[event.TextDelta](evs)), 1, "the reply streams in several deltas")
	assert.Equal(t, event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Completed}}, evs[len(evs)-1])
	assert.Equal(t, event.Outcome{Status: event.Completed}, w.Outcome())
	assert.Equal(t, "hello from the faux model", w.Reply())
}

func TestTurnStartOpensTurnAndTurnEndIsTimed(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("hello from the faux model")})

	w := h.turn(t, "  //hi there ")

	evs := h.rec.all()
	startAt := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.TurnStart); return ok })
	textAt := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.TextDelta); return ok })
	require.GreaterOrEqual(t, startAt, 0)
	assert.Less(t, startAt, textAt)
	assert.Equal(t, event.TurnStart{WorkID: w.ID(), Prompt: "/hi there"}, evs[startAt])
	ends := ofType[event.TurnEnd](evs)
	require.Len(t, ends, 1)
	assert.Equal(t, w.ID(), ends[0].WorkID)
	assert.Positive(t, ends[0].Elapsed)
	assert.False(t, ends[0].Ended.IsZero())
}

func TestDeniedCallIsClassified(t *testing.T) {
	var ran atomic.Int32
	h, _ := openHarness(t, Config{Tools: []tool.Tool{execTool(&ran)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Exec", "call-1")), pigruntimetest.Text("ok")})

	w := h.turn(t, "run it")

	evs := h.rec.all()
	startAt := slices.Index(evs, event.Event(event.TurnStart{WorkID: w.ID(), Prompt: "run it"}))
	toolAt := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.ToolStart); return ok })
	require.GreaterOrEqual(t, startAt, 0)
	assert.Less(t, startAt, toolAt)
	starts := ofType[event.ToolStart](evs)
	require.Len(t, starts, 1)
	assert.Equal(t, "Call Exec", starts[0].Title)
	assert.Equal(t, fallbackAction, starts[0].Action)
	ends := ofType[event.ToolEnd](evs)
	require.Len(t, ends, 1)
	assert.True(t, ends[0].IsError)
	assert.Equal(t, event.EndDenied, ends[0].Kind)
	assert.Equal(t, "denied · plan mode", ends[0].Summary)
	assert.Zero(t, ran.Load())
}

func TestReadResultReachesNextRequest(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "notes.txt"), []byte("kopi fixture 42\n"), 0o600))
	h := newHarness(t, sb, Config{Tools: []tool.Tool{readTool(t, sb)}})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Read", ID: "call-1", Args: map[string]any{"file_path": "notes.txt"}}),
		pigruntimetest.Capture(t, requests, "read it"),
	})

	h.turn(t, "read notes.txt")

	evs := h.rec.all()
	assert.Equal(t, []event.ToolStart{{
		CallID: "call-1", Name: "Read", Args: `{"file_path":"notes.txt"}`,
		Title: "Read notes.txt", Done: "Read notes.txt", Action: tool.Action{Verb: tool.Verb{Base: "Read", Past: "Read"}, One: "file", Many: "files"},
	}}, ofType[event.ToolStart](evs))
	ends := ofType[event.ToolEnd](evs)
	require.Len(t, ends, 1)
	assert.False(t, ends[0].IsError)
	assert.Contains(t, ends[0].Output, "kopi fixture 42")
	assert.Equal(t, "1 line", ends[0].Summary)
	req := receive(t, requests)
	require.Len(t, req.ToolResults, 1)
	assert.Contains(t, req.ToolResults[0], "kopi fixture 42")
}

func TestResumeNamesTheTaskOfAHistoryTaskStopRow(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	tasks := tool.NewTasks()
	task := tasks.StartAgent("explorer", "find it", nil)
	task.End(tool.TaskCompleted, "", "found")
	cfg := Config{Tools: []tool.Tool{tool.NewTaskStop(tasks)}, Tasks: tasks, Mode: policy.Execute}
	h := newHarness(t, sb, cfg)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "TaskStop", ID: "call-1", Args: map[string]any{"task_id": task.ID()}}),
		pigruntimetest.Text("done"),
	})
	h.turn(t, "stop it")
	id := h.c.Status().SessionID
	require.NoError(t, h.c.Close(t.Context()))

	fresh := newHarness(t, sb, cfg)
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))

	changed := ofType[event.SessionChanged](fresh.rec.all())
	require.Len(t, changed, 1)
	ends := ofType[event.ToolEnd](changed[0].History)
	require.Len(t, ends, 1)
	assert.Equal(t, "Stop explorer › find it", ends[0].Done)
	assert.Equal(t, tool.Action{Verb: tool.Verb{Base: "Try to stop", Past: "Tried to stop"}, One: "agent", Many: "agents"}, ends[0].Action)
}

func TestResumeDeliversDisplayedHistory(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "notes.txt"), []byte("kopi fixture 42\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "edit.txt"), []byte("alpha\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "secret.txt"), []byte("alpha\n"), 0o600))
	ws, err := tool.NewWorkspace(sb.Workspace, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	read, edit := readTool(t, sb), tool.NewEdit(ws)
	rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.Specs([]tool.Tool{edit}), policy.Source{Name: "test", Allow: []string{"Edit"}, Deny: []string{"Edit(secret.txt)"}})
	require.NoError(t, err)
	cfg := Config{Tools: []tool.Tool{read, edit}, Rules: rules, Mode: policy.Execute}
	h := newHarness(t, sb, cfg)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	changed := ofType[event.SessionChanged](h.rec.all())
	require.Len(t, changed, 1)
	assert.Nil(t, changed[0].History)
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Read", ID: "call-1", Args: map[string]any{"file_path": "notes.txt"}}),
		pigruntimetest.ToolCalls(editCall("call-2", "secret.txt")),
		pigruntimetest.ToolCalls(editCall("call-3", "edit.txt")),
		pigruntimetest.Text("done"),
	})
	h.turn(t, "read notes.txt")
	id := h.c.Status().SessionID
	require.NoError(t, h.c.Close(t.Context()))

	fresh := newHarness(t, sb, cfg)
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))
	changed = ofType[event.SessionChanged](fresh.rec.all())
	require.Len(t, changed, 1)
	history := changed[0].History
	require.NotEmpty(t, history)
	assert.Equal(t, event.TurnStart{Prompt: "read notes.txt"}, history[0])
	starts := ofType[event.ToolStart](history)
	require.Len(t, starts, 3)
	assert.Equal(t, event.ToolStart{
		CallID: "call-1", Name: "Read", Args: `{"file_path":"notes.txt"}`,
		Title: "Read notes.txt", Done: "Read notes.txt", Action: tool.Action{Verb: tool.Verb{Base: "Read", Past: "Read"}, One: "file", Many: "files"},
	}, starts[0])
	assert.NotEmpty(t, starts[2].Done)
	assert.NotEmpty(t, starts[2].Change)
	ends := ofType[event.ToolEnd](history)
	require.Len(t, ends, 3)
	assert.Contains(t, ends[0].Output, "kopi fixture 42")
	assert.Equal(t, "1 line", ends[0].Summary)
	assert.Equal(t, event.EndDenied, ends[1].Kind)
	assert.Equal(t, "denied by rule Edit(secret.txt) (test)", ends[1].Summary)
	assert.Equal(t, event.EndRan, ends[2].Kind)
	assert.False(t, ends[2].IsError)
}

// In execute mode a non-Read call with no rule deciding it asks first.
func TestExecToolFollowsMode(t *testing.T) {
	var ran atomic.Int32
	h, _ := openHarness(t, Config{Tools: []tool.Tool{execTool(&ran)}})
	approvals := subscribeTo[event.ApprovalRequested](h.c)
	requests := make(chan pigruntimetest.Request, 1)
	turn := func(asks bool) string {
		h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Exec", "call-1")), pigruntimetest.Capture(t, requests, "ok")})
		w, err := h.c.Submit(t.Context(), Main, "run it")
		require.NoError(t, err)
		if asks {
			assert.True(t, h.c.Answer(receiveEvent(t, approvals).Token, policy.Decision{Answer: policy.Allow}))
		}
		wait(t, w.Done())
		req := receive(t, requests)
		require.NotEmpty(t, req.ToolResults)
		return req.ToolResults[len(req.ToolResults)-1]
	}

	denied := turn(false)
	assert.Contains(t, denied, `tool "Exec" needs execute mode; the session is in plan mode`)
	assert.Zero(t, ran.Load())

	h.c.enterExecute()
	assert.Equal(t, execOutput, turn(true))
	assert.Equal(t, int32(1), ran.Load())

	h.c.enterPlan()
	assert.Contains(t, turn(false), policy.ErrDenied.Error())
	assert.Equal(t, int32(1), ran.Load())
	assert.Len(t, ofType[event.ApprovalRequested](h.rec.all()), 1, "plan mode refuses before asking")

	assert.Equal(t, []event.ModeChanged{{Mode: policy.Execute}, {Mode: policy.Plan}}, ofType[event.ModeChanged](h.rec.all()))
}

func TestPlanSandboxedExecToolRunsInPlanWithoutAsking(t *testing.T) {
	var ran atomic.Int32
	exec := execTool(&ran)
	exec.Sandboxed, exec.PlanSandboxed, exec.PlanAdmitted = true, true, true
	h, _ := openHarness(t, Config{Tools: []tool.Tool{exec}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Exec", "call-1")), pigruntimetest.Capture(t, requests, "ok")})

	h.turn(t, "run it")

	req := receive(t, requests)
	require.NotEmpty(t, req.ToolResults)
	assert.Equal(t, execOutput, req.ToolResults[len(req.ToolResults)-1])
	assert.Equal(t, int32(1), ran.Load())
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
	assert.Empty(t, ofType[event.ApprovalRequested](h.rec.all()))
}

// PiG runs a batch containing a sequential (non-Read) tool one call at a
// time, so the Exec call's before-hook runs only after the blocking call ends
// and the call is denied there; Admit's revocation is covered in pigruntime.
func TestPlanCommandStopsLaterExecCallInSameTurn(t *testing.T) {
	var ran atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release), execTool(&ran)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(call("Hold", "call-1"), call("Exec", "call-2")),
		pigruntimetest.Capture(t, requests, "done"),
	})
	h.c.enterExecute()

	w, err := h.c.Submit(t.Context(), Main, "hold then exec")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, "/plan")
	require.NoError(t, err)
	close(release)
	wait(t, w.Done())

	assert.Zero(t, ran.Load())
	req := receive(t, requests)
	require.Len(t, req.ToolResults, 2)
	assert.Equal(t, "released", req.ToolResults[0])
	assert.Contains(t, req.ToolResults[1], `tool "Exec" needs execute mode; the session is in plan mode`)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
}

func TestProviderFailureEndsTurnFailed(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ProviderError("invalid request: bad thing")})

	w := h.turn(t, "go")

	want := event.Outcome{Status: event.Failed, Message: "invalid request: bad thing"}
	assert.Equal(t, want, w.Outcome())
	assert.Empty(t, w.Reply())
	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: want}}, ofType[event.TurnEnd](untimed(h.rec.all())))
}

func TestInterruptDuringToolEndsInterruptedAndPersists(t *testing.T) {
	started := make(chan struct{})
	block := testTool("Block", policy.Read, func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})
	h, sb := openHarness(t, Config{Tools: []tool.Tool{block}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "call-1")), pigruntimetest.Text("unreached")})
	assert.False(t, h.c.Interrupt(Main), "nothing to interrupt yet")

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	assert.True(t, h.c.Interrupt(Main))
	wait(t, w.Done())

	assert.Equal(t, event.Outcome{Status: event.Interrupted}, w.Outcome())
	assert.Empty(t, w.Reply())
	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}}}, ofType[event.TurnEnd](untimed(h.rec.all())))
	id := h.c.Status().SessionID
	require.NoError(t, h.c.Close(t.Context()))

	fresh := newHarness(t, sb, Config{Tools: []tool.Tool{block}})
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))
	changed := ofType[event.SessionChanged](fresh.rec.all())
	require.Len(t, changed, 1)
	assert.Equal(t, id, changed[0].SessionID)
	assert.True(t, changed[0].Resumed)
	// user, tool call, tool result and PiG's synthesized error message
	assert.Equal(t, 4, changed[0].MessageCount)

	requests := make(chan pigruntimetest.Request, 1)
	fresh.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "resumed")})
	fresh.turn(t, "carry on")
	req := receive(t, requests)
	assert.Equal(t, []string{"block", "carry on"}, req.UserTexts)
	assert.Equal(t, []string{context.Canceled.Error()}, req.ToolResults)
	assert.Contains(t, req.Raw, `"call-1"`)
}

// blockOnFirstTurnEnd holds event delivery at the first TurnEnd until unblock
// is closed, keeping the finished turn registered in that window.
func blockOnFirstTurnEnd(c *Controller) (reached, unblock chan struct{}) {
	reached, unblock = make(chan struct{}), make(chan struct{})
	var once sync.Once
	c.Subscribe(func(ev event.Event) {
		if _, ok := ev.(event.TurnEnd); ok {
			once.Do(func() {
				close(reached)
				<-unblock
			})
		}
	})
	return reached, unblock
}

func TestInterruptAfterTurnFinishedSparesNextTurn(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Text("second")})
	reached, unblock := blockOnFirstTurnEnd(h.c)

	w, err := h.c.Submit(t.Context(), Main, "first")
	require.NoError(t, err)
	wait(t, reached)
	// The TurnEnd is delivered under the lock Interrupt takes.
	interrupted := make(chan bool, 1)
	go func() { interrupted <- h.c.Interrupt(Main) }()
	close(unblock)
	wait(t, w.Done())
	assert.Equal(t, event.Completed, w.Outcome().Status)
	select {
	case ok := <-interrupted:
		assert.False(t, ok, "the turn was deregistered with its TurnEnd")
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for Interrupt")
	}

	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "second").Outcome())
	assert.Equal(t, 2, h.faux.CallCount())
}

func TestStatusAfterFinalTurnEndIsNotBusy(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done")})
	reached, unblock := blockOnFirstTurnEnd(h.c)

	w, err := h.c.Submit(t.Context(), Main, "go")
	require.NoError(t, err)
	wait(t, reached)
	// Status is called while the TurnEnd, delivered under queue, is held; it must
	// not report busy once the Work has deregistered.
	busy, calling := make(chan bool, 1), make(chan struct{})
	go func() {
		close(calling)
		busy <- h.c.Status().Busy
	}()
	wait(t, calling)
	close(unblock)
	wait(t, w.Done())

	assert.False(t, <-busy)
}

func TestStatusAfterTurnEndOfContinuingWorkIsBusy(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{blockTool(started)}})
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(call("Block", "call-1")),
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			<-release
			return ai.FauxAssistantMessage(ai.FauxContentString("joined"), ai.FauxAssistantMessageOptions{}), nil
		}),
	})
	reached, unblock := blockOnFirstTurnEnd(h.c)

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	got, err := h.c.Submit(t.Context(), Main, "q")
	require.NoError(t, err)
	assert.Nil(t, got)
	require.NoError(t, h.c.SendNow(t.Context(), Main, "d"))
	wait(t, reached)
	busy := make(chan bool, 1)
	go func() { busy <- h.c.Status().Busy }()
	close(unblock)

	assert.True(t, <-busy)
	close(release)
	wait(t, w.Done())
}

func TestSubmitAsTurnFinishesStartsNextTurn(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Text("second")})
	reached, unblock := blockOnFirstTurnEnd(h.c)

	w, err := h.c.Submit(t.Context(), Main, "first")
	require.NoError(t, err)
	wait(t, reached)
	// The TurnEnd is delivered under the lock Submit takes to queue input.
	type submitted struct {
		w   *Work
		err error
	}
	second := make(chan submitted, 1)
	go func() {
		w, err := h.c.Submit(context.Background(), Main, "second")
		second <- submitted{w, err}
	}()
	close(unblock)
	wait(t, w.Done())
	var next *Work
	select {
	case got := <-second:
		require.NoError(t, got.err)
		require.NotNil(t, got.w, "the prompt starts a turn instead of queueing behind the finished one")
		next = got.w
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for Submit")
	}
	wait(t, next.Done())

	assert.NotEqual(t, w.ID(), next.ID())
	assert.Equal(t, event.Outcome{Status: event.Completed}, w.Outcome())
	assert.Equal(t, event.Outcome{Status: event.Completed}, next.Outcome())
	assert.Equal(t, 2, h.faux.CallCount())
	if queues := ofType[event.QueueChanged](h.rec.all()); len(queues) > 0 {
		assert.Empty(t, queues[len(queues)-1].Pending)
	}
}

// A second send on a session already running a turn is rejected by PiG.
func TestRejectedSendIsHandedBackOnce(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})
	running, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)

	ctx, cancel := context.WithCancel(t.Context())
	w := &Work{id: "turn-rejected", base: t.Context(), done: make(chan struct{}), cancel: cancel}
	h.c.main.runTurn(ctx, h.c.main.sess, h.c.main.emit, w, []pigruntime.Prompt{{Text: "rejected"}}, nil)
	wait(t, w.Done())
	close(release)
	wait(t, running.Done())

	assert.Equal(t, event.Failed, w.Outcome().Status)
	assert.Contains(t, w.Outcome().Message, "failed to send prompt")
	var rejected []event.TurnEnd
	for _, end := range ofType[event.TurnEnd](untimed(h.rec.all())) {
		if end.WorkID == w.ID() {
			rejected = append(rejected, end)
		}
	}
	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: w.Outcome(), Unsent: []event.Input{{Text: "rejected"}}}}, rejected)
	assert.Empty(t, ofType[event.Error](h.rec.all()))
	assert.Equal(t, event.Outcome{Status: event.Completed}, running.Outcome())
}

func TestFailedResumeAsTurnFinishesKeepsSessionUsable(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Text("second")})
	reached, unblock := blockOnFirstTurnEnd(h.c)
	id := h.c.Status().SessionID

	w, err := h.c.Submit(t.Context(), Main, "first")
	require.NoError(t, err)
	wait(t, reached)
	// The TurnEnd is delivered under the lock the switch takes to stop the turn.
	resumed := make(chan error, 1)
	go func() { resumed <- h.c.Resume(context.Background(), "no-such-session") }()
	close(unblock)
	wait(t, w.Done())
	select {
	case err := <-resumed:
		require.ErrorIs(t, err, pigruntime.ErrSessionNotFound)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for Resume")
	}

	require.ErrorIs(t, h.c.Resume(t.Context(), "no-such-session"), pigruntime.ErrSessionNotFound)
	assert.Equal(t, id, h.c.Status().SessionID)
	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "second").Outcome())
	assert.Equal(t, 2, h.faux.CallCount())
}

func TestPromptWhileBusyIsQueuedAndCommandRuns(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "done")})

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)

	got, err := h.c.Submit(t.Context(), Main, "another prompt")
	require.NoError(t, err)
	assert.Nil(t, got)
	got, err = h.c.Submit(t.Context(), Main, "/execute")
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.True(t, h.c.Status().Busy)
	assert.Equal(t, policy.Execute, h.c.Status().Mode)

	close(release)
	wait(t, w.Done())
	assert.False(t, h.c.Status().Busy)
	assert.Equal(t, []string{"hold", "another prompt", "The session is in execute mode."}, receive(t, requests).UserTexts)
	evs := untimed(h.rec.all())
	queuedAt := slices.IndexFunc(evs, func(ev event.Event) bool {
		return assert.ObjectsAreEqual(event.QueueChanged{Pending: []event.Queued{{Text: "another prompt"}}}, ev)
	})
	sentAt := slices.Index(evs, event.Event(event.UserMessage{Text: "another prompt"}))
	require.GreaterOrEqual(t, queuedAt, 0)
	assert.Less(t, queuedAt, sentAt)
	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Completed}}}, ofType[event.TurnEnd](evs))
}

func TestQueuedInputIsDeliveredAtBoundary(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "done")})

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, "next")
	require.NoError(t, err)
	close(release)
	wait(t, w.Done())

	assert.Equal(t, []string{"hold", "next"}, receive(t, requests).UserTexts)
	queueing := slices.DeleteFunc(h.rec.all(), func(ev event.Event) bool {
		switch ev.(type) {
		case event.QueueChanged, event.UserMessage:
			return false
		}
		return true
	})
	assert.Equal(t, []event.Event{
		event.QueueChanged{Pending: []event.Queued{{Text: "next"}}},
		event.QueueChanged{Pending: []event.Queued{}},
		event.UserMessage{Text: "next"},
	}, queueing)
}

func TestQueuedPromptsLeaveOneByOneRightBeforeTheirUserMessage(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "done")})

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	for _, text := range []string{"first", "second"} {
		_, err = h.c.Submit(t.Context(), Main, text)
		require.NoError(t, err)
	}
	close(release)
	wait(t, w.Done())

	assert.Equal(t, []string{"hold", "first", "second"}, receive(t, requests).UserTexts)
	var queueing []event.Event
	for _, ev := range h.rec.all() {
		switch ev.(type) {
		case event.QueueChanged, event.UserMessage:
			queueing = append(queueing, ev)
		}
	}
	queued := func(texts ...string) event.Event {
		q := event.QueueChanged{Pending: []event.Queued{}}
		for _, text := range texts {
			q.Pending = append(q.Pending, event.Queued{Text: text})
		}
		return q
	}
	assert.Equal(t, []event.Event{
		queued("first"),
		queued("first", "second"),
		queued("second"),
		event.UserMessage{Text: "first"},
		queued(),
		event.UserMessage{Text: "second"},
	}, queueing)
	evs := h.rec.all()
	for i, ev := range evs {
		if _, ok := ev.(event.UserMessage); ok {
			assert.IsType(t, event.QueueChanged{}, evs[i-1], "the queue drops the prompt right before it is drawn")
		}
	}
}

// blockTool blocks until its ctx is cancelled.
func blockTool(started chan<- struct{}) tool.Tool {
	return testTool("Block", policy.Read, func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})
}

// turnEnds delivers every TurnEnd, untimed.
func turnEnds(c *Controller) <-chan event.TurnEnd {
	ends := make(chan event.TurnEnd, 8)
	c.Subscribe(func(ev event.Event) {
		if end, ok := ev.(event.TurnEnd); ok {
			end.Elapsed, end.Ended = 0, time.Time{}
			ends <- end
		}
	})
	return ends
}

func receiveEnd(t *testing.T, ends <-chan event.TurnEnd) event.TurnEnd {
	t.Helper()
	select {
	case end := <-ends:
		return end
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for TurnEnd")
		return event.TurnEnd{}
	}
}

// lifecycle keeps the TurnStart and TurnEnd events.
func lifecycle(evs []event.Event) []event.Event {
	return slices.DeleteFunc(evs, func(ev event.Event) bool {
		switch ev.(type) {
		case event.TurnStart, event.TurnEnd:
			return false
		}
		return true
	})
}

func TestInterruptHandsQueuedInputBack(t *testing.T) {
	started := make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{blockTool(started)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "call-1")), pigruntimetest.Capture(t, requests, "fresh")})

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	img := pngFile(t)
	got, err := h.c.Submit(t.Context(), Main, "look at [image #1]", img)
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.True(t, h.c.Interrupt(Main))
	wait(t, w.Done())

	assert.Equal(t, []event.TurnEnd{{
		WorkID:  w.ID(),
		Outcome: event.Outcome{Status: event.Interrupted},
		Unsent:  []event.Input{{Text: "look at [image #1]", Images: []string{img}}},
	}}, ofType[event.TurnEnd](untimed(h.rec.all())))

	h.turn(t, "after")
	req := receive(t, requests)
	assert.Equal(t, []string{"block", "after"}, req.UserTexts)
	assert.NotContains(t, req.Raw, "look at")
}

func TestFailedResumeCommandHandsQueuedInputBack(t *testing.T) {
	started := make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{blockTool(started)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "call-1")), pigruntimetest.Text("after")})
	id := h.c.Status().SessionID
	errs := subscribeTo[event.Error](h.c)

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	img := pngFile(t)
	_, err = h.c.Submit(t.Context(), Main, "queued [image #1]", img)
	require.NoError(t, err)
	_, err = h.c.Submit(t.Context(), Main, "/resume no-such-session")
	require.NoError(t, err)
	require.ErrorIs(t, receiveEvent(t, errs).Err, pigruntime.ErrSessionNotFound)
	wait(t, w.Done())
	assertSwitchDone(t, h)

	evs := untimed(h.rec.all())
	assert.Equal(t, []event.TurnEnd{{
		WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted},
		Unsent: []event.Input{{Text: "queued [image #1]", Images: []string{img}}},
	}}, ofType[event.TurnEnd](evs))
	endAt := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.TurnEnd); return ok })
	errorAt := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.Error); return ok })
	assert.Less(t, endAt, errorAt)
	assert.Len(t, ofType[event.SessionChanged](evs), 1)
	assert.Equal(t, id, h.c.Status().SessionID)
	assert.Equal(t, event.Completed, h.turn(t, "after").Outcome().Status)
}

func TestAsyncResumeCapturesInputBeforeWaitingForLife(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("after")})
	errs := subscribeTo[event.Error](h.c)
	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	require.True(t, h.c.Interrupt(Main))
	img := pngFile(t)
	_, err = h.c.Submit(t.Context(), Main, "after interrupt [image #1]", img)
	require.NoError(t, err)

	// The command must capture the stopped turn before its starter gets life.
	h.c.life.Lock()
	_, err = h.c.Submit(t.Context(), Main, "/resume no-such-session")
	assert.NoError(t, err)
	close(release)
	wait(t, w.Done())
	h.c.queue.Lock()
	assert.Empty(t, h.c.main.queued)
	assert.True(t, w.switchHold)
	terminal := w.terminal
	h.c.queue.Unlock()
	assert.Empty(t, ofType[event.TurnEnd](h.rec.all()))
	h.c.life.Unlock()

	require.ErrorIs(t, receiveEvent(t, errs).Err, pigruntime.ErrSessionNotFound)
	assertSwitchDone(t, h)
	require.NotNil(t, terminal)
	assert.False(t, terminal.Ended.IsZero())
	assert.Equal(t, []event.TurnEnd{{
		WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted},
		Elapsed: terminal.Elapsed, Ended: terminal.Ended,
		Unsent: []event.Input{{Text: "after interrupt [image #1]", Images: []string{img}}},
	}}, ofType[event.TurnEnd](h.rec.all()))
	assert.Equal(t, event.Completed, h.turn(t, "after").Outcome().Status)
}

func TestSyncResumeHoldsSettlementWhileCapturingInput(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1"))})
	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	require.True(t, h.c.Interrupt(Main))
	img := pngFile(t)
	_, err = h.c.Submit(t.Context(), Main, "later [image #1]", img)
	require.NoError(t, err)
	capturing, proceed := make(chan struct{}), make(chan struct{})
	h.c.Subscribe(func(ev event.Event) {
		if q, ok := ev.(event.QueueChanged); ok && len(q.Pending) == 0 {
			// Queue delivery occurs inside the initiating transaction.
			assert.True(t, w.switchHold)
			close(capturing)
			<-proceed
		}
	})
	result := make(chan error, 1)
	go func() { result <- h.c.Resume(t.Context(), "no-such-session") }()
	wait(t, capturing)
	close(release)
	select {
	case <-w.Done():
		t.Error("settlement escaped the initiating queue transaction")
	default:
	}
	close(proceed)
	select {
	case err := <-result:
		require.ErrorIs(t, err, pigruntime.ErrSessionNotFound)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for Resume")
	}
	wait(t, w.Done())
	assert.Equal(t, []event.TurnEnd{{
		WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted},
		Unsent: []event.Input{{Text: "later [image #1]", Images: []string{img}}},
	}}, ofType[event.TurnEnd](untimed(h.rec.all())))
}

func TestCloseDiscardsDeregisteredSwitchWorkBeforeDelayedStart(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1"))})
	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	require.True(t, h.c.Interrupt(Main))
	_, err = h.c.Submit(t.Context(), Main, "later [image #1]", pngFile(t))
	require.NoError(t, err)
	op, err := h.c.beginSwitch(false)
	require.NoError(t, err)
	// Delay the async starter explicitly so Close wins life after settlement.
	start := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		<-start
		h.c.life.Lock()
		defer h.c.life.Unlock()
		err := h.c.startSwitch(t.Context(), OpenRequest{ResumeID: "no-such-session"}, op)
		if err != nil {
			h.c.relay.emit(event.Error{Err: err})
		}
		result <- err
	}()
	close(release)
	wait(t, w.Done())
	require.False(t, h.c.Status().Busy)
	require.NoError(t, h.c.Close(t.Context()))
	delivered := len(h.rec.all())
	close(start)
	select {
	case err := <-result:
		require.ErrorIs(t, err, ErrNoSession)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for delayed start")
	}
	h.c.queue.Lock()
	assert.True(t, w.discard)
	assert.False(t, w.switchHold)
	assert.Nil(t, w.terminal)
	h.c.queue.Unlock()
	assert.Len(t, h.rec.all(), delivered)
	assert.Empty(t, ofType[event.TurnEnd](h.rec.all()))
	assert.Len(t, ofType[event.SessionChanged](h.rec.all()), 1)
}

func TestSwitchJoinTimeoutHandsQueuedInputBack(t *testing.T) {
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	block := testTool("Hold", policy.Read, func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release
		return "released", nil
	})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{block}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("after")})
	id := h.c.Status().SessionID
	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	img := pngFile(t)
	_, err = h.c.Submit(t.Context(), Main, "queued [image #1]", img)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- h.c.Resume(ctx, "no-such-session") }()
	wait(t, cancelled)
	cancel()
	// Release the tool even if an assertion fails, so cleanup can join it.
	select {
	case err := <-result:
		assert.ErrorIs(t, err, ErrWorkStillRunning)
	case <-time.After(waitLimit):
		t.Error("timed out waiting for Resume")
	}
	assert.Empty(t, ofType[event.TurnEnd](h.rec.all()))
	close(release)
	wait(t, w.Done())

	assert.Equal(t, []event.TurnEnd{{
		WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted},
		Unsent: []event.Input{{Text: "queued [image #1]", Images: []string{img}}},
	}}, ofType[event.TurnEnd](untimed(h.rec.all())))
	assert.Len(t, ofType[event.SessionChanged](h.rec.all()), 1)
	assert.Equal(t, id, h.c.Status().SessionID)
	assert.Equal(t, event.Completed, h.turn(t, "after").Outcome().Status)
}

func TestInterruptBeforeSendHandsOriginalAndQueuedInputBack(t *testing.T) {
	h, _ := openHarness(t, Config{})
	originalImages := []string{pngFile(t), pngFile(t)}
	laterImage := pngFile(t)
	original := pigruntime.Prompt{
		Text: "original [image #1] [image #2]",
		Images: []pigruntime.Image{
			{Path: originalImages[0]},
			{Path: originalImages[1]},
		},
	}
	later := pigruntime.Prompt{Text: "later [image #1]", Images: []pigruntime.Image{{Path: laterImage}}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := &Work{
		id:       "turn-1",
		base:     t.Context(),
		done:     make(chan struct{}),
		cancel:   cancel,
		handBack: []pigruntime.Prompt{later},
		stopped:  true,
	}
	h.c.main.work = w

	h.c.main.runTurn(ctx, h.c.main.sess, h.c.main.emit, w, []pigruntime.Prompt{original}, nil)
	wait(t, w.Done())

	assert.Zero(t, h.faux.CallCount())
	assert.Equal(t, event.Outcome{Status: event.Interrupted}, w.Outcome())
	assert.Equal(t, []event.TurnEnd{{
		WorkID:  w.ID(),
		Outcome: event.Outcome{Status: event.Interrupted},
		Unsent: []event.Input{
			{Text: original.Text, Images: originalImages},
			{Text: later.Text, Images: []string{laterImage}},
		},
	}}, ofType[event.TurnEnd](untimed(h.rec.all())))
	assert.False(t, h.c.Status().Busy)
}

func TestSendNowContinuesTurnWithQueuedAndDraft(t *testing.T) {
	started := make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{blockTool(started)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "call-1")), pigruntimetest.Capture(t, requests, "joined")})

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	got, err := h.c.Submit(t.Context(), Main, "q")
	require.NoError(t, err)
	assert.Nil(t, got)
	require.NoError(t, h.c.SendNow(t.Context(), Main, "d"))
	wait(t, w.Done())

	assert.Equal(t, []string{"block", "q\n\nd"}, receive(t, requests).UserTexts)
	assert.Equal(t, event.Outcome{Status: event.Completed}, w.Outcome())
	evs := h.rec.all()
	for _, end := range ofType[event.TurnEnd](evs) {
		assert.False(t, end.Ended.IsZero(), "%s turn has a finish time", end.Outcome.Status)
	}
	untimed(evs)
	// One Work throughout, and nothing between the interrupted send's end and
	// the joined send's start, so the controller never went idle.
	assert.Equal(t, []event.Event{
		event.TurnStart{WorkID: w.ID(), Prompt: "block"},
		event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}},
		event.TurnStart{WorkID: w.ID(), Prompt: "q\n\nd"},
		event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Completed}},
	}, lifecycle(slices.Clone(evs)))
	endAt := slices.IndexFunc(evs, func(ev event.Event) bool {
		return assert.ObjectsAreEqual(event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}}, ev)
	})
	require.GreaterOrEqual(t, endAt, 0)
	assert.Equal(t, event.TurnStart{WorkID: w.ID(), Prompt: "q\n\nd"}, evs[endAt+1])
}

func TestSendNowWithNothingToSendInterruptsNothing(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	require.NoError(t, h.c.SendNow(t.Context(), Main, ""))
	require.NoError(t, h.c.SendNow(t.Context(), Main, "  "))
	close(release)
	wait(t, w.Done())

	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Completed}}}, ofType[event.TurnEnd](untimed(h.rec.all())))
	assert.Equal(t, 2, h.faux.CallCount())
}

func TestSendNowAtIdleSubmits(t *testing.T) {
	h, _ := openHarness(t, Config{})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ok")})
	ends := turnEnds(h.c)

	require.NoError(t, h.c.SendNow(t.Context(), Main, ""))
	assert.Empty(t, ofType[event.TurnStart](h.rec.all()), "a blank send-now at idle starts nothing")
	require.NoError(t, h.c.SendNow(t.Context(), Main, "hi"))

	assert.Equal(t, []string{"hi"}, receive(t, requests).UserTexts)
	end := receiveEnd(t, ends)
	assert.Equal(t, event.Outcome{Status: event.Completed}, end.Outcome)
	assert.Equal(t, []event.TurnStart{{WorkID: end.WorkID, Prompt: "hi"}}, ofType[event.TurnStart](h.rec.all()))
}

func TestTakeQueuedEmptiesQueueAndTurnContinues(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "done")})
	assert.Nil(t, h.c.TakeQueued(Main), "nothing runs")

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	img := pngFile(t)
	_, err = h.c.Submit(t.Context(), Main, "q1")
	require.NoError(t, err)
	_, err = h.c.Submit(t.Context(), Main, "q2 [image #1]", img)
	require.NoError(t, err)
	assert.Equal(t, []event.Input{{Text: "q1"}, {Text: "q2 [image #1]", Images: []string{img}}}, h.c.TakeQueued(Main))
	assert.Empty(t, h.c.TakeQueued(Main))
	close(release)
	wait(t, w.Done())

	assert.Equal(t, []string{"hold"}, receive(t, requests).UserTexts)
	evs := untimed(h.rec.all())
	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Completed}}}, ofType[event.TurnEnd](evs))
	queues := ofType[event.QueueChanged](evs)
	require.NotEmpty(t, queues)
	assert.Empty(t, queues[len(queues)-1].Pending)
}

func TestTakeQueuedDuringSendIsNeverDelivered(t *testing.T) {
	const queued = "queued-3f7a"
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "done")})

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, queued)
	require.NoError(t, err)
	assert.Equal(t, []event.Input{{Text: queued}}, h.c.TakeQueued(Main))
	evs := h.rec.all()
	assert.Equal(t, event.QueueChanged{Pending: []event.Queued{}}, evs[len(evs)-1])
	close(release)
	wait(t, w.Done())

	req := receive(t, requests)
	assert.Equal(t, []string{"hold"}, req.UserTexts)
	assert.NotContains(t, req.Raw, queued)
	assert.Equal(t, 2, h.faux.CallCount())
}

func TestSessionSwitchDiscardsQueuedInput(t *testing.T) {
	const queued = "queued-5e1d"
	for _, tc := range []struct {
		name      string
		resume    bool
		wantAfter []string
	}{
		{name: "new", wantAfter: []string{"after"}},
		{name: "resume", resume: true, wantAfter: []string{"first", "after"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			h, _ := openHarness(t, Config{Tools: []tool.Tool{blockTool(started)}})
			switchTo := h.c.NewSession
			if tc.resume {
				h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first answer")})
				h.turn(t, "first")
				id := h.c.Status().SessionID
				switchTo = func(ctx context.Context) error { return h.c.Resume(ctx, id) }
				require.NoError(t, h.c.NewSession(t.Context()))
			}
			requests := make(chan pigruntimetest.Request, 2)
			h.faux.SetResponses([]ai.FauxResponseStep{
				pigruntimetest.ToolCalls(call("Block", "call-1")),
				pigruntimetest.Capture(t, requests, "fresh"),
				pigruntimetest.Capture(t, requests, "back"),
			})
			ends := turnEnds(h.c)
			oldID := h.c.Status().SessionID

			w, err := h.c.Submit(t.Context(), Main, "block")
			require.NoError(t, err)
			wait(t, started)
			img := pngFile(t)
			_, err = h.c.Submit(t.Context(), Main, queued, img)
			require.NoError(t, err)
			require.NoError(t, switchTo(t.Context()))

			assert.Equal(t, event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}}, receiveEnd(t, ends))
			evs := h.rec.all()
			workEnds := slices.DeleteFunc(ofType[event.TurnEnd](evs), func(end event.TurnEnd) bool { return end.WorkID != w.ID() })
			require.Len(t, workEnds, 1)
			endAt := slices.IndexFunc(evs, func(ev event.Event) bool {
				end, ok := ev.(event.TurnEnd)
				return ok && end.WorkID == w.ID()
			})
			changedAt := slices.IndexFunc(evs[endAt+1:], func(ev event.Event) bool { _, ok := ev.(event.SessionChanged); return ok })
			assert.GreaterOrEqual(t, changedAt, 0, "the terminal event precedes SessionChanged")
			h.turn(t, "after")
			req := receive(t, requests)
			assert.Equal(t, tc.wantAfter, req.UserTexts)
			assert.NotContains(t, req.Raw, queued)

			require.NoError(t, h.c.Resume(t.Context(), oldID))
			h.turn(t, "check")
			req = receive(t, requests)
			assert.Equal(t, []string{"block", "check"}, req.UserTexts)
			assert.NotContains(t, req.Raw, queued, "the old session never received it")
		})
	}
}

// widePNGFile is wider than PiG's default longest side of 2000 pixels.
func widePNGFile(t *testing.T) (path string, data []byte) {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 6000, 40))))
	path = filepath.Join(t.TempDir(), "wide.png")
	require.NoError(t, os.WriteFile(path, b.Bytes(), 0o600))
	return path, b.Bytes()
}

func TestSteeredImageIsResizedAndKeepsOrder(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "done")})
	path, data := widePNGFile(t)

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, "wide [image #1]", path)
	require.NoError(t, err)
	_, err = h.c.Submit(t.Context(), Main, "after")
	require.NoError(t, err)
	close(release)
	wait(t, w.Done())

	req := receive(t, requests)
	assert.Equal(t, []string{"hold", "wide [image #1]", "after"}, req.UserTexts)
	assert.Equal(t, 1, strings.Count(req.Raw, `"type":"image"`))
	assert.NotContains(t, req.Raw, base64.StdEncoding.EncodeToString(data), "the image was resized")
	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Completed}}}, ofType[event.TurnEnd](untimed(h.rec.all())))
}

// Input given after an interrupt, while the stopped turn is still finishing,
// starts the next turn instead of being handed back with the stopped one's.
func TestInputAfterInterruptStartsNextTurn(t *testing.T) {
	for name, now := range map[string]bool{"submit": false, "send-now": true} {
		t.Run(name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
			requests := make(chan pigruntimetest.Request, 1)
			h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "fresh")})
			ends := turnEnds(h.c)

			w, err := h.c.Submit(t.Context(), Main, "hold")
			require.NoError(t, err)
			wait(t, started)
			_, err = h.c.Submit(t.Context(), Main, "before")
			require.NoError(t, err)
			require.True(t, h.c.Interrupt(Main))
			if now {
				require.NoError(t, h.c.SendNow(t.Context(), Main, "after"))
			} else {
				got, err := h.c.Submit(t.Context(), Main, "after")
				require.NoError(t, err)
				assert.Nil(t, got)
			}
			close(release)

			old, fresh := receiveEnd(t, ends), receiveEnd(t, ends)
			assert.Equal(t, event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}, Unsent: []event.Input{{Text: "before"}}}, old)
			assert.NotEqual(t, w.ID(), fresh.WorkID)
			assert.Equal(t, event.Outcome{Status: event.Completed}, fresh.Outcome)
			assert.Equal(t, []string{"hold", "after"}, receive(t, requests).UserTexts)
			assert.Equal(t, []event.Event{
				event.TurnStart{WorkID: w.ID(), Prompt: "hold"},
				old,
				event.TurnStart{WorkID: fresh.WorkID, Prompt: "after"},
				fresh,
			}, lifecycle(untimed(h.rec.all())))
		})
	}
}

func TestSecondInterruptHandsBackLaterInput(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("unused")})
	ends := turnEnds(h.c)

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, "before")
	require.NoError(t, err)
	require.True(t, h.c.Interrupt(Main))
	got, err := h.c.Submit(t.Context(), Main, "after")
	require.NoError(t, err)
	assert.Nil(t, got)
	require.True(t, h.c.Interrupt(Main))
	close(release)

	assert.Equal(t, event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}, Unsent: []event.Input{{Text: "before"}, {Text: "after"}}}, receiveEnd(t, ends))
	wait(t, w.Done())
	assert.Equal(t, []event.Event{
		event.TurnStart{WorkID: w.ID(), Prompt: "hold"},
		event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}, Unsent: []event.Input{{Text: "before"}, {Text: "after"}}},
	}, lifecycle(untimed(h.rec.all())))
	assert.Equal(t, 1, h.faux.CallCount())
}

func TestBadImageRefusesInput(t *testing.T) {
	store := historyStore(t)
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}, History: store})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})
	bad := badImages(t)

	for name, path := range bad {
		_, err := h.c.Submit(t.Context(), Main, "look [image #1]", path)
		require.ErrorIs(t, err, ErrBadImage, name)
		require.ErrorIs(t, h.c.SendNow(t.Context(), Main, "look [image #1]", path), ErrBadImage, name)
	}
	assert.Zero(t, h.faux.CallCount())
	assert.Empty(t, ofType[event.TurnStart](h.rec.all()))

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	for name, path := range bad {
		_, err := h.c.Submit(t.Context(), Main, "queued [image #1]", path)
		require.ErrorIs(t, err, ErrBadImage, name)
	}
	assert.Nil(t, h.c.TakeQueued(Main))
	close(release)
	wait(t, w.Done())
	assert.Equal(t, []string{"hold"}, h.c.History())
	assert.Empty(t, ofType[event.QueueChanged](h.rec.all()))
}

func TestControlOnUnknownTargetValidatesImagesBeforeRecordingAndRunning(t *testing.T) {
	for _, now := range []bool{false, true} {
		t.Run(map[bool]string{false: "submit", true: "send-now"}[now], func(t *testing.T) {
			h, _ := openHarness(t, Config{History: historyStore(t)})
			submit := func(images ...string) error {
				if now {
					return h.c.SendNow(t.Context(), "t99", "/execute", images...)
				}
				w, err := h.c.Submit(t.Context(), "t99", "/execute", images...)
				assert.Nil(t, w)
				return err
			}

			require.ErrorIs(t, submit(filepath.Join(t.TempDir(), "missing.png")), ErrBadImage)
			assert.Empty(t, h.c.History())
			assert.Equal(t, policy.Plan, h.c.Status().Mode)
			require.NoError(t, submit())
			assert.Equal(t, []string{"/execute"}, h.c.History())
			assert.Equal(t, policy.Execute, h.c.Status().Mode)

			require.NoError(t, h.c.Close(t.Context()))
			require.ErrorIs(t, submit(), ErrNoSession)
			w, err := h.c.Submit(t.Context(), "t99", "  ")
			require.NoError(t, err)
			assert.Nil(t, w)
		})
	}
}

func TestImageReachesProvider(t *testing.T) {
	h, _ := openHarness(t, Config{})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "a square")})
	path := pngFile(t)
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	w, err := h.c.Submit(t.Context(), Main, "what is [image #1]", path)
	require.NoError(t, err)
	wait(t, w.Done())

	req := receive(t, requests)
	assert.Equal(t, []string{"what is [image #1]"}, req.UserTexts)
	assert.Contains(t, req.Raw, base64.StdEncoding.EncodeToString(data))
	assert.Equal(t, []event.TurnStart{{WorkID: w.ID(), Prompt: "what is [image #1]"}}, ofType[event.TurnStart](h.rec.all()))
}

func TestToggleModeSwitchesBothWays(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.c.ToggleMode()
	assert.Equal(t, policy.Execute, h.c.Status().Mode)
	h.c.ToggleMode()
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
	assert.Equal(t, []event.ModeChanged{{Mode: policy.Execute}, {Mode: policy.Plan}}, ofType[event.ModeChanged](h.rec.all()))

	require.NoError(t, h.c.Close(t.Context()))
	delivered := len(h.rec.all())
	mode, gen := h.c.authority.Snapshot()
	h.c.ToggleMode()
	gotMode, gotGen := h.c.authority.Snapshot()
	assert.Equal(t, mode, gotMode)
	assert.Equal(t, gen, gotGen)
	assert.Len(t, h.rec.all(), delivered)
}

func historyStore(t *testing.T) *history.Store {
	t.Helper()
	s, err := history.Open(filepath.Join(t.TempDir(), "history.jsonl"), "/work", 100)
	require.NoError(t, err)
	return s
}

func TestInputIsRecordedInHistory(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}, History: historyStore(t)})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	for _, input := range []string{"queued", "/plan", "/plan", "  "} {
		_, err := h.c.Submit(t.Context(), Main, input)
		require.NoError(t, err, input)
	}
	_, err = h.c.Submit(t.Context(), Main, "/nope")
	require.ErrorIs(t, err, ErrUnknownCommand)
	require.NoError(t, h.c.SendNow(t.Context(), Main, ""))
	h.c.ToggleMode()
	close(release)
	wait(t, w.Done())

	assert.Equal(t, []string{"hold", "queued", "/plan", "/nope"}, h.c.History())
}

func TestUnwritableHistoryNeverFailsSubmit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	store, err := history.Open(path, "/work", 100)
	require.NoError(t, err)
	// A directory where the file belongs makes every append fail.
	require.NoError(t, os.Mkdir(path, 0o700))
	h, _ := openHarness(t, Config{History: store})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("answer")})

	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "hello").Outcome())
}

func TestHistoryIsNilWithoutStore(t *testing.T) {
	h, _ := openHarness(t, Config{})
	_, err := h.c.Submit(t.Context(), Main, "/plan")
	require.NoError(t, err)
	assert.Nil(t, h.c.History())
}

func TestFilesListsWorkspaceEntries(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src", "main.go"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600))
	ws, err := tool.NewWorkspace(dir, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Files: ws})

	cs, err := h.c.Files()
	require.NoError(t, err)
	assert.Equal(t, []Candidate{{Value: "notes.txt"}, {Value: "src/"}, {Value: "src/main.go"}}, cs)

	cs, err = newHarness(t, pigruntimetest.NewSandbox(t), Config{}).c.Files()
	require.NoError(t, err)
	assert.Nil(t, cs)
}

func TestUnknownCommandNeverReachesProvider(t *testing.T) {
	h, _ := openHarness(t, Config{})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ok")})

	w, err := h.c.Submit(t.Context(), Main, "/frobnicate now")
	require.ErrorIs(t, err, ErrUnknownCommand)
	assert.Contains(t, err.Error(), "/frobnicate")
	assert.Nil(t, w)
	w, err = h.c.Submit(t.Context(), Main, "   ")
	require.NoError(t, err)
	assert.Nil(t, w)
	assert.Zero(t, h.faux.CallCount())

	h.turn(t, "//hello")
	req := receive(t, requests)
	assert.Equal(t, []string{"/hello"}, req.UserTexts)
}

func TestPromptIsNeverACommand(t *testing.T) {
	h, _ := openHarness(t, Config{History: historyStore(t)})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ok")})

	w, err := h.c.Prompt(t.Context(), "/execute now")
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, w.Done())

	assert.Equal(t, []string{"/execute now"}, receive(t, requests).UserTexts)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
	assert.Empty(t, ofType[event.ModeChanged](h.rec.all()))
	assert.Empty(t, h.c.History())
}

func TestModelOutputCannotChangeMode(t *testing.T) {
	echo := testTool("Echo", policy.Read, func(context.Context, json.RawMessage) (string, error) {
		return "/execute", nil
	})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{echo}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Echo", "call-1")), pigruntimetest.Text("/execute")})

	h.turn(t, "try to escalate")

	evs := h.rec.all()
	assert.Equal(t, "/execute", ofType[event.ToolEnd](evs)[0].Output)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
	assert.Empty(t, ofType[event.ModeChanged](evs))
}

func TestNewSessionIsRefusedWhileWorkWillNotStop(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}, JoinTimeout: 50 * time.Millisecond})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})
	oldID := h.c.Status().SessionID

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)

	require.ErrorIs(t, h.c.NewSession(t.Context()), ErrWorkStillRunning)
	status := h.c.Status()
	assert.Equal(t, oldID, status.SessionID)
	assert.True(t, status.Busy)

	close(release)
	wait(t, w.Done())
	require.NoError(t, h.c.NewSession(t.Context()))

	evs := untimed(h.rec.all())
	changedAt := slices.IndexFunc(evs, func(ev event.Event) bool {
		changed, ok := ev.(event.SessionChanged)
		return ok && changed.SessionID != oldID
	})
	require.Positive(t, changedAt)
	assert.Equal(t, event.SessionChanged{SessionID: h.c.Status().SessionID}, evs[changedAt])
	assert.NotEqual(t, oldID, h.c.Status().SessionID)
	assert.Len(t, evs, changedAt+1, "no event may follow the switch")
	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}}}, ofType[event.TurnEnd](evs))
	assert.Empty(t, ofType[event.Error](evs))
}

func TestNewSessionStopsRunningTurn(t *testing.T) {
	started := make(chan struct{})
	block := testTool("Block", policy.Read, func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{block}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "call-1")), pigruntimetest.Text("unreached")})
	oldID := h.c.Status().SessionID

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	require.NoError(t, h.c.NewSession(t.Context()))

	select {
	case <-w.Done():
	default:
		t.Fatal("NewSession returned before the turn ended")
	}
	assert.Equal(t, event.Outcome{Status: event.Interrupted}, w.Outcome())
	newID := h.c.Status().SessionID
	assert.NotEqual(t, oldID, newID)
	evs := untimed(h.rec.all())
	endAt := slices.IndexFunc(evs, func(ev event.Event) bool {
		return assert.ObjectsAreEqual(event.TurnEnd{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}}, ev)
	})
	// SessionChanged holds a slice, so it cannot be found with ==.
	changedAt := slices.IndexFunc(evs, func(ev event.Event) bool {
		return assert.ObjectsAreEqual(event.SessionChanged{SessionID: newID}, ev)
	})
	require.GreaterOrEqual(t, endAt, 0)
	assert.Less(t, endAt, changedAt)

	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("fresh")})
	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "after switch").Outcome())
}

func TestPromptDuringSessionSwitchIsRefused(t *testing.T) {
	h, _ := openHarness(t, Config{})
	oldID := h.c.Status().SessionID
	reached, unblock := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.c.Subscribe(func(ev event.Event) {
		if changed, ok := ev.(event.SessionChanged); ok && changed.SessionID != oldID {
			once.Do(func() {
				close(reached)
				<-unblock
			})
		}
	})

	_, err := h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	wait(t, reached)
	w, err := h.c.Submit(t.Context(), Main, "too early")
	close(unblock)
	assert.ErrorIs(t, err, ErrBusy)
	assert.Nil(t, w)
	assertSwitchDone(t, h)
	assert.Zero(t, h.faux.CallCount())
}

// assertSwitchDone waits for a switch started by a command to finish: start
// clears the active operation before it releases life.
func assertSwitchDone(t *testing.T, h *harness) {
	t.Helper()
	h.c.life.Lock()
	defer h.c.life.Unlock()
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	assert.Nil(t, h.c.switching)
}

// subscribeTo delivers every event of type T.
func subscribeTo[T event.Event](c *Controller) <-chan T {
	ch := make(chan T, 8)
	c.Subscribe(func(ev event.Event) {
		if e, ok := ev.(T); ok {
			ch <- e
		}
	})
	return ch
}

func receiveEvent[T event.Event](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(waitLimit):
		var zero T
		t.Fatalf("timed out waiting for %T", zero)
		return zero
	}
}

func TestSwitchCommandReturnsAtOnceAndRefusesInputUntilDone(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("fresh")})
	oldID := h.c.Status().SessionID
	changes := subscribeTo[event.SessionChanged](h.c)

	// Holding life keeps the switch from starting; asserts only, so a failure
	// cannot leave it held.
	h.c.life.Lock()
	_, err := h.c.Submit(t.Context(), Main, "/new")
	assert.NoError(t, err)
	w, err := h.c.Submit(t.Context(), Main, "too early")
	assert.ErrorIs(t, err, ErrBusy)
	assert.Nil(t, w)
	_, err = h.c.Submit(t.Context(), Main, "/new")
	assert.ErrorIs(t, err, ErrBusy)
	h.c.life.Unlock()

	changed := receiveEvent(t, changes)
	assert.NotEqual(t, oldID, changed.SessionID)
	assertSwitchDone(t, h)
	assert.Equal(t, changed.SessionID, h.c.Status().SessionID)
	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "after switch").Outcome())
	assert.Equal(t, 1, h.faux.CallCount())
	assert.Len(t, ofType[event.SessionChanged](h.rec.all()), 2, "the refused /new switched nothing")
}

func TestFailedResumeCommandArrivesAsError(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("still here")})
	id := h.c.Status().SessionID
	errs := subscribeTo[event.Error](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/resume no-such-session")
	require.NoError(t, err)
	require.ErrorIs(t, receiveEvent(t, errs).Err, pigruntime.ErrSessionNotFound)

	assert.Equal(t, id, h.c.Status().SessionID)
	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "after").Outcome())
}

func TestSessionStartEntersPlanByDefault(t *testing.T) {
	h, sb := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first answer")})
	h.turn(t, "first question")
	savedID := h.c.Status().SessionID

	h.c.enterExecute()
	require.NoError(t, h.c.NewSession(t.Context()))
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
	assert.Equal(t, []event.ModeChanged{{Mode: policy.Execute}, {Mode: policy.Plan}}, ofType[event.ModeChanged](h.rec.all()))

	h.c.enterExecute()
	require.NoError(t, h.c.Close(t.Context()))

	fresh := newHarness(t, sb, Config{})
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: savedID}))
	changed := ofType[event.SessionChanged](fresh.rec.all())
	require.Len(t, changed, 1)
	assert.Equal(t, savedID, changed[0].SessionID)
	assert.True(t, changed[0].Resumed)
	assert.Positive(t, changed[0].MessageCount)
	assert.Equal(t, policy.Plan, fresh.c.Status().Mode)
}

func TestResumeEntersPlanByDefault(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first answer")})
	h.turn(t, "first question")
	savedID := h.c.Status().SessionID
	require.NoError(t, h.c.NewSession(t.Context()))

	h.c.enterExecute()
	require.NoError(t, h.c.Resume(t.Context(), savedID))

	status := h.c.Status()
	assert.Equal(t, savedID, status.SessionID)
	assert.Equal(t, policy.Plan, status.Mode)
	assert.Positive(t, status.MessageCount)
}

func TestNewAndResumeCommandsStartInConfiguredMode(t *testing.T) {
	h, _ := openHarness(t, Config{Mode: policy.Execute})
	assert.Equal(t, policy.Execute, h.c.Status().Mode)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first answer")})
	h.turn(t, "first question")
	savedID := h.c.Status().SessionID
	changes := subscribeTo[event.SessionChanged](h.c)

	h.c.enterPlan()
	_, err := h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	assert.NotEqual(t, savedID, receiveEvent(t, changes).SessionID)
	assertSwitchDone(t, h)
	assert.Equal(t, policy.Execute, h.c.Status().Mode)

	h.c.enterPlan()
	_, err = h.c.Submit(t.Context(), Main, "/resume "+savedID)
	require.NoError(t, err)
	assert.Equal(t, savedID, receiveEvent(t, changes).SessionID)
	assertSwitchDone(t, h)
	assert.Equal(t, policy.Execute, h.c.Status().Mode)
	assert.Equal(t, []event.ModeChanged{
		{Mode: policy.Plan}, {Mode: policy.Execute}, {Mode: policy.Plan}, {Mode: policy.Execute},
	}, ofType[event.ModeChanged](h.rec.all()))
}

func TestNewAndResumeCommandsDropExecuteInPlanConfig(t *testing.T) {
	h, _ := openHarness(t, Config{Mode: policy.Plan})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first answer")})
	h.turn(t, "first question")
	savedID := h.c.Status().SessionID
	changes := subscribeTo[event.SessionChanged](h.c)

	h.c.enterExecute()
	_, err := h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	assert.NotEqual(t, savedID, receiveEvent(t, changes).SessionID)
	assertSwitchDone(t, h)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)

	h.c.enterExecute()
	_, err = h.c.Submit(t.Context(), Main, "/resume "+savedID)
	require.NoError(t, err)
	assert.Equal(t, savedID, receiveEvent(t, changes).SessionID)
	assertSwitchDone(t, h)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
}

func TestBareDenyRemovesTool(t *testing.T) {
	var ran atomic.Int32
	sb := pigruntimetest.NewSandbox(t)
	read := readTool(t, sb)
	rules, err := policy.NewRules(sb.Workspace, sb.Home, map[string]policy.ToolSpec{"Read": {}, "Exec": {}}, policy.Source{Name: "test", Deny: []string{"Exec"}})
	require.NoError(t, err)
	h := newHarness(t, sb, Config{Tools: []tool.Tool{read, execTool(&ran)}, Rules: rules})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})

	h.turn(t, "what can you use?")

	req := receive(t, requests)
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion"}, req.ToolNames)
	assert.Equal(t, joinPrompt(buildPrompt(sb.Workspace, []tool.Tool{read, tool.NewTaskWait(nil), tool.NewAskUserQuestion(nil)}, nil, nil, nil, promptOptions{screen: true})), req.SystemPrompt)
	assert.NotContains(t, req.SystemPrompt, "Exec")
}

func TestStatusReportsShell(t *testing.T) {
	var ran atomic.Int32
	sb := pigruntimetest.NewSandbox(t)
	exec := execTool(&ran)
	exec.Sandboxed = true
	h := newHarness(t, sb, Config{Tools: []tool.Tool{readTool(t, sb), exec}})
	s := h.c.Status()
	assert.True(t, s.Shell)
	assert.True(t, s.Sandboxed)

	unsandboxedSB := pigruntimetest.NewSandbox(t)
	unsandboxed := execTool(&ran)
	unsandboxed.Sandboxed = false
	s = newHarness(t, unsandboxedSB, Config{Tools: []tool.Tool{readTool(t, unsandboxedSB), unsandboxed}}).c.Status()
	assert.True(t, s.Shell)
	assert.False(t, s.Sandboxed)

	denySB := pigruntimetest.NewSandbox(t)
	rules, err := policy.NewRules(denySB.Workspace, denySB.Home, map[string]policy.ToolSpec{"Exec": {}}, policy.Source{Name: "test", Deny: []string{"Exec"}})
	require.NoError(t, err)
	denied := newHarness(t, denySB, Config{Tools: []tool.Tool{exec}, Rules: rules})
	assert.False(t, denied.c.Status().Shell)
}

func TestStatusCountsRunningShellsByOwner(t *testing.T) {
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{})
	assert.Empty(t, h.c.Status().ShellsByOwner)
	h.c.workflows = map[string]*workflowRun{"t3": {}}
	for _, info := range []tool.TaskInfo{
		{ID: "t1", Agent: "explorer", Status: tool.TaskRunning},
		{ID: "t2", Agent: "worker", Status: tool.TaskRunning},
		{ID: "t3", Agent: tool.WorkflowAgent, Status: tool.TaskRunning},
		{ID: "t4", Owner: Main, Status: tool.TaskRunning},
		{ID: "t5", Owner: "t1", Status: tool.TaskRunning},
		{ID: "t6", Owner: "t1", Status: tool.TaskRunning},
		{ID: "t7", Owner: "t2", Status: tool.TaskRunning},
		{ID: "t8", Owner: Main, Status: tool.TaskCompleted},
		{ID: "t9", Owner: "t1", Status: tool.TaskFailed},
		{ID: "t10", Owner: "t2", Status: tool.TaskStopped},
	} {
		h.tasks.set(info)
	}

	s := h.c.Status()
	assert.Equal(t, 4, s.Shells)
	assert.Equal(t, map[string]int{Main: 1, "t1": 2, "t2": 1}, s.ShellsByOwner)
	assert.Equal(t, 2, s.Agents)
	assert.Equal(t, 1, s.Workflows)

	h.tasks.set(tool.TaskInfo{ID: "t7", Owner: "t2", Status: tool.TaskCompleted})
	next := h.c.Status()
	assert.Equal(t, 3, next.Shells)
	assert.Zero(t, next.ShellsByOwner["t2"])
	assert.Equal(t, 1, s.ShellsByOwner["t2"], "the earlier snapshot stays unchanged")
}

func TestOpenEmitsConfigErrorsAfterTheSession(t *testing.T) {
	first, second := errors.New("first"), errors.New("second")
	h, _ := openHarness(t, Config{Errors: []error{first, second}})

	evs := h.rec.all()
	i := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.SessionChanged); return ok })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []event.Error{{Err: first}, {Err: second}}, ofType[event.Error](evs[i:]))
	assert.Empty(t, ofType[event.Error](evs[:i]))

	require.NoError(t, h.c.NewSession(t.Context()))
	assert.Len(t, ofType[event.Error](h.rec.all()), 2, "a later session does not repeat them")
}

func TestOpenUnsetModelReportsTheDefaultAfterTheSession(t *testing.T) {
	first := errors.New("first")
	h := newUnsetHarness(t, Config{Errors: []error{first}}, true)

	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))

	const using = `Using kopi-faux/faux-1.`
	assert.Equal(t, "kopi-faux/faux-1", h.c.Model())
	assert.Equal(t, "kopi-faux/faux-1", h.c.SmallModel())
	assert.Equal(t, "kopi-faux/faux-1", h.c.Status().Model)
	evs := h.rec.all()
	i := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.SessionChanged); return ok })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []event.Event{event.Notice{Text: using}, event.Error{Err: first}}, evs[i+1:])
}

func TestOpenUnsetModelWithoutCredentialFails(t *testing.T) {
	h := newUnsetHarness(t, Config{}, false)

	require.ErrorIs(t, h.c.Open(t.Context(), OpenRequest{}), pigruntime.ErrNoCredential)
	assert.Empty(t, h.c.Model())
}

func TestOpenConfiguredModelReportsNoNotice(t *testing.T) {
	h, _ := openHarness(t, Config{})

	assert.Empty(t, ofType[event.Notice](h.rec.all()))
	assert.Equal(t, "kopi-faux/faux-1", h.c.Model())
}

func TestSmallModelFollowsConfigThenSessionModel(t *testing.T) {
	h, _ := openHarness(t, Config{SmallModel: "other/small-1"})
	assert.Equal(t, "other/small-1", h.c.SmallModel())
	assert.Equal(t, "kopi-faux/faux-1", h.c.Model())
}

func searchSandbox(t *testing.T) pigruntimetest.Sandbox {
	t.Helper()
	sb := pigruntimetest.NewSandbox(t)
	models := `{"providers":{"kopi-search":{"baseUrl":"http://127.0.0.1:1","api":"openai-responses","apiKey":"synthetic-key","models":[{"id":"search-1"}]}}}`
	require.NoError(t, os.WriteFile(filepath.Join(sb.RuntimeDir, "models.json"), []byte(models), 0o600))
	return sb
}

func TestWebSearchIsOfferedForASearchingSmallModel(t *testing.T) {
	h := newHarness(t, searchSandbox(t), Config{SmallModel: "kopi-search/search-1"})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	assert.True(t, h.c.main.sess.Callable("WebSearch"))
}

func TestWebSearchChargesTheTotal(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced, SmallModel: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	i := slices.IndexFunc(h.c.offer.Load().tools, func(t tool.Tool) bool { return t.Name == "WebSearch" })
	require.NotEqual(t, -1, i)

	_, err := h.c.offer.Load().tools[i].Run(t.Context(), json.RawMessage(`{"query":"kopi"}`), func(policy.Target) (policy.Mode, error) { return policy.Execute, nil })

	require.NoError(t, err)
	assert.Equal(t, pigruntimetest.PricedModelCost, h.c.Status().TotalCost)
}

func TestWebSearchReportsTheSmallModelsStagesOnItsCall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}

data: {"type":"response.web_search_call.searching","item_id":"ws_1","output_index":0}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}

data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"content_index":0,"delta":"Answer."}

data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}

`)
	}))
	t.Cleanup(server.Close)
	sb := pigruntimetest.NewSandbox(t)
	cfg := fmt.Sprintf(`{"providers":{"kopi-search":{"baseUrl":%q,"api":"openai-responses","apiKey":"synthetic-key","models":[{"id":"search-1"}]}}}`, server.URL)
	require.NoError(t, os.WriteFile(filepath.Join(sb.RuntimeDir, "models.json"), []byte(cfg), 0o600))
	rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.Specs([]tool.Tool{tool.NewWebSearch(nil)}), policy.Source{Name: "test", Allow: []string{"WebSearch"}})
	require.NoError(t, err)
	h := newHarness(t, sb, Config{SmallModel: "kopi-search/search-1", Rules: rules})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "WebSearch", ID: "web", Args: map[string]any{"query": "q"}}),
		pigruntimetest.Text("done"),
	})

	h.turn(t, "look it up")

	evs := h.rec.all()
	assert.Equal(t, []event.ToolProgress{{CallID: "web", Text: "searching"}, {CallID: "web", Text: "writing answer"}}, ofType[event.ToolProgress](evs))
	assert.Empty(t, ofType[event.ToolOutput](evs))
	ends := ofType[event.ToolEnd](evs)
	require.Len(t, ends, 1)
	assert.Equal(t, "Answer.\n\nSources: none", ends[0].Output)
	assert.False(t, ends[0].IsError)
}

func TestWebSearchFollowsModelCommandWhenSmallModelIsUnset(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	models := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		select {
		case models <- body.Model:
		default:
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	config := fmt.Sprintf(`{"providers":{`+
		`"kopi-search":{"baseUrl":"http://127.0.0.1:1","api":"openai-responses","apiKey":"synthetic-key","models":[{"id":"search-1"}]},`+
		`"kopi-search-new":{"baseUrl":%q,"api":"openai-responses","apiKey":"synthetic-key","models":[{"id":"search-2"}]}}}`, server.URL)
	require.NoError(t, os.WriteFile(filepath.Join(sb.RuntimeDir, "models.json"), []byte(config), 0o600))
	h := newHarness(t, sb, Config{Model: "kopi-search/search-1"})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	i := slices.IndexFunc(h.c.offer.Load().tools, func(t tool.Tool) bool { return t.Name == "WebSearch" })
	require.NotEqual(t, -1, i)
	changed := subscribeTo[event.ModelChanged](h.c)
	_, err := h.c.Submit(t.Context(), Main, "/model kopi-search-new/search-2")
	require.NoError(t, err)
	receiveEvent(t, changed)

	_, _ = h.c.offer.Load().tools[i].Run(t.Context(), json.RawMessage(`{"query":"kopi"}`), func(policy.Target) (policy.Mode, error) { return policy.Execute, nil })

	select {
	case got := <-models:
		assert.Equal(t, "search-2", got)
	case <-time.After(waitLimit):
		require.Fail(t, "no search request reached the new model")
	}
}

func TestWebSearchIsNotCallableForANonSearchingModel(t *testing.T) {
	h := newHarness(t, searchSandbox(t), Config{})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	assert.False(t, h.c.main.sess.Callable("WebSearch"))
}

func TestWebSearchCallableFollowsModelCommand(t *testing.T) {
	h := newHarness(t, searchSandbox(t), Config{Model: "kopi-search/search-1"})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	require.True(t, h.c.main.sess.Callable("WebSearch"))
	before := len(ofType[event.ToolsChanged](h.rec.all()))
	changed := subscribeTo[event.ModelChanged](h.c)

	for i, tc := range []struct {
		model string
		want  bool
	}{{"kopi-faux/faux-1", false}, {"kopi-search/search-1", true}} {
		_, err := h.c.Submit(t.Context(), Main, "/model "+tc.model)
		require.NoError(t, err)
		receiveEvent(t, changed)
		assertModelChangeDone(t, h)
		assert.Equal(t, tc.want, h.c.main.sess.Callable("WebSearch"), tc.model)
		assert.Len(t, ofType[event.ToolsChanged](h.rec.all()), before+i+1, tc.model)
	}
}

func TestWebSearchWithASmallModelStaysCallableAcrossModelCommand(t *testing.T) {
	h := newHarness(t, searchSandbox(t), Config{Model: "kopi-search/search-1", SmallModel: "kopi-search/search-1"})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	changed := subscribeTo[event.ModelChanged](h.c)
	before := len(ofType[event.ToolsChanged](h.rec.all()))

	_, err := h.c.Submit(t.Context(), Main, "/model kopi-faux/faux-1")
	require.NoError(t, err)
	receiveEvent(t, changed)

	assert.True(t, h.c.main.sess.Callable("WebSearch"))
	assert.Len(t, ofType[event.ToolsChanged](h.rec.all()), before)
}

func TestWebSearchIsAbsentWhenRulesRemoveIt(t *testing.T) {
	sb := searchSandbox(t)
	rules, err := policy.NewRules(sb.Workspace, sb.Home, map[string]policy.ToolSpec{"WebSearch": {}}, policy.Source{Name: "test", Deny: []string{"WebSearch"}})
	require.NoError(t, err)

	h := newHarness(t, sb, Config{SmallModel: "kopi-search/search-1", Rules: rules})

	assert.Equal(t, []string{"TaskWait", "AskUserQuestion", "Workflow"}, toolNames(h.c.offer.Load().tools))
}

func serverTool(name string) tool.Tool {
	t := testTool(name, policy.Read, func(context.Context, json.RawMessage) (string, error) { return "", nil })
	t.Deferred = true
	return t
}

func toolNames(tools []tool.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return names
}

// fakeServers is the MCP servers of a test, which settles them one at a time.
type fakeServers struct {
	names []string
	mu    sync.Mutex
	done  []pigruntime.ServerStatus
	fn    func(pigruntime.ServerStatus)
	// all is closed once every server has settled; grace ends Ready when the
	// test closes it; waiting and readying are closed by the first Wait and
	// Ready, and none by the first Connecting that finds no server left.
	all, grace, waiting, readying, none chan struct{}
	waitOnce, readyOnce, noneOnce       sync.Once
}

// holdServers returns servers that settle only when the test settles them.
func holdServers(names ...string) *fakeServers {
	s := &fakeServers{names: names, all: make(chan struct{}), grace: make(chan struct{}), waiting: make(chan struct{}), readying: make(chan struct{}), none: make(chan struct{})}
	if len(names) == 0 {
		close(s.all)
	}
	return s
}

// servers returns servers that have all settled, with statuses.
func servers(statuses ...pigruntime.ServerStatus) *fakeServers {
	names := make([]string, 0, len(statuses))
	for _, st := range statuses {
		names = append(names, st.Name)
	}
	s := holdServers(names...)
	for _, st := range statuses {
		s.settle(st)
	}
	return s
}

// settle settles one server; the Controller has taken it in when it returns.
func (s *fakeServers) settle(st pigruntime.ServerStatus) { s.settleUntold(st)() }

// settleUntold settles one server and returns the call that tells the
// Controller, as the real servers do a moment after one has settled.
func (s *fakeServers) settleUntold(st pigruntime.ServerStatus) (tell func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = append(s.done, st)
	if len(s.done) == len(s.names) {
		close(s.all)
	}
	fn := s.fn
	return func() {
		if fn != nil {
			fn(st)
		}
	}
}

func (s *fakeServers) Names() []string { return s.names }

func (s *fakeServers) Connecting() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	left := slices.DeleteFunc(slices.Clone(s.names), func(name string) bool {
		return slices.ContainsFunc(s.done, func(st pigruntime.ServerStatus) bool { return st.Name == name })
	})
	if len(left) == 0 {
		s.noneOnce.Do(func() { close(s.none) })
	}
	return left
}

func (s *fakeServers) Watch(fn func(pigruntime.ServerStatus)) {
	s.mu.Lock()
	s.fn = fn
	done := slices.Clone(s.done)
	s.mu.Unlock()
	for _, st := range done {
		fn(st)
	}
}

func (s *fakeServers) Wait(ctx context.Context) []pigruntime.ServerStatus {
	s.waitOnce.Do(func() { close(s.waiting) })
	select {
	case <-s.all:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.done)
}

func (s *fakeServers) Ready(ctx context.Context) {
	s.readyOnce.Do(func() { close(s.readying) })
	select {
	case <-s.all:
	case <-s.grace:
	case <-ctx.Done():
	}
}

func receiveErr(t *testing.T, errs <-chan error) error {
	t.Helper()
	select {
	case err := <-errs:
		return err
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for a call to return")
		return nil
	}
}

func TestOpenWaitsForServersAndAddsTheirTools(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	read, mcp := readTool(t, sb), serverTool("mcp__s__t")
	h := newHarness(t, sb, Config{
		Tools:   []tool.Tool{read},
		Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{mcp}, Instructions: "use t wisely"}),
	})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 2)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done"), pigruntimetest.Capture(t, requests, "done")})

	h.turn(t, "what can you use?")

	req := receive(t, requests)
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion", "ToolSearch"}, req.ToolNames)
	search := tool.NewToolSearch(nil, nil, nil, nil)
	assert.Equal(t, joinPrompt(buildPrompt(sb.Workspace, []tool.Tool{read, tool.NewTaskWait(nil), tool.NewAskUserQuestion(nil), search, mcp}, nil, []mcpServer{{name: "s", instructions: "use t wisely", tools: []string{mcp.Name}}}, nil, promptOptions{joining: true, screen: true})), req.SystemPrompt)
	assert.Contains(t, req.SystemPrompt, "use t wisely")
	assert.Contains(t, req.SystemPrompt, "MCP server s tools, loaded by ToolSearch: mcp__s__t.")

	require.NoError(t, h.c.NewSession(t.Context()))
	h.turn(t, "and now?")
	again := receive(t, requests)
	assert.Equal(t, req.ToolNames, again.ToolNames, "a later session keeps the server tools")
	assert.Equal(t, req.SystemPrompt, again.SystemPrompt)
}

func TestOpenWaitsUntilTheServersHaveSettled(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	srv := holdServers("s")
	h := newHarness(t, sb, Config{Servers: srv})
	opened := make(chan error, 1)
	go func() { opened <- h.c.Open(t.Context(), OpenRequest{}) }()

	wait(t, srv.waiting)
	assert.Empty(t, ofType[event.SessionChanged](h.rec.all()))
	srv.settle(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}})

	require.NoError(t, receiveErr(t, opened))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})
	h.turn(t, "what can you use?")
	assert.Contains(t, receive(t, requests).SystemPrompt, "MCP server s tools, loaded by ToolSearch: mcp__s__t.")
}

func TestOpenReportsServerFailuresAsErrors(t *testing.T) {
	first, broken := errors.New("first"), errors.New("no such command")
	h, _ := openHarness(t, Config{
		Errors: []error{first},
		Servers: servers(
			pigruntime.ServerStatus{Name: "broken", Err: broken},
			pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}, Skipped: []string{"bad: name longer than 64 characters"}},
		),
	})

	errs := ofType[event.Error](h.rec.all())
	require.Len(t, errs, 2)
	assert.Equal(t, first, errs[0].Err)
	require.ErrorIs(t, errs[1].Err, broken)
	assert.EqualError(t, errs[1].Err, "MCP server broken failed to start: no such command")
	assert.Equal(t, []event.Notice{{Text: "MCP server s: skipped tool bad: name longer than 64 characters"}}, ofType[event.Notice](h.rec.all()))
}

func TestOpenFailsWhenTheWaitForServersIsInterrupted(t *testing.T) {
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	ctx, cancel := context.WithCancel(t.Context())
	opened := make(chan error, 1)
	go func() { opened <- h.c.Open(ctx, OpenRequest{}) }()

	wait(t, srv.waiting)
	cancel()

	err := receiveErr(t, opened)
	require.ErrorIs(t, err, context.Canceled)
	assert.ErrorContains(t, err, "failed to start MCP servers: startup was interrupted")
	assert.Empty(t, h.c.Status().SessionID)
	assert.Empty(t, ofType[event.SessionChanged](h.rec.all()))
}

func TestStartOpensTheSessionWhileServersConnect(t *testing.T) {
	first := errors.New("first")
	srv := holdServers("broken", "s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Errors: []error{first}, Servers: srv})

	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))

	assertSwitchDone(t, h)
	assert.NotEmpty(t, h.c.Status().SessionID)
	evs := h.rec.all()
	require.Len(t, ofType[event.SessionChanged](evs), 1)
	assert.Equal(t, []event.Activity{{Text: "Connecting to MCP servers…"}}, ofType[event.Activity](evs))
	assert.Equal(t, []event.Error{{Err: first}}, ofType[event.Error](evs))

	srv.settle(pigruntime.ServerStatus{Name: "broken", Err: errors.New("no such command")})
	errs := ofType[event.Error](h.rec.all())
	require.Len(t, errs, 2, "a server's failure is reported when it fails")
	assert.EqualError(t, errs[1].Err, "MCP server broken failed to start: no such command")
	assert.Len(t, ofType[event.Activity](h.rec.all()), 1, "a server is still connecting")

	srv.settle(pigruntime.ServerStatus{Name: "s", Skipped: []string{"bad: name longer than 64 characters"}})
	assert.Equal(t, []event.Activity{{Text: "Connecting to MCP servers…"}, {}}, ofType[event.Activity](h.rec.all()))
	assert.Equal(t, []event.Notice{{Text: "MCP server s: skipped tool bad: name longer than 64 characters"}}, ofType[event.Notice](h.rec.all()))

	bare := newHarness(t, pigruntimetest.NewSandbox(t), Config{})
	require.NoError(t, bare.c.Start(t.Context(), OpenRequest{}))
	assert.Empty(t, ofType[event.Activity](bare.rec.all()), "without servers there is nothing to connect to")
}

func TestStartResumesWhileServersConnect(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	earlier := newHarness(t, sb, Config{})
	require.NoError(t, earlier.c.Open(t.Context(), OpenRequest{}))
	earlier.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done")})
	earlier.turn(t, "earlier")
	id := earlier.c.Status().SessionID
	require.NoError(t, earlier.c.Close(t.Context()))

	h := newHarness(t, sb, Config{Servers: holdServers("s")})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{ResumeID: id}))

	changes := ofType[event.SessionChanged](h.rec.all())
	require.Len(t, changes, 1)
	assert.Equal(t, id, changes[0].SessionID)
	require.NotEmpty(t, changes[0].History)
	assert.Equal(t, event.TurnStart{Prompt: "earlier"}, changes[0].History[0])
}

func TestServerJoinsTheOpenSession(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	var called atomic.Int32
	mcp := testTool("mcp__s__t", policy.Read, func(context.Context, json.RawMessage) (string, error) {
		called.Add(1)
		return "from the server", nil
	})
	mcp.Deferred = true
	srv := holdServers("s")
	h := newHarness(t, sb, Config{Tools: []tool.Tool{readTool(t, sb)}, Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	close(srv.grace)
	requests := make(chan pigruntimetest.Request, 4)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "nothing yet")})

	h.turn(t, "what can you use?")

	before := receive(t, requests)
	assert.Contains(t, before.ToolNames, "ToolSearch", "ToolSearch is there before any server")
	assert.NotContains(t, before.SystemPrompt, "MCP server s")

	srv.settle(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{mcp}, Instructions: "use t wisely"})
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "ToolSearch", Args: map[string]any{"query": mcp.Name}}),
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: mcp.Name, Args: map[string]any{}}),
		pigruntimetest.Capture(t, requests, "used it"),
	})

	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "and now?").Outcome())

	after := receive(t, requests)
	assert.Equal(t, strings.Replace(after.SystemPrompt, "\n\nMCP server s tools, loaded by ToolSearch: mcp__s__t.\nInstructions from MCP server s:\nuse t wisely", "", 1), before.SystemPrompt, "only the servers' part was added")
	assert.Contains(t, after.ToolNames, mcp.Name)
	assert.Equal(t, int32(1), called.Load())
}

func TestServersPartIsReplacedOnceTheLastServerSettles(t *testing.T) {
	srv := holdServers("a", "b")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	close(srv.grace)
	requests := make(chan pigruntimetest.Request, 1)
	prompt := func() string {
		h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})
		h.turn(t, "what can you use?")
		return receive(t, requests).SystemPrompt
	}

	before := prompt()
	srv.settle(pigruntime.ServerStatus{Name: "a", Tools: []tool.Tool{serverTool("mcp__a__t")}})
	assert.Equal(t, before, prompt(), "the part waits for the last server")

	srv.settle(pigruntime.ServerStatus{Name: "b", Tools: []tool.Tool{serverTool("mcp__b__t")}})
	got := prompt()
	assert.Contains(t, got, "MCP server a tools, loaded by ToolSearch: mcp__a__t.")
	assert.Contains(t, got, "MCP server b tools, loaded by ToolSearch: mcp__b__t.")
	assert.Equal(t, before, strings.Replace(got, "\n\nMCP server a tools, loaded by ToolSearch: mcp__a__t.\nMCP server b tools, loaded by ToolSearch: mcp__b__t.", "", 1), "only the servers' part changed")
}

func TestServerJoiningMidTurnIsFoundAndCalled(t *testing.T) {
	var called atomic.Int32
	mcp := testTool("mcp__s__t", policy.Read, func(context.Context, json.RawMessage) (string, error) {
		called.Add(1)
		return "from the server", nil
	})
	mcp.Deferred = true
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	close(srv.grace)
	h.faux.SetResponses([]ai.FauxResponseStep{
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			srv.settle(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{mcp}})
			return pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "ToolSearch", Args: map[string]any{"query": mcp.Name}}).(ai.AssistantMessage), nil
		}),
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: mcp.Name, Args: map[string]any{}}),
		pigruntimetest.Text("used it"),
	})

	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "use the server").Outcome())
	assert.Equal(t, int32(1), called.Load())
}

func TestServerSettlingDuringAFailedSwitchReachesTheSessionThatStayed(t *testing.T) {
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	close(srv.grace)
	req := OpenRequest{ResumeID: "no-such-session"}
	op, err := h.c.beginSwitch(false)
	require.NoError(t, err)

	srv.settle(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}, Skipped: []string{"odd"}})
	assert.Empty(t, ofType[event.Notice](h.rec.all()), "the pending switch would wipe it")

	h.c.life.Lock()
	h.c.finishSwitch(t.Context(), req, op)
	h.c.life.Unlock()

	assert.Len(t, ofType[event.Error](h.rec.all()), 1, "the switch failed")
	assert.Equal(t, []event.Notice{{Text: "MCP server s: skipped tool odd"}}, ofType[event.Notice](h.rec.all()))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})
	h.turn(t, "what can you use?")
	assert.Contains(t, receive(t, requests).SystemPrompt, "MCP server s tools, loaded by ToolSearch: mcp__s__t.")
}

func TestToolSearchNamesServersUntilTheyJoin(t *testing.T) {
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	close(srv.grace)
	requests := make(chan pigruntimetest.Request, 1)
	var tell func()
	h.faux.SetResponses([]ai.FauxResponseStep{
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			// The server has settled, and the Controller has not been told yet.
			tell = srv.settleUntold(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}})
			return pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "ToolSearch", Args: map[string]any{"query": "mcp__s__t"}}).(ai.AssistantMessage), nil
		}),
		pigruntimetest.Capture(t, requests, "done"),
	})

	h.turn(t, "find it")

	assert.Equal(t, []string{"s"}, h.c.connectingNow())
	assert.Contains(t, receive(t, requests).ToolResults[0], "MCP servers still connecting, whose tools cannot be found yet: s.")
	tell()
	assert.Empty(t, h.c.connectingNow())
	assert.Len(t, h.c.serverToolsNow(), 1)
}

func TestResumedSessionKeepsItsServersPartWhileServersConnect(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	tools := []tool.Tool{serverTool("mcp__s__t")}
	earlier := newHarness(t, sb, Config{Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: tools})})
	require.NoError(t, earlier.c.Open(t.Context(), OpenRequest{}))
	earlier.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done")})
	earlier.turn(t, "earlier")
	id := earlier.c.Status().SessionID
	require.NoError(t, earlier.c.Close(t.Context()))

	srv := holdServers("s")
	h := newHarness(t, sb, Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{ResumeID: id}))
	close(srv.grace)
	requests := make(chan pigruntimetest.Request, 1)
	prompt := func() string {
		h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})
		h.turn(t, "what can you use?")
		return receive(t, requests).SystemPrompt
	}

	before := prompt()
	assert.Contains(t, before, "MCP server s tools, loaded by ToolSearch: mcp__s__t.", "the stored part stays while the server connects")

	srv.settle(pigruntime.ServerStatus{Name: "s", Tools: tools})
	assert.Equal(t, before, prompt())
}

func TestResumedSessionServersPartFollowsTheLastServer(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	earlier := newHarness(t, sb, Config{Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}})})
	require.NoError(t, earlier.c.Open(t.Context(), OpenRequest{}))
	earlier.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done")})
	earlier.turn(t, "earlier")
	id := earlier.c.Status().SessionID
	require.NoError(t, earlier.c.Close(t.Context()))

	for name, st := range map[string]pigruntime.ServerStatus{
		"another tool": {Name: "s", Tools: []tool.Tool{serverTool("mcp__s__u")}},
		"failure":      {Name: "s", Err: errors.New("boom")},
	} {
		t.Run(name, func(t *testing.T) {
			srv := holdServers("s")
			h := newHarness(t, sb, Config{Servers: srv})
			require.NoError(t, h.c.Start(t.Context(), OpenRequest{ResumeID: id}))
			close(srv.grace)
			requests := make(chan pigruntimetest.Request, 1)
			h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})

			srv.settle(st)
			h.turn(t, "what can you use?")

			got := receive(t, requests).SystemPrompt
			assert.NotContains(t, got, "mcp__s__t", "the stored part is replaced")
			if st.Err == nil {
				assert.Contains(t, got, "MCP server s tools, loaded by ToolSearch: mcp__s__u.")
			} else {
				assert.NotContains(t, got, "MCP server s")
			}
		})
	}
}

func TestPromptWaitsForServersStillConnecting(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	srv := holdServers("s")
	h := newHarness(t, sb, Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})

	w, err := h.c.Submit(t.Context(), Main, "what can you use?")
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, srv.readying)
	assert.Zero(t, h.faux.CallCount(), "the prompt is not sent while the servers have time left")

	srv.settle(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}})
	wait(t, w.Done())
	assert.Contains(t, receive(t, requests).SystemPrompt, "MCP server s tools, loaded by ToolSearch: mcp__s__t.")
}

func TestPromptWaitsForASettledServerToJoin(t *testing.T) {
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})
	w, err := h.c.Submit(t.Context(), Main, "what can you use?")
	require.NoError(t, err)
	wait(t, srv.readying)

	// The server has settled, and the Controller has not been told yet.
	tell := srv.settleUntold(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}})
	wait(t, srv.none)
	assert.Zero(t, h.faux.CallCount())
	tell()

	wait(t, w.Done())
	assert.Contains(t, receive(t, requests).SystemPrompt, "MCP server s tools, loaded by ToolSearch: mcp__s__t.")
}

func TestSwitchCommandsWorkWhileServersConnect(t *testing.T) {
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	changes := subscribeTo[event.SessionChanged](h.c)
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	first := receiveEvent(t, changes).SessionID

	_, err := h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	second := receiveEvent(t, changes).SessionID
	assertSwitchDone(t, h)
	assert.NotEqual(t, first, second)

	srv.settle(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})
	h.turn(t, "what can you use?")
	assert.Contains(t, receive(t, requests).SystemPrompt, "MCP server s tools, loaded by ToolSearch: mcp__s__t.", "the server joins the session that is open when it settles")
}

func TestServerSettlingAfterCloseChangesNothing(t *testing.T) {
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	w, err := h.c.Submit(t.Context(), Main, "never sent")
	require.NoError(t, err)
	wait(t, srv.readying)

	require.NoError(t, h.c.Close(t.Context()))
	wait(t, w.Done())
	delivered := len(h.rec.all())
	srv.settle(pigruntime.ServerStatus{Name: "s", Err: errors.New("no such command")})

	assert.Len(t, h.rec.all(), delivered, "no event may be delivered after Close returned")
	assert.Zero(t, h.faux.CallCount())
}

var errOpen = errors.New("this open fails")

// failOnce fails to encode once.
type failOnce struct{ armed *atomic.Bool }

func (f failOnce) MarshalJSON() ([]byte, error) {
	if f.armed.CompareAndSwap(true, false) {
		return nil, errOpen
	}
	return []byte(`"object"`), nil
}

// unopenableOnce is a tool that makes the first open it is part of fail, after
// that open's check has passed.
func unopenableOnce() tool.Tool {
	armed := &atomic.Bool{}
	armed.Store(true)
	t := serverTool("Flaky")
	t.Parameters = map[string]any{"type": failOnce{armed}, "properties": map[string]any{}}
	return t
}

func TestNewAfterFailedStartOpensInConfiguredMode(t *testing.T) {
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Mode: policy.Plan, Tools: []tool.Tool{unopenableOnce()}})
	changes := subscribeTo[event.SessionChanged](h.c)
	require.ErrorIs(t, h.c.Start(t.Context(), OpenRequest{}), errOpen)
	assertSwitchDone(t, h)
	assert.Empty(t, h.c.Status().SessionID)

	h.c.ToggleMode()
	assert.Equal(t, policy.Execute, h.c.Status().Mode)
	_, err := h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	receiveEvent(t, changes)
	assertSwitchDone(t, h)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
}

func TestStartupEventsWaitForTheFirstSessionThatOpens(t *testing.T) {
	first, broken := errors.New("first"), errors.New("no such command")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{
		Errors:  []error{first},
		Tools:   []tool.Tool{unopenableOnce()},
		Servers: servers(pigruntime.ServerStatus{Name: "broken", Err: broken}),
	})
	require.ErrorIs(t, h.c.Start(t.Context(), OpenRequest{}), errOpen)
	assert.Empty(t, ofType[event.Error](h.rec.all()))

	require.NoError(t, h.c.NewSession(t.Context()))
	evs := h.rec.all()
	i := slices.IndexFunc(evs, func(ev event.Event) bool { _, ok := ev.(event.SessionChanged); return ok })
	require.GreaterOrEqual(t, i, 0)
	after := ofType[event.Error](evs[i:])
	require.Len(t, after, 2)
	assert.Equal(t, first, after[0].Err)
	assert.ErrorIs(t, after[1].Err, broken)

	require.NoError(t, h.c.NewSession(t.Context()))
	assert.Len(t, ofType[event.Error](h.rec.all()), 2, "a later session does not repeat them")
}

func TestBareDenyRemovesServerTool(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	read, kept, denied := readTool(t, sb), serverTool("mcp__s__kept"), serverTool("mcp__s__denied")
	rules, err := policy.NewRules(sb.Workspace, sb.Home, map[string]policy.ToolSpec{"Read": {}}, policy.Source{Name: "test", Deny: []string{denied.Name}})
	require.NoError(t, err)
	h := newHarness(t, sb, Config{
		Tools:   []tool.Tool{read},
		Rules:   rules,
		Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{denied, kept}}),
	})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})

	h.turn(t, "what can you use?")

	req := receive(t, requests)
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion", "ToolSearch"}, req.ToolNames)
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion", "WebSearch", "ToolSearch", kept.Name, "Workflow"}, toolNames(h.c.offer.Load().tools))
	assert.NotContains(t, req.SystemPrompt, denied.Name)
}

func TestBareDenyRemovesToolSearch(t *testing.T) {
	for _, deny := range []string{"ToolSearch", "*"} {
		t.Run(deny, func(t *testing.T) {
			sb := pigruntimetest.NewSandbox(t)
			mcp := serverTool("mcp__s__t")
			rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.Specs([]tool.Tool{tool.NewToolSearch(nil, nil, nil, nil)}), policy.Source{Name: "test", Deny: []string{deny}})
			require.NoError(t, err)
			h := newHarness(t, sb, Config{
				Rules:   rules,
				Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{mcp}}),
			})
			require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
			requests := make(chan pigruntimetest.Request, 1)
			h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})

			h.turn(t, "what can you use?")

			req := receive(t, requests)
			assert.NotContains(t, req.ToolNames, "ToolSearch")
			assert.NotContains(t, req.SystemPrompt, mcp.Name)
			assert.NotContains(t, toolNames(h.c.offer.Load().tools), "ToolSearch")
			assert.Equal(t, deny == "ToolSearch", slices.Contains(toolNames(h.c.offer.Load().tools), "AskUserQuestion"))
		})
	}
}

func TestToolSearchFollowsPermissionRules(t *testing.T) {
	for _, effect := range []string{"allow", "ask"} {
		t.Run(effect, func(t *testing.T) {
			sb := pigruntimetest.NewSandbox(t)
			mcp := serverTool("mcp__s__t")
			source := policy.Source{Name: "test", Allow: []string{"ToolSearch"}}
			if effect == "ask" {
				source.Allow, source.Ask = nil, []string{"ToolSearch"}
			}
			rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.Specs([]tool.Tool{tool.NewToolSearch(nil, nil, nil, nil)}), source)
			require.NoError(t, err)
			h := newHarness(t, sb, Config{
				Rules: rules, Unattended: true,
				Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{mcp}}),
			})
			require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
			requests := make(chan pigruntimetest.Request, 1)
			h.faux.SetResponses([]ai.FauxResponseStep{
				pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "ToolSearch", ID: "call-1", Args: map[string]any{"query": mcp.Name}}),
				pigruntimetest.Capture(t, requests, "done"),
			})

			h.turn(t, "load t")

			req := receive(t, requests)
			assert.Contains(t, req.ToolNames, "ToolSearch")
			require.Len(t, req.ToolResults, 1)
			if effect == "ask" {
				assert.Contains(t, req.ToolResults[0], `rule ToolSearch (test) requires approval`)
				assert.NotContains(t, req.ToolNames, mcp.Name)
			} else {
				assert.Contains(t, req.ToolResults[0], "Loaded 1 tool")
				assert.Contains(t, req.ToolNames, mcp.Name)
			}
		})
	}
}

func TestOpenDefersServerTools(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	read, a, b := readTool(t, sb), serverTool("mcp__s__a"), serverTool("mcp__s__b")
	h := newHarness(t, sb, Config{
		Tools:   []tool.Tool{read},
		Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{a, b}}),
	})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	require.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion", "WebSearch", "ToolSearch", a.Name, b.Name, "Workflow"}, toolNames(h.c.offer.Load().tools))
	for i, deferred := range []bool{false, false, false, true, false, true, true} {
		assert.Equal(t, deferred, h.c.offer.Load().tools[i].Deferred, h.c.offer.Load().tools[i].Name)
	}
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "ToolSearch", ID: "call-1", Args: map[string]any{"query": a.Name}}),
		pigruntimetest.Capture(t, requests, "done"),
	})

	h.turn(t, "load a")

	ends := ofType[event.ToolEnd](h.rec.all())
	require.Len(t, ends, 1)
	assert.False(t, ends[0].IsError, "ToolSearch runs in plan mode without asking")
	assert.ElementsMatch(t, []string{"Read", "TaskWait", "AskUserQuestion", "ToolSearch", a.Name}, receive(t, requests).ToolNames)
}

func TestToolSearchIsThereOnlyWhenAServerIsConfigured(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	read := readTool(t, sb)
	h := newHarness(t, sb, Config{Tools: []tool.Tool{read}})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion", "WebSearch", "Workflow"}, toolNames(h.c.offer.Load().tools))
	assert.NotContains(t, joinPrompt(h.c.offer.Load().prompt), "deferred")

	denySB := pigruntimetest.NewSandbox(t)
	denied := serverTool("mcp__s__denied")
	rules, err := policy.NewRules(denySB.Workspace, denySB.Home, map[string]policy.ToolSpec{"Read": {}}, policy.Source{Name: "test", Deny: []string{denied.Name}})
	require.NoError(t, err)
	h = newHarness(t, denySB, Config{
		Tools:   []tool.Tool{readTool(t, denySB)},
		Rules:   rules,
		Servers: servers(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{denied}}),
	})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	// What a server will offer is not known when a session opens, so
	// ToolSearch is there whenever a server is configured.
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion", "WebSearch", "ToolSearch", "Workflow"}, toolNames(h.c.offer.Load().tools))
	assert.NotContains(t, joinPrompt(h.c.offer.Load().prompt), " available: ")
	assert.NotContains(t, joinPrompt(h.c.offer.Load().prompt), "MCP server s tools")
}

func TestResumeWithoutIDIsMissingArgument(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("still here")})
	id := h.c.Status().SessionID

	_, err := h.c.Submit(t.Context(), Main, "/resume")
	require.ErrorIs(t, err, ErrMissingArgument)

	assert.Equal(t, id, h.c.Status().SessionID)
	assert.Equal(t, event.Outcome{Status: event.Completed}, h.turn(t, "after").Outcome())
}

func TestOpenErrorsPassThrough(t *testing.T) {
	codex := ai.GetBuiltinModels("openai-codex")
	require.NotEmpty(t, codex)
	for _, tc := range []struct {
		name  string
		model string
		req   OpenRequest
		want  error
		// unattended skips the first-run login that Start would run.
		unattended bool
	}{
		{name: "continue without sessions", req: OpenRequest{Continue: true}, want: pigruntime.ErrSessionNotFound},
		{name: "resume a missing session", req: OpenRequest{ResumeID: "no-such-session"}, want: pigruntime.ErrSessionNotFound},
		{name: "unknown model", model: fauxProvider + "/missing", want: pigruntime.ErrUnknownModel},
		{name: "missing credential", model: "openai-codex/" + codex[0].ID, want: pigruntime.ErrNoCredential, unattended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := holdServers("s")
			h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Model: tc.model, Unattended: tc.unattended, Servers: srv})
			require.ErrorIs(t, h.c.Open(t.Context(), tc.req), tc.want)
			select {
			case <-srv.waiting:
				t.Error("the servers were waited for before the check")
			default:
			}
			require.ErrorIs(t, h.c.Start(t.Context(), tc.req), tc.want)
			_, err := h.c.Submit(t.Context(), Main, "hello")
			assert.ErrorIs(t, err, ErrNoSession)
			assert.Empty(t, h.rec.all())
		})
	}
}

func TestStatusReportsContextUsageAndBranch(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	h := newHarness(t, sb, Config{})
	assert.Empty(t, h.c.Status().Branch, "the sandbox workspace is in no repository")
	status := h.c.Status()
	assert.Zero(t, status.ContextTokens)
	assert.Zero(t, status.ContextWindow)

	require.NoError(t, os.MkdirAll(filepath.Join(sb.Workspace, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, ".git", "HEAD"), []byte("ref: refs/heads/feature/status\n"), 0o600))
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("counted")})
	h.turn(t, "count me")

	status = h.c.Status()
	tokens, window, ok := h.c.main.sess.ContextUsage()
	require.True(t, ok)
	assert.Positive(t, tokens)
	assert.Equal(t, tokens, status.ContextTokens)
	assert.Equal(t, window, status.ContextWindow)
	compactAt, ok := h.c.main.sess.CompactAt()
	require.True(t, ok)
	assert.Positive(t, compactAt)
	assert.Equal(t, compactAt, status.CompactAt)
	assert.Equal(t, "feature/status", status.Branch)

	main := h.c.Agents()[0]
	assert.Equal(t, window, main.ContextWindow)
	assert.Equal(t, compactAt, main.CompactAt)
}

func TestStatusTotalCostIncludesARootTurn(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	h := newHarness(t, sb, Config{Model: sb.PricedModel(t)})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	assert.Zero(t, h.c.Status().TotalCost)

	h.turn(t, "price me")

	assert.Equal(t, pigruntimetest.PricedModelCost, h.c.Status().TotalCost)
}

func TestStatusTokensMatchUsage(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	h := newHarness(t, sb, Config{Model: sb.PricedModel(t)})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))

	h.turn(t, "count me")

	tokens := h.c.Status().Tokens
	assert.NotZero(t, tokens)
	assert.Equal(t, h.c.Usage().Tokens, tokens)
}

func TestStatusLimitsFollowOpenWhenEnabled(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	h := newHarness(t, sb, Config{Limits: true})
	changed := make(chan struct{}, 1)
	h.c.Subscribe(func(ev event.Event) {
		if _, ok := ev.(event.LimitsChanged); ok {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	})
	assert.Zero(t, h.c.Status().Limits)

	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))

	wait(t, changed)
	assert.Equal(t, fauxProvider, h.c.Status().Limits.Provider)
}

func TestStatusLimitsAreNotReadByDefault(t *testing.T) {
	h, _ := openHarness(t, Config{})

	require.NoError(t, h.c.Close(t.Context()))

	assert.Empty(t, ofType[event.LimitsChanged](h.rec.all()))
	assert.Zero(t, h.c.Status().Limits)
}

func TestStatusKeepsRootAndChildCostsTogetherDuringSwitch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a named pipe")
	}
	mkfifo, err := exec.LookPath("mkfifo")
	require.NoError(t, err)
	sb := pigruntimetest.NewSandbox(t)
	model := sb.PricedModel(t)
	def := agentDef("explorer")
	def.Model = model
	a := newAgentHarness(t, sb, Config{Model: model}, def)
	// Only the root's turns reach this channel; a child's arrive wrapped in a
	// Session event.
	ends := turnEnds(a.c)
	// A finished subagent wakes the root for one more priced turn.
	child := func(description string) {
		id := a.launch(t, "explorer", description, "go")
		a.untilStatus(t, id, tool.TaskCompleted)
		receiveEnd(t, ends)
	}
	a.turn(t, "old root")
	receiveEnd(t, ends)
	child("old child")
	old := a.c.Status()
	require.Equal(t, 3*pigruntimetest.PricedModelCost, old.TotalCost)

	gitDir := filepath.Join(sb.Workspace, ".git")
	require.NoError(t, os.Mkdir(gitDir, 0o700))
	head := filepath.Join(gitDir, "HEAD")
	require.NoError(t, exec.Command(mkfifo, head).Run())
	reached, release, written := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(written)
		f, err := os.OpenFile(head, os.O_WRONLY, 0)
		if !assert.NoError(t, err) {
			return
		}
		defer f.Close()
		close(reached)
		<-release
		_, err = f.WriteString("ref: refs/heads/status\n")
		assert.NoError(t, err)
	}()
	var unblock sync.Once
	defer func() {
		unblock.Do(func() { close(release) })
		wait(t, written)
	}()
	result := make(chan Status, 1)
	go func() { result <- a.c.Status() }()
	// Opening the writer proves Status has reached the branch read, after
	// snapshotting the root; Status takes the root and its children in one
	// critical section, so a switch during the branch read cannot mix the old
	// root with new children.
	wait(t, reached)

	require.NoError(t, a.c.NewSession(t.Context()))
	a.turn(t, "new root one")
	receiveEnd(t, ends)
	a.turn(t, "new root two")
	receiveEnd(t, ends)
	for range 2 {
		child("new child")
	}
	// Unlinking leaves the blocked reader on the pipe, but lets later status
	// calls read the replacement HEAD without blocking.
	require.NoError(t, os.Remove(head))
	require.NoError(t, os.WriteFile(head, []byte("ref: refs/heads/status\n"), 0o600))
	fresh := a.c.Status()
	assert.NotEqual(t, old.SessionID, fresh.SessionID)
	assert.Equal(t, 6*pigruntimetest.PricedModelCost, fresh.TotalCost)
	// The writer must close before ReadFile returns.
	unblock.Do(func() { close(release) })
	wait(t, written)
	select {
	case got := <-result:
		assert.Equal(t, old.SessionID, got.SessionID)
		assert.Equal(t, old.TotalCost, got.TotalCost)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for Status")
	}
}

func TestAgentsReportEffortAndUsage(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "notes.txt"), []byte("kopi fixture 42\n"), 0o600))
	rt := pigruntimetest.NewRuntime(t, sb)
	thinker := ai.NewFauxProvider(ai.FauxConfig{ProviderID: fauxProvider, Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(thinker.Provider()))
	h := buildHarness(t, rt, thinker, sb, Config{Model: fauxProvider + "/thinker", Tools: []tool.Tool{readTool(t, sb)}})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Read", ID: "call-1", Args: map[string]any{"file_path": "notes.txt"}}),
		pigruntimetest.Text("counted"),
	})
	h.turn(t, "count me")

	main := h.c.Agents()[0]
	toolCalls, cost := h.c.main.sess.Usage()
	assert.Equal(t, h.c.main.sess.Effort(), main.Effort)
	assert.NotEmpty(t, main.Effort)
	assert.Equal(t, 1, main.ToolCalls)
	assert.Equal(t, toolCalls, main.ToolCalls)
	assert.Equal(t, cost, main.Cost)
}

func TestQuitReturnsErrQuit(t *testing.T) {
	h, _ := openHarness(t, Config{})
	_, err := h.c.Submit(t.Context(), Main, "/quit")
	assert.ErrorIs(t, err, ErrQuit)
}

func TestTurnUsesNoAmbientState(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	sb.PlantDecoys(t)
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "notes.txt"), []byte("kopi fixture 42\n"), 0o600))
	before := pigruntimetest.Snapshot(t, sb.Home, sb.Workspace)
	tools := []tool.Tool{readTool(t, sb)}
	h := newHarness(t, sb, Config{Tools: tools})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Read", ID: "call-1", Args: map[string]any{"file_path": "notes.txt"}}),
		pigruntimetest.Capture(t, requests, "done"),
	})

	h.turn(t, "read notes.txt")
	require.NoError(t, h.c.Close(t.Context()))

	req := receive(t, requests)
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion"}, req.ToolNames)
	assert.Equal(t, joinPrompt(buildPrompt(sb.Workspace, append(tools, tool.NewTaskWait(nil), tool.NewAskUserQuestion(nil)), nil, nil, nil, promptOptions{screen: true})), req.SystemPrompt)
	for _, marker := range pigruntimetest.DecoyMarkers {
		assert.NotContains(t, req.Raw, marker)
	}
	assert.Equal(t, before, pigruntimetest.Snapshot(t, sb.Home, sb.Workspace))
}

func TestTurnSendsConfiguredInstructions(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	global := instruction.Group{Dir: sb.KopiHome, Global: true, Files: []instruction.File{{Path: filepath.Join(sb.KopiHome, "AGENTS.md"), Text: "GLOBAL_RULE"}}}
	project := instruction.Group{Dir: sb.Workspace, Files: []instruction.File{{Path: filepath.Join(sb.Workspace, "AGENTS.md"), Text: "PROJECT_RULE"}}}
	h := newHarness(t, sb, Config{Instructions: []instruction.Group{global, project}})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})

	h.turn(t, "hello")

	req := receive(t, requests)
	assert.Equal(t, joinPrompt(buildPrompt(sb.Workspace, []tool.Tool{tool.NewAskUserQuestion(nil)}, []instruction.Group{global, project}, nil, nil, promptOptions{screen: true})), req.SystemPrompt)
	g, p := strings.Index(req.SystemPrompt, "GLOBAL_RULE"), strings.Index(req.SystemPrompt, "PROJECT_RULE")
	require.GreaterOrEqual(t, g, 0)
	assert.Greater(t, p, g, "the global group comes before the project's")
}

func TestTurnRetainsGlobalAndProjectSharingDirectoryAcrossResume(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	repo := filepath.Dir(sb.KopiHome)
	require.NoError(t, os.Mkdir(filepath.Join(repo, ".git"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("PROJECT_SHARED_DIR"), 0o600))
	global := filepath.Join(sb.KopiHome, "AGENTS.md")
	require.NoError(t, os.WriteFile(global, []byte("GLOBAL_SHARED_DIR"), 0o600))
	sb.Workspace = sb.KopiHome
	groups, errs := instruction.Load(global, []instruction.Root{{Dir: sb.Workspace, Trusted: true}}, nil)
	require.Empty(t, errs)
	require.Len(t, groups, 2)
	cfg := Config{Instructions: groups}
	h := newHarness(t, sb, cfg)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})
	h.turn(t, "hello")
	first := receive(t, requests).SystemPrompt
	id := h.c.Status().SessionID
	require.NoError(t, h.c.Close(t.Context()))

	fresh := newHarness(t, sb, cfg)
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))
	fresh.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "resumed")})
	fresh.turn(t, "again")
	resumed := receive(t, requests).SystemPrompt
	for _, prompt := range []string{first, resumed} {
		assert.Equal(t, 1, strings.Count(prompt, "GLOBAL_SHARED_DIR"))
		assert.Equal(t, 1, strings.Count(prompt, "PROJECT_SHARED_DIR"))
		assert.Less(t, strings.Index(prompt, "GLOBAL_SHARED_DIR"), strings.Index(prompt, "PROJECT_SHARED_DIR"))
	}
	assert.Equal(t, first, resumed)
}

func TestCloseJoinsRunningTurn(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	started := make(chan struct{})
	block := testTool("Block", policy.Read, func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})
	h := newHarness(t, sb, Config{Tools: []tool.Tool{block}})
	ignore := goleak.IgnoreCurrent()
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "call-1")), pigruntimetest.Text("unreached")})

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	require.NoError(t, h.c.Close(t.Context()))

	select {
	case <-w.Done():
	default:
		t.Fatal("Close returned before the turn ended")
	}
	assert.Equal(t, event.Interrupted, w.Outcome().Status)
	goleak.VerifyNone(t, ignore)
}

func TestCloseDiscardsQueuedInput(t *testing.T) {
	const queued = "queued-9b2c"
	started := make(chan struct{})
	tools := []tool.Tool{blockTool(started)}
	h, sb := openHarness(t, Config{Tools: tools})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "call-1")), pigruntimetest.Text("unreached")})
	id := h.c.Status().SessionID

	w, err := h.c.Submit(t.Context(), Main, "block")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, queued, pngFile(t))
	require.NoError(t, err)
	require.NoError(t, h.c.Close(t.Context()))

	assert.Equal(t, []event.TurnEnd{{WorkID: w.ID(), Outcome: event.Outcome{Status: event.Interrupted}}}, ofType[event.TurnEnd](untimed(h.rec.all())))

	fresh := newHarness(t, sb, Config{Tools: tools})
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))
	requests := make(chan pigruntimetest.Request, 1)
	fresh.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "resumed")})
	fresh.turn(t, "check")
	req := receive(t, requests)
	assert.Equal(t, []string{"block", "check"}, req.UserTexts)
	assert.NotContains(t, req.Raw, queued)
}

func TestCloseKeepsSessionWhileWorkWillNotStop(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}, JoinTimeout: 50 * time.Millisecond})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})
	id := h.c.Status().SessionID

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, "queued [image #1]", pngFile(t))
	require.NoError(t, err)

	// Assertions only until the tool is released, so a failure cannot hang the test.
	assert.ErrorIs(t, h.c.Close(t.Context()), pigruntime.ErrJoinTimeout)
	assert.ErrorIs(t, h.c.Close(t.Context()), pigruntime.ErrJoinTimeout)
	status := h.c.Status()
	assert.Equal(t, id, status.SessionID)
	assert.True(t, status.Busy)
	_, err = h.c.Submit(t.Context(), Main, "after close")
	assert.ErrorIs(t, err, ErrNoSession)
	assertInertAfterClose(t, h)
	delivered := len(h.rec.all())

	close(release)
	wait(t, w.Done())
	h.c.queue.Lock()
	assert.True(t, w.discard, "Close's discard survives its join timeout")
	assert.False(t, w.switchHold)
	assert.Nil(t, w.terminal)
	h.c.queue.Unlock()
	assert.Len(t, h.rec.all(), delivered, "no event may be delivered after Close returned")
	require.NoError(t, h.c.Close(t.Context()))
	assert.Empty(t, h.c.Status().SessionID)
}

// assertInertAfterClose checks that a closed controller refuses commands,
// keeps its mode and delivers nothing.
func assertInertAfterClose(t *testing.T, h *harness) {
	t.Helper()
	delivered := len(h.rec.all())
	mode, gen := h.c.authority.Snapshot()
	for _, cmd := range []string{"/execute", "/plan", "/new", "/resume", "/resume no-such-session"} {
		_, err := h.c.Submit(t.Context(), Main, cmd)
		assert.ErrorIs(t, err, ErrNoSession, cmd)
	}
	cs, err := h.c.Arguments("resume", "")
	require.NoError(t, err)
	assert.Nil(t, cs)
	cs, err = h.c.Arguments("add-dir", "../")
	require.NoError(t, err)
	assert.Nil(t, cs)
	h.c.enterExecute()
	h.c.enterPlan()
	gotMode, gotGen := h.c.authority.Snapshot()
	assert.Equal(t, mode, gotMode)
	assert.Equal(t, gen, gotGen)
	assert.Len(t, h.rec.all(), delivered, "no event may be delivered after Close returned")
}

func TestClosedControllerIsInert(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("answer")})
	h.turn(t, "hello")
	require.NoError(t, h.c.Close(t.Context()))
	assertInertAfterClose(t, h)
}

func skillConfig(prefix string, names ...string) Config {
	var skills []skill.Skill
	for _, n := range names {
		skills = append(skills, skill.Skill{Name: n, Description: "does " + n, Body: "body of " + n, Dir: "/skills/" + n})
	}
	return Config{Skills: skills, SkillPrefix: prefix}
}

func skillText(name string) string {
	return skill.Text(skill.Skill{Name: name, Body: "body of " + name, Dir: "/skills/" + name})
}

func TestTypedSkillsLoadWithTheirPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        []string
	}{
		{"leading", "/skill:a do it", []string{"/skill:a do it", skillText("a")}},
		{"mid prompt", "use /skill:b now", []string{"use /skill:b now", skillText("b")}},
		{"twice", "/skill:a and /skill:a", []string{"/skill:a and /skill:a", skillText("a")}},
		{"two in order", "/skill:b then /skill:a", []string{"/skill:b then /skill:a", skillText("b"), skillText("a")}},
		{"escaped", "//skill:a", []string{"/skill:a"}},
		{"multiline", "/skill:a\nmore", []string{"/skill:a\nmore", skillText("a")}},
		{"unknown mid prompt", "use /skill:z", []string{"use /skill:z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := openHarness(t, skillConfig("skill", "a", "b"))
			requests := make(chan pigruntimetest.Request, 1)
			h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ok")})

			h.turn(t, tc.input)

			assert.Equal(t, tc.want, receive(t, requests).UserTexts)
		})
	}
}

func TestUnknownLeadingSkillIsUnknownCommand(t *testing.T) {
	h, _ := openHarness(t, skillConfig("skill", "a"))

	_, err := h.c.Submit(t.Context(), Main, "/skill:nope x")

	require.ErrorIs(t, err, ErrUnknownCommand)
	assert.Zero(t, h.faux.CallCount())
}

func TestSkillNamedLikeControlCommandIsNotTypable(t *testing.T) {
	h, _ := openHarness(t, skillConfig("", "plan", "a"))
	h.c.enterExecute()

	w, err := h.c.Submit(t.Context(), Main, "/plan")

	require.NoError(t, err)
	assert.Nil(t, w)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
	assert.Equal(t, []Command{{Name: "a", Summary: "does a", Skill: true}}, h.c.Commands()[len(commandTable()):])
	errs := ofType[event.Error](h.rec.all())
	require.Len(t, errs, 1)
	assert.EqualError(t, errs[0].Err, "skill plan cannot be typed: /plan is a control command")
}

func TestPromptLoadsSkillsButRunsNoCommand(t *testing.T) {
	h, _ := openHarness(t, skillConfig("skill", "a"))
	requests := make(chan pigruntimetest.Request, 2)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ok"), pigruntimetest.Capture(t, requests, "ok")})

	for _, text := range []string{"/skill:a x", "/plan"} {
		w, err := h.c.Prompt(t.Context(), text)
		require.NoError(t, err)
		wait(t, w.Done())
	}

	assert.Equal(t, []string{"/skill:a x", skillText("a")}, receive(t, requests).UserTexts[:2])
	assert.Contains(t, receive(t, requests).UserTexts, "/plan")
}

func TestQueuedPromptKeepsItsSkill(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	cfg := skillConfig("skill", "a")
	cfg.Tools = []tool.Tool{releaseTool(started, release)}
	h, _ := openHarness(t, cfg)
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Capture(t, requests, "done")})

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, "/skill:a next")
	require.NoError(t, err)
	close(release)
	wait(t, w.Done())

	assert.Equal(t, []string{"hold", "/skill:a next", skillText("a")}, receive(t, requests).UserTexts)
}

func TestCommandsListSkillsAfterControlCommands(t *testing.T) {
	c := NewController(nil, skillConfig("skill", "b", "a"))

	cmds := c.Commands()

	n := len(commandTable())
	assert.Equal(t, []Command{
		{Name: "skill:a", Summary: "does a", Skill: true},
		{Name: "skill:b", Summary: "does b", Skill: true},
	}, cmds[n:])
	assert.Equal(t, []Span{{Start: 0, End: 8, Kind: KindCommand}}, c.Spans(Main, "/skill:a"))
	assert.Nil(t, c.Spans(Main, "/skill:z"))
	assert.Equal(t, []Span{{Start: 6, End: 14, Kind: KindCommand}}, c.PromptSpans(Main, "/plan /skill:a"), "a sent prompt is never a command")
}

func TestControllerSpansHighlightTheKeywordOnlyWhereItTriggers(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	deny, err := policy.NewRules(sb.Workspace, sb.Home, map[string]policy.ToolSpec{"Workflow": {}}, policy.Source{Name: "test", Deny: []string{"Workflow"}})
	require.NoError(t, err)
	want := []Span{{Start: 0, End: 9, Kind: KindCommand}}

	assert.Equal(t, want, NewController(nil, Config{MaxWorkflows: 1, MaxAgents: 1}).Spans(Main, "ultracode"))
	assert.Nil(t, NewController(nil, Config{MaxWorkflows: 1, MaxAgents: 1}).Spans("t1", "ultracode"), "a subagent's view")
	assert.Equal(t, want, NewController(nil, Config{Unattended: true, MaxWorkflows: 1, MaxAgents: 1}).Spans(Main, "ultracode"))
	assert.Nil(t, NewController(nil, Config{Rules: deny}).Spans(Main, "ultracode"), "removed by a rule")

	assert.Equal(t, want, NewController(nil, Config{MaxWorkflows: 1, MaxAgents: 1}).PromptSpans(Main, "ultracode"))
	assert.Nil(t, NewController(nil, Config{MaxWorkflows: 1, MaxAgents: 1}).PromptSpans("t1", "ultracode"), "a subagent's view")
	assert.Equal(t, want, NewController(nil, Config{Unattended: true, MaxWorkflows: 1, MaxAgents: 1}).PromptSpans(Main, "ultracode"))
	assert.Nil(t, NewController(nil, Config{Rules: deny}).PromptSpans(Main, "ultracode"), "removed by a rule")
}

func TestControllerSpansHighlightUltrathinkOnlyWhereItTriggers(t *testing.T) {
	want := []Span{{Start: 0, End: 10, Kind: KindCommand}}
	h := openThinkerHarness(t, Config{})
	assert.Equal(t, want, h.c.Spans(Main, "ultrathink"))
	assert.Equal(t, want, h.c.PromptSpans(Main, "ultrathink"))
	assert.Nil(t, h.c.Spans("t1", "ultrathink"), "a subagent's view")
	assert.Nil(t, h.c.PromptSpans("t1", "ultrathink"), "a subagent's view")

	plain, _ := openHarness(t, Config{})
	assert.Nil(t, plain.c.Spans(Main, "ultrathink"), "the model does not reason")
	assert.Nil(t, plain.c.PromptSpans(Main, "ultrathink"), "the model does not reason")
}

// openThinkerHarness opens a harness whose model reasons.
func openThinkerHarness(t *testing.T, cfg Config) *harness {
	t.Helper()
	sb := pigruntimetest.NewSandbox(t)
	rt := pigruntimetest.NewRuntime(t, sb)
	thinker := ai.NewFauxProvider(ai.FauxConfig{ProviderID: fauxProvider, Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(thinker.Provider()))
	cfg.Model = fauxProvider + "/thinker"
	h := buildHarness(t, rt, thinker, sb, cfg)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	return h
}

func TestSubmitUltrathinkRaisesEffortForTheTurnOnly(t *testing.T) {
	h := openThinkerHarness(t, Config{})
	levels := make(chan ai.ThinkingLevel, 2)
	step := ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
		levels <- o.Thinking
		return ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{}), nil
	})
	h.faux.SetResponses([]ai.FauxResponseStep{step, step})
	before := h.c.main.sess.Effort()
	require.NotEmpty(t, before)

	h.turn(t, "plain")
	plain := <-levels
	h.turn(t, "please ultrathink")
	assert.NotEqual(t, plain, <-levels)
	assert.Equal(t, before, h.c.main.sess.Effort(), "restored when the turn ends")
	assert.Len(t, ofType[event.EffortChanged](h.rec.all()), 2, "raise and restore")
}

func TestSendNowKeepsTheUltrathinkRaiseForTheTurn(t *testing.T) {
	started := make(chan struct{}, 1)
	h := openThinkerHarness(t, Config{Tools: []tool.Tool{blockingTool(started)}})
	levels := make(chan ai.ThinkingLevel, 3)
	step := func(msg ai.AssistantMessage) ai.FauxResponseStep {
		return ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
			levels <- o.Thinking
			return msg, nil
		})
	}
	block := ai.FauxAssistantMessage(
		ai.FauxContentBlocks{ai.FauxToolCall("Block", map[string]any{}, &ai.FauxToolCallOptions{ID: "c1"})},
		ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
	)
	text := ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{})
	h.faux.SetResponses([]ai.FauxResponseStep{step(block), step(text), step(text)})
	before := h.c.main.sess.Effort()

	w, err := h.c.Submit(t.Context(), Main, "ultrathink")
	require.NoError(t, err)
	wait(t, started)
	require.NoError(t, h.c.SendNow(t.Context(), Main, "instead"))
	wait(t, w.Done())
	assert.Equal(t, ai.ThinkingLevelHigh, <-levels)
	assert.Equal(t, ai.ThinkingLevelHigh, <-levels, "the send-now continuation of the turn")
	assert.Equal(t, before, h.c.main.sess.Effort())

	h.turn(t, "plain")
	assert.NotEqual(t, ai.ThinkingLevelHigh, <-levels, "the next turn")
}

func TestPlainPromptAfterACompletedRaisedTurnIsNotRaised(t *testing.T) {
	h := openThinkerHarness(t, Config{})
	levels := make(chan ai.ThinkingLevel, 2)
	step := ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
		levels <- o.Thinking
		return ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{}), nil
	})
	h.faux.SetResponses([]ai.FauxResponseStep{step, step})
	// The restore at the end of the send is the last thing that happens in it,
	// after the final hand-over: input given then is left for the Work's next
	// send.
	var changes int
	h.c.main.sess.Subscribe(func(ev event.Event) {
		if _, ok := ev.(event.EffortChanged); ok {
			if changes++; changes == 2 {
				_, err := h.c.Submit(t.Context(), Main, "plain")
				assert.NoError(t, err)
			}
		}
	})

	w, err := h.c.Submit(t.Context(), Main, "ultrathink")
	require.NoError(t, err)
	wait(t, w.Done())

	assert.Equal(t, ai.ThinkingLevelHigh, <-levels)
	assert.NotEqual(t, ai.ThinkingLevelHigh, <-levels, "the follow-up prompt")
}

func TestSetEffortThenSendNowKeepsTheUsersLevel(t *testing.T) {
	started := make(chan struct{}, 1)
	h := openThinkerHarness(t, Config{Tools: []tool.Tool{blockingTool(started)}})
	levels := make(chan ai.ThinkingLevel, 3)
	step := func(msg ai.AssistantMessage) ai.FauxResponseStep {
		return ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
			levels <- o.Thinking
			return msg, nil
		})
	}
	block := ai.FauxAssistantMessage(
		ai.FauxContentBlocks{ai.FauxToolCall("Block", map[string]any{}, &ai.FauxToolCallOptions{ID: "c1"})},
		ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
	)
	text := ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{})
	h.faux.SetResponses([]ai.FauxResponseStep{step(block), step(text)})

	w, err := h.c.Submit(t.Context(), Main, "ultrathink")
	require.NoError(t, err)
	wait(t, started)
	require.NotEqual(t, "low", h.c.main.sess.Effort())
	require.NoError(t, h.c.main.sess.SetEffort(pigruntime.LowEffort))
	require.NoError(t, h.c.SendNow(t.Context(), Main, "instead"))
	wait(t, w.Done())

	assert.Equal(t, ai.ThinkingLevelHigh, <-levels)
	assert.Equal(t, ai.ThinkingLevelLow, <-levels, "the send-now continuation keeps the level /effort set")
	assert.Equal(t, "low", h.c.main.sess.Effort())
}

// A send-now that cancels the continuation before its send starts must not
// drop the raise.
func TestSendNowBeforeTheContinuationStartsKeepsTheUltrathinkRaise(t *testing.T) {
	started := make(chan struct{}, 1)
	h := openThinkerHarness(t, Config{Tools: []tool.Tool{blockingTool(started)}})
	levels := make(chan ai.ThinkingLevel, 3)
	step := func(msg ai.AssistantMessage) ai.FauxResponseStep {
		return ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
			levels <- o.Thinking
			return msg, nil
		})
	}
	block := ai.FauxAssistantMessage(
		ai.FauxContentBlocks{ai.FauxToolCall("Block", map[string]any{}, &ai.FauxToolCallOptions{ID: "c1"})},
		ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
	)
	text := ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{})
	h.faux.SetResponses([]ai.FauxResponseStep{step(block), step(text)})

	w, err := h.c.Submit(t.Context(), Main, "ultrathink")
	require.NoError(t, err)
	wait(t, started)
	// The listener runs inside runTurn with the queue held, before the
	// continuation's send, so cancelling there is the send-now that lands first.
	var starts int
	h.c.Subscribe(func(ev event.Event) {
		if _, ok := ev.(event.TurnStart); ok {
			if starts++; starts == 1 {
				w.cancel()
			}
		}
	})
	require.NoError(t, h.c.SendNow(t.Context(), Main, "instead"))
	wait(t, w.Done())

	assert.Equal(t, ai.ThinkingLevelHigh, <-levels)
	assert.Equal(t, ai.ThinkingLevelHigh, <-levels, "the continuation that ran after the cancelled one")
}

func TestSubmitUltrathinkToASubagentLeavesItsEffortAlone(t *testing.T) {
	def := agentDef("explorer")
	def.Effort = "low"
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, def)
	requests := make(chan childRequest, 2)
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, nil, "first"), captureChild(requests, nil, "second")})
	a.rootAcks(2)
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.workOf(a.childOf(id)) == nil })
	require.Equal(t, ai.ThinkingLevelLow, receiveChild(t, requests).thinking)

	w, err := a.c.Submit(t.Context(), id, "ultrathink")
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, w.Done())

	assert.Equal(t, ai.ThinkingLevelLow, receiveChild(t, requests).thinking)
	assert.Equal(t, "low", a.childOf(id).sess.Effort())
}

func TestPromptUltrathinkDoesNotRaiseEffort(t *testing.T) {
	h := openThinkerHarness(t, Config{})
	levels := make(chan ai.ThinkingLevel, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{
		ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
			levels <- o.Thinking
			return ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{}), nil
		}),
	})
	before := h.c.main.sess.Effort()
	w, err := h.c.Prompt(t.Context(), "ultrathink")
	require.NoError(t, err)
	wait(t, w.Done())
	assert.Equal(t, ai.ThinkingLevel(before), <-levels)
	assert.Equal(t, before, h.c.main.sess.Effort())
	assert.Empty(t, ofType[event.EffortChanged](h.rec.all()))
}

func TestSubmitUltrathinkIsIgnoredWhenTheModelDoesNotReason(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("one")})
	h.turn(t, "ultrathink")
	assert.Empty(t, ofType[event.EffortChanged](h.rec.all()))
	assert.Empty(t, h.c.main.sess.Effort())
}

// modeHarness opens a harness whose sessions have a plan file and tell the
// model their mode, the way a real first prompt does.
func modeHarness(t *testing.T) *harness {
	t.Helper()
	sb := pigruntimetest.NewSandbox(t)
	plans := tool.NewPlans(filepath.Join(sb.Home, "plans"))
	h := newHarness(t, sb, Config{Plans: plans})
	h.showModeLine()
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	return h
}

func (h *harness) planLine() string {
	return "Plan mode is on: do not change the workspace. Research the request; if it asks for changes, write them as a plan to " + h.c.PlanFile() +
		" (Read, Write and Edit work on that file in both modes) and call ExitPlanMode for the user's approval instead of ending your turn. " +
		"Otherwise, just answer."
}

// userTexts sends each prompt as its own turn and returns the user messages the
// model read in each.
func (h *harness) userTexts(t *testing.T, prompts ...string) [][]string {
	t.Helper()
	requests := make(chan pigruntimetest.Request, len(prompts))
	var steps []ai.FauxResponseStep
	for range prompts {
		steps = append(steps, pigruntimetest.Capture(t, requests, "ok"))
	}
	h.faux.SetResponses(steps)
	var out [][]string
	for _, p := range prompts {
		h.turn(t, p)
		// The model reads the whole conversation: keep what this prompt added.
		texts := receive(t, requests).UserTexts
		out = append(out, texts[h.read:])
		h.read = len(texts)
	}
	return out
}

func TestFirstPromptCarriesTheModeLineOnce(t *testing.T) {
	h := modeHarness(t)
	assert.Equal(t, [][]string{{"hi", h.planLine()}, {"again"}}, h.userTexts(t, "hi", "again"))
}

func TestModeLineFollowsTheNextPromptAfterAChange(t *testing.T) {
	h := modeHarness(t)
	got := h.userTexts(t, "one")
	h.c.ToggleMode()
	got = append(got, h.userTexts(t, "two")...)
	h.c.ToggleMode()
	h.c.ToggleMode()
	got = append(got, h.userTexts(t, "three")...)

	assert.Equal(t, [][]string{{"one", h.planLine()}, {"two", "The session is in execute mode."}, {"three"}}, got)
}

func TestNewSessionGetsTheModeLineAgain(t *testing.T) {
	h := modeHarness(t)
	h.userTexts(t, "one")
	oldPath := h.c.PlanFile()
	require.NoError(t, h.c.NewSession(t.Context()))
	require.NotEqual(t, oldPath, h.c.PlanFile())
	h.read = 0

	assert.Equal(t, [][]string{{"two", h.planLine()}}, h.userTexts(t, "two"))
}

func TestResumedSessionRestoresItsPlanFile(t *testing.T) {
	h := modeHarness(t)
	h.userTexts(t, "one")
	writePlan(t, h, "# Plan\n")
	oldPath, oldID := h.c.PlanFile(), h.c.Status().SessionID
	require.NoError(t, h.c.NewSession(t.Context()))
	require.NotEqual(t, oldPath, h.c.PlanFile())
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{ResumeID: oldID}))
	h.read = 0

	assert.Equal(t, oldPath, h.c.PlanFile())
	assert.Equal(t, [][]string{{"one", h.planLine(), "two", h.planLine()}}, h.userTexts(t, "two"), "the resumed history, then the line told again")
}

func TestHeadlessPromptCarriesTheModeLine(t *testing.T) {
	h := modeHarness(t)
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ok")})

	w, err := h.c.Prompt(t.Context(), "hi")
	require.NoError(t, err)
	wait(t, w.Done())

	assert.Equal(t, []string{"hi", h.planLine()}, receive(t, requests).UserTexts)
}

func TestUnattendedPlanModeLineDoesNotNameExitPlanMode(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	plans := tool.NewPlans(filepath.Join(sb.Home, "plans"))
	h := newHarness(t, sb, Config{Plans: plans, Unattended: true})
	h.showModeLine()
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))

	line := "The session is in plan mode. Its plan file is " + h.c.PlanFile() + "; Read, Write and Edit work on that file in both modes."
	assert.Equal(t, [][]string{{"hi", line}}, h.userTexts(t, "hi"))
}

func TestModeLineIsToldAgainWhenItsPromptWasNotRead(t *testing.T) {
	c := &Controller{authority: policy.NewAuthority()}
	c.main = &runner{c: c}
	line := modeLine(policy.Plan, "", false)
	sent := c.main.tell([]pigruntime.Prompt{{Text: "a"}})
	assert.Equal(t, line, sent[0].Mode)
	assert.Equal(t, line, c.main.tell([]pigruntime.Prompt{{Text: "b"}})[0].Mode)

	sent[0].ModeRead()
	assert.Empty(t, c.main.tell([]pigruntime.Prompt{{Text: "c"}})[0].Mode)
}

func TestOpenReportsPlanFileSelectionFailure(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	blocker := filepath.Join(sb.Home, "blocker")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	h := newHarness(t, sb, Config{Plans: tool.NewPlans(filepath.Join(blocker, "plans"))})

	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))

	errs := ofType[event.Error](h.rec.all())
	require.Len(t, errs, 1)
	assert.ErrorContains(t, errs[0].Err, "failed to select the plan file")
	assert.Empty(t, h.c.PlanFile())
}

func TestSessionsSelectTheirOutputFolder(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	outputsDir := filepath.Join(sb.Home, "outputs")
	outputs := tool.NewOutputs(outputsDir)
	// No plan file: a print-mode run has none, and still saves output.
	h := newHarness(t, sb, Config{Outputs: outputs})
	reaches := reachesOutputs(t, outputs, outputsDir)

	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	first := h.c.Status().SessionID
	require.NotEmpty(t, first)
	assert.True(t, reaches(first))
	h.userTexts(t, "one")

	require.NoError(t, h.c.NewSession(t.Context()))
	second := h.c.Status().SessionID
	require.NotEqual(t, first, second)
	assert.True(t, reaches(second))
	assert.False(t, reaches(first))

	require.NoError(t, h.c.Open(t.Context(), OpenRequest{ResumeID: first}))
	assert.True(t, reaches(first))
	assert.False(t, reaches(second))
}

// reachesOutputs returns a func that reports whether Read, through a workspace
// with outputs, reaches a file in the folder of the session id.
func reachesOutputs(t *testing.T, outputs *tool.Outputs, dir string) func(id string) bool {
	t.Helper()
	ws, err := tool.NewWorkspace(t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { ws.Close() })
	read := tool.NewRead(ws.WithOutputs(outputs))
	return func(id string) bool {
		path := filepath.Join(dir, id, "x.txt")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("saved\n"), 0o600))
		raw, err := json.Marshal(map[string]string{"file_path": path})
		require.NoError(t, err)
		_, err = read.Run(t.Context(), raw, func(policy.Target) (policy.Mode, error) { return policy.Plan, nil })
		return err == nil
	}
}

func TestResumeRestoresACutCommand(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	show := testTool("Show", policy.Read, func(context.Context, json.RawMessage) (string, error) { return "out", nil })
	show.Display.Command = func(json.RawMessage) string { return "the whole command" }
	cfg := Config{Tools: []tool.Tool{show}}
	h := newHarness(t, sb, cfg)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Show", "call-1")), pigruntimetest.Text("done")})
	h.turn(t, "show")
	require.Equal(t, "the whole command", ofType[event.ToolStart](h.rec.all())[0].Command)
	id := h.c.Status().SessionID
	require.NoError(t, h.c.Close(t.Context()))

	fresh := newHarness(t, sb, cfg)
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))

	starts := ofType[event.ToolStart](ofType[event.SessionChanged](fresh.rec.all())[0].History)
	require.Len(t, starts, 1)
	assert.Equal(t, "the whole command", starts[0].Command)
}

func openRequests(c *Controller) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

func TestRequestEndsOnceHoweverOftenItIsCalled(t *testing.T) {
	c := NewController(pigruntimetest.NewRuntime(t, pigruntimetest.NewSandbox(t)), Config{})
	var ends atomic.Int32
	c.mu.Lock()
	_, end := c.openRequestLocked(func(uint64) { ends.Add(1) })
	c.mu.Unlock()
	require.Equal(t, 1, openRequests(c))

	end()
	end()
	c.endRequests()

	assert.Equal(t, int32(1), ends.Load())
	assert.Zero(t, openRequests(c))
}

func TestEndRequestsEndsAnOpenRequestOnce(t *testing.T) {
	c := NewController(pigruntimetest.NewRuntime(t, pigruntimetest.NewSandbox(t)), Config{})
	var ends atomic.Int32
	c.mu.Lock()
	_, end := c.openRequestLocked(func(uint64) { ends.Add(1) })
	c.mu.Unlock()

	c.endRequests()
	end()

	assert.Equal(t, int32(1), ends.Load())
	assert.Zero(t, openRequests(c))
}

func TestAnsweredApprovalLeavesNoOpenRequest(t *testing.T) {
	h, _ := editHarness(t, Config{})
	approvals, ended := subscribeTo[event.ApprovalRequested](h.c), subscribeTo[event.ApprovalEnded](h.c)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(editCall("call-1", "a.txt")), pigruntimetest.Text("done")})

	w, err := h.c.Submit(t.Context(), Main, "edit a.txt")
	require.NoError(t, err)
	req := receiveEvent(t, approvals)
	require.Equal(t, 1, openRequests(h.c))
	require.True(t, h.c.Answer(req.Token, policy.Decision{Answer: policy.Allow}))
	wait(t, w.Done())

	assert.Equal(t, event.ApprovalEnded{Token: req.Token}, receiveEvent(t, ended))
	assert.Zero(t, openRequests(h.c))
}

func TestStatusUltracodeFollowsTheKeywordPrompt(t *testing.T) {
	h, _ := openHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("one"), pigruntimetest.Text("two")})
	assert.False(t, h.c.Status().Ultracode)

	h.turn(t, "plain prompt")
	assert.False(t, h.c.Status().Ultracode)
	assert.Empty(t, ofType[event.ToolsChanged](h.rec.all()))

	h.turn(t, "please ultracode this")
	assert.True(t, h.c.Status().Ultracode)
	assert.Len(t, ofType[event.ToolsChanged](h.rec.all()), 1)

	require.NoError(t, h.c.NewSession(t.Context()))
	assert.False(t, h.c.Status().Ultracode)
}

func TestSetEffortAtTheContinuationBoundaryInvalidatesTheRaise(t *testing.T) {
	for _, preCancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "next send", true: "after pre-cancelled send"}[preCancelled], func(t *testing.T) {
			started := make(chan struct{}, 1)
			h := openThinkerHarness(t, Config{Tools: []tool.Tool{blockingTool(started)}})
			levels := make(chan ai.ThinkingLevel, 2)
			step := func(msg ai.AssistantMessage) ai.FauxResponseStep {
				return ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
					levels <- o.Thinking
					return msg, nil
				})
			}
			block := ai.FauxAssistantMessage(
				ai.FauxContentBlocks{ai.FauxToolCall("Block", map[string]any{}, &ai.FauxToolCallOptions{ID: "c1"})},
				ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
			)
			text := ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{})
			h.faux.SetResponses([]ai.FauxResponseStep{step(block), step(text)})
			w, err := h.c.Submit(t.Context(), Main, "ultrathink")
			require.NoError(t, err)
			wait(t, started)
			var starts int
			h.c.Subscribe(func(ev event.Event) {
				if _, ok := ev.(event.TurnStart); !ok {
					return
				}
				starts++
				if starts == 1 && preCancelled {
					w.cancel()
					return
				}
				assert.NoError(t, h.c.main.sess.SetEffort(pigruntime.LowEffort))
			})
			require.NoError(t, h.c.SendNow(t.Context(), Main, "instead"))
			wait(t, w.Done())
			assert.Equal(t, ai.ThinkingLevelHigh, <-levels)
			assert.Equal(t, ai.ThinkingLevelLow, <-levels)
			assert.Equal(t, "low", h.c.main.sess.Effort())
		})
	}
}

func TestPreCancelledFreshPromptKeepsItsExplicitRaise(t *testing.T) {
	h := openThinkerHarness(t, Config{})
	levels := make(chan ai.ThinkingLevel, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{ai.FauxFactoryStep(func(_ ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
		levels <- o.Thinking
		return ai.FauxAssistantMessage(ai.FauxContentString("ok"), ai.FauxAssistantMessageOptions{}), nil
	})})
	var starts int
	h.c.Subscribe(func(ev event.Event) {
		if _, ok := ev.(event.TurnStart); ok {
			if starts++; starts == 1 {
				h.c.main.work.cancel()
				assert.NoError(t, h.c.main.sess.SetEffort(pigruntime.LowEffort))
			}
		}
	})
	h.turn(t, "ultrathink")
	assert.Equal(t, ai.ThinkingLevelHigh, <-levels)
	assert.Equal(t, "low", h.c.main.sess.Effort())
	assert.Equal(t, 1, h.faux.CallCount())
}

func TestEffortKeyOpensNewContinuedAndResumedSessions(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	rt := pigruntimetest.NewRuntime(t, sb)
	thinker := ai.NewFauxProvider(ai.FauxConfig{ProviderID: fauxProvider, Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(thinker.Provider()))
	cfg := Config{Model: fauxProvider + "/thinker", Effort: pigruntime.LowEffort}
	h := buildHarness(t, rt, thinker, sb, cfg)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	assert.Equal(t, "low", h.c.Agents()[0].Effort)
	require.NoError(t, h.c.main.sess.SetEffort(pigruntime.HighEffort))
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("answer")})
	h.turn(t, "question")
	savedID := h.c.Status().SessionID

	continued := buildHarness(t, rt, thinker, sb, cfg)
	require.NoError(t, continued.c.Open(t.Context(), OpenRequest{Continue: true}))
	assert.Equal(t, savedID, continued.c.Status().SessionID)
	assert.Equal(t, "low", continued.c.Agents()[0].Effort)

	resumed := buildHarness(t, rt, thinker, sb, cfg)
	require.NoError(t, resumed.c.Open(t.Context(), OpenRequest{ResumeID: savedID}))
	assert.Equal(t, savedID, resumed.c.Status().SessionID)
	assert.Equal(t, "low", resumed.c.Agents()[0].Effort)
}

func TestEffortCommandCarriesToNewAndResumedSessions(t *testing.T) {
	h := openThinkerHarness(t, Config{Effort: pigruntime.LowEffort})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("answer")})
	h.turn(t, "question")
	savedID := h.c.Status().SessionID
	_, err := h.c.Submit(t.Context(), Main, "/effort high")
	require.NoError(t, err)

	require.NoError(t, h.c.NewSession(t.Context()))
	assert.Equal(t, "high", h.c.Agents()[0].Effort)

	_, err = h.c.Submit(t.Context(), Main, "/effort off")
	require.NoError(t, err)
	sessions := subscribeTo[event.SessionChanged](h.c)
	_, err = h.c.Submit(t.Context(), Main, "/resume "+savedID)
	require.NoError(t, err)
	assert.Equal(t, savedID, receiveEvent(t, sessions).SessionID)
	assertSwitchDone(t, h)
	assert.Equal(t, "off", h.c.Agents()[0].Effort)
}
