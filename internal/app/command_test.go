package app

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		line, name, args string
		isCommand        bool
	}{
		{line: "/plan", name: "plan", isCommand: true},
		{line: "/resume abc", name: "resume", args: "abc", isCommand: true},
		{line: "  /status  ", name: "status", isCommand: true},
		{line: "/frobnicate now", name: "frobnicate", args: "now", isCommand: true},
		{line: "//x"},
		{line: "explain this repo"},
		{line: ""},
	} {
		t.Run(tc.line, func(t *testing.T) {
			name, args, isCommand := parse(tc.line)
			assert.Equal(t, tc.name, name)
			assert.Equal(t, tc.args, args)
			assert.Equal(t, tc.isCommand, isCommand)
		})
	}
}

func TestArgumentsListsSessionsForResume(t *testing.T) {
	h, _ := openHarness(t, Config{})
	cs, err := h.c.Arguments("resume", "")
	require.NoError(t, err)
	assert.Empty(t, cs)

	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Text("second"), pigruntimetest.Text("third")})
	h.turn(t, "first line\nsecond line")
	saved := h.c.Status().SessionID
	cs, err = h.c.Arguments("resume", "")
	require.NoError(t, err)
	assert.Empty(t, cs, "the active session is not suggested even after it is saved")

	require.NoError(t, h.c.NewSession(t.Context()))
	h.turn(t, "another prompt")
	titled := h.c.Status().SessionID
	require.NoError(t, h.c.main.sess.SetName("Fix flaky tests"))
	require.NoError(t, h.c.NewSession(t.Context()))
	h.turn(t, "active prompt")
	active := h.c.Status().SessionID

	sessions, err := h.c.Sessions()
	require.NoError(t, err)
	require.Len(t, sessions, 3, "the underlying list still includes the active session")
	cs, err = h.c.Arguments("resume", "")
	require.NoError(t, err)
	require.Len(t, cs, 2)
	labels := map[string]string{saved: "first line", titled: "Fix flaky tests"}
	var want []Candidate
	for _, s := range sessions {
		if label, ok := labels[s.ID]; ok {
			assert.False(t, s.Modified.IsZero())
			want = append(want, Candidate{Value: s.ID, Label: label, Modified: s.Modified})
		}
	}
	assert.NotContains(t, values(cs), active)
	assert.Equal(t, want, cs, "the list keeps newest-first order and modification times")
	assert.Equal(t, []string{saved}, values(Match(Query{Kind: KindArgument, Command: "resume", Text: "fst line"}, cs)))
	assert.Empty(t, Match(Query{Kind: KindArgument, Command: "resume", Text: "second line"}, cs))

	switched := subscribeTo[event.SessionChanged](h.c)
	_, err = h.c.Submit(t.Context(), Main, "/resume "+saved)
	require.NoError(t, err)
	assert.Equal(t, saved, receiveEvent(t, switched).SessionID)
	assertSwitchDone(t, h)

	for _, name := range []string{"execute", "nope"} {
		cs, err := h.c.Arguments(name, "")
		require.NoError(t, err)
		assert.Nil(t, cs, name)
	}
}

func TestPlanOffersOpenAsOptionalArgument(t *testing.T) {
	h, _ := openHarness(t, Config{})
	cs, err := h.c.Arguments("plan", "")
	require.NoError(t, err)
	assert.Equal(t, []Candidate{{Value: "open", Description: "edit the plan file"}}, cs)

	i := slices.IndexFunc(h.c.Commands(), func(c Command) bool { return c.Name == "plan" })
	require.GreaterOrEqual(t, i, 0)
	assert.True(t, h.c.Commands()[i].Argument)
	assert.True(t, h.c.Commands()[i].Optional)
}

