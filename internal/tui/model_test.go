package tui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/quota"
	"github.com/keyute/kopi/internal/skill"
	"github.com/keyute/kopi/internal/tool"
)

type fakeController struct {
	// calls logs Submit, SendNow and Interrupt in the order they were made.
	calls []string
	// sessions logs the session argument of every Submit, SendNow, TakeQueued
	// and Interrupt, in call order.
	sessions   []string
	agents     []app.AgentStatus
	status     app.Status
	running    bool
	interrupts int
	submitted  []string
	images     [][]string
	submitErr  error
	sentNow    []string
	nowImages  [][]string
	sendNowErr error
	// queued is what TakeQueued hands out once; takes counts the calls.
	queued     []event.Input
	takes      int
	toggles    int
	history    []string
	histories  int
	subscriber func(event.Event)
	answers    []answer
	// loginAnswers logs AnswerLogin.
	loginAnswers []loginAnswer
	// dirAnswers logs AnswerDir.
	dirAnswers []dirAnswer
	// questionAnswers logs AnswerQuestion.
	questionAnswers []questionAnswer
	// planAnswers logs AnswerPlan, refreshes RefreshPlan; planFile is PlanFile.
	planAnswers []planAnswer
	refreshes   []uint64
	planFile    string
	commands    []app.Command
	// skills is what Spans highlights as skill commands; nil means none.
	skills *skill.Set
	args   map[string][]app.Candidate
	// typedArgs is the candidates of a Typed command by the text typed; asks
	// logs every Arguments call as "<name> <typed>".
	typedArgs map[string]func(typed string) []app.Candidate
	asks      []string
	// typedErr is what a Typed command's Arguments fails with.
	typedErr error
	files    []app.Candidate
	filesErr error
	// foreground is what Background returns; backgrounds counts the calls.
	foreground  bool
	backgrounds int
	// commandOutput is what CommandOutput returns.
	commandOutput string
	// tasks is what Tasks returns; TaskOutput adds the output in outputs and logs
	// the id in taskReads.
	tasks     []tool.TaskInfo
	outputs   map[string]string
	taskReads []string
	// sideStops logs the ids StopSideQuestion was called with.
	sideStops []int
	// stops logs StopTask, which marks the task stopped.
	stops []string
	// stopErr is what StopTask returns.
	stopErr error
	// workflows is what Workflows returns; runs is what Workflow returns by id,
	// counted in workflowReads.
	workflows     []app.WorkflowStatus
	runs          map[string]fakeRun
	workflowReads int
	// agentStops logs StopWorkflowAgent as "<id>#<n>".
	agentStops []string
	// usage is what Usage returns, counted in usageReads.
	usage      app.Usage
	usageReads int
}

// fakeRun is a workflow run the fake knows: its status and agents, and each
// ended agent's saved events by number or the error reading them gives.
type fakeRun struct {
	status     app.WorkflowStatus
	agents     []app.WorkflowAgent
	history    map[int][]event.Event
	historyErr error
}

type answer struct {
	token uint64
	d     policy.Decision
}

type loginAnswer struct {
	token  uint64
	answer string
}

func (f *fakeController) Answer(token uint64, d policy.Decision) bool {
	f.answers = append(f.answers, answer{token, d})
	return true
}

func (f *fakeController) AnswerLogin(token uint64, answer string) bool {
	f.loginAnswers = append(f.loginAnswers, loginAnswer{token, answer})
	return true
}

type dirAnswer struct {
	token        uint64
	add, trusted bool
}

func (f *fakeController) AnswerDir(token uint64, add, trusted bool) bool {
	f.dirAnswers = append(f.dirAnswers, dirAnswer{token, add, trusted})
	return true
}

type questionAnswer struct {
	token   uint64
	answers []tool.Answer
}

func (f *fakeController) AnswerQuestion(token uint64, answers []tool.Answer) bool {
	f.questionAnswers = append(f.questionAnswers, questionAnswer{token, answers})
	return true
}

type planAnswer struct {
	token  uint64
	answer tool.PlanAnswer
}

func (f *fakeController) AnswerPlan(token uint64, a tool.PlanAnswer) bool {
	f.planAnswers = append(f.planAnswers, planAnswer{token, a})
	return true
}

func (f *fakeController) RefreshPlan(token uint64) bool {
	f.refreshes = append(f.refreshes, token)
	return true
}

func (f *fakeController) PlanFile() string { return f.planFile }

func (f *fakeController) Subscribe(fn func(event.Event)) func() {
	f.subscriber = fn
	return func() { f.subscriber = nil }
}

func (f *fakeController) Submit(_ context.Context, session, text string, images ...string) (*app.Work, error) {
	f.sessions = append(f.sessions, session)
	f.calls = append(f.calls, "submit "+text)
	f.submitted = append(f.submitted, text)
	f.images = append(f.images, images)
	return nil, f.submitErr
}

func (f *fakeController) SendNow(_ context.Context, session, text string, images ...string) error {
	f.sessions = append(f.sessions, session)
	f.calls = append(f.calls, "send-now "+text)
	f.sentNow = append(f.sentNow, text)
	f.nowImages = append(f.nowImages, images)
	return f.sendNowErr
}

func (f *fakeController) TakeQueued(session string) []event.Input {
	f.sessions = append(f.sessions, session)
	f.takes++
	q := f.queued
	f.queued = nil
	return q
}

func (f *fakeController) ToggleMode() { f.toggles++ }

func (f *fakeController) History() []string {
	f.histories++
	return f.history
}

func (f *fakeController) Interrupt(session string) bool {
	f.sessions = append(f.sessions, session)
	f.calls = append(f.calls, "interrupt")
	f.interrupts++
	return f.running
}

func (f *fakeController) Status() app.Status { return f.status }

func (f *fakeController) Agents() []app.AgentStatus { return f.agents }

func (f *fakeController) Commands() []app.Command { return f.commands }

func (f *fakeController) PromptSpans(session, text string) []app.Span {
	return app.Spans(text, f.skills, session == app.Main, false)
}

func (f *fakeController) Spans(session, text string) []app.Span {
	return app.Spans(text, f.skills, session == app.Main, false)
}

func (f *fakeController) Arguments(name, typed string) ([]app.Candidate, error) {
	f.asks = append(f.asks, name+" "+typed)
	if g := f.typedArgs[name]; g != nil {
		return g(typed), f.typedErr
	}
	return f.args[name], nil
}

func (f *fakeController) Files() ([]app.Candidate, error) { return f.files, f.filesErr }

func (f *fakeController) Background() bool {
	f.backgrounds++
	return f.foreground
}

func (f *fakeController) CommandOutput() string { return f.commandOutput }

func (f *fakeController) Usage() app.Usage {
	f.usageReads++
	return f.usage
}

func (f *fakeController) Tasks() []tool.TaskInfo { return slices.Clone(f.tasks) }

func (f *fakeController) TaskOutput(id string) (tool.TaskInfo, error) {
	f.taskReads = append(f.taskReads, id)
	for _, info := range f.tasks {
		if info.ID == id {
			info.Output = f.outputs[id]
			return info, nil
		}
	}
	return tool.TaskInfo{}, tool.ErrUnknownTask
}

func (f *fakeController) StopSideQuestion(id int) { f.sideStops = append(f.sideStops, id) }

func (f *fakeController) StopTask(id string) error {
	f.stops = append(f.stops, id)
	for i := range f.tasks {
		if f.tasks[i].ID == id && f.tasks[i].Status == tool.TaskRunning {
			f.tasks[i].Status, f.tasks[i].Ended = tool.TaskStopped, time.Now()
		}
	}
	return f.stopErr
}

func (f *fakeController) Workflows() []app.WorkflowStatus { return slices.Clone(f.workflows) }

func (f *fakeController) Workflow(id string) (app.WorkflowStatus, []app.WorkflowAgent, bool) {
	f.workflowReads++
	run, ok := f.runs[id]
	return run.status, slices.Clone(run.agents), ok
}

func (f *fakeController) StopWorkflowAgent(id string, n int) {
	f.agentStops = append(f.agentStops, fmt.Sprintf("%s#%d", id, n))
}

func (f *fakeController) WorkflowHistory(id string, n int) ([]event.Event, error) {
	run := f.runs[id]
	return run.history[n], run.historyErr
}

// testOptions are the options config's defaults resolve to.
func testOptions() Options {
	return Options{Version: "v1.2.3", Keys: config.DefaultKeys(), StatusLine: config.DefaultStatusLine(), Rows: config.DefaultRows(), Themes: testThemes, Terminal: config.DefaultTerminal()}
}

var testThemes = Themes{dark: mocha(), light: latte()}

func newTestModel(t *testing.T, width, height int) (*model, *fakeController) {
	t.Helper()
	return newTestModelWith(t, width, height, testOptions())
}

func newTestModelWith(t *testing.T, width, height int, opts Options) (*model, *fakeController) {
	t.Helper()
	c := &fakeController{status: app.Status{Model: "mock/model-1", Mode: policy.Plan}}
	m := newModel(t.Context(), c, newBridge(), opts)
	m.clip = &fakeClipboard{}
	m.pickVerb = func() verb { return fallbackVerb }
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return m, c
}

func send(m *model, evs ...event.Event) {
	m.Update(eventsMsg(evs))
}

func press(m *model, k tea.KeyPressMsg) tea.Cmd {
	_, cmd := m.Update(k)
	return cmd
}

// typeText enters s as typing would, so it never collapses into a block.
func typeText(m *model, s string) {
	m.composer.update(tea.PasteMsg{Content: s})
	m.arrange()
}

// pasteText delivers s as a terminal paste.
func pasteText(m *model, s string) {
	m.Update(tea.PasteMsg{Content: s})
}

var (
	enter  = tea.KeyPressMsg{Code: tea.KeyEnter}
	ctrlC  = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	ctrlD  = tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}
	ctrlB  = tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl}
	escape = tea.KeyPressMsg{Code: tea.KeyEscape}
	left   = tea.KeyPressMsg{Code: tea.KeyLeft}
)

// screen is the view's text, one string per row, with trailing blanks trimmed.
func screen(m *model) []string {
	rows := strings.Split(ansi.Strip(m.View().Content), "\n")
	for i, r := range rows {
		rows[i] = strings.TrimRight(r, " ")
	}
	return rows
}

// body is the transcript's text below the header.
func body(m *model) []string {
	var out []string
	for _, l := range m.view().lines[len(header(m.version, m.width, m.th)):] {
		out = append(out, strings.TrimRight(ansi.Strip(l.text), " "))
	}
	return out
}

var readAction = tool.Action{Verb: tool.Verb{Base: "Read", Past: "Read"}, One: "file", Many: "files"}

func start(id string) event.ToolStart {
	return event.ToolStart{CallID: id, Name: "Read", Title: id + ".go", Action: readAction}
}

func ok(id, summary string) event.ToolEnd {
	return okOut(id, summary, "")
}

func okOut(id, summary, output string) event.ToolEnd {
	return event.ToolEnd{CallID: id, Name: "Read", Summary: summary, Output: output, Body: output}
}

func TestPromptTurnRendersUserBoxThenLiveThenSealedGroup(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)

	send(m, event.TurnStart{Prompt: "read them"}, start("a"), ok("a", "3 lines"), start("b"), ok("b", "4 lines"))
	assert.Equal(t, []string{
		"", "", "❯ read them", "",
		"", "• Read 2 files", "  ↳ a.go · 3 lines", "  ↳ b.go · 4 lines",
	}, body(m))

	send(m, event.TextDelta{Text: "Done."})
	assert.Equal(t, []string{
		"", "", "❯ read them", "",
		"", "▸ Read 2 files",
		"", "Done.",
	}, body(m))
}

func TestRowStates(t *testing.T) {
	for _, tc := range []struct {
		name string
		evs  []event.Event
		want []string
	}{
		{"running", []event.Event{start("a")}, []string{"", "• a.go"}},
		{"ok", []event.Event{start("a"), ok("a", "3 lines")}, []string{"", "• a.go", "  ↳ 3 lines"}},
		{
			"failed",
			[]event.Event{start("a"), event.ToolEnd{CallID: "a", IsError: true, Summary: "failed", Output: "boom\nbang\n", Body: "boom\nbang\n"}},
			[]string{"", "• a.go", "  ↳ failed"},
		},
		{
			"unfinished",
			[]event.Event{start("a"), event.TurnEnd{Outcome: event.Outcome{Status: event.Interrupted}}},
			[]string{"", "• a.go", "  ↳ interrupted", "", "κ Interrupted"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newTestModel(t, 40, 30)
			send(m, tc.evs...)
			assert.Equal(t, tc.want, body(m))
		})
	}
}

