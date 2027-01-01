package tui

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/event"
)

const (
	// chromeRows is the rows below the transcript besides the input: the
	// blank row, the composer's two shaded rows and the status line, which
	// a prompt takes back.
	chromeRows = 4
	// busyRows is what the working row adds: the row and the blank row
	// below it.
	busyRows = 2
	// minWidth is the narrowest terminal Kopi lays out for: a narrower one is
	// laid out as this wide and the terminal cuts what is past its edge.
	minWidth = 20
	flashFor = 2 * time.Second
	// barEvery is under Ghostty's removal of a progress bar 15 s after its last
	// report.
	barEvery = 10 * time.Second
)

// geometry is the row heights and field areas arrange last computed, which
// View draws and the mouse hit-tests.
type geometry struct {
	transcript, menu, composerTop int
	// agents is the agent rows drawn below the status line.
	agents int
	fields []fieldArea
	// working is the working row's index in model.below, -1 without one.
	working int
	// side is the box of a preview beside a dialog's options, h 0 without one:
	// its first screen row y, its rows h and its left column x.
	side struct{ y, h, x int }
	// floating is the floating dialog's screen rectangle, empty without one.
	floating uv.Rectangle
}

// fieldArea is where an editable field is drawn: its first text row y and
// column x on screen, and its h rows.
type fieldArea struct {
	c       *composer
	x, y, h int
}

// interruptMsg is an external SIGINT.
type interruptMsg struct{}

// flashMsg ends the flash numbered seq; a later flash outlives it.
type flashMsg struct{ seq int }

// hintMsg wakes the screen once an activity has lasted hintDelay.
type hintMsg struct{}

// barMsg is a tick of the progress bar's keepalive.
type barMsg struct{}

type model struct {
	// ctx is Run's context, passed to Submit.
	ctx     context.Context
	c       Controller
	bridge  *bridge
	version string
	// editing is set while an editor runs in the terminal, whose SIGINT is not
	// a cancel; the signal goroutine reads it.
	editing atomic.Bool

	th             theme
	themes         Themes
	width, height  int
	keys           keyMap
	composer       composer
	spinner        spinner.Model
	layout         statusLayout
	home           string
	commands       statusCommands
	commandOut     map[string]string
	added, removed int
	geo            geometry
	clip           clipboard
	imageDir       string
	// getenv, execProcess and raw are os.Getenv, tea.ExecProcess and tea.Raw,
	// replaced in tests.
	getenv      func(string) string
	execProcess func(*exec.Cmd, tea.ExecCallback) tea.Cmd
	raw         func(any) tea.Cmd
	terminal    config.Terminal
	// term is the terminal's focus, status and resume state.
	term terminalState
	// barBeating is set while a barMsg is due, so one chain runs at a time;
	// barBeat is the bar's value, flipped on each so Bubble Tea writes it again.
	barBeating bool
	barBeat    int
	// spinning is set while a spinner tick is due, so one chain runs at a time.
	spinning bool
	// animation is the instant every spinner draws for, even between ticks.
	animation time.Time

	// views holds each session's state by id, main's under app.Main; shown is
	// the id of the one drawn and acted on.
	views map[string]*view
	shown string
	// below is the rows under the transcript, with spans for the text a copy takes.
	below []line
	// side is below's rows with spans only on the box of a preview beside a
	// dialog's options.
	side []line
	// ptr is the pointer's drag, selection and click state.
	ptr pointer

	status app.Status
	// agents is the Controller's sessions as of the last refresh.
	agents []app.AgentStatus
	// workflows is the running workflows as of the last refresh.
	workflows []app.WorkflowStatus
	// rows is the agent rows' layouts, focus and window.
	rows agentRowsState
	// activity is the Controller's latest event.Activity text.
	activity string
	// activitySince is when activity last went from empty to text.
	activitySince time.Time
	// pending is the shown view's queued rows.
	pending      []line
	pendingCache pendingCache
	// flashText is the notice until flashMsg{flashSeq}.
	flashText string
	flashSeq  int
	// exitArmed is set by a cancel at idle with an empty draft; the next
	// cancel quits.
	exitArmed bool
	pickVerb  func() verb
	// prompts are the open prompts, the earliest first; prompt is the front
	// one's rows, drawn inline or within geo.floating.
	prompts []held
	prompt  []line
	// drafting is set when a prompt that waits for an answer opens over a draft;
	// those prompts stay hidden until the draft is blank.
	drafting bool
	menu     menu
	// seen is the draft, shown session and cursor syncInput last reconciled.
	seen struct {
		value     string
		shown     string
		line, col int
	}
}