func TestCommandsReportWhetherTheirArgumentsAreTyped(t *testing.T) {
	d := newDirHarness(t, Config{}, true)
	byName := map[string]Command{}
	for _, cm := range d.c.Commands() {
		byName[cm.Name] = cm
	}

	assert.True(t, byName["add-dir"].Argument)
	assert.True(t, byName["add-dir"].Typed)
	assert.False(t, byName["add-dir"].Optional)
	for _, name := range []string{"plan", "effort", "model", "resume", "login", "logout"} {
		assert.True(t, byName[name].Argument, name)
		assert.False(t, byName[name].Typed, name)
	}
	assert.True(t, byName["btw"].Text)
	for _, name := range []string{"execute", "new", "tasks", "usage", "copy", "quit", "btw"} {
		assert.False(t, byName[name].Argument, name)
		assert.False(t, byName[name].Typed, name)
	}
}

func TestRemoveDirTakesAnArgumentThatIsNeitherTypedNorOptional(t *testing.T) {
	d := newDirHarness(t, Config{}, true)
	i := slices.IndexFunc(d.c.Commands(), func(cm Command) bool { return cm.Name == "remove-dir" })
	require.GreaterOrEqual(t, i, 0)

	cm := d.c.Commands()[i]

	assert.True(t, cm.Argument)
	assert.False(t, cm.Typed)
	assert.False(t, cm.Optional)
}

func TestArgumentsPassesTheTypedTextToATypedSourceOnly(t *testing.T) {
	d := newDirHarness(t, Config{}, true)
	other := filepath.Join(filepath.Dir(d.sb.Workspace), "alpha")
	require.NoError(t, os.Mkdir(other, 0o700))

	all, err := d.c.Arguments("add-dir", "")
	require.NoError(t, err)
	some, err := d.c.Arguments("add-dir", "../al")
	require.NoError(t, err)
	assert.NotEqual(t, all, some)
	assert.Equal(t, []Candidate{{Value: "../alpha/"}}, some)

	for _, typed := range []string{"", "open", "anything"} {
		cs, err := d.c.Arguments("plan", typed)
		require.NoError(t, err)
		assert.Equal(t, []Candidate{{Value: "open", Description: "edit the plan file"}}, cs, "a list is not filtered by the controller")
	}
}

func TestTasksCommandShowsTasksIdleAndMidTurn(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})

	_, err := h.c.Submit(t.Context(), Main, "/tasks")
	assert.ErrorIs(t, err, ErrShowTasks)

	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	got, err := h.c.Submit(t.Context(), Main, "/tasks")
	assert.ErrorIs(t, err, ErrShowTasks)
	assert.Nil(t, got)
	assert.Empty(t, h.c.TakeQueued(Main))
	close(release)
	wait(t, w.Done())
}