func TestTurnLine(t *testing.T) {
	local := time.Date(2026, 11, 23, 14, 32, 59, 0, time.Local)
	_, offset := local.Zone()
	ended := local.In(time.FixedZone("other", offset+3600))
	for _, tc := range []struct {
		status  event.Status
		elapsed time.Duration
		ended   time.Time
		want    []string
	}{
		{event.Completed, 41 * time.Second, ended, []string{"", "κ Worked for 41s · 14:32"}},
		{event.Completed, 0, time.Time{}, nil},
		{event.Completed, 999 * time.Millisecond, ended, nil},
		{event.Interrupted, 12 * time.Second, ended, []string{"", "κ Interrupted after 12s · 14:32"}},
		{event.Interrupted, 0, time.Time{}, []string{"", "κ Interrupted"}},
		{event.Interrupted, 999 * time.Millisecond, ended, []string{"", "κ Interrupted"}},
		{event.Failed, time.Second, ended, []string{"", "κ Failed after 1s · 14:32"}},
		{event.Failed, 0, time.Time{}, []string{"", "κ Failed"}},
		{event.Failed, 999 * time.Millisecond, ended, []string{"", "κ Failed"}},
	} {
		t.Run(fmt.Sprintf("%s %s", tc.status, tc.elapsed), func(t *testing.T) {
			m, _ := newTestModel(t, 40, 30)
			send(m, event.TurnStart{}, event.TurnEnd{Outcome: event.Outcome{Status: tc.status}, Elapsed: tc.elapsed, Ended: tc.ended})
			assert.Equal(t, tc.want, body(m))
		})
	}
}

func TestFailedTurnShowsItsReason(t *testing.T) {
	failed := func(msg string) event.Outcome { return event.Outcome{Status: event.Failed, Message: msg} }
	for _, tc := range []struct {
		name string
		ev   event.TurnEnd
		want []string
	}{
		{"live", event.TurnEnd{Outcome: failed("401: token expired\nlog in again"), Elapsed: 2 * time.Second}, []string{"", "κ Failed after 2s", "    401: token expired", "    log in again"}},
		{"restored", event.TurnEnd{Outcome: failed("rate limited")}, []string{"", "κ Failed", "    rate limited"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newTestModel(t, 40, 30)
			send(m, tc.ev)
			assert.Equal(t, tc.want, body(m))
		})
	}
}

func TestFailedTurnWrapsItsReasonFourIn(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.TurnEnd{Outcome: event.Outcome{Status: event.Failed, Message: strings.Repeat("rate limited ", 6)}})
	rows := body(m)
	require.Greater(t, len(rows), 3)
	for _, l := range rows[2:] {
		assert.True(t, strings.HasPrefix(l, "    ") && !strings.HasPrefix(l, "     "), "%q is four in", l)
		assert.LessOrEqual(t, ansi.StringWidth(l), 40, "%q fits the width", l)
	}
}

func TestNoticeAndErrorContinueTwoIn(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)

	send(m, event.Notice{Text: "first\nsecond"}, event.Error{Err: errors.New("bad\nworse")})

	assert.Equal(t, []string{"", "κ first", "  second", "", "κ bad", "  worse"}, body(m))
}

func TestWrapsToWidthAndReflowsOnResize(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m,
		event.TextDelta{Text: "alpha beta gamma delta"},
		event.Notice{Text: "one two three four five"},
		start("a-very-long-name-here"),
	)
	assert.Equal(t, []string{"", "alpha beta gamma delta", "", "κ one two three four five", "", "• a-very-long-name-here.go"}, body(m))

	m.Update(tea.WindowSizeMsg{Width: 20, Height: 30})

	assert.Equal(t, []string{
		"", "alpha beta gamma", "delta",
		"", "κ one two three four", "  five",
		"", "• a-very-long-name-", "  here.go",
	}, body(m))
	for _, l := range m.view().lines[len(header(m.version, m.width, m.th)):] {
		assert.LessOrEqual(t, lipgloss.Width(l.text), 20, ansi.Strip(l.text))
	}
}

func TestComposerIsShadedFullWidthWithPromptAtEdge(t *testing.T) {
	m, _ := newTestModel(t, 30, 30)
	typeText(m, "hello")

	rows := strings.Split(m.View().Content, "\n")
	composer := rows[len(rows)-4 : len(rows)-1]
	for _, r := range composer {
		assert.Equal(t, 30, lipgloss.Width(r))
	}
	assert.Equal(t, []string{"", "❯ hello", ""}, screen(m)[len(rows)-4:len(rows)-1])
}

func TestComposerGrowsToAThirdOfTheHeight(t *testing.T) {
	m, _ := newTestModel(t, 30, 30)

	typeText(m, "a\nb")
	assert.Equal(t, 2, m.composer.height())
	assert.Equal(t, "  b", screen(m)[len(screen(m))-3])

	typeText(m, strings.Repeat("\nline", 20))
	assert.Equal(t, 10, m.composer.height())
	assert.Len(t, screen(m), 30)
}

func TestStatusRefreshesOnEventsThatChangeIt(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	last := func() string { return screen(m)[len(screen(m))-1] }
	assert.Equal(t, "  model-1"+strings.Repeat(" ", 25)+"plan", last())

	c.status.Branch = "main"
	send(m, event.Notice{Text: "no refresh"})
	assert.Equal(t, "  model-1"+strings.Repeat(" ", 25)+"plan", last())

	send(m, event.TurnEnd{})
	assert.Equal(t, "  model-1 · main"+strings.Repeat(" ", 18)+"plan", last())

	c.status.Mode = policy.Execute
	send(m, event.ModeChanged{Mode: policy.Execute})
	assert.Equal(t, "  model-1 · main"+strings.Repeat(" ", 15)+"execute", last())

	c.status.Shells = 2
	send(m, event.TasksChanged{})
	assert.Equal(t, "  model-1 · main"+strings.Repeat(" ", 4)+"2 shells · execute", last())
}

func TestStatusRefreshesOnALimitsReading(t *testing.T) {
	opts := testOptions()
	opts.StatusLine = config.StatusLine{Left: []string{"(wk $limit_wk)"}, Right: []string{"$mode"}, Separator: " "}
	m, c := newTestModelWith(t, 40, 20, opts)
	last := func() string { return screen(m)[len(screen(m))-1] }
	assert.Equal(t, strings.Repeat(" ", 34)+"plan", last())

	c.status.Limits = quota.Limits{Provider: "mock", Windows: []quota.Window{{Label: "wk", UsedPercent: 40}}}
	send(m, event.LimitsChanged{})

	assert.Equal(t, "  wk 40%"+strings.Repeat(" ", 26)+"plan", last())
}

func TestStatusRefreshesOnToolsChanged(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	last := func() string { return screen(m)[len(screen(m))-1] }
	assert.NotContains(t, last(), "ultracode")

	c.status.Ultracode = true
	send(m, event.ToolsChanged{})

	assert.Equal(t, "  model-1             ultracode · plan", last())
}

func TestStatusRefreshesOnEffortChanged(t *testing.T) {
	opts := testOptions()
	opts.StatusLine = config.StatusLine{Left: []string{"$effort"}, Right: []string{"$mode"}, Separator: " "}
	m, c := newTestModelWith(t, 40, 20, opts)
	last := func() string { return screen(m)[len(screen(m))-1] }
	assert.Equal(t, strings.Repeat(" ", 34)+"plan", last())

	c.agents = []app.AgentStatus{{ID: app.Main, Effort: "high"}}
	send(m, event.EffortChanged{})

	assert.Equal(t, "  high"+strings.Repeat(" ", 28)+"plan", last())
}

func TestStatusRefreshesOnATitleRequest(t *testing.T) {
	m, c := newTestModel(t, 40, 20)

	c.status.TotalCost = 1.5
	send(m, event.SessionNamed{Name: "usage"})

	assert.InDelta(t, 1.5, m.status.TotalCost, 0)
}

func TestStatusRefreshesOnModelChanged(t *testing.T) {
	opts := testOptions()
	opts.StatusLine = config.StatusLine{Left: []string{"$model"}, Right: []string{"$mode"}, Separator: " "}
	m, c := newTestModelWith(t, 40, 20, opts)
	last := func() string { return screen(m)[len(screen(m))-1] }
	assert.Equal(t, "  model-1"+strings.Repeat(" ", 25)+"plan", last())

	c.agents = []app.AgentStatus{{ID: app.Main, Model: "kopi-other/faux-1"}}
	send(m, event.ModelChanged{Model: "kopi-other/faux-1"})

	assert.Equal(t, "  faux-1"+strings.Repeat(" ", 26)+"plan", last())
}

func TestStatusLimitsFollowTheShownAgentsProvider(t *testing.T) {
	opts := testOptions()
	opts.StatusLine = config.StatusLine{Left: []string{"(wk $limit_wk)"}, Separator: " "}
	opts.Rows = config.DefaultRows()
	m, c := newTestModelWith(t, 40, 20, opts)
	main := app.AgentStatus{ID: app.Main, Model: "openai-codex/gpt-5.2-codex"}
	child := app.AgentStatus{ID: "t1", Agent: "explorer", Model: "xai/grok-4", State: "running"}
	c.agents = []app.AgentStatus{main, child}
	c.status.Limits = quota.Limits{Provider: "openai-codex", Windows: []quota.Window{{Label: "wk", UsedPercent: 40}}}
	m.viewOf("t1").busy = true
	send(m, event.TasksChanged{})
	assert.Contains(t, statusText(m), "wk 40%")

	m.show("t1")
	send(m, event.TasksChanged{})
	assert.NotContains(t, statusText(m), "wk")

	m.show(app.Main)
	send(m, event.TasksChanged{})
	assert.Contains(t, statusText(m), "wk 40%")
}

func TestBackgroundKeyIsConsumedOnlyWhenACommandMoves(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	typeText(m, "ab")

	c.foreground = true
	assert.Nil(t, press(m, ctrlB))
	assert.Equal(t, 1, c.backgrounds)
	assert.Equal(t, 2, m.composer.ta.Column(), "a moved command takes the key")

	c.foreground = false
	press(m, ctrlB)
	assert.Equal(t, 2, c.backgrounds)
	assert.Equal(t, 1, m.composer.ta.Column(), "otherwise the composer moves the cursor left")
	assert.Equal(t, "ab", m.composer.value())
}

func TestBackgroundKeyWaitsForAnApproval(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	c.foreground = true
	send(m, editApproval())

	press(m, ctrlB)

	assert.Zero(t, c.backgrounds)
	assert.Empty(t, c.answers)
}

func TestRunningCallNamesTheConfiguredBackgroundKeyUnlessAPromptIsInFront(t *testing.T) {
	call := goTest("a")
	call.Backgroundable = true
	running := func(m *model) {
		send(m, event.TurnStart{Prompt: "go"}, call, event.ToolBegan{CallID: "a", At: time.Now().Add(-time.Minute)})
	}
	hinted := func(m *model) bool { return strings.Contains(strings.Join(screen(m), "\n"), "to background") }

	m, _ := newTestModel(t, 60, 30)
	running(m)
	assert.Contains(t, strings.Join(screen(m), "\n"), "ctrl+b to background")
	ask := editApproval()
	send(m, ask)
	assert.False(t, hinted(m), "not while a prompt is in front")
	send(m, event.ApprovalEnded{Token: ask.Token})
	assert.True(t, hinted(m), "the key works again once it is gone")

	for keys, want := range map[string]string{"ctrl+g": "ctrl+g to background", "": ""} {
		opts := testOptions()
		opts.Keys["background"] = nil
		if keys != "" {
			opts.Keys["background"] = []string{keys}
		}
		m, _ := newTestModelWith(t, 60, 30, opts)
		running(m)
		assert.Equal(t, want != "", hinted(m), keys)
		if want != "" {
			assert.Contains(t, strings.Join(screen(m), "\n"), want)
		}
	}
}

func TestBackgroundSwitchesTheme(t *testing.T) {
	m, _ := newTestModel(t, 30, 20)

	m.Update(tea.BackgroundColorMsg{Color: color.Black})
	assert.Equal(t, mocha(), m.th)

	m.Update(tea.BackgroundColorMsg{Color: color.White})
	assert.Equal(t, latte(), m.th)
	assert.Equal(t, latte().userMessageBg, m.composer.ta.Styles().Focused.Text.GetBackground())

	m.Update(tea.BackgroundColorMsg{})
	assert.Equal(t, latte(), m.th, "a reply with no colour changes nothing")

	m.Update(tea.BackgroundColorMsg{Color: color.Black})
	assert.Equal(t, mocha(), m.th)
	assert.Equal(t, mocha().userMessageBg, m.composer.ta.Styles().Focused.Text.GetBackground())
}