func newModel(ctx context.Context, c Controller, b *bridge, opts Options) *model {
	th, km := opts.Themes.dark, newKeyMap(opts.Keys)
	subagentLayout := newRowLayout(opts.Rows.Subagent)
	var agentNames []string
	for _, f := range slices.Concat(subagentLayout.left, subagentLayout.right) {
		agentNames = append(agentNames, f.Segments()...)
	}
	m := &model{
		ctx: ctx, c: c, bridge: b, version: opts.Version,
		th: th, themes: opts.Themes, keys: km, composer: newComposer(th, km.newline), spinner: newSpinner(),
		layout:     newStatusLayout(opts.StatusLine),
		commandOut: map[string]string{},
		clip:       systemClipboard{},
		imageDir:   opts.ImageDir,
		views:      map[string]*view{app.Main: newView()},
		shown:      app.Main,
		geo:        geometry{working: -1},
		status:     c.Status(),
		agents:     c.Agents(),
		workflows:  c.Workflows(),
		pickVerb:   randomVerb,
		terminal:   opts.Terminal,
		term:       terminalState{resume: opts.ResumeCommand},
		rows: agentRowsState{
			subagentLayout: subagentLayout,
			workflowLayout: newRowLayout(opts.Rows.Workflow),
			usesActivity:   slices.Contains(agentNames, "activity"),
			usesElapsed:    slices.Contains(agentNames, "elapsed"),
			workflowSel:    map[string]int{},
		},
	}
	m.composer.setHistory(c.History())
	m.home, _ = os.UserHomeDir()
	m.getenv, m.execProcess, m.raw = os.Getenv, tea.ExecProcess, tea.Raw
	return m
}

func (m *model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.bridge.wait(), tea.RequestBackgroundColor, m.raw(ansi.SetModeLightDark), m.quitOnDone}
	if m.terminal.Title {
		cmds = append(cmds, tea.RequestProgramStatusSupport)
	}
	return tea.Batch(cmds...)
}

// quitOnDone quits when ctx ends. Unlike Program.Quit, a command cannot run before the program has started, so the quit is not lost.
func (m *model) quitOnDone() tea.Msg {
	<-m.ctx.Done()
	return tea.Quit()
}

func (m *model) statusInput() statusInput {
	in := statusInput{Status: m.status, notice: m.flashText, home: m.home, commands: m.commandOut, added: m.added, removed: m.removed}
	in.ownShells = m.status.ShellsByOwner[m.shown]
	a, ok := m.agent(m.shown)
	if ok {
		in.Model, in.ContextTokens, in.ContextWindow, in.CompactAt = a.Model, a.ContextTokens, a.ContextWindow, a.CompactAt
		in.Effort, in.ToolCalls, in.Cost = a.Effort, a.ToolCalls, a.Cost
	}
	return in
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if !m.spinning {
		m.animation = time.Now()
	}
	wasHeld, was := m.holding(), m.attention()
	hadPrompt := m.front() != nil
	cmd := m.update(msg)
	if m.drafting && m.composer.blank() {
		m.drafting = false
		if m.shown != app.Main && slices.ContainsFunc(m.prompts, func(h held) bool { return h.kind == promptPlan }) {
			m.show(app.Main)
		}
	}
	cmd = tea.Batch(cmd, m.syncInput(wasHeld), m.attend(msg, was), m.syncRecords(), m.beat(), m.usageWake(), m.tick())
	if hadPrompt != (m.front() != nil) && m.view().tr.Live() {
		m.relayout()
	}
	m.syncFocus()
	m.arrange()
	m.syncFocus()
	if m.ptr.stale && m.ptr.drag.region != regionTranscript {
		m.relayout()
	}
	return m, cmd
}

func (m *model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(msg.Width, minWidth), msg.Height
		m.deselect()
		m.ptr.drag = drag{}
		m.composer.resize(m.width, m.height)
		m.relayout()
	case tea.ProgramStatusSupportMsg:
		m.term.readsStatus = true
	case recordsWrittenMsg:
		m.term.records = msg
		m.term.recordsWriting = false
	case uv.DarkColorSchemeEvent, uv.LightColorSchemeEvent:
		// The report's value is not used: terminals disagree on what it means
		// (Ghostty with a single theme always reports light), so the background decides.
		return tea.RequestBackgroundColor
	case tea.BackgroundColorMsg:
		// A malformed reply parses to a nil colour, which IsDark reports as dark.
		if msg.Color == nil {
			return nil
		}
		th := m.themes.light
		if msg.IsDark() {
			th = m.themes.dark
		}
		if th != m.th {
			m.th = th
			m.ptr.clearSelection()
			m.composer.style(m.th)
			m.relayout()
		}
	case eventsMsg:
		return m.applyBatch(msg)
	case spinner.TickMsg:
		m.animation = msg.Time
		m.sweep(msg)
		if !m.tickWanted() {
			m.spinning = false
			return nil
		}
		if m.view().tr.Live() {
			m.relayout()
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return cmd
	case tea.MouseMsg:
		return m.mouse(msg)
	case autoScrollMsg:
		return m.autoScroll()
	case interruptMsg:
		return m.cancel()
	case editorDoneMsg:
		return m.editorDone(msg)
	case tea.BlurMsg:
		if m.ptr.drag.region == regionTranscript {
			m.ptr.clearSelection()
		}
	case barMsg:
		m.barBeating = false
		m.barBeat = 1 - m.barBeat
	case flashMsg:
		if msg.seq == m.flashSeq {
			m.flashText, m.exitArmed = "", false
		}
	case tea.KeyPressMsg:
		return m.key(msg)
	case clipboardTextMsg:
		if msg.field != nil {
			if d := m.frontDialog(); d != nil && d.field() == msg.field {
				return d.paste(msg.text)
			}
			return nil
		}
		if m.front() == nil {
			return m.paste(msg.text)
		}
		return nil
	case tea.PasteMsg:
		if d := m.frontDialog(); d != nil {
			return d.paste(msg.Content)
		}
		return m.paste(msg.Content)
	case imagePastedMsg:
		m.rows.focus = agentFocus{}
		return m.composer.insertImage(msg.path)
	case pasteFailedMsg:
		return m.flash("paste failed")
	case candidatesMsg:
		return m.loaded(msg)
	}
	return nil
}