func TestPlanCommandEntersPlanModeAndOpensThePlanFile(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	plans := tool.NewPlans(filepath.Join(sb.Home, "plans"))
	h := newHarness(t, sb, Config{Plans: plans})
	notices := subscribeTo[event.Notice](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/plan open")
	require.NoError(t, err, "without a session")
	assert.Equal(t, event.Notice{Text: "This session has no plan file yet."}, receiveEvent(t, notices))

	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.c.enterExecute()
	_, err = h.c.Submit(t.Context(), Main, "/plan open")
	require.NoError(t, err, "before the plan file exists")
	assert.Equal(t, event.Notice{Text: "This session has no plan file yet."}, receiveEvent(t, notices))
	assert.Equal(t, policy.Execute, h.c.Status().Mode)

	require.NoError(t, os.WriteFile(h.c.PlanFile(), []byte("# Plan\n"), 0o600))
	_, err = h.c.Submit(t.Context(), Main, "/plan open")
	assert.ErrorIs(t, err, ErrOpenPlan)
	assert.Equal(t, policy.Execute, h.c.Status().Mode)

	_, err = h.c.Submit(t.Context(), Main, "/plan something")
	assert.ErrorIs(t, err, ErrUnknownArgument)
	assert.Equal(t, policy.Execute, h.c.Status().Mode)

	_, err = h.c.Submit(t.Context(), Main, "/plan")
	require.NoError(t, err)
	assert.Equal(t, policy.Plan, h.c.Status().Mode)
}

func TestEffortCommandSetsTheLevelForAReasoningModel(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	rt := pigruntimetest.NewRuntime(t, sb)
	thinker := ai.NewFauxProvider(ai.FauxConfig{ProviderID: fauxProvider, Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(thinker.Provider()))
	h := buildHarness(t, rt, thinker, sb, Config{Model: fauxProvider + "/thinker"})
	_, err := h.c.Submit(t.Context(), Main, "/effort high")
	require.ErrorIs(t, err, ErrNoSession)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	changed, notices := subscribeTo[event.EffortChanged](h.c), subscribeTo[event.Notice](h.c)

	for arg, want := range map[string]error{"": ErrMissingArgument, "loud": ErrUnknownArgument} {
		_, err = h.c.Submit(t.Context(), Main, "/effort "+arg)
		assert.ErrorIs(t, err, want, arg)
	}

	// The faux model tops out at high, so max clamps to it.
	_, err = h.c.Submit(t.Context(), Main, "/effort max")
	require.NoError(t, err)
	receiveEvent(t, changed)
	assert.Equal(t, event.Notice{Text: "Effort set to max until kopi exits. This model uses high."}, receiveEvent(t, notices))

	_, err = h.c.Submit(t.Context(), Main, "/effort low")
	require.NoError(t, err)
	assert.Equal(t, "low", h.c.Agents()[0].Effort)
	receiveEvent(t, changed)
	assert.Equal(t, event.Notice{Text: "Effort set to low until kopi exits."}, receiveEvent(t, notices))
	cs, err := h.c.Arguments("effort", "")
	require.NoError(t, err)
	var current []string
	for _, cand := range cs {
		if cand.Description == "current" {
			current = append(current, cand.Value)
		}
	}
	assert.Equal(t, []string{"low"}, current)
	assert.Equal(t, h.c.main.sess.Efforts(), values(cs))

	for _, level := range []string{"off", "high"} {
		_, err = h.c.Submit(t.Context(), Main, "/effort "+level)
		require.NoError(t, err)
		receiveEvent(t, changed)
		assert.Equal(t, event.Notice{Text: "Effort set to " + level + " until kopi exits."}, receiveEvent(t, notices))
	}

	// A switch holds the old session until it finishes.
	switched := subscribeTo[event.SessionChanged](h.c)
	h.c.life.Lock()
	_, err = h.c.Submit(t.Context(), Main, "/new")
	assert.NoError(t, err)
	_, err = h.c.Submit(t.Context(), Main, "/effort low")
	assert.ErrorIs(t, err, ErrBusy)
	h.c.life.Unlock()
	receiveEvent(t, switched)
	assertSwitchDone(t, h)
	assert.Equal(t, "high", h.c.Agents()[0].Effort, "/new keeps the level typed last")
}

func TestEffortCommandKeepsRequestedMaxAcrossNewAndModelSwitch(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	rt := pigruntimetest.NewRuntime(t, sb)
	thinker := ai.NewFauxProvider(ai.FauxConfig{ProviderID: fauxProvider, Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(thinker.Provider()))
	other := ai.NewFauxProvider(ai.FauxConfig{ProviderID: "kopi-other", Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	other.Models()[0].Capabilities.MaxThinking = ai.ThinkingLevelMax
	other.Models()[0].ThinkingLevelMap = ai.ThinkingLevelMap{ai.ThinkingMax: new("max")}
	require.NoError(t, rt.RegisterProvider(other.Provider()))
	h := buildHarness(t, rt, thinker, sb, Config{Model: fauxProvider + "/thinker"})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))

	_, err := h.c.Submit(t.Context(), Main, "/effort max")
	require.NoError(t, err)
	require.Equal(t, "high", h.c.Agents()[0].Effort)
	require.NoError(t, h.c.NewSession(t.Context()))
	require.Equal(t, "high", h.c.Agents()[0].Effort)

	changed := subscribeTo[event.ModelChanged](h.c)
	_, err = h.c.Submit(t.Context(), Main, "/model kopi-other/thinker")
	require.NoError(t, err)
	receiveEvent(t, changed)
	assertModelChangeDone(t, h)
	assert.Equal(t, "max", h.c.Agents()[0].Effort)
}

// readOnlySessionFile makes the one session file under the sandbox's Kopi
// home refuse appends, and skips the test when that does not stop this user.
func readOnlySessionFile(t *testing.T, sb pigruntimetest.Sandbox) {
	t.Helper()
	var files []string
	require.NoError(t, filepath.WalkDir(sb.KopiHome, func(path string, _ fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".jsonl") {
			files = append(files, path)
		}
		return err
	}))
	require.Len(t, files, 1)
	// The write is refused as the file is opened for appending.
	require.NoError(t, os.Chmod(files[0], 0o400))
	t.Cleanup(func() { _ = os.Chmod(files[0], 0o600) })
	if f, err := os.OpenFile(files[0], os.O_WRONLY|os.O_APPEND, 0); err == nil {
		_ = f.Close()
		t.Skip("file permissions do not stop this user from appending")
	}
}

func TestEffortCommandFailedSaveKeepsTheRequestedLevel(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	rt := pigruntimetest.NewRuntime(t, sb)
	thinker := ai.NewFauxProvider(ai.FauxConfig{ProviderID: fauxProvider, Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(thinker.Provider()))
	h := buildHarness(t, rt, thinker, sb, Config{Model: fauxProvider + "/thinker"})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	thinker.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("answer")})
	h.turn(t, "hello")
	readOnlySessionFile(t, sb)
	changed := subscribeTo[event.EffortChanged](h.c)
	notices := subscribeTo[event.Notice](h.c)
	switched := subscribeTo[event.SessionChanged](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/effort high")
	require.ErrorContains(t, err, "failed to save the effort to the session file")
	assert.Equal(t, event.EffortChanged{}, receiveEvent(t, changed))
	assert.Empty(t, notices)
	assert.Equal(t, "high", h.c.Agents()[0].Effort)

	_, err = h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	receiveEvent(t, switched)
	assertSwitchDone(t, h)
	assert.Equal(t, "high", h.c.Agents()[0].Effort)
}

func TestEffortCommandRefusesAModelThatDoesNotReason(t *testing.T) {
	h, _ := openHarness(t, Config{})
	notices := subscribeTo[event.Notice](h.c)
	_, err := h.c.Submit(t.Context(), Main, "/effort high")
	require.NoError(t, err)
	assert.Equal(t, event.Notice{Text: "This model does not reason."}, receiveEvent(t, notices))
	assert.Empty(t, h.c.Agents()[0].Effort)
	cs, err := h.c.Arguments("effort", "")
	require.NoError(t, err)
	assert.Empty(t, cs)
}

func TestModelCommandSwitchesModelAndKeepsItAcrossNew(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	other, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	changed := subscribeTo[event.ModelChanged](h.c)
	notices := subscribeTo[event.Notice](h.c)
	sessions := subscribeTo[event.SessionChanged](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)

	assert.Equal(t, event.ModelChanged{Model: otherRef}, receiveEvent(t, changed))
	assert.Equal(t, otherRef, h.c.Model())
	assert.Equal(t, event.Notice{Text: "Using " + otherRef + " until kopi exits."}, receiveEvent(t, notices))
	assertModelChangeDone(t, h)

	_, err = h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	receiveEvent(t, sessions)
	assertSwitchDone(t, h)
	requests := make(chan pigruntimetest.Request, 1)
	other.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "answer")})
	h.turn(t, "hello")
	receive(t, requests)
	assert.Equal(t, otherRef, h.c.Model())
}