func TestThemeSwitchRedrawsTheTranscript(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	send(m, event.Notice{Text: "hello"})
	before := m.view().lines[len(m.view().lines)-1].text

	m.Update(tea.BackgroundColorMsg{Color: color.White})

	after := m.view().lines[len(m.view().lines)-1].text
	assert.NotEqual(t, before, after)
	assert.Equal(t, ansi.Strip(before), ansi.Strip(after))

	m.Update(tea.BackgroundColorMsg{Color: color.Black})

	last := m.view().lines[len(m.view().lines)-1].text
	assert.NotEqual(t, after, last)
	assert.Equal(t, ansi.Strip(after), ansi.Strip(last))
}

func TestColorSchemeReportsAskForTheBackground(t *testing.T) {
	for _, msg := range []tea.Msg{uv.DarkColorSchemeEvent{}, uv.LightColorSchemeEvent{}} {
		m, _ := newTestModel(t, 30, 20)
		_, cmd := m.Update(msg)
		msgs := messagesOf(cmd)
		assert.Contains(t, msgs, tea.RequestBackgroundColor(), "%T", msg)
		assert.Equal(t, mocha(), m.th, "the report itself changes nothing")
	}
}

func TestInitSetsTheColorSchemeMode(t *testing.T) {
	m, _ := newTestModel(t, 30, 20)
	raw := recordRaw(m)

	m.Init()

	assert.Equal(t, []any{ansi.SetModeLightDark}, *raw)
}

func TestSessionChangedRestoresHistory(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.Notice{Text: "old"})

	send(m, event.SessionChanged{SessionID: "s2", Resumed: true, History: []event.Event{
		event.TurnStart{Prompt: "earlier"},
		start("a"), okOut("a", "3 lines", "a1"), start("b"), ok("b", "1 line"),
		event.TextDelta{Text: "reply"},
		start("c"),
		event.ToolEnd{CallID: "c", IsError: true, Summary: "failed", Body: "nope"},
		event.TurnEnd{Elapsed: 5 * time.Second},
	}})
	send(m, start("d"), ok("d", "2 lines"), start("e"), ok("e", "4 lines"))

	assert.Equal(t, []string{
		"", "", "❯ earlier", "",
		"", "▸ Read 2 files",
		"", "reply",
		"", "• c.go", "  ↳ failed",
		"", "κ Worked for 5s",
		"", "• Read 2 files", "  ↳ d.go · 2 lines", "  ↳ e.go · 4 lines",
	}, body(m))
	assert.Equal(t, "        ▗▛▜▖", screen(m)[0], "the header stays first")
}

func TestSessionChangedClearsTranscript(t *testing.T) {
	m, _ := newTestModel(t, 30, 20)
	send(m, event.Notice{Text: "old"})

	send(m, event.SessionChanged{SessionID: "s2"})

	assert.Empty(t, body(m))
}