// syncInput reconciles what is derived from the draft after any message that
// may have changed it. The menu follows once a composer hold ends, as well as
// on a change, so it never acts on a token from before the hold.
func (m *model) syncInput(wasHeld bool) tea.Cmd {
	value := m.composer.value()
	if value != m.seen.value || m.shown != m.seen.shown || m.composer.stale() {
		m.composer.setSpans(m.c.Spans(m.shown, value), m.th)
	}
	value = m.composer.value()
	line, col := m.composer.ta.Line(), m.composer.ta.Column()
	changed := value != m.seen.value || line != m.seen.line || col != m.seen.col
	m.seen.value, m.seen.shown, m.seen.line, m.seen.col = value, m.shown, line, col
	if m.holding() || (!changed && !wasHeld) {
		return nil
	}
	return m.followMenu()
}

func (m *model) key(msg tea.KeyPressMsg) tea.Cmd {
	m.ptr.clearSelection()
	km := &m.keys
	if m.front() == nil && key.Matches(msg, km.cancel) {
		m.rows.focus = agentFocus{}
		return m.cancel()
	}
	if m.exitArmed {
		m.exitArmed, m.flashText = false, ""
	}
	switch {
	case key.Matches(msg, km.pageUp):
		m.pageFront(-1)
		return nil
	case key.Matches(msg, km.pageDown):
		m.pageFront(1)
		return nil
	}
	if front := m.front(); front != nil {
		// A key may open or close prompts, so it goes to a copy.
		h := *front
		d := h.dialog(m.width, m.th)
		d.warn = ""
		if key.Matches(msg, km.paste) {
			if f := d.field(); f != nil {
				return readClipboardText(m.clip, f)
			}
			return nil
		}
		cmd, keep := h.key(m, msg)
		if !keep {
			m.prompts = slices.DeleteFunc(m.prompts, func(x held) bool { return x.prompt == h.prompt })
		}
		return cmd
	}
	if m.rows.focus.on {
		if cmd, ok := m.agentKey(msg); ok {
			return cmd
		}
	}
	// Unconsumed, the key reaches the composer, which may bind it too.
	if m.shown == app.Main && key.Matches(msg, km.background) && m.c.Background() {
		return nil
	}
	pendingNav := m.menu.open && m.menu.pending && m.navKey(msg)
	if (m.menuHeight() > 0 || pendingNav) && !m.holding() {
		if cmd, ok := m.menuKey(msg); ok {
			return cmd
		}
	}
	switch {
	case key.Matches(msg, km.interrupt):
		m.c.Interrupt(m.shown)
		return nil
	case key.Matches(msg, km.quit) && m.composer.empty():
		return m.term.quit()
	case key.Matches(msg, km.submit):
		return m.submit()
	case key.Matches(msg, km.sendNow):
		return m.sendNow()
	case key.Matches(msg, km.toggleMode):
		m.c.ToggleMode()
		return nil
	case key.Matches(msg, km.queueEdit) && slices.ContainsFunc(m.view().queued, isPrompt) && m.composer.atTop():
		m.editQueue()
		return nil
	case key.Matches(msg, km.historyPrev) && m.composer.historyPrev():
		return nil
	case key.Matches(msg, km.historyNext) && m.composer.historyNext():
		return nil
	case key.Matches(msg, km.historyNext) && m.menuHeight() == 0 && m.composer.atBottom() && m.focusRows():
		return nil
	case key.Matches(msg, km.expandAll):
		m.holdTop(m.view().folds.toggleAll)
		return nil
	case key.Matches(msg, km.paste):
		return readClipboard(m.ctx, m.clip, m.imageDir)
	}
	return m.composer.update(msg)
}

// cancel is the cancel key and SIGINT: it clears the draft that holds a request
// back, else interrupts a running turn, else clears the draft, else takes two in
// a row to quit.
func (m *model) cancel() tea.Cmd {
	first := m.first()
	switch {
	case first != nil && first.kind.waits() && first != m.front() && !m.composer.blank():
		m.composer.reset()
		return nil
	case m.c.Interrupt(m.shown):
		return nil
	case !m.composer.empty():
		m.composer.reset()
		return nil
	case m.exitArmed:
		return m.term.quit()
	}
	m.exitArmed = true
	k := "interrupt"
	if ks := m.keys.cancel.Keys(); len(ks) > 0 {
		k = ks[0]
	}
	return m.flash(k + " again to exit")
}