func TestModelCommandKeepsTheChoiceAcrossResume(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	other, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first answer")})
	h.turn(t, "first question")
	savedID := h.c.Status().SessionID
	changed := subscribeTo[event.ModelChanged](h.c)
	sessions := subscribeTo[event.SessionChanged](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)
	receiveEvent(t, changed)
	assertModelChangeDone(t, h)
	_, err = h.c.Submit(t.Context(), Main, "/resume "+savedID)
	require.NoError(t, err)
	assert.Equal(t, savedID, receiveEvent(t, sessions).SessionID)
	assertSwitchDone(t, h)
	requests := make(chan pigruntimetest.Request, 1)
	other.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "answer")})
	h.turn(t, "hello")

	receive(t, requests)
	assert.Equal(t, otherRef, h.c.Model())
}

func TestModelCommandCarriesTheEffortToTheNewModel(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	rt := pigruntimetest.NewRuntime(t, sb)
	thinker := ai.NewFauxProvider(ai.FauxConfig{ProviderID: fauxProvider, Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(thinker.Provider()))
	other := ai.NewFauxProvider(ai.FauxConfig{ProviderID: "kopi-other", Models: []ai.FauxModelDefinition{{ID: "thinker", Reasoning: true}}})
	require.NoError(t, rt.RegisterProvider(other.Provider()))
	h := buildHarness(t, rt, thinker, sb, Config{Model: fauxProvider + "/thinker"})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	changed := subscribeTo[event.ModelChanged](h.c)
	_, err := h.c.Submit(t.Context(), Main, "/effort low")
	require.NoError(t, err)
	require.Equal(t, "low", h.c.Agents()[0].Effort)

	_, err = h.c.Submit(t.Context(), Main, "/model kopi-other/thinker")
	require.NoError(t, err)
	receiveEvent(t, changed)
	assertModelChangeDone(t, h)

	assert.Equal(t, "low", h.c.Agents()[0].Effort, "the level asked for survives the switch rather than the default")
}

func TestModelCommandReadsTheNewProvidersLimits(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Limits: true})
	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	limits := subscribeTo[event.LimitsChanged](h.c)
	changed := subscribeTo[event.ModelChanged](h.c)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	receiveEvent(t, limits)
	require.Equal(t, fauxProvider, h.c.Status().Limits.Provider)

	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)
	receiveEvent(t, changed)

	receiveEvent(t, limits)
	assert.Equal(t, "kopi-other", h.c.Status().Limits.Provider, "the minute's throttle does not hold back the new provider")
}