func TestFollowsTailUntilScrolledUp(t *testing.T) {
	m, _ := newTestModel(t, 30, 20)
	for i := range 20 {
		send(m, event.Notice{Text: fmt.Sprintf("n%d", i)})
	}
	assert.Contains(t, screen(m), "κ n19")

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	assert.NotContains(t, screen(m), "κ n19")
	top := screen(m)[0]

	send(m, event.Notice{Text: "n20"})
	assert.Equal(t, top, screen(m)[0], "scrolled up stays put")
	assert.NotContains(t, screen(m), "κ n20")

	press(m, tea.KeyPressMsg{Code: tea.KeyPgDown})
	send(m, event.Notice{Text: "n21"})
	assert.Contains(t, screen(m), "κ n21", "back at the bottom follows again")

	press(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	assert.NotContains(t, screen(m), "κ n21")
	for range 5 {
		m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	}
	assert.Contains(t, screen(m), "κ n21")
}

func TestHeaderShowsVersion(t *testing.T) {
	m, _ := newTestModel(t, 30, 30)
	assert.Contains(t, screen(m), "  kopi v1.2.3")
	assert.Equal(t, "        ▗▛▜▖", screen(m)[0])
}

// submitText types text and presses Enter, returning the key's command.
func submitText(m *model, text string) tea.Cmd {
	typeText(m, text)
	return press(m, enter)
}

func TestEnterSubmitsInlineAndClearsOnlyOnAcceptance(t *testing.T) {
	m, c := newTestModel(t, 30, 20)

	assert.Nil(t, submitText(m, "hello"))
	assert.Equal(t, []string{"hello"}, c.submitted)
	assert.Empty(t, m.composer.value())

	c.submitErr = errors.New("boom")
	submitText(m, "again")
	assert.Equal(t, []string{"hello", "again"}, c.submitted)
	assert.Equal(t, "again", m.composer.value())
}

func TestSubmitSendsExpandedTextAndImages(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	img := writeImage(t, t.TempDir(), "a.png")
	n := imageCount.Load() + 1
	typeText(m, "look ")
	pasteText(m, img)
	pasteText(m, linesOf(11))

	assert.Nil(t, press(m, enter))

	assert.Equal(t, []string{fmt.Sprintf("look [image #%d]", n) + linesOf(11)}, c.submitted)
	assert.Equal(t, [][]string{{img}}, c.images)
	assert.Empty(t, m.composer.value())
	assert.Empty(t, m.composer.blocks)
}

func TestSubmitSendsADraftOpeningWithBangAsACommand(t *testing.T) {
	long := "!" + linesOf(11)
	for name, tc := range map[string]struct {
		paste bool
		text  string
		want  string
		shell bool
		// box is what the textarea holds of a command.
		box string
	}{
		"typed command":   {text: "!ls", want: "!ls", shell: true, box: "ls"},
		"short paste":     {paste: true, text: "!ls", want: "!ls", shell: true, box: "ls"},
		"spaced paste":    {paste: true, text: "! ls", want: "!ls", shell: true, box: "ls"},
		"collapsed paste": {paste: true, text: long, want: long, shell: true, box: "[paste #1 +11 lines]"},
		"plain prompt":    {text: "hello", want: "hello"},
	} {
		t.Run(name, func(t *testing.T) {
			m, c := newTestModel(t, 40, 20)
			if tc.paste {
				pasteText(m, tc.text)
			} else {
				typeText(m, tc.text)
				m.syncInput(false)
			}
			require.Equal(t, tc.shell, m.composer.bang)
			if tc.shell {
				assert.Equal(t, tc.box, m.composer.ta.Value())
			}

			press(m, enter)

			assert.Equal(t, []string{tc.want}, c.submitted)
		})
	}
}

func TestSendNowSendsACollapsedBangPasteAsACommand(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	pasteText(m, "!"+linesOf(11))
	require.True(t, m.composer.bang)
	assert.True(t, strings.HasPrefix(m.composer.ta.Value(), "[paste"))

	press(m, ctrlEnter)

	assert.Equal(t, []string{"!" + linesOf(11)}, c.sentNow)
}

func TestBlankEnterDoesNothing(t *testing.T) {
	m, _ := newTestModel(t, 30, 20)
	typeText(m, "  ")

	assert.Nil(t, press(m, enter))
	assert.Equal(t, "  ", m.composer.value())
}

func TestNewlineKeysInsertNewline(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{
		{Code: tea.KeyEnter, Mod: tea.ModAlt},
		{Code: tea.KeyEnter, Mod: tea.ModShift},
		{Code: 'j', Mod: tea.ModCtrl},
	} {
		t.Run(k.String(), func(t *testing.T) {
			m, c := newTestModel(t, 30, 20)
			typeText(m, "a")
			assert.Nil(t, press(m, k))
			typeText(m, "b")
			assert.Equal(t, "a\nb", m.composer.value())
			assert.Empty(t, c.submitted)
		})
	}
}

func TestEnterWhileBusyQueuesAndClears(t *testing.T) {
	m, c := newTestModel(t, 60, 20)
	send(m, event.TurnStart{Prompt: "first"})

	submitText(m, "more")

	assert.Equal(t, []string{"more"}, c.submitted)
	assert.Empty(t, m.composer.value())
	s := screen(m)
	assert.Equal(t, "Working… 0s", afterFrame(s[len(s)-6]), "no hint on the working row")
}

func TestWorkingRowOnShortScreen(t *testing.T) {
	for _, height := range []int{4, 5} {
		t.Run(fmt.Sprint(height), func(t *testing.T) {
			m, _ := newTestModel(t, 40, height)
			send(m, event.TurnStart{Prompt: "go"})
			typeText(m, "draft")

			rows := strings.Split(m.View().Content, "\n")
			require.Len(t, rows, height)
			for _, row := range rows {
				assert.LessOrEqual(t, ansi.StringWidth(row), 40)
			}
			assert.Equal(t, m.composer.view(40, m.th), rows[height-4:height-1])
			assert.Equal(t, statusLine(m.statusInput(), m.layout, 40, m.th), rows[height-1])
			assert.Contains(t, ansi.Strip(rows[height-3]), "❯ draft")
			if height == 4 {
				assert.Equal(t, -1, m.geo.working)
			} else {
				assert.Equal(t, 0, m.geo.working)
				assert.Contains(t, ansi.Strip(rows[0]), "Working…")
			}
		})
	}
}

func TestBusyRefusalKeepsDraftAndFlashes(t *testing.T) {
	m, c := newTestModel(t, 60, 20)
	c.submitErr = app.ErrBusy

	cmd := submitText(m, "more")

	assert.NotNil(t, cmd, "the flash expires")
	assert.Equal(t, "more", m.composer.value())
	assert.Contains(t, statusText(m), "busy switching the session or model")
	assert.Empty(t, body(m))
}

func TestBadImageRefusalKeepsDraft(t *testing.T) {
	m, c := newTestModel(t, 60, 20)
	c.submitErr = fmt.Errorf("%w: content is text/plain", app.ErrBadImage)

	submitText(m, "look")

	assert.Equal(t, "look", m.composer.value())
	assert.Equal(t, []string{"", "κ not a supported image: content is text/plain"}, body(m))
}

func TestCommandDuringTurnIsSubmitted(t *testing.T) {
	m, c := newTestModel(t, 30, 20)
	send(m, event.TurnStart{Prompt: "first"})

	submitText(m, "/status")

	assert.Equal(t, []string{"/status"}, c.submitted)
}

func TestSubmitErrors(t *testing.T) {
	m, c := newTestModel(t, 60, 20)
	c.submitErr = fmt.Errorf("%w: /nope", app.ErrUnknownCommand)

	assert.Nil(t, submitText(m, "/nope"))
	assert.Equal(t, "/nope", m.composer.value(), "the draft is kept so a typo can be fixed")
	assert.Equal(t, []string{"", "κ unknown command: /nope"}, body(m))

	m.composer.reset()
	c.submitErr = app.ErrQuit
	cmd := submitText(m, "/quit")
	require.NotNil(t, cmd)
	assert.Equal(t, tea.QuitMsg{}, cmd())
}

func TestSubmittedErrorsShowInTheViewOnScreen(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{enter, ctrlEnter} {
		for _, shown := range []string{app.Main, "child"} {
			for _, text := range []string{"/plan invalid", "/unknown", "prompt", "/skill:review details", "//plan invalid"} {
				t.Run(key.String()+"/"+shown+"/"+text, func(t *testing.T) {
					m, c := newTestModel(t, 60, 20)
					m.agents = []app.AgentStatus{{ID: "child"}}
					m.show(shown)
					require.Equal(t, shown, m.shown)
					c.submitErr, c.sendNowErr = errors.New("refused"), errors.New("refused")
					c.history = []string{"earlier", text}
					typeText(m, text)

					press(m, key)

					assert.Equal(t, shown, m.shown)
					assert.Equal(t, text, m.composer.value())
					assert.Equal(t, 2, c.histories, "refusal refreshes history")
					assert.Equal(t, []string{shown}, c.sessions, "dispatch still targets the selected session")
					if key == enter {
						assert.Equal(t, []string{text}, c.submitted)
					} else {
						assert.Equal(t, []string{text}, c.sentNow)
					}
					assert.Len(t, m.view().tr.Blocks(), 1)
					other := app.Main
					if shown == app.Main {
						other = "child"
					}
					assert.Empty(t, m.viewOf(other).tr.Blocks())
					assert.Equal(t, []string{"", "κ refused"}, body(m))
				})
			}
		}
	}
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// statusText is the status line's text.
func statusText(m *model) string {
	s := screen(m)
	return s[len(s)-1-m.geo.agents]
}

func TestCancelInterruptsThenClearsThenTakesTwoToQuit(t *testing.T) {
	for _, msg := range []tea.Msg{ctrlC, interruptMsg{}} {
		t.Run(fmt.Sprintf("%T", msg), func(t *testing.T) {
			// isQuit runs the flash's tea.Tick; the bubble's fake clock fires it at once.
			synctest.Test(t, func(t *testing.T) {
				cancel := func(m *model) tea.Cmd { _, cmd := m.Update(msg); return cmd }
				m, c := newTestModel(t, 40, 20)
				typeText(m, "draft")

				c.running = true
				assert.Nil(t, cancel(m))
				assert.Equal(t, 1, c.interrupts)
				assert.Equal(t, "draft", m.composer.value(), "interrupting keeps the draft")

				c.running = false
				assert.Nil(t, cancel(m))
				assert.Empty(t, m.composer.value(), "at idle the draft is cleared")

				cmd := cancel(m)
				assert.False(t, isQuit(cmd))
				assert.True(t, strings.HasSuffix(statusText(m), "ctrl+c again to exit · plan"), statusText(m))
				assert.True(t, isQuit(cancel(m)))

				m.Update(flashMsg{m.flashSeq})
				assert.False(t, strings.Contains(statusText(m), "again to exit"), "the hint expires")
				assert.False(t, isQuit(cancel(m)), "the next press arms again")
				assert.Contains(t, statusText(m), "ctrl+c again to exit")

				press(m, left)
				assert.NotContains(t, statusText(m), "again to exit", "another key disarms")
				assert.False(t, isQuit(cancel(m)))
			})
		})
	}
}

func TestStaleFlashMsgKeepsNewerFlash(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	m.flash("first")
	stale := m.flashSeq
	m.flash("second")

	m.Update(flashMsg{stale})

	assert.Contains(t, statusText(m), "second")
}

func TestCtrlDQuitsOnlyWhenEmpty(t *testing.T) {
	m, _ := newTestModel(t, 30, 20)
	typeText(m, "ab")
	press(m, tea.KeyPressMsg{Code: tea.KeyHome})

	assert.False(t, isQuit(press(m, ctrlD)))
	assert.Equal(t, "b", m.composer.value(), "with text it deletes forward")

	m.composer.reset()
	assert.True(t, isQuit(press(m, ctrlD)))
}

func TestEscInterruptsAndNeverQuits(t *testing.T) {
	m, c := newTestModel(t, 30, 20)
	c.running = true
	assert.Nil(t, press(m, escape))

	c.running = false
	typeText(m, "draft")
	assert.Nil(t, press(m, escape))
	assert.Equal(t, 2, c.interrupts)
	assert.Equal(t, "draft", m.composer.value(), "esc at idle keeps the draft")
}

func TestReboundKeys(t *testing.T) {
	opts := testOptions()
	opts.Keys = map[string][]string{"submit": {"ctrl+s"}}
	m, c := newTestModelWith(t, 30, 20, opts)
	typeText(m, "hi")

	press(m, enter)
	assert.Empty(t, c.submitted, "enter no longer submits")
	press(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	assert.Equal(t, []string{"hi"}, c.submitted)

	assert.False(t, isQuit(press(m, ctrlC)), "cancel is unbound")
	assert.False(t, isQuit(press(m, ctrlC)))
	assert.Zero(t, c.interrupts)
}

func TestThinkingBatchKeepsLayoutAndRearmsBridge(t *testing.T) {
	m, _ := newTestModel(t, 80, 24)
	send(m, event.TurnStart{Prompt: "go"}, event.Notice{Text: "visible"})
	oldLines := &m.view().lines[0]
	oldView := m.View().Content
	m.bridge.push(event.ThinkingDelta{Text: "thinking"})
	_, cmd := m.Update(m.bridge.wait()())
	require.NotNil(t, cmd)
	assert.Same(t, oldLines, &m.view().lines[0])
	assert.Equal(t, oldView, m.View().Content)
	assert.True(t, m.view().busy)
	m.bridge.push(event.TextDelta{Text: "answer"})
	m.Update(cmd())
	assert.Contains(t, body(m), "answer", "the bridge wait was rearmed")
	assert.NotSame(t, oldLines, &m.view().lines[0])
}

func TestMixedThinkingBatchRebuildsVisibleLayout(t *testing.T) {
	m, _ := newTestModel(t, 80, 24)
	_, cmd := m.Update(eventsMsg{event.ThinkingDelta{Text: "thinking"}, event.TurnStart{Prompt: "go"}, event.TextDelta{Text: "answer"}})
	require.NotNil(t, cmd)
	assert.True(t, m.view().busy)
	assert.Contains(t, body(m), "answer")
	batch, ok := cmd().(tea.BatchMsg)
	require.True(t, ok)
	assert.Len(t, batch, 2, "mixed turn start still starts the spinner and rearms the bridge")
}

func TestInitAsksForStatusSupportOnlyWithTheTitle(t *testing.T) {
	for _, title := range []bool{true, false} {
		opts := testOptions()
		opts.Terminal.Title = title
		m, _ := newTestModelWith(t, 30, 20, opts)
		m.bridge.push(event.Notice{Text: "early"}) // lets the bridge wait return
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // lets the quit-on-cancel command return
		m.ctx = ctx
		batch, ok := m.Init()().(tea.BatchMsg)
		require.True(t, ok)
		assert.Len(t, batch, map[bool]int{true: 5, false: 4}[title], "title %v", title)
		msgs := messagesOf(func() tea.Msg { return batch })
		assert.Equal(t, title, slices.Contains(msgs, tea.RequestProgramStatusSupport()), "title %v", title)
	}
}

func TestInitWaitsForEvents(t *testing.T) {
	m, _ := newTestModel(t, 30, 20)
	m.bridge.push(event.Notice{Text: "early"})

	_, cmd := m.Update(m.bridge.wait()())

	require.NotNil(t, cmd, "the wait is re-armed")
	assert.Equal(t, []string{"", "κ early"}, body(m))
}

var (
	up        = tea.KeyPressMsg{Code: tea.KeyUp}
	down      = tea.KeyPressMsg{Code: tea.KeyDown}
	ctrlEnter = tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModCtrl}
	shiftTab  = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
)

func TestSendNowSendsExpandedTextAndImages(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	img := writeImage(t, t.TempDir(), "a.png")
	n := imageCount.Load() + 1
	typeText(m, "look ")
	pasteText(m, img)
	pasteText(m, linesOf(11))

	assert.Nil(t, press(m, ctrlEnter))

	assert.Equal(t, []string{fmt.Sprintf("look [image #%d]", n) + linesOf(11)}, c.sentNow)
	assert.Equal(t, [][]string{{img}}, c.nowImages)
	assert.Empty(t, c.submitted)
	assert.Empty(t, m.composer.value())
}

func TestSendNowWithEmptyDraftSendsTheQueue(t *testing.T) {
	m, c := newTestModel(t, 40, 20)

	assert.Nil(t, press(m, ctrlEnter))

	assert.Equal(t, []string{""}, c.sentNow)
}

func TestSendNowRefusalKeepsDraft(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	c.sendNowErr = errors.New("boom")
	typeText(m, "draft")

	press(m, ctrlEnter)

	assert.Equal(t, "draft", m.composer.value())
	assert.Equal(t, []string{"", "κ boom"}, body(m))
}

// queueTwo starts a turn with a and b queued.
func queueTwo(m *model, c *fakeController) {
	send(m, event.TurnStart{Prompt: "go"}, event.QueueChanged{Pending: []event.Queued{{Text: "a"}, {Text: "b"}}})
	c.queued = []event.Input{{Text: "a"}, {Text: "b"}}
}

func TestQueueEditMovesQueueBeforeDraft(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	queueTwo(m, c)
	typeText(m, "draft")

	assert.Nil(t, press(m, up))

	assert.Equal(t, 1, c.takes)
	assert.Equal(t, "a\n\nb\n\ndraft", m.composer.value())
	assert.NotContains(t, strings.Join(screen(m), "\n"), "queued", "the area empties at once")
	press(m, up)
	assert.Equal(t, 1, c.takes, "a second press does not take again")
}

func TestQueueEditAfterSubmitRestoresBeforeNewDraft(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, event.TurnStart{Prompt: "go"})
	submitText(m, "x")
	c.queued = []event.Input{{Text: "x"}}
	send(m, event.QueueChanged{Pending: []event.Queued{{Text: "x"}}})
	typeText(m, "draft")

	press(m, up)

	assert.Equal(t, "x\n\ndraft", m.composer.value())
	assert.Equal(t, 1, c.takes)
}

func TestQueueEditRegistersImages(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	m.composer.insertImage("/tmp/a.png")
	mk := fmt.Sprintf("[image #%d]", imageCount.Load())
	m.composer.reset()
	send(m, event.TurnStart{Prompt: "go"}, event.QueueChanged{Pending: []event.Queued{{Text: "see " + mk}}})
	c.queued = []event.Input{{Text: "see " + mk, Images: []string{"/tmp/a.png"}}}

	press(m, up)

	text, imgs := m.composer.expanded()
	assert.Equal(t, "see "+mk, text)
	assert.Equal(t, []string{"/tmp/a.png"}, imgs)
}

func TestUpWithNothingPendingBrowsesHistory(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	c.history = []string{"old"}
	m.composer.setHistory(c.History())
	send(m, event.TurnStart{Prompt: "go"})

	press(m, up)

	assert.Zero(t, c.takes)
	assert.Equal(t, "old", m.composer.value())
}

func TestUpInsideMultiLineDraftMovesCursor(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	queueTwo(m, c)
	c.history = []string{"old"}
	m.composer.setHistory(c.History())
	typeText(m, "one\ntwo\nthree")

	press(m, up)

	assert.Zero(t, c.takes)
	assert.Equal(t, "one\ntwo\nthree", m.composer.value())
	assert.Equal(t, 1, m.composer.ta.Line())
}

func TestUnsentInputReturnsBeforeDraft(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, event.TurnStart{Prompt: "go"})
	typeText(m, "draft")

	send(m, event.TurnEnd{Outcome: event.Outcome{Status: event.Interrupted}, Unsent: []event.Input{{Text: "a"}, {Text: "b"}}})

	assert.Equal(t, "a\n\nb\n\ndraft", m.composer.value())
}

func TestUnsentEventReturnsInputs(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	typeText(m, "draft")

	send(m, event.Unsent{Inputs: []event.Input{{Text: "a"}, {Text: "b"}}})

	assert.Equal(t, "a\n\nb\n\ndraft", m.composer.value())
}

func TestUnsentEventWhileMainIsHiddenReturnsOnShowingMain(t *testing.T) {
	m, _ := agentsModel(t)
	display(m, "t1")

	send(m, event.Unsent{Inputs: []event.Input{{Text: "a"}, {Text: "b"}}})
	require.Empty(t, m.composer.value())

	m.show(app.Main)

	assert.Equal(t, "a\n\nb", m.composer.value())
}

func TestUnsentDroppedCommandsFlash(t *testing.T) {
	for n, want := range map[int]string{1: "dropped 1 queued command", 2: "dropped 2 queued commands"} {
		m, _ := newTestModel(t, 60, 30)

		send(m, event.Unsent{Dropped: n})

		assert.Contains(t, statusText(m), want)
	}
}

// submitThenStop types text and presses Enter in a running turn, then
// delivers the stopped turn's TurnEnd handing back unsent.
func submitThenStop(m *model, text string, unsent ...event.Input) {
	send(m, event.TurnStart{Prompt: "go"})
	submitText(m, text)
	send(m, event.TurnEnd{Outcome: event.Outcome{Status: event.Interrupted}, Unsent: unsent})
}

func TestUnsentInputAfterAcceptedSubmitIsAllThatIsLeft(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)

	submitThenStop(m, "/new", event.Input{Text: "fix the test"})

	assert.Equal(t, "fix the test", m.composer.value())
}

func TestUnsentInputAfterRefusedSubmitGoesBeforeIt(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	c.submitErr = errors.New("boom")

	submitThenStop(m, "/new", event.Input{Text: "fix the test"})

	assert.Equal(t, "fix the test\n\n/new", m.composer.value())
}