// quit ends the program at the human's request.
func (t *terminalState) quit() tea.Cmd {
	t.quitting = true
	return tea.Quit
}

// barWanted reports whether the progress bar shows: the option is on and the
// session is working.
func (m *model) barWanted() bool {
	return m.terminal.Progress && m.attention().State == tea.ProgramStateWorking
}

// beat starts the progress bar's keepalive when the bar shows and none is due;
// a due tick that finds the bar gone is not followed by another.
func (m *model) beat() tea.Cmd {
	if !m.barWanted() || m.barBeating {
		return nil
	}
	m.barBeating = true
	return tea.Tick(barEvery, func(time.Time) tea.Msg { return barMsg{} })
}

// tick starts the spinner's tick when something on screen changes with time and
// none is due. Nothing else starts it.
func (m *model) tick() tea.Cmd {
	if m.spinning || !m.tickWanted() {
		return nil
	}
	m.spinning = true
	return m.spinner.Tick
}

func (m *model) spinnerFrame() string { return spinnerFrame(m.animation) }

// flash shows text as the notice for flashFor: on the status line, or with the
// key hints of the prompt in front.
func (m *model) flash(text string) tea.Cmd {
	m.flashSeq++
	m.flashText = text
	seq := m.flashSeq
	return tea.Tick(flashFor, func(time.Time) tea.Msg { return flashMsg{seq} })
}

// draft is the composer's text with pastes expanded. Only a draft that is a
// shell command is sent as one; any other is guarded against opening with "!".
func (m *model) draft() (string, []string) {
	text, images := m.composer.expanded()
	if !m.composer.bang {
		text = app.AsPrompt(text)
	}
	return text, images
}

func (m *model) submit() tea.Cmd {
	if m.composer.blank() {
		return nil
	}
	text, images := m.draft()
	_, err := m.c.Submit(m.ctx, m.shown, text, images...)
	return m.submitted(err)
}

// sendNow is submit through SendNow; an empty draft sends just the queue.
func (m *model) sendNow() tea.Cmd {
	text, images := m.draft()
	return m.submitted(m.c.SendNow(m.ctx, m.shown, text, images...))
}

// submitted clears the draft once the Controller accepts it, and keeps it on
// any refusal so it can be fixed or sent again.
func (m *model) submitted(err error) tea.Cmd {
	// The Controller records refused commands too.
	m.composer.setHistory(m.c.History())
	switch {
	case errors.Is(err, app.ErrQuit):
		return m.term.quit()
	case errors.Is(err, app.ErrShowTasks):
		m.composer.reset()
		return m.showTasks()
	case errors.Is(err, app.ErrShowUsage):
		m.composer.reset()
		return m.showUsage()
	case errors.Is(err, app.ErrCopy):
		m.composer.reset()
		return m.showCopy()
	case errors.Is(err, app.ErrOpenPlan):
		m.composer.reset()
		return m.openEditor(m.c.PlanFile())
	case err == nil:
		m.composer.reset()
	case errors.Is(err, app.ErrBusy):
		return m.flash("busy switching the session or model")
	case errors.Is(err, app.ErrLoggingIn):
		return m.flash("a login is under way")
	default:
		m.view().tr.Apply(event.Error{Err: err})
		m.relayout()
	}
	return nil
}

// editQueue moves the queued input into the composer, before the draft.
func (m *model) editQueue() {
	m.composer.restore(m.c.TakeQueued(m.shown))
	// QueueChanged follows; clearing now keeps a second press from taking again.
	m.view().queued = slices.DeleteFunc(m.view().queued, isPrompt)
}

func isPrompt(q event.Queued) bool { return q.Command == nil }

// applyBatch applies events in order and refreshes the status when one of them
// can change it.
func (m *model) applyBatch(evs eventsMsg) tea.Cmd {
	wasSince := m.activitySince
	refresh, redraw, respan := false, false, false
	dropped := 0
	pureThinking := len(evs) > 0
	for _, ev := range evs {
		_, inner := unwrap(ev)
		if _, ok := inner.(event.ThinkingDelta); !ok {
			pureThinking = false
		}
		switch inner.(type) {
		case event.SessionChanged, event.ModeChanged, event.ModelChanged, event.ToolEnd, event.TurnEnd, event.TasksChanged, event.LimitsChanged, event.ToolsChanged, event.EffortChanged, event.SideQuestionEnded, event.SessionNamed:
			refresh = true
		}
		switch inner.(type) {
		case event.SessionChanged, event.EffortChanged, event.ModelChanged:
			respan = true
		}
		if u, ok := inner.(event.Unsent); ok {
			dropped += u.Dropped
		}
		if m.commands != nil {
			m.commands.Observe(ev)
		}
		if m.apply(ev) == m.view() {
			redraw = true
		}
	}
	if refresh {
		m.status, m.agents, m.workflows = m.c.Status(), m.c.Agents(), m.c.Workflows()
	}
	if respan {
		m.composer.setSpans(m.c.Spans(m.shown, m.composer.value()), m.th)
	}
	if redraw && !pureThinking {
		m.relayout()
	}
	cmds := []tea.Cmd{m.bridge.wait()}
	if dropped > 0 {
		cmds = append(cmds, m.flash(droppedText(dropped)))
	}
	if m.activity != "" && !m.activitySince.Equal(wasSince) {
		cmds = append(cmds, tea.Tick(hintDelay, func(time.Time) tea.Msg { return hintMsg{} }))
	}
	return tea.Batch(cmds...)
}