func TestUsageCommandShowsUsage(t *testing.T) {
	h, _ := openHarness(t, Config{})

	got, err := h.c.Submit(t.Context(), Main, "/usage")

	assert.ErrorIs(t, err, ErrShowUsage)
	assert.Nil(t, got)
}

func TestCopyCommandAsksForTheCopyDialog(t *testing.T) {
	h, _ := openHarness(t, Config{})

	got, err := h.c.Submit(t.Context(), Main, "/copy")

	assert.ErrorIs(t, err, ErrCopy)
	assert.Nil(t, got)
}

func TestUsageReadsTheLimitsOnceWithoutALimitSegment(t *testing.T) {
	h, _ := openHarness(t, Config{})
	limits := subscribeTo[event.LimitsChanged](h.c)

	h.c.Usage()
	receiveEvent(t, limits)
	h.c.limits.mu.Lock()
	attempted := h.c.limits.attempted
	h.c.limits.mu.Unlock()

	require.Equal(t, fauxProvider, h.c.Usage().Limits.Provider)

	h.c.limits.mu.Lock()
	defer h.c.limits.mu.Unlock()
	assert.Equal(t, attempted, h.c.limits.attempted, "the second call is inside the minute")
	assert.False(t, h.c.limits.running)
}

func TestModelCommandReadsNoLimitsBeforeUsageIsAsked(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	changed := subscribeTo[event.ModelChanged](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)
	receiveEvent(t, changed)
	assertModelChangeDone(t, h)

	h.c.limits.mu.Lock()
	defer h.c.limits.mu.Unlock()
	assert.True(t, h.c.limits.attempted.IsZero(), "no read was started")
	assert.False(t, h.c.limits.running)
}

func TestModelCommandReadsTheNewProvidersLimitsAfterUsageWasAsked(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	limits := subscribeTo[event.LimitsChanged](h.c)
	changed := subscribeTo[event.ModelChanged](h.c)
	h.c.Usage()
	receiveEvent(t, limits)

	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)
	receiveEvent(t, changed)

	receiveEvent(t, limits)
	assert.Equal(t, "kopi-other", h.c.Usage().Limits.Provider)
}

func TestModelCommandRefusesDuringNew(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	switched := subscribeTo[event.SessionChanged](h.c)

	// A switch holds the old session until it finishes.
	h.c.life.Lock()
	_, err := h.c.Submit(t.Context(), Main, "/new")
	require.NoError(t, err)
	_, err = h.c.Submit(t.Context(), Main, "/model "+otherRef)
	assert.ErrorIs(t, err, ErrBusy)
	h.c.life.Unlock()

	receiveEvent(t, switched)
	assertSwitchDone(t, h)
	assert.NotEqual(t, otherRef, h.c.Model())
}