func TestUnsentInputAfterBusyRefusalGoesBeforeIt(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	c.submitErr = app.ErrBusy

	submitThenStop(m, "/new", event.Input{Text: "fix the test"})

	assert.Equal(t, "fix the test\n\n/new", m.composer.value())
}

func TestOwnTextHandedBackAfterAcceptedSubmitAppearsOnce(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)

	submitThenStop(m, "x", event.Input{Text: "x"})

	assert.Equal(t, "x", m.composer.value())
}

func TestEnterThenCancelSubmitsBeforeInterrupting(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	c.running = true
	send(m, event.TurnStart{Prompt: "go"})

	submitText(m, "x")
	assert.Empty(t, m.composer.value())
	press(m, ctrlC)

	assert.Equal(t, []string{"submit x", "interrupt"}, c.calls)
	send(m, event.TurnEnd{Outcome: event.Outcome{Status: event.Interrupted}, Unsent: []event.Input{{Text: "x"}}})
	assert.Equal(t, "x", m.composer.value())
}

func TestAcceptedSubmitReloadsHistory(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	require.Equal(t, 1, c.histories, "loaded at start")
	c.history = []string{"hello"}

	submitText(m, "hello")

	assert.Equal(t, 2, c.histories)
	press(m, up)
	assert.Equal(t, "hello", m.composer.value())
}

func TestToggleModeKey(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	assert.Nil(t, press(m, shiftTab))
	assert.Equal(t, 1, c.toggles)

	opts := testOptions()
	opts.Keys["toggle-mode"] = []string{"ctrl+t"}
	m, c = newTestModelWith(t, 60, 30, opts)
	press(m, shiftTab)
	press(m, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	assert.Equal(t, 1, c.toggles)
}

func editApproval() event.ApprovalRequested {
	return event.ApprovalRequested{
		Token: 1, CallID: "c1", Title: "Edit a.go",
		Preview: []tool.PreviewLine{{Kind: tool.Removed, Text: "old"}, {Kind: tool.Added, Text: "new"}},
		Edits:   true,
	}
}

func digit(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func TestApprovalCapturesKeys(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval())

	press(m, digit('x'))
	pasteText(m, "pasted")
	press(m, shiftTab)

	assert.Empty(t, m.composer.value())
	assert.Zero(t, c.toggles)
	assert.Empty(t, c.answers)
	assert.Contains(t, screen(m), "❭ 1. Yes")
}

func TestApprovalEnterAnswersTheSelectedOption(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval())

	press(m, up)
	press(m, down)
	press(m, down)
	press(m, down)
	press(m, up)
	press(m, enter)

	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.AllowEdits}}}, c.answers)
	assert.Contains(t, screen(m), "❭ 2. Yes, allow all edits this session", "the prompt stays until it ends")
}

func TestApprovalFollowsReboundMenuKeys(t *testing.T) {
	opts := testOptions()
	opts.Keys["menu-up"] = []string{"ctrl+p"}
	opts.Keys["menu-down"] = []string{"ctrl+n"}
	m, c := newTestModelWith(t, 60, 30, opts)
	send(m, editApproval())

	press(m, tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	press(m, tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	press(m, tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	assert.Contains(t, screen(m), "❭ 2. Yes, allow all edits this session")

	press(m, down)
	press(m, up)
	press(m, up)
	assert.Contains(t, screen(m), "❭ 2. Yes, allow all edits this session", "the arrow keys are unbound")
	press(m, enter)
	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.AllowEdits}}}, c.answers)
}

func TestApprovalDigitAnswersDirectly(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval())

	press(m, digit('4'))
	press(m, digit('1'))
	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.Allow}}}, c.answers)

	press(m, digit('3'))
	assert.Contains(t, screen(m), "❭ 3. No  What should change?", "the No digit moves to its field")
	press(m, digit('1'))
	assert.Contains(t, screen(m), "❭ 3. No  1", "digits in the field are text")
	assert.Len(t, c.answers, 1)
}

func TestApprovalEscRejects(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval())
	press(m, digit('3'))
	keys(m, "draft")

	press(m, escape)

	assert.Equal(t, []answer{{1, policy.Decision{}}}, c.answers, "esc drops the draft")
	assert.Zero(t, c.interrupts, "the controller interrupts on a rejection")
}

func TestApprovalNoSendsTheReason(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval())
	press(m, down)
	press(m, down)
	keys(m, "use b.go")
	assert.Contains(t, screen(m), "❭ 3. No  use b.go")

	press(m, enter)

	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.Reject, Reason: "use b.go"}}}, c.answers)
}

func TestApprovalPasteReachesTheField(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	m.clip = &fakeClipboard{text: " from\r\nclipboard"}
	send(m, editApproval())
	press(m, digit('3'))
	big := strings.Repeat("line\r\n", 20)
	pasteText(m, big)
	assert.Contains(t, screen(m), "❭ 3. No  [paste #1 +20 lines]")

	cmd := press(m, ctrlV)
	require.NotNil(t, cmd)
	m.Update(cmd())
	press(m, enter)

	want := strings.ReplaceAll(big, "\r\n", "\n") + " from\nclipboard"
	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.Reject, Reason: want}}}, c.answers)
	assert.Empty(t, m.composer.value())
}

func TestApprovalClipboardCompletionAfterItsEndIsDiscarded(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	m.clip = &fakeClipboard{text: "stale clipboard"}
	send(m, editApproval())
	send(m, event.Unsent{Inputs: []event.Input{{Text: "composer draft"}}})
	press(m, digit('3'))
	keys(m, "feedback")
	oldField := m.frontDialog().field()
	cmd := press(m, ctrlV)
	require.NotNil(t, cmd)

	send(m, event.ApprovalEnded{Token: 1})
	m.Update(cmd())

	assert.Equal(t, "composer draft", m.composer.value())
	assert.Equal(t, "feedback", oldField.value())
}

func TestTwoApprovalsStayThroughTurnEndAndSessionChangeUntilAnswered(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval(), subagentAsk(2, "explore"))

	send(m, event.TurnEnd{}, event.SessionChanged{SessionID: "s2"})
	require.Equal(t, uint64(1), approvalOf(m).req.Token)

	press(m, enter)
	send(m, event.ApprovalEnded{Token: 1})
	require.Equal(t, uint64(2), approvalOf(m).req.Token)
	press(m, enter)

	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.Allow}}, {2, policy.Decision{Answer: policy.Allow}}}, c.answers)
}

func TestApprovalClipboardCompletionAfterPromotionIsDiscarded(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	m.clip = &fakeClipboard{text: "stale clipboard"}
	send(m, editApproval(), subagentAsk(2, "explore"))
	press(m, digit('3'))
	keys(m, "feedback")
	oldField := m.frontDialog().field()
	cmd := press(m, ctrlV)
	require.NotNil(t, cmd)

	send(m, event.ApprovalEnded{Token: 1})
	require.Equal(t, uint64(2), approvalOf(m).req.Token)
	press(m, digit('3'))
	m.Update(cmd())

	assert.Equal(t, "feedback", oldField.value())
	assert.Empty(t, m.frontDialog().text(), "the promoted ask's reason field is unchanged")
}

func subagentAsk(token uint64, agent string) event.ApprovalRequested {
	return event.ApprovalRequested{Token: token, Title: "Edit " + agent + ".go", Agent: agent, TaskID: fmt.Sprintf("t%d", token)}
}

func TestApprovalQueuePromotesInOrder(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval(), subagentAsk(2, "explore"), subagentAsk(3, "review"))
	assert.Equal(t, uint64(1), approvalOf(m).req.Token)
	assert.Contains(t, strings.Join(screen(m), "\n"), "Edit a.go")

	send(m, event.ApprovalEnded{Token: 1})
	assert.Equal(t, uint64(2), approvalOf(m).req.Token)
	assert.Contains(t, strings.Join(screen(m), "\n"), "explore t2 › Edit explore.go")
	press(m, enter)
	assert.Equal(t, []answer{{2, policy.Decision{Answer: policy.Allow}}}, c.answers, "answers use the shown ask's token")

	send(m, event.ApprovalEnded{Token: 2})
	assert.Equal(t, uint64(3), approvalOf(m).req.Token)
	send(m, event.ApprovalEnded{Token: 3})
	assert.Nil(t, approvalOf(m))
}

func TestApprovalQueueEndOfAQueuedAskRemovesIt(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, editApproval(), subagentAsk(2, "explore"), subagentAsk(3, "review"))

	send(m, event.ApprovalEnded{Token: 2})
	assert.Equal(t, uint64(1), approvalOf(m).req.Token)
	send(m, event.ApprovalEnded{Token: 1})
	assert.Equal(t, uint64(3), approvalOf(m).req.Token)
}

func TestApprovalQueueEndedRootAskLeavesTheSubagentAsk(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, editApproval(), subagentAsk(2, "explore"))
	send(m, event.ApprovalEnded{Token: 1}, event.TurnEnd{})
	assert.Equal(t, uint64(2), approvalOf(m).req.Token, "the root's ask is ended and the subagent's is shown")
	assert.Contains(t, strings.Join(screen(m), "\n"), "explore t2 › Edit explore.go")

	send(m, event.TurnEnd{})
	assert.Equal(t, uint64(2), approvalOf(m).req.Token)

	m, _ = newTestModel(t, 60, 30)
	send(m, subagentAsk(2, "explore"), editApproval())
	send(m, event.ApprovalEnded{Token: 1}, event.TurnEnd{})
	assert.Equal(t, uint64(2), approvalOf(m).req.Token)
	send(m, event.ApprovalEnded{Token: 2})
	assert.Nil(t, approvalOf(m), "the queued root ask was ended")
}

func TestApprovalQueueEmptyAfterEveryAskEnded(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, editApproval(), subagentAsk(2, "explore"))
	send(m, event.ApprovalEnded{Token: 1}, event.ApprovalEnded{Token: 2}, event.SessionChanged{SessionID: "s2"})
	assert.Nil(t, approvalOf(m))
	assert.Empty(t, queuedOf(m))
}

func TestApprovalClipboardCompletionAfterLeavingFieldIsDiscarded(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	m.clip = &fakeClipboard{text: "stale clipboard"}
	send(m, editApproval())
	press(m, digit('3'))
	keys(m, "feedback")
	field := m.frontDialog().field()
	cmd := press(m, ctrlV)
	require.NotNil(t, cmd)

	press(m, up)
	m.Update(cmd())

	assert.Equal(t, "feedback", field.value())
	assert.Empty(t, m.composer.value())
}

func TestApprovalFieldGrowsWithinTheScreen(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, editApproval())
	press(m, digit('3'))
	before := len(m.prompt)
	for i, r := range "abcdefghijk" {
		if i > 0 {
			press(m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
		}
		press(m, digit(r))
	}

	s := screen(m)
	assert.Len(t, s, 30)
	assert.Greater(t, len(m.prompt), before)
	want := []string{"❭ 3. No"}
	for _, r := range "bcdefghijk" {
		want = append(want, "  "+string(r))
	}
	want = append(want, "", "  enter to choose · esc to reject", strings.Repeat("─", 60))
	assert.Equal(t, want, s[len(s)-len(want):], "the field grows to a third of the screen, then scrolls")
}

func TestApprovalTallDraftKeepsOptionsOnASmallScreen(t *testing.T) {
	m, c := newTestModel(t, 60, 10)
	send(m, event.TurnStart{}, editApproval())
	press(m, digit('3'))
	keys(m, "a")
	press(m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	keys(m, "b")
	press(m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	keys(m, "c")
	for range 4 {
		press(m, up)
	}

	s := screen(m)
	assert.Len(t, s, 10)
	assert.Contains(t, s, "❭ 1. Yes")
	assert.Contains(t, s, "  2. Yes, allow all edits this session")
	assert.Contains(t, s, "  3. No")
	press(m, enter)
	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.Allow}}}, c.answers)
}

func TestApprovalPasteKeyLeavesAnImageOut(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	m.imageDir = t.TempDir()
	m.clip = &fakeClipboard{image: []byte("png bytes")}
	send(m, editApproval())
	press(m, digit('3'))

	cmd := press(m, ctrlV)
	require.NotNil(t, cmd)
	m.Update(cmd())

	assert.Empty(t, m.frontDialog().options[2].field.value())
	assert.Empty(t, m.composer.value())
}