func droppedText(n int) string {
	return "dropped " + countText(n, "queued command")
}

// unwrap is the session an event belongs to and the event itself; a bare
// event is the main session's.
func unwrap(ev event.Event) (string, event.Event) {
	if s, ok := ev.(event.Session); ok {
		return s.ID, s.Event
	}
	return app.Main, ev
}

// apply routes an event: the global ones act on the model, the rest on their
// session's view, which it returns; nil when no view changed.
func (m *model) apply(ev event.Event) *view {
	id, inner := unwrap(ev)
	switch inner.(type) {
	case event.CopyTarget, event.ReplyEnd:
		m.sweep(ev)
	default:
		m.sweep(inner)
	}
	ev = inner
	switch ev := ev.(type) {
	case event.StatusCommandResult:
		if ev.Err != nil {
			delete(m.commandOut, ev.Name)
		} else {
			m.commandOut[ev.Name] = cleanStatusOutput(ev.Output)
		}
		return nil
	case event.Changes:
		m.added, m.removed = ev.Added, ev.Removed
		return nil
	case event.SessionNamed:
		m.term.title = ev.Name
		return nil
	case event.SessionChanged:
		return m.sessionChanged(ev)
	case event.SessionClosed:
		// Only a shown view stays, for the human to read until they leave it.
		if v := m.views[ev.ID]; v != nil {
			if ev.ID == m.shown {
				v.closed = true
			} else {
				delete(m.views, ev.ID)
			}
		}
		return nil
	case event.TasksChanged, event.LimitsChanged, event.ToolsChanged, event.EffortChanged, event.ModelChanged:
		return nil
	case event.ModeChanged:
		return nil
	case event.Activity:
		if m.activity == "" && ev.Text != "" {
			m.activitySince = time.Now()
		}
		m.activity = ev.Text
		return nil
	case event.ApprovalRequested:
		m.open(promptApproval, newApprovalDialog(&ev, &m.keys, m.th))
		return nil
	case event.QuestionRequested:
		m.open(promptQuestion, newQuestionDialog(ev, &m.keys, m.th))
		return nil
	case event.PlanRequested:
		// A repeat after an edit keeps the dialog and what was typed in it.
		if !m.owned(ev) {
			m.open(promptPlan, newPlanDialog(ev, &m.keys, m.th))
			// The plan is the body of a row in the main transcript and the dialog takes
			// every key. Held back, the switch waits too, so the draft is not sent to
			// the wrong session.
			if m.shown != app.Main && !m.drafting {
				m.show(app.Main)
			}
		}
	case event.LoginRequested:
		m.open(promptLogin, newLoginDialog(ev, &m.keys, m.th))
		return nil
	case event.DirRequested:
		m.open(promptDir, newDirDialog(ev, &m.keys))
		return nil
	case event.SideQuestionAsked:
		m.open(promptBtw, newBtwDialog(ev, &m.keys))
		return nil
	case event.QuestionEnded, event.PlanEnded, event.LoginEnded, event.DirEnded, event.ApprovalEnded, event.SideQuestionEnded:
		return nil
	}
	v := m.viewOf(id)
	if v.closed {
		return nil
	}
	switch ev := ev.(type) {
	case event.QueueChanged:
		v.queued = ev.Pending
		return v
	case event.Unsent:
		if id == m.shown {
			m.composer.restore(ev.Inputs)
		} else {
			v.unsent = append(v.unsent, ev.Inputs...)
		}
		return nil
	case event.TurnStart:
		if id == app.Main {
			m.term.unseen = ""
		}
		v.busy = true
		v.turnStart = time.Now()
		v.verb = m.pickVerb()
	case event.TurnEnd:
		return m.turnEnded(v, id, ev)
	}
	v.tr.Apply(ev)
	return v
}