func TestModelCommandFailures(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	before := h.c.Model()

	_, err := h.c.Submit(t.Context(), Main, "/model")
	assert.ErrorIs(t, err, ErrMissingArgument)

	_, err = h.c.Submit(t.Context(), Main, "/model sonnet")
	assert.ErrorIs(t, err, ErrUnknownArgument)
	assert.Equal(t, before, h.c.Model())

	errs := subscribeTo[event.Error](h.c)
	_, err = h.c.Submit(t.Context(), Main, "/model "+fauxProvider+"/missing")
	require.NoError(t, err)
	assert.ErrorIs(t, receiveEvent(t, errs).Err, pigruntime.ErrUnknownModel)
	assert.Equal(t, before, h.c.Model())
	assertModelChangeDone(t, h)

	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})
	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)
	_, err = h.c.Submit(t.Context(), Main, "/model "+otherRef)
	assert.ErrorIs(t, err, ErrWorkStillRunning)
	assert.Equal(t, before, h.c.Model())
	close(release)
	wait(t, w.Done())
}

func TestModelCommandHoldsTurnsAndSwitchesUntilTheChangeEnds(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{Wake: true})
	other, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	changed := subscribeTo[event.ModelChanged](h.c)
	ends := turnEnds(h.c)
	other.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("noted")})

	// The change's goroutine waits for life, as it would for the runtime.
	h.c.life.Lock()
	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)
	h.tasks.end(endedTask("t1"))
	for _, text := range []string{"/model " + otherRef, "/new", "/resume some-id", "/login " + fauxProvider, "/logout " + fauxProvider, "/effort high", "hello"} {
		_, err = h.c.Submit(t.Context(), Main, text)
		assert.ErrorIs(t, err, ErrBusy, text)
	}
	assert.Zero(t, other.CallCount()+h.faux.CallCount(), "the notice does not wake main during the change")
	h.c.life.Unlock()

	receiveEvent(t, changed)
	receiveEnd(t, ends)
	assert.Equal(t, 1, other.CallCount(), "the woken turn runs on the new model")
	assertSwitchDone(t, h)
}

func TestModelChangeThatAcquiresLifeAfterCloseChangesNothing(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	before := h.c.Model()

	// The change's goroutine waits for life. Close sets closed under mu before
	// it releases life, so the goroutine can only run after it; setting it here
	// fixes that order without relying on which waiter the mutex wakes first.
	h.c.life.Lock()
	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)
	h.c.mu.Lock()
	h.c.closed = true
	h.c.mu.Unlock()
	h.c.life.Unlock()

	// The change's goroutine ends with endModelChange, which takes mu.
	deadline := time.Now().Add(waitLimit)
	for !modelChangeEnded(h.c) {
		require.True(t, time.Now().Before(deadline), "the model change never ended")
		runtime.Gosched()
	}
	assert.Equal(t, before, h.c.Model())
}

// openCompactableHarness is a harness whose session holds enough for /compact
// to summarise.
func openCompactableHarness(t *testing.T, cfg Config) *harness {
	t.Helper()
	h, _ := openHarness(t, cfg)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Text("second")})
	h.turn(t, "old prompt")
	// More than PiG keeps verbatim, so the turn before it is summarised.
	h.turn(t, strings.Repeat("a", 100_000))
	return h
}

// heldSummary closes started when the summary is requested and answers once
// gate is closed.
func heldSummary(started chan<- struct{}, gate <-chan struct{}) ai.FauxResponseStep {
	return ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
		close(started)
		<-gate
		return ai.FauxAssistantMessage(ai.FauxContentString("the summary"), ai.FauxAssistantMessageOptions{}), nil
	})
}