func TestApprovalUpLeavesTheFieldKeepingTheDraft(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, editApproval())
	press(m, digit('3'))
	keys(m, "draft")

	press(m, up)
	assert.Contains(t, screen(m), "❭ 2. Yes, allow all edits this session")
	assert.Contains(t, screen(m), "  3. No  draft")
	press(m, down)
	press(m, enter)

	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.Reject, Reason: "draft"}}}, c.answers)
}

func TestApprovalEndedRestoresTheComposerWithItsDraft(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, editApproval())
	send(m, event.Unsent{Inputs: []event.Input{{Text: "draft"}}})
	assert.NotContains(t, screen(m), "❯ draft")

	send(m, event.ApprovalEnded{Token: 2})
	assert.Contains(t, screen(m), "❭ 1. Yes", "another call's end leaves the prompt")

	send(m, event.ApprovalEnded{Token: 1})
	assert.Contains(t, screen(m), "❯ draft")
	assert.NotContains(t, screen(m), "❭ 1. Yes")
	assert.Len(t, screen(m), 30)
}

func TestStaleApprovalEndedCannotDismissReusedCallID(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	first := editApproval()
	send(m, first, event.ApprovalEnded{Token: first.Token})
	second := first
	second.Token++
	second.Title = "Edit b.go"
	send(m, second, event.ApprovalEnded{Token: first.Token})

	require.NotNil(t, approvalOf(m))
	assert.Equal(t, second, *approvalOf(m).req)
	assert.Contains(t, screen(m), "  Edit b.go")
	press(m, enter)
	assert.Equal(t, []answer{{second.Token, policy.Decision{Answer: policy.Allow}}}, c.answers)
	send(m, event.ApprovalEnded{Token: second.Token})
	assert.Nil(t, approvalOf(m))
}

func TestComposerReturnsAfterTheApprovalEndsThenTurnEndOrSessionChange(t *testing.T) {
	for _, ev := range []event.Event{event.TurnEnd{}, event.SessionChanged{SessionID: "s2"}} {
		m, _ := newTestModel(t, 60, 30)
		send(m, editApproval())
		send(m, event.ApprovalEnded{Token: 1}, ev)
		assert.Nil(t, approvalOf(m))
		assert.Contains(t, screen(m), "❯")
		assert.NotContains(t, screen(m), "❭ 1. Yes")
	}
}

func TestWorkingRowWaitsDuringApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 30)
		ask := editApproval()
		send(m, event.TurnStart{}, ask)
		assert.Contains(t, screen(m), spin(m, "Waiting for you…"))
		assert.NotContains(t, screen(m), spin(m, "Working… 0s"))

		send(m, event.ApprovalEnded{Token: ask.Token})
		assert.Contains(t, screen(m), spin(m, "Working… 0s"))
		assert.NotContains(t, screen(m), spin(m, "Waiting for you…"))
	})
}

func TestCancelRejectsDuringApproval(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	c.running = true
	send(m, event.TurnStart{}, editApproval())

	assert.Nil(t, press(m, ctrlC))

	assert.Zero(t, c.interrupts)
	assert.Equal(t, []answer{{1, policy.Decision{}}}, c.answers)
}

func TestApprovalSurvivesTinyTerminalResizes(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	send(m, event.TurnStart{}, editApproval())
	press(m, down)
	prompt := slices.Clone(m.prompt)

	for height := 0; height <= 3; height++ {
		require.NotPanics(t, func() {
			m.Update(tea.WindowSizeMsg{Width: 60, Height: height})
			m.View()
		}, "height %d", height)
		assert.NotNil(t, approvalOf(m))
		assert.Equal(t, height == 0, len(m.prompt) == 0, "height %d", height)
	}

	m.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
	assert.Equal(t, prompt, m.prompt)
	s := screen(m)
	assert.Len(t, s, 30)
	assert.Contains(t, s, "  Edit a.go")
	assert.Contains(t, s, "  - old")
	assert.Contains(t, s, "  + new")
	assert.Equal(t, []string{"  1. Yes", "❭ 2. Yes, allow all edits this session", "  3. No  What should change?", "", "  enter to choose · esc to reject", strings.Repeat("─", 60)}, s[len(s)-6:])
	assert.Empty(t, c.answers)
	press(m, enter)
	assert.Equal(t, []answer{{1, policy.Decision{Answer: policy.AllowEdits}}}, c.answers)
}

func TestApprovalWithLongPreviewFitsTheTerminal(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	ev := editApproval()
	for i := range 50 {
		ev.Preview = append(ev.Preview, tool.PreviewLine{Kind: tool.Added, Text: fmt.Sprintf("line %d", i)})
	}
	send(m, event.TurnStart{}, ev)

	s := screen(m)
	assert.Len(t, s, 20)
	assert.Equal(t, []string{"❭ 1. Yes", "  2. Yes, allow all edits this session", "  3. No  What should change?", "", "  pgup/pgdown to scroll", "  enter to choose · esc to reject", strings.Repeat("─", 40)}, s[len(s)-7:])
	assert.Contains(t, s, "  … 47 more lines")
	assert.Contains(t, strings.Join(s, "\n"), scrollHint(&m.keys))
	assert.Contains(t, s, "  Edit a.go")
}

func TestRowsFillTheScreenStatusLast(t *testing.T) {
	shiftEnter := tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift}
	for _, tc := range []struct {
		name          string
		width, height int
		setup         func(m *model, c *fakeController)
	}{
		{"idle", 60, 30, func(*model, *fakeController) {}},
		{"menu", 60, 30, func(m *model, _ *fakeController) { keys(m, "/") }},
		{"menu and busy", 60, 30, func(m *model, _ *fakeController) {
			send(m, event.TurnStart{Prompt: "go"})
			keys(m, "/")
		}},
		{"short with queue and menu", 40, 10, func(m *model, c *fakeController) {
			queueTwo(m, c)
			keys(m, "/")
		}},
		{"approval over menu", 60, 30, func(m *model, _ *fakeController) {
			keys(m, "/")
			send(m, editApproval())
		}},
		{"approval with a tall reason", 60, 30, func(m *model, _ *fakeController) {
			send(m, editApproval())
			press(m, digit('3'))
			for i, r := range "abcdef" {
				if i > 0 {
					press(m, shiftEnter)
				}
				press(m, digit(r))
			}
		}},
		{"approval after a paste", 60, 30, func(m *model, _ *fakeController) {
			send(m, editApproval())
			press(m, digit('3'))
			pasteText(m, "one\ntwo\nthree")
		}},
		{"task output on a short screen", 40, 10, func(m *model, c *fakeController) {
			c.tasks = []tool.TaskInfo{{ID: "t1", Command: "yes", Status: tool.TaskRunning}}
			c.outputs = map[string]string{"t1": strings.Repeat("y\n", 50)}
			c.submitErr = app.ErrShowTasks
			submitText(m, "/tasks")
			press(m, enter)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, c := newMenuModel(t, tc.width, tc.height)
			tc.setup(m, c)

			s := screen(m)
			require.Len(t, s, m.height)
			assert.Equal(t, m.height, m.transcriptHeight()+len(m.below))
			last := strings.TrimRight(ansi.Strip(statusLine(m.statusInput(), m.layout, m.width, m.th)), " ")
			if m.front() != nil {
				last = strings.Repeat("─", m.width)
			}
			assert.Equal(t, last, s[m.height-1])
			if approvalOf(m) == nil && tasksOf(m) == nil {
				assert.True(t, strings.HasPrefix(s[m.composerTop()], "❯"), "row %d: %q", m.composerTop(), s[m.composerTop()])
			}
		})
	}
}

func TestCommandSegmentResultsRenderAndRecover(t *testing.T) {
	opts := testOptions()
	opts.StatusLine = config.StatusLine{Left: []string{"$git"}, Right: []string{"$mode"}, Separator: " ", Segments: map[string]config.StatusSegment{"git": {Command: "git-info"}}}
	m, _ := newTestModelWith(t, 40, 20, opts)
	assert.NotContains(t, statusText(m), "ok")
	send(m, event.StatusCommandResult{Name: "git", Output: "\x1b[32mok\x1b[0m\nsecond line"})
	assert.Equal(t, "  ok"+strings.Repeat(" ", 30)+"plan", strings.TrimRight(ansi.Strip(statusText(m)), " "))
	assert.Contains(t, statusLine(m.statusInput(), m.layout, m.width, m.th), "\x1b[32mok")
	send(m, event.StatusCommandResult{Name: "git", Err: errors.New("exit status 1")})
	assert.NotContains(t, statusText(m), "ok", "a failed run hides the segment")
	send(m, event.StatusCommandResult{Name: "git", Output: "back"})
	assert.Contains(t, statusText(m), "back")
	assert.Empty(t, body(m), "footer results are not transcript events")
}

func TestChangesEventRendersInStatusLine(t *testing.T) {
	opts := testOptions()
	opts.StatusLine.Left = []string{"$branch( $changes)"}
	m, c := newTestModelWith(t, 60, 20, opts)
	c.status.Branch = "main"
	send(m, event.ModeChanged{}, event.Changes{Added: 12, Removed: 3})
	assert.Contains(t, ansi.Strip(statusText(m)), "main +12 -3")
	send(m, event.Changes{})
	assert.NotContains(t, statusText(m), "+12")
	assert.Empty(t, body(m), "footer counts are not transcript events")
}

func TestPageKeyDropsAgentFocusAndScrollsTheTranscript(t *testing.T) {
	m, _ := focused(t, explorer("t1"))
	notices(m, 40)
	require.True(t, m.rows.focus.on)
	require.True(t, m.view().follow)

	press(m, pgUp)

	assert.False(t, m.rows.focus.on)
	assert.False(t, m.view().follow)
}

func TestPromptHidesTheFooterAndTheDialogEndsTheScreen(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(m *model, c *fakeController)
	}{
		{"approval", func(m *model, _ *fakeController) { send(m, editApproval()) }},
		{"tasks", func(m *model, c *fakeController) {
			c.tasks = []tool.TaskInfo{{ID: "t1", Command: "sleep 30", Started: time.Now(), Status: tool.TaskRunning}}
			c.submitErr = app.ErrShowTasks
			submitText(m, "/tasks")
		}},
		{"copy", func(m *model, c *fakeController) {
			reply(m, "```sh\ntask test\n```")
			c.submitErr = app.ErrCopy
			submitText(m, "/copy")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, c := subagentRowsModel(t, 60, config.DefaultRows().Subagent, explorer("t1"))
			status := strings.TrimRight(ansi.Strip(statusLine(m.statusInput(), m.layout, m.width, m.th)), " ")
			require.Contains(t, screen(m), "  ○ explorer › Find the config loader")
			require.Equal(t, status, statusText(m))
			tc.open(m, c)

			require.NotNil(t, m.front())
			s := screen(m)
			require.Len(t, s, m.height)
			assert.Equal(t, strings.Repeat("─", 60), s[len(s)-1], "the dialog's bottom rule is the last row")
			assert.NotContains(t, s, status)
			assert.NotContains(t, strings.Join(s, "\n"), "Find the config loader")
			assert.Zero(t, m.geo.agents)
			below := len(m.prompt) + 1
			if m.geo.working >= 0 {
				below += busyRows
			}
			assert.Len(t, m.below, below, "only the blank row, the working row and the dialog are below the transcript")
			assert.Equal(t, m.height-below, m.transcriptHeight())
			assert.Equal(t, plainRows(texts(m.prompt)), s[len(s)-len(m.prompt):])
		})
	}
}

func TestPromptNoticeJoinsTheHintsAndLeavesWithTheFlash(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, editApproval())
	before := lastRows(m, len(m.prompt))

	m.flash("copied")
	m.arrange()
	rows := lastRows(m, len(m.prompt))
	assert.Equal(t, "  enter to choose · esc to reject · copied", ansi.Strip(strings.TrimRight(rows[len(rows)-2], " ")))

	m.Update(flashMsg{m.flashSeq})
	m.arrange()
	assert.Equal(t, before, lastRows(m, len(m.prompt)))
}

func TestPromptKeepsEveryDialogRowWhenAgentRowsComeAndGo(t *testing.T) {
	m, c := subagentRowsModel(t, 60, config.DefaultRows().Subagent)
	send(m, editApproval())
	dialog := func() []string { return lastRows(m, len(m.prompt)) }
	want := dialog()
	require.Equal(t, plainRows(texts(m.prompt)), want)

	c.agents = []app.AgentStatus{mainAgent, explorer("t1")}
	m.viewOf("t1").busy = true
	send(m, event.TasksChanged{})
	assert.Equal(t, want, dialog(), "an agent row arriving")
	assert.Zero(t, m.geo.agents)

	c.agents = []app.AgentStatus{mainAgent}
	send(m, event.TasksChanged{})
	assert.Equal(t, want, dialog(), "an agent row leaving")
}