// sessionChanged replaces every view with a fresh main one, carrying what the
// human typed and the turn running across the switch.
func (m *model) sessionChanged(ev event.SessionChanged) *view {
	old := m.views[app.Main]
	unsent := old.unsent
	// A turn running across the switch keeps its working row.
	main := newView()
	main.busy, main.turnStart, main.verb = old.busy, old.turnStart, old.verb
	delete(m.views, app.Main)
	for _, a := range m.agents {
		if v := m.views[a.ID]; v != nil {
			unsent = append(unsent, v.unsent...)
			delete(m.views, a.ID)
		}
	}
	// m.agents is the controller's list now: a switch has already dropped its
	// subagents when an earlier batch refreshed it.
	for _, id := range slices.Sorted(maps.Keys(m.views)) {
		unsent = append(unsent, m.views[id].unsent...)
	}
	m.views, m.shown = map[string]*view{app.Main: main}, app.Main
	m.term.title = ev.Name
	m.term.unseen, m.term.ended, m.term.mainEnded = "", "", false
	m.composer.restore(unsent)
	if len(ev.History) > 0 {
		m.view().tr.Restore(ev.History)
	}
	m.ptr.clearSelection()
	m.rows.focus = agentFocus{}
	clear(m.rows.workflowSel)
	return m.view()
}

// turnEnded records the end of a turn in the session whose view v is.
func (m *model) turnEnded(v *view, id string, ev event.TurnEnd) *view {
	v.tr.Apply(ev)
	// Only a turn seen starting picked a verb; the Turn block is last.
	if v.busy {
		blocks := v.tr.Blocks()
		v.folds.verbs[blocks[len(blocks)-1].Key()] = v.verb
	}
	v.busy = false
	if id == app.Main {
		m.term.ended, m.term.mainEnded = "", true
		switch ev.Outcome.Status {
		case event.Completed:
			m.term.ended = tea.ProgramStateDone
		case event.Failed:
			m.term.ended = tea.ProgramStateError
		}
	}
	if id == m.shown {
		m.composer.restore(ev.Unsent)
	} else {
		v.unsent = append(v.unsent, ev.Unsent...)
	}
	return v
}

// holdTop applies a fold change without moving the first visible line unless
// the transcript shrinks past it.
func (m *model) holdTop(change func()) {
	top := m.top()
	change()
	m.foldAt(top, hit{})
}

// foldAt redraws after a fold change, capping scroll at top or the revealed
// fold's title. Following stops unless the view reaches the bottom.
func (m *model) foldAt(top int, reveal hit) {
	v := m.view()
	m.ptr.clearSelection()
	m.relayout()
	if reveal.kind != hitNone {
		at := slices.IndexFunc(v.lines, func(l line) bool { return l.hit == reveal })
		for ; at >= 0; at-- {
			if v.lines[at].itemStart {
				top = at
				break
			}
		}
	}
	bottom := m.maxOffset()
	v.offset = min(top, bottom)
	v.follow = v.offset == bottom
}

// relayout rebuilds the transcript's lines: the header, then each block
// that draws anything with one blank line above it. A selection, which holds
// line indices, is dropped once a line it covers changes. While a drag is
// held in the transcript the lines stay as they are and stale is set; Update
// lays out once the drag has ended.
func (m *model) relayout() {
	if m.width == 0 {
		return
	}
	if m.ptr.drag.region == regionTranscript {
		m.ptr.stale = true
		return
	}
	m.ptr.stale = false
	v := m.view()
	timing := renderTime{now: time.Now(), frame: m.spinnerFrame()}
	blocks := v.tr.Blocks()
	v.folds.settle(blocks)
	spans := func(t string) []app.Span { return m.c.PromptSpans(m.shown, t) }
	var bg string
	if ks := m.keys.background.Keys(); m.shown == app.Main && m.front() == nil && len(ks) > 0 {
		bg = ks[0]
	}
	old := v.lines
	v.lines = header(m.version, m.width, m.th)
	for _, b := range blocks {
		ls := v.cache.lines(b, v.folds.of(b), spans, bg, timing, m.width, m.th)
		if len(ls) == 0 {
			continue
		}
		v.lines = append(v.lines, blank())
		first := len(v.lines)
		v.lines = append(v.lines, ls...)
		v.lines[first].itemStart = true
	}
	if m.ptr.selIn != regionTranscript {
		return
	}
	// Only selectable text on the selected rows counts.
	from, to := m.ptr.sel.ordered()
	rows := func(ls []line) []line { return ls[min(max(from.line, 0), len(ls)):min(to.line+1, len(ls))] }
	if from.line >= len(v.lines) || !slices.EqualFunc(rows(old), rows(v.lines), sameSelectable) {
		m.ptr.clearSelection()
	}
}

// arrange computes every row height below the transcript, and the prompt's
// and queue's rows, for the state Update leaves; it is the only place they are
// computed.
// A lower-row selection is dropped once the row count changes or the
// selectable text or spans on a row it covers change.
func (m *model) arrange() {
	old, oldPane, oldPrompt := m.below, m.side, m.prompt
	wasSide, wasFloating := m.geo.side, m.geo.floating
	m.place()
	if m.ptr.drag.region == regionTranscript && m.transcriptHeight() == 0 {
		m.ptr.clearSelection()
	}
	var lines []line
	switch m.ptr.selIn {
	case regionRows:
		lines = m.below
	case regionPane:
		if m.geo.side != wasSide || len(m.side) == 0 {
			m.ptr.clearSelection()
			return
		}
		old, lines = oldPane, m.side
	case regionFloating:
		if m.geo.floating != wasFloating {
			m.ptr.clearSelection()
			return
		}
		old, lines = oldPrompt, m.prompt
	default:
		return
	}
	if len(old) != len(lines) {
		m.ptr.clearSelection()
		return
	}
	from, to := m.ptr.sel.ordered()
	for i := from.line; i <= to.line; i++ {
		if !sameSelectable(old[i], lines[i]) {
			m.ptr.clearSelection()
			return
		}
	}
}