func TestCompactCommandCompactsAnIdleSession(t *testing.T) {
	h := openCompactableHarness(t, Config{})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("the summary")})
	starts := subscribeTo[event.TurnStart](h.c)
	notices := subscribeTo[event.Notice](h.c)
	ends := turnEnds(h.c)

	w, err := h.c.Submit(t.Context(), Main, "/compact")
	require.NoError(t, err)
	assert.Nil(t, w)

	start := receiveEvent(t, starts)
	assert.Empty(t, start.Prompt)
	assert.Equal(t, event.Notice{Text: "Compacting context (manual)"}, receiveEvent(t, notices))
	assert.Equal(t, event.Notice{Text: "Compaction done"}, receiveEvent(t, notices))
	end := receiveEnd(t, ends)
	assert.Equal(t, start.WorkID, end.WorkID)
	assert.Equal(t, event.Outcome{Status: event.Completed}, end.Outcome)
	assert.Equal(t, 3, h.faux.CallCount(), "two replies and the summary")
}

func TestCompactCommandRefusedWhileATurnRuns(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h, _ := openHarness(t, Config{Tools: []tool.Tool{releaseTool(started, release)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "call-1")), pigruntimetest.Text("done")})
	w, err := h.c.Submit(t.Context(), Main, "hold")
	require.NoError(t, err)
	wait(t, started)

	_, err = h.c.Submit(t.Context(), Main, "/compact")

	assert.ErrorIs(t, err, ErrWorkStillRunning)
	close(release)
	wait(t, w.Done())
}

func TestCompactCommandRefusedWhileASilentRecordIsInFlight(t *testing.T) {
	h, _ := openHarness(t, Config{})
	works := h.c.FollowWork()
	defer works.Close()

	// Hold the state of a silent record that has not read its command yet.
	handed := &entry{cmd: &userCommand{text: "echo hi", state: event.CommandStopped}, handed: true}
	h.c.queue.Lock()
	h.c.main.recording = true
	h.c.main.queued = []*entry{handed}
	h.c.queue.Unlock()

	w, err := h.c.Submit(t.Context(), Main, "/compact")

	assert.ErrorIs(t, err, ErrBusy)
	assert.Nil(t, w)
	if registered, _, _ := works.Next(); registered != nil {
		t.Errorf("unexpected work registered: %s", registered.ID())
	}
	h.c.queue.Lock()
	defer h.c.queue.Unlock()
	require.Len(t, h.c.main.queued, 1)
	assert.Same(t, handed, h.c.main.queued[0])
	assert.True(t, handed.handed, "the silent record still owns the command")
}

func TestInterruptStopsACompaction(t *testing.T) {
	h := openCompactableHarness(t, Config{})
	started, gate := make(chan struct{}), make(chan struct{})
	h.faux.SetResponses([]ai.FauxResponseStep{heldSummary(started, gate)})
	notices := subscribeTo[event.Notice](h.c)
	ends := turnEnds(h.c)

	_, err := h.c.Submit(t.Context(), Main, "/compact")
	require.NoError(t, err)
	wait(t, started)
	assert.True(t, h.c.Interrupt(Main))
	close(gate)

	assert.Equal(t, event.Outcome{Status: event.Interrupted}, receiveEnd(t, ends).Outcome)
	assert.Equal(t, event.Notice{Text: "Compacting context (manual)"}, receiveEvent(t, notices))
	assert.Equal(t, event.Notice{Text: "Compaction aborted"}, receiveEvent(t, notices))
}

func TestPromptDuringACompactionIsSentAfterIt(t *testing.T) {
	h := openCompactableHarness(t, Config{})
	started, gate := make(chan struct{}), make(chan struct{})
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{heldSummary(started, gate), pigruntimetest.Capture(t, requests, "answer")})
	starts := subscribeTo[event.TurnStart](h.c)
	ends := turnEnds(h.c)

	_, err := h.c.Submit(t.Context(), Main, "/compact keep the file names")
	require.NoError(t, err)
	wait(t, started)
	w, err := h.c.Submit(t.Context(), Main, "next")
	require.NoError(t, err)
	assert.Nil(t, w)
	close(gate)

	texts := receive(t, requests).UserTexts
	assert.Contains(t, texts[0], "the summary")
	assert.Equal(t, "next", texts[len(texts)-1])
	first := receiveEnd(t, ends)
	assert.Equal(t, first.WorkID, receiveEnd(t, ends).WorkID)
	assert.Empty(t, receiveEvent(t, starts).Prompt)
	assert.Equal(t, event.TurnStart{WorkID: first.WorkID, Prompt: "next"}, receiveEvent(t, starts))
}