func TestClosingTheLastPromptBringsTheFooterBack(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, config.DefaultRows().Subagent, explorer("t1"))
	send(m, editApproval())
	require.Zero(t, m.geo.agents)

	send(m, event.ApprovalEnded{Token: 1})

	require.Nil(t, m.front())
	assert.Positive(t, m.geo.agents)
	assert.Contains(t, screen(m), "  ○ explorer › Find the config loader")
	assert.Equal(t, strings.TrimRight(ansi.Strip(statusLine(m.statusInput(), m.layout, m.width, m.th)), " "), statusText(m))
}

func TestTickLaysOutOnlyWhileTheTranscriptIsLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 20)
		send(m, event.TurnStart{Prompt: "go"})
		require.True(t, m.tickWanted(), "the working row ticks")
		idle := &m.view().lines[0]

		m.Update(m.spinner.Tick())
		assert.Same(t, idle, &m.view().lines[0], "nothing in the transcript depends on the clock")

		send(m, goTest("a"), event.ToolBegan{CallID: "a", At: time.Now()})
		time.Sleep(3 * time.Second)
		shown := &m.view().lines[0]
		m.Update(m.spinner.Tick())
		assert.NotSame(t, shown, &m.view().lines[0])
		assert.Contains(t, body(m), "  ↳ 3s")

		send(m, event.ToolEnd{CallID: "a", Name: "Bash", Summary: "ok"}, event.TurnEnd{})
		require.False(t, m.view().tr.Live())
		settled := &m.view().lines[0]
		m.Update(m.spinner.Tick())
		assert.Same(t, settled, &m.view().lines[0])
	})
}

func TestFirstSpinnerUsesTheTimeAfterIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 30)
		first := spinnerFrame(time.Now())
		time.Sleep(spinner.MiniDot.FPS)
		fresh := spinnerFrame(time.Now())
		require.NotEqual(t, first, fresh)

		send(m, event.TurnStart{Prompt: "go"}, goTest("a"), event.ToolBegan{CallID: "a", At: time.Now()})

		assert.Contains(t, screen(m), fresh+" Bash go test ./...")
		assert.Contains(t, screen(m), fresh+" Working… 0s")
	})
}

func TestOneSpinnerChainRunsAndOnlyTickStartsIt(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	require.False(t, m.spinning)
	assert.Nil(t, m.tick(), "nothing wants the screen to tick")

	_, cmd := m.Update(eventsMsg{event.TurnStart{Prompt: "go"}})
	require.NotNil(t, cmd)
	require.True(t, m.spinning)
	for _, msg := range []tea.Msg{eventsMsg{event.TextDelta{Text: "a"}}, hintMsg{}, eventsMsg{event.Activity{Text: "x"}}, tea.FocusMsg{}} {
		m.Update(msg)
		assert.True(t, m.spinning)
		assert.Nil(t, m.tick(), "a chain is already due")
	}
	_, next := m.Update(m.spinner.Tick())
	assert.NotNil(t, next, "the chain goes on")
	assert.True(t, m.spinning)

	m.Update(eventsMsg{event.TurnEnd{}, event.Activity{}})
	_, next = m.Update(m.spinner.Tick())
	assert.Nil(t, next, "nothing wants it, so the chain ends")
	assert.False(t, m.spinning)

	_, cmd = m.Update(eventsMsg{event.TurnStart{Prompt: "again"}})
	assert.NotNil(t, cmd)
	assert.True(t, m.spinning, "and starts again from the next update")
}

func TestFloatingUsageCentersOverTheNormalSession(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, _ := usageModel(t, 81, &app.Usage{SessionID: "demo"})
		m.Update(tea.WindowSizeMsg{Width: 81, Height: 25})
		check := func() {
			before, geo := screen(m), m.geo
			openUsage(t, m)
			box := m.geo.floating
			after := screen(m)
			require.Equal(t, 60, box.Dx())
			assert.InDelta(t, box.Min.X, m.width-box.Max.X, 1)
			assert.InDelta(t, box.Min.Y, m.height-box.Max.Y, 1)
			assert.Equal(t, geo.transcript, m.geo.transcript)
			assert.Equal(t, geo.composerTop, m.geo.composerTop)
			assert.Equal(t, geo.working, m.geo.working)
			above, below := box.Min.Y-1, box.Max.Y+1
			require.Positive(t, above)
			require.Less(t, below, len(before))
			assert.Equal(t, before[:above], after[:above])
			assert.Equal(t, before[below:], after[below:])
			press(m, escape)
			assert.Equal(t, before, screen(m))
		}
		check()

		reply(m, strings.Repeat("Previous answer.\n\n", 30))
		send(m, event.TurnStart{Prompt: "working now"}, event.QueueChanged{Pending: []event.Queued{{Text: "queued next"}}})
		require.NotEmpty(t, m.pending)
		require.GreaterOrEqual(t, m.geo.working, 0)
		check()
	})
}

func TestFloatingUsageHidesLiveWorkKeyHints(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  string
		stop bool
		work func(*model)
	}{
		{"tool call", "↳ 12s", false, func(m *model) {
			call := goTest("a")
			call.Backgroundable = true
			send(m, event.TurnStart{Prompt: "go"}, call, event.ToolBegan{CallID: call.CallID, At: time.Now().Add(-12 * time.Second)})
		}},
		{"user command", "running 12s", true, func(m *model) {
			running := queuedCommand("make", event.CommandRunning)
			running.Command.Started = time.Now().Add(-12 * time.Second)
			send(m, event.QueueChanged{Pending: []event.Queued{running}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usageBubble(t, func(t *testing.T) {
				m, c := usageModel(t, 80, &app.Usage{SessionID: "demo"})
				m.Update(tea.WindowSizeMsg{Width: 80, Height: 50})
				c.foreground, c.running = true, true
				tc.work(m)
				before := screen(m)
				row := slices.IndexFunc(before, func(s string) bool { return strings.Contains(s, tc.row) })
				require.GreaterOrEqual(t, row, 0, "the live row is on screen")
				require.Contains(t, before[row], "ctrl+b to background")
				require.Equal(t, tc.stop, strings.Contains(before[row], "esc to stop"))

				openUsage(t, m)
				box := m.geo.floating
				require.False(t, box.Empty())
				require.True(t, row < box.Min.Y-1 || row > box.Max.Y, "live row %d is outside the receipt and its gutter %v", row, box)
				hidden := func(when string) {
					live := screen(m)[row]
					assert.Contains(t, live, tc.row, when)
					assert.NotContains(t, live, "ctrl+b to background", when)
					assert.NotContains(t, live, "esc to stop", when)
				}
				hidden("immediately on opening")
				tick(m)
				hidden("after a spinner redraw")

				press(m, ctrlB)
				assert.Zero(t, c.backgrounds)
				require.NotNil(t, m.front())
				press(m, escape)
				assert.Nil(t, m.front())
				assert.Zero(t, c.interrupts)
				assert.Equal(t, before[row], screen(m)[row], "the hints return immediately")
			})
		})
	}
}

func TestFloatingUsageShowsAReportTallerThanHalfTheScreenWithoutPaging(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, c := usageModel(t, 80, nil)
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 40})

		rows := openUsage(t, m)
		d := m.frontDialog()
		require.Greater(t, len(d.body), m.height/2)
		assert.False(t, d.scroll.cut())
		assert.Contains(t, receiptText(rows), c.usage.SessionID)
		assert.NotContains(t, receiptText(rows), "to scroll")
		press(m, pgDown)
		assert.Equal(t, rows, receiptRows(m))
	})
}