// place hands out the terminal's rows and builds the lower rows from them. A
// part takes what it needs of what is left, in order of how little the screen
// can do without it, and the transcript takes the rest, so the rows always
// total the height.
func (m *model) place() {
	hadFloating := !m.geo.floating.Empty()
	m.geo, m.prompt, m.pending, m.below, m.side = geometry{working: -1}, nil, nil, nil, nil
	if m.width <= 0 || m.height <= 0 {
		return
	}
	room := m.height
	// take gives up to n rows; whole gives n or nothing.
	take := func(n int) int {
		n = min(n, room)
		room -= n
		return n
	}
	whole := func(n int) bool {
		if n > room {
			return false
		}
		room -= n
		return true
	}
	working, shown := m.workingText()
	d := m.frontDialog()
	if d != nil {
		d.scrollHint, d.notice = scrollHint(&m.keys), m.flashText
		m.prompt = d.lines(m.width, m.height, max(2, m.height/3), m.th)
		if d.presentation.floating() {
			w, h := d.dimensions(m.width).frameWidth, len(m.prompt)
			m.geo.floating = uv.Rect((m.width-w)/2, (m.height-h)/2, w, h)
			if !hadFloating {
				m.deselect()
				m.ptr.drag = drag{}
			}
			d = nil // a floating dialog takes no rows away from the session
		} else {
			room -= len(m.prompt)
		}
	}
	var input int
	var status, framed bool
	if d == nil {
		input = take(m.composer.height())
		status = whole(1)
		framed = whole(2)
	}
	shown = shown && whole(1)
	spacer := shown && whole(1)
	gap := whole(1)
	if d == nil {
		m.geo.menu = take(m.menu.want())
	}
	m.pendingCache.tail = nil
	m.pendingCache.backgroundable = m.front() == nil
	m.pendingCache.stoppable = m.pendingCache.backgroundable && m.shown == app.Main && !m.view().busy && (m.menuHeight() == 0 || m.holding())
	if m.queuedRunning() {
		m.pendingCache.tail = m.c.CommandOutput
	}
	timing := renderTime{now: time.Now(), frame: m.spinnerFrame()}
	budget := pendingBudget{maxContent: max(2, m.height/3), maxRows: room}
	m.pending = m.pendingCache.rows(m.view().queued, m.shown, func(t string) []app.Span { return m.c.PromptSpans(m.shown, t) }, &m.keys, timing, m.width, budget, m.th)
	room -= len(m.pending)
	var agentRows []string
	if d == nil {
		agentRows = m.agentRows(room)
		m.geo.agents = len(agentRows)
		room -= m.geo.agents
	}
	m.geo.transcript = room

	var rows []line
	if gap {
		rows = append(rows, blank())
	}
	rows = append(rows, m.pending...)
	if shown {
		m.geo.working = len(rows)
		rows = append(rows, inset(workingRow(timing.frame, working, m.width, m.th), 2))
		if spacer {
			rows = append(rows, blank())
		}
	}
	// The screen row of the shaded row that the composer and the prompt both draw first.
	top := m.geo.transcript + len(rows)
	promptAt := len(rows)
	if d != nil {
		m.geo.composerTop = top + 1
		rows = append(rows, m.prompt...)
		// The prompt's first row is the composer's top shaded row.
		for _, fa := range d.areas {
			// A secret is never selectable, so it has no area.
			if !fa.c.secret {
				fa.y += top
				m.geo.fields = append(m.geo.fields, fa)
			}
		}
	} else {
		view := m.composer.view(m.width, m.th)
		text := view[1 : len(view)-1]
		m.geo.composerTop = top
		if framed {
			m.geo.composerTop++
			rows = append(rows, plain(view[:1])...)
		}
		rows = append(rows, plain(text[:min(input, len(text))])...)
		if framed {
			rows = append(rows, plain(view[len(view)-1:])...)
		}
		rows = append(rows, plain(m.menuRows())...)
		m.geo.fields = []fieldArea{{c: &m.composer, y: m.geo.composerTop, h: input}}
	}
	if status {
		in := m.statusInput()
		if !m.geo.floating.Empty() {
			in.notice = "" // the floating dialog shows it with its hints
		}
		rows = append(rows, plain([]string{statusLine(in, m.layout, m.width, m.th)})...)
	}
	rows = append(rows, plain(agentRows)...)
	m.below = rows
	if d != nil && len(d.side.rows) > 0 {
		m.placeSide(d, top, promptAt)
	}
}