// assertModelChangeDone waits for the model change that emitted its events to release the controller.
func assertModelChangeDone(t *testing.T, h *harness) {
	t.Helper()
	h.c.life.Lock()
	defer h.c.life.Unlock()
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	assert.False(t, h.c.changingModel)
}

func modelChangeEnded(c *Controller) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.changingModel
}

func TestModelCommandLeavesRunningSubagentsAlone(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	def := agentDef("explorer")
	def.Model = ""
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, def)
	other, otherRef := pigruntimetest.RegisterFaux(t, a.c.rt, "kopi-other")
	gate := make(chan struct{})
	oldRequests := make(chan pigruntimetest.Request, 1)
	a.faux.SetResponses([]ai.FauxResponseStep{gated(gate, "first"), pigruntimetest.Capture(t, oldRequests, "second")})
	newRequests := make(chan pigruntimetest.Request, 1)
	rootRequests := make(chan pigruntimetest.Request, 1)
	other.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, rootRequests, "ack"), pigruntimetest.Capture(t, newRequests, "done")})
	changed := subscribeTo[event.ModelChanged](a.c)
	id := a.launch(t, "explorer", "find it", "go")

	_, err := a.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)
	receiveEvent(t, changed)
	_, err = a.c.message(t.Context(), id, "also check b")
	assert.NoError(t, err, "the change does not touch the subagent")
	close(gate)
	texts := receive(t, oldRequests).UserTexts
	assert.Equal(t, "also check b", texts[len(texts)-1], "the running subagent keeps the old model")
	assert.Contains(t, receive(t, rootRequests).UserTexts, fmt.Sprintf("Agent %s (explorer) completed: find it\nsecond", id))
	assert.Equal(t, 1, other.CallCount(), "only main's wake ran on the new model; the running subagent kept the old one")

	a.launch(t, "explorer", "find more", "again")
	assert.Equal(t, []string{"again"}, receive(t, newRequests).UserTexts, "a later subagent inherits the new model")
}

func TestModelCommandReportsAFailedSaveAfterSwitching(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, sb := openHarness(t, Config{})
	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("answer")})
	h.turn(t, "hello")
	readOnlySessionFile(t, sb)
	changed := subscribeTo[event.ModelChanged](h.c)
	errs := subscribeTo[event.Error](h.c)
	notices := subscribeTo[event.Notice](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/model "+otherRef)
	require.NoError(t, err)

	assert.Equal(t, event.ModelChanged{Model: otherRef}, receiveEvent(t, changed))
	assert.ErrorIs(t, receiveEvent(t, errs).Err, pigruntime.ErrModelNotSaved)
	assert.Empty(t, notices)
	assert.Equal(t, otherRef, h.c.Model())
}

func TestModelCommandWithoutCredentialPointsAtLogin(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	pigruntimetest.RegisterLoginProvider(t, h.c.rt, "kopi-login")
	before := h.c.Model()
	errs := subscribeTo[event.Error](h.c)

	_, err := h.c.Submit(t.Context(), Main, "/model kopi-login/login-1")
	require.NoError(t, err)

	got := receiveEvent(t, errs).Err
	assert.ErrorIs(t, got, pigruntime.ErrNoCredential)
	assert.EqualError(t, got, `failed to change model to "kopi-login/login-1": provider "kopi-login": no credential: run /login kopi-login`)
	assert.Equal(t, before, h.c.Model())
}

func TestArgumentsListsAvailableModelsForModel(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	h, _ := openHarness(t, Config{})
	_, otherRef := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-other")

	cs, err := h.c.Arguments("model", "")

	require.NoError(t, err)
	assert.Equal(t, []Candidate{
		{Value: fauxProvider + "/faux-1", Description: "Faux Model (current)"},
		{Value: otherRef, Description: "Faux Model"},
	}, cs)
}