func TestScreenProperties(t *testing.T) {
	const doc = "## Notes\n\n| name | kind | note |\n|---|---|---|\n| alpha | first | the very first row |\n| beta | second | x |\n\n```go\nfunc main() { fmt.Println(\"hello, world, a long line of code\") }\n```\n\n- one\n- two "
	long := strings.Repeat("word ", 30)
	configured := func(t *testing.T, f func(*model, *fakeController)) *model {
		m, c := newTestModel(t, 80, 24)
		f(m, c)
		return m
	}
	history := func(m *model) {
		send(m, sealedGroup()...)
		send(m, event.TurnEnd{})
		reply(m, doc+strings.Repeat("word ", 40))
		send(m, event.TurnStart{Prompt: "run " + strings.Repeat("please ", 20)},
			event.ToolStart{CallID: "b1", Name: "Bash", Title: "Bash " + strings.Repeat("echo hi && ", 15)},
			event.ToolEnd{CallID: "b1", Name: "Bash", Summary: "exit 1", Body: "l1\nl2\nl3", IsError: true}, event.TurnEnd{})
	}
	preview := tool.Question{Question: "Which layout should the page use?", Header: "Layout", Options: []tool.QuestionOption{
		{Label: "Grid", Description: "cards in a grid", Preview: "```\n+--+--+\n|  |  |\n+--+--+\n```"},
		{Label: "List", Description: "one per row", Preview: "a\nb\nc\nd\ne\nf"},
	}}
	extras := tool.Question{Question: "Which extras?", Header: "Extras", MultiSelect: true, Options: []tool.QuestionOption{{Label: "Search"}, {Label: "Filters"}}}
	states := []struct {
		name  string
		build func(*testing.T) *model
	}{
		{"idle empty", func(t *testing.T) *model { return configured(t, func(*model, *fakeController) {}) }},
		{"idle with a timed turn", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.TurnStart{Prompt: "go"}, event.TurnEnd{Elapsed: 2 * time.Second, Ended: time.Date(2026, 11, 23, 14, 32, 0, 0, time.Local)})
			})
		}},
		{"idle with a long transcript", func(t *testing.T) *model { return configured(t, func(m *model, _ *fakeController) { history(m) }) }},
		{"running turn", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) { history(m); send(m, event.TurnStart{Prompt: "again"}) })
		}},
		{"running call with the background hint", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				call := goTest("b")
				call.Backgroundable = true
				send(m, event.TurnStart{Prompt: "again"}, call, event.ToolBegan{CallID: "b", At: time.Now().Add(-time.Minute)})
			})
		}},
		{"queued tool call", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.TurnStart{Prompt: "again"}, goTest("b"),
					event.ToolWaiting{CallID: "b", On: policy.WaitApproval, Since: time.Now().Add(-hintDelay)},
					event.ToolWaiting{CallID: "b", On: policy.NotWaiting})
			})
		}},
		{"near compaction", func(t *testing.T) *model {
			return configured(t, func(m *model, c *fakeController) {
				c.agents = []app.AgentStatus{{ID: app.Main, Model: "mock/model-1", ContextTokens: 84_000, ContextWindow: 100_000, CompactAt: 91_800}}
				send(m, event.TasksChanged{})
			})
		}},
		{"idle while background work runs", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) { m.status.Agents, m.status.Workflows, m.status.Shells = 2, 1, 1 })
		}},
		{"long activity", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				m.activity, m.activitySince = "Connecting to "+strings.Repeat("server-", 10), time.Now().Add(-time.Minute)
			})
		}},
		{"ten line draft", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) { history(m); typeText(m, linesOf(10)) })
		}},
		{"menu", func(t *testing.T) *model { m, _ := newMenuModel(t, 80, 24); settle(m, keys(m, "/")); return m }},
		{"resume menu", func(t *testing.T) *model {
			m, c := newMenuModel(t, 80, 24)
			c.args["resume"] = []app.Candidate{{Value: "abc123", Label: long, Modified: time.Now()}}
			settle(m, keys(m, "/resume "))
			return m
		}},
		{"queued input", func(t *testing.T) *model { return configured(t, func(m *model, c *fakeController) { queueTwo(m, c) }) }},
		{"agent and workflow rows", func(t *testing.T) *model { m, _ := workflowRows(t); return m }},
		{"focused custom main row while viewing a child", func(t *testing.T) *model {
			opts := testOptions()
			opts.Rows.Main = lineOf([]string{"$agent", "$tokens"}, "$model")
			m, c := newTestModelWith(t, 80, 24, opts)
			c.agents = []app.AgentStatus{mainAgent, explorer("t1")}
			send(m, event.TasksChanged{})
			display(m, "t1")
			press(m, down)
			require.True(t, m.rows.focus.on)
			require.Equal(t, app.Main, m.rows.focus.id)
			return m
		}},
		{"long version", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				m.version = "0.0.0-20261130101010-abcdef123456+dirty"
				m.relayout()
			})
		}},
		{"approval of a long command", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "Bash", Preview: []tool.PreviewLine{{Kind: tool.Context, Text: strings.Repeat("echo 0123456789 && ", 15) + "END"}}})
			})
		}},
		{"approval of a long write scrolled down", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "Write a.go", Preview: numberedPreview(300)})
				for range 30 {
					press(m, tea.KeyPressMsg{Code: tea.KeyPgDown})
				}
			})
		}},
		{"question with previews", func(t *testing.T) *model { m, _ := openQuestion(t, preview); return m }},
		{"question with two tabs", func(t *testing.T) *model { m, _ := openQuestion(t, preview, extras); return m }},
		{"plan", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.PlanRequested{Token: 1, Path: "/tmp/p.md", Plan: "# Plan\n\n" + strings.Repeat("- step\n", 20)})
			})
		}},
		{"tasks", func(t *testing.T) *model { m, _ := tasksModel(t); submitText(m, "/tasks"); return m }},
		{"grouped tasks", func(t *testing.T) *model {
			m, c := groupedTasksModel(t)
			c.tasks[2].Status, c.tasks[2].Ended = tool.TaskCompleted, time.Now()
			c.tasks[6].Command += " " + long
			submitText(m, "/tasks")
			for range 3 {
				press(m, down)
			}
			return m
		}},
		{"usage", func(t *testing.T) *model { m, _ := usageModel(t, 70, nil); submitText(m, "/usage"); return m }},
		{"login secret", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.LoginRequested{Token: 1, Message: "API key", Secret: true})
			})
		}},
		{"login options", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.LoginRequested{Token: 1, Message: "Sign in", Options: []event.LoginOption{{ID: "a", Label: "Browser", Description: "opens a browser"}, {ID: "b", Label: "Key"}}})
			})
		}},
		{"btw pending", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) { asked(m, 1, long) })
		}},
		{"btw", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				asked(m, 1, "why?")
				send(m, event.SideQuestionEnded{ID: 1, Answer: doc})
			})
		}},
		{"copy picker", func(t *testing.T) *model {
			return configured(t, func(m *model, c *fakeController) { reply(m, "x\n\n```\na\n```\n\n```\nb\n```"); runCopyCommand(m, c) })
		}},
		{"add dir", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) { send(m, event.DirRequested{Token: 1, Dir: "/some/where/deep"}) })
		}},
		{"workflow dialog", func(t *testing.T) *model { m, _ := workflowModel(t, 100); m.openWorkflow("w1"); return m }},
		{"workflow dialog watching an agent", func(t *testing.T) *model {
			m, _ := workflowModel(t, 100)
			send(m, sub("s2", event.TurnStart{Prompt: "review users.ts"}))
			openFromRow(t, m)
			press(m, down)
			press(m, enter)
			return m
		}},
		{"queued running command with output", func(t *testing.T) *model {
			return configured(t, func(m *model, c *fakeController) {
				c.commandOutput = strings.Repeat("output line that is long enough to wrap around\n", 30)
				send(m, event.TurnStart{Prompt: "go"}, event.QueueChanged{Pending: []event.Queued{{Text: long}, queuedCommand("make "+long, event.CommandRunning), queuedCommand("ls", event.CommandQueued)}})
			})
		}},
		{"approval waiting for a draft", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				history(m)
				typeText(m, "also check the lockfile")
				send(m, event.TurnStart{Prompt: "again"}, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "Bash", Preview: []tool.PreviewLine{{Kind: tool.Context, Text: "npm install left-pad"}}})
			})
		}},
		{"queued input under an approval", func(t *testing.T) *model {
			return configured(t, func(m *model, c *fakeController) {
				queueTwo(m, c)
				send(m, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "Bash", Preview: []tool.PreviewLine{{Kind: tool.Context, Text: "git push"}}})
			})
		}},
		{"other block kinds", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.Notice{Text: long}, event.Error{Err: errors.New(long)}, event.Retry{Attempt: 1, Max: 3, Until: time.Now().Add(time.Minute), Reason: long})
				send(m, event.TaskEnded{ID: "t1", Command: "make " + long, Status: "failed", Elapsed: 12 * time.Second, Reason: "exit 2 " + long, Result: "boom"})
				send(m, event.UserCommand{Command: "seq " + long, State: event.CommandExited, Exit: "exit 0", Elapsed: 2 * time.Second, Output: strings.Repeat("x ", 300)})
			})
		}},
		{"running call with live output", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.TurnStart{Prompt: "p"}, goTest("b"), event.ToolBegan{CallID: "b", At: time.Now().Add(-time.Minute)}, event.ToolOutput{CallID: "b", Text: strings.Repeat("y", 400)})
			})
		}},
		{"running web call with progress", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.TurnStart{Prompt: "p"}, event.ToolStart{CallID: "w", Name: "WebFetch", Title: "Fetch example.com"},
					event.ToolBegan{CallID: "w", At: time.Now().Add(-8 * time.Second)}, event.ToolProgress{CallID: "w", Text: "answering from page"})
			})
		}},
		{"running group with a spinning member", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.TurnStart{Prompt: "p"}, start("a"), okOut("a", "1 line", "x"), goTest("b"), event.ToolBegan{CallID: "b", At: time.Now().Add(-time.Minute)})
			})
		}},
		{"mixed tool group with folded and open summaries", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, start("a"), ok("a", "1 line"), start("b"), event.ToolEnd{CallID: "b", IsError: true, Summary: "failed"},
					start("c"), event.ToolEnd{CallID: "c", Kind: event.EndRejected, Summary: "rejected", Body: long}, event.TextDelta{Text: "Done."},
					start("d"), ok("d", "1 line"), start("e"), event.ToolEnd{CallID: "e", Kind: event.EndInterrupted, Body: long}, event.TextDelta{Text: "Stopped."})
				row := rowOf(t, m, "▸ Read 1 file, 1 interrupted")
				pressAt(m, 4, row)
				releaseAt(m, 4, row)
			})
		}},
		{"group with mixed overflow", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) { send(m, overflowingGroup(false)...) })
		}},
		{"opened calls with a preview and a plan", func(t *testing.T) *model {
			return configured(t, func(m *model, _ *fakeController) {
				send(m, event.TurnStart{Prompt: "p"},
					event.ToolStart{CallID: "e", Name: "Edit", Title: "Edit " + long, Preview: []tool.PreviewLine{{Kind: tool.Removed, Text: long}, {Kind: tool.Added, Text: long}}},
					event.ToolEnd{CallID: "e", Name: "Edit", Summary: "+1 -1"},
					goTest("b"), event.ToolEnd{CallID: "b", Name: "Bash", Summary: "exit 1", Body: strings.Repeat("l\n", 20) + long, IsError: true},
					event.ToolStart{CallID: "p", Name: "ExitPlanMode", Title: "Plan approval", Solo: true},
					event.PlanRequested{Token: 1, Path: "/tmp/p.md", Plan: "# Plan\n\n" + strings.Repeat("- step "+long+"\n", 5)}, event.PlanEnded{Token: 1},
					event.ToolEnd{CallID: "p", Name: "ExitPlanMode", Kind: event.EndRejected, Summary: "revision requested", Body: long})
				m.view().folds.all = true
				m.relayout()
			})
		}},
		{"subagent view", func(t *testing.T) *model {
			m, c := newTestModel(t, 80, 24)
			c.agents = []app.AgentStatus{mainAgent, explorer("t1")}
			send(m, event.TasksChanged{}, sub("t1", event.TurnStart{Prompt: "look " + long}), sub("t1", event.Notice{Text: long}))
			m.show("t1")
			return m
		}},
	}
	widths := []int{20, 21, 24, 32, 40, 60, 80, 120}
	heights := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 16, 24, 40}
	rule := func(r string, width int) bool { return ansi.Strip(r) == strings.Repeat("─", width) }

	// problems is what is wrong with m's screen at its size.
	problems := func(m *model, width, height int) (found []string) {
		defer func() {
			if p := recover(); p != nil {
				found = append(found, fmt.Sprintf("panic: %v", p))
			}
		}()
		m.Update(tea.WindowSizeMsg{Width: width, Height: height})
		rows := strings.Split(m.View().Content, "\n")
		if len(rows) != height {
			found = append(found, fmt.Sprintf("%d rows", len(rows)))
		}
		for i, r := range rows {
			if w := ansi.StringWidth(r); w > width {
				found = append(found, fmt.Sprintf("row %d is %d wide: %q", i, w, ansi.Strip(r)))
			}
		}
		if got := m.geo.transcript + len(m.below); got != height {
			found = append(found, fmt.Sprintf("transcript and lower rows are %d", got))
		}
		inside := func(what string, y, n int) {
			if y < 0 || y+n > height {
				found = append(found, fmt.Sprintf("%s at rows %d..%d", what, y, y+n-1))
			}
		}
		d := m.frontDialog()
		if d == nil {
			inside("composer text", m.geo.composerTop, 1)
			if top := m.geo.composerTop; top >= 0 && top < len(rows) && rows[top] != m.composer.view(width, m.th)[1] {
				found = append(found, fmt.Sprintf("row %d is not the composer's first text row: %q", top, ansi.Strip(rows[top])))
			}
		} else {
			if d.presentation == receiptPresentation {
				box := m.geo.floating
				w, h := box.Dx(), box.Dy()
				inside("receipt", box.Min.Y, h)
				switch {
				case w <= 0 || w > maxReceiptWidth || box.Min.X < 0 || box.Max.X > width || h < 1 || h != len(m.prompt):
					found = append(found, fmt.Sprintf("invalid receipt bounds %v", box))
				case box.Min.X != (width-w)/2 || box.Min.Y != (height-h)/2:
					found = append(found, "receipt is not centered")
				default:
					receipt := receiptRows(m)
					top := ansi.Truncate(strings.Repeat("╱╲", (w+1)/2), w, "")
					bottom := ansi.Truncate(strings.Repeat("╲╱", (w+1)/2), w, "")
					if receipt[0] != top || h >= 2 && receipt[h-1] != bottom {
						found = append(found, "the receipt is missing its torn edges")
					}
					if !slices.Equal(receipt, plainRows(texts(m.prompt))) {
						found = append(found, "the receipt differs from its screen cells")
					}
				}
			} else if height >= 2 {
				if len(m.prompt) < 2 || !rule(m.prompt[0].text, width) || !rule(m.prompt[len(m.prompt)-1].text, width) || !rule(rows[height-1], width) {
					found = append(found, "the dialog's rules are not its first row and the screen's last")
				}
			}
			if height >= 3 && len(d.options) > 0 && !slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(ansi.Strip(r), cursorMark) }) {
				found = append(found, "the selected option is not on screen")
			}
		}
		for _, a := range m.geo.fields {
			inside("field", a.y, a.h)
		}
		if m.geo.side.h > 0 {
			inside("side box", m.geo.side.y, m.geo.side.h)
		}
		return found
	}
	sweep := func(t *testing.T, m *model) {
		var bad []string
		// Tallest first: a dialog too short to scroll forgets its offset.
		for _, h := range slices.Backward(heights) {
			for _, w := range widths {
				for _, p := range problems(m, w, h) {
					bad = append(bad, fmt.Sprintf("%dx%d: %s", w, h, p))
				}
			}
		}
		assert.Empty(t, bad)
	}

	for _, s := range states {
		t.Run(s.name, func(t *testing.T) { sweep(t, s.build(t)) })
	}
	t.Run("trust", func(t *testing.T) {
		tm := newTrustModel(app.TrustRequest{Folder: "/home/u/projects/some-folder", Servers: []string{"db: npx db-server --port 5432"}, Saved: true}, config.DefaultKeys(), testThemes)
		var bad []string
		for _, h := range heights {
			for _, w := range widths {
				func() {
					defer func() {
						if p := recover(); p != nil {
							bad = append(bad, fmt.Sprintf("%dx%d: panic: %v", w, h, p))
						}
					}()
					tm.Update(tea.WindowSizeMsg{Width: w, Height: h})
					rows := strings.Split(tm.View().Content, "\n")
					if len(rows) != h {
						bad = append(bad, fmt.Sprintf("%dx%d: %d rows", w, h, len(rows)))
					}
					for i, r := range rows {
						if rw := ansi.StringWidth(r); rw > w {
							bad = append(bad, fmt.Sprintf("%dx%d: row %d is %d wide", w, h, i, rw))
						}
					}
				}()
			}
		}
		assert.Empty(t, bad)
	})
}