// placeSide builds m.side from m.below and d's preview beside its options,
// whose rows are those of the prompt from index start of m.below, drawn from
// screen row top.
func (m *model) placeSide(d *dialog, top, start int) {
	m.side = make([]line, len(m.below))
	for i, r := range m.below {
		m.side[i] = line{text: r.text}
	}
	for j, r := range d.side.rows {
		m.side[start+d.side.at+j].spans = r.spans
	}
	m.geo.side.y, m.geo.side.h, m.geo.side.x = top+d.side.at, len(d.side.rows), d.side.col
}

func (m *model) transcriptHeight() int { return m.geo.transcript }

// composerTop is the screen row of the composer's first text line: below the
// transcript, the queue and the busy rows, and under the blank row and the
// shaded row only when place() granted them.
func (m *model) composerTop() int { return m.geo.composerTop }

func (m *model) maxOffset() int {
	return max(0, len(m.view().lines)-m.transcriptHeight())
}

// top is the first visible transcript line. Outside a drag it is derived
// while following, so the composer growing keeps the bottom in view.
func (m *model) top() int {
	if m.ptr.drag.region == regionTranscript {
		return m.ptr.drag.top
	}
	v := m.view()
	if v.follow {
		return m.maxOffset()
	}
	return min(v.offset, m.maxOffset())
}

// scroll moves the view by n lines; reaching the bottom resumes following.
func (m *model) scroll(n int) {
	v := m.view()
	limit := m.maxOffset()
	if m.ptr.drag.region == regionTranscript {
		// The held view may lie past the bottom of lines that grew under it.
		limit = max(limit, m.ptr.drag.top)
	}
	v.offset = min(max(0, m.top()+n), limit)
	v.follow = v.offset >= m.maxOffset()
	if m.ptr.drag.region == regionTranscript {
		m.ptr.drag.top = v.offset
	}
}

// lit is the cells of each line of space r that the selection covers, to be
// reversed.
func (m *model) lit(r region) map[int][]lipgloss.Range {
	if m.ptr.selIn != r {
		return nil
	}
	lines, _ := m.space(r)
	out := map[int][]lipgloss.Range{}
	for _, p := range m.ptr.sel.pieces(lines) {
		if p.from < p.to {
			out[p.line] = append(out[p.line], lipgloss.NewRange(p.from, p.to, lipgloss.NewStyle().Reverse(true)))
		}
	}
	return out
}

// selected is line i of space r with the cells in lit reversed.
func (m *model) selected(r region, i int, lit map[int][]lipgloss.Range) string {
	lines, _ := m.space(r)
	if rs := lit[i]; len(rs) > 0 {
		return lipgloss.StyleRanges(lines[i].text, rs...)
	}
	return lines[i].text
}

func (m *model) View() tea.View {
	v := tea.View{AltScreen: true, MouseMode: tea.MouseModeCellMotion, ReportFocus: true}
	attention := m.attention()
	status := m.term.programStatus(attention)
	v.ProgramStatus = &status
	v.ProgramResume = m.programResume()
	if m.terminal.Title {
		v.WindowTitle = m.terminalTitle(attention.State)
	}
	if m.terminal.Progress && attention.State == tea.ProgramStateWorking {
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, m.barBeat)
	}
	if m.width == 0 || m.height == 0 {
		return v
	}
	lines := m.view().lines
	h, top := m.transcriptHeight(), m.top()
	rows := make([]string, 0, h+len(m.below))
	litTranscript, litBelow := m.lit(regionTranscript), m.lit(regionRows)
	if m.ptr.selIn == regionPane {
		litBelow = m.lit(regionPane)
	}
	for i := top; i < top+h; i++ {
		if i < len(lines) {
			rows = append(rows, m.selected(regionTranscript, i, litTranscript))
		} else {
			rows = append(rows, "")
		}
	}
	for i := range m.below {
		rows = append(rows, m.selected(regionRows, i, litBelow))
	}
	if !m.geo.floating.Empty() {
		m.drawFloatingDialog(rows)
	}
	v.SetContent(strings.Join(rows, "\n"))
	return v
}

// drawFloatingDialog clears a gutter around the frame without changing its
// bounds. Painting in cells clears straddling glyphs without shifting or
// restyling the rest of the row.
func (m *model) drawFloatingDialog(rows []string) {
	box := m.geo.floating
	buffer := uv.NewScreenBuffer(m.width, 1)
	buffer.Method = ansi.GraphemeWidth
	area := uv.Rect(box.Min.X, 0, box.Dx(), 1)
	gutter := uv.Rect(box.Min.X-2, 0, box.Dx()+4, 1).Intersect(buffer.Bounds())
	lit := m.lit(regionFloating)
	for y := max(0, box.Min.Y-1); y < min(len(rows), box.Max.Y+1); y++ {
		uv.NewStyledString(rows[y]).Draw(buffer, buffer.Bounds())
		buffer.ClearArea(gutter)
		if y >= box.Min.Y && y < box.Max.Y {
			uv.NewStyledString(m.selected(regionFloating, y-box.Min.Y, lit)).Draw(buffer, area)
		}
		rows[y] = buffer.Lines[0].Render()
	}
}
