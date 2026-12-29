package tui

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/tool"
)

const (
	// barCells is the width of a workflow's progress bar.
	barCells = 16
	// descriptionFloor is the width reserved for a long workflow description
	// before the footer drops an entry or the dialog stacks the header.
	descriptionFloor = 12
)

// progressBar is the workflow's calls as barCells cells, stacked done, failed,
// running and queued; the ends are proportional to the counts.
func progressBar(s app.WorkflowStatus, th theme) string {
	n := workflowCalls(s)
	if n == 0 {
		return fg(th.dim).Render(strings.Repeat("▱", barCells))
	}
	var b strings.Builder
	cum, drawn := 0, 0
	for _, seg := range []struct {
		n     int
		glyph string
		c     color.Color
	}{{s.Done, "▰", th.success}, {s.Failed, "▰", th.error}, {s.Running, "▰", th.accent}, {s.Queued, "▱", th.dim}} {
		cum += seg.n
		end := cum * barCells / n
		if end > drawn {
			b.WriteString(fg(seg.c).Render(strings.Repeat(seg.glyph, end-drawn)))
			drawn = end
		}
	}
	return b.String()
}

// workflowCalls is all the workflow's calls, whatever their state.
func workflowCalls(s app.WorkflowStatus) int {
	return s.Done + s.Failed + s.Running + s.Queued
}

// failedSuffix is " · 1 failed", empty when none did.
func failedSuffix(failed int) string {
	if failed == 0 {
		return ""
	}
	return fmt.Sprintf(" · %d failed", failed)
}

// progressText is "5/9", done of all calls.
func progressText(s app.WorkflowStatus) string {
	return fmt.Sprintf("%d/%d", s.Done, workflowCalls(s))
}

// workflowCounts is "5/9", done of all calls, and " · 1 failed" when any call
// ended without completing.
func workflowCounts(s app.WorkflowStatus) string {
	return progressText(s) + failedSuffix(s.Failed)
}

// workflowSegment renders one part of a workflow row; false draws nothing.
type workflowSegment func(app.WorkflowStatus, theme) (string, bool)

// workflowSegments is keyed by the config's workflow segment names.
var workflowSegments = map[string]workflowSegment{
	"description": func(w app.WorkflowStatus, _ theme) (string, bool) { return oneLine(w.Description), true },
	"bar":         func(w app.WorkflowStatus, th theme) (string, bool) { return progressBar(w, th), true },
	"progress":    func(w app.WorkflowStatus, _ theme) (string, bool) { return progressText(w), true },
	"failed": func(w app.WorkflowStatus, _ theme) (string, bool) {
		return fmt.Sprintf("%d failed", w.Failed), w.Failed > 0
	},
	"phase": func(w app.WorkflowStatus, _ theme) (string, bool) { return oneLine(w.Phase), w.Phase != "" },
	"elapsed": func(w app.WorkflowStatus, _ theme) (string, bool) {
		return formatDuration(time.Since(w.Started)), true
	},
	"id": func(w app.WorkflowStatus, _ theme) (string, bool) { return w.ID, true },
}

// workflowRow is a running workflow's agent row. The description is whole when
// the row fits. Otherwise it takes the room the other entries leave, at least
// descriptionFloor, and only an entry that does not fit beside those columns is
// dropped; the description then takes back the room that frees.
func (m *model) workflowRow(w app.WorkflowStatus) string {
	desc := oneLine(w.Description)
	draw := func(descWidth int) row {
		return m.row(w.ID, "○", m.rows.workflowLayout, func(name string) (string, bool) {
			if name == "description" {
				return cut(desc, descWidth), true
			}
			return workflowSegments[name](w, m.th)
		})
	}
	whole := draw(lipgloss.Width(desc))
	if whole.used(len(whole.left)) <= m.width {
		return whole.fit(m.width)
	}
	floored := draw(descriptionFloor)
	_, n := floored.fitLeft(m.width)
	if n == 0 && floored.used(n) > m.width {
		return floored.fit(m.width)
	}
	// A cut ends in "…" unless it is the whole description. Nothing before "…"
	// joins it and what follows joins it the same way at every width, so among
	// those cuts a wider one never makes a narrower row and they are searched.
	// The whole description can join the literal after it into one grapheme
	// cluster and make a narrower row than a cut does, so it is measured on its
	// own; a cut that comes back whole draws this same row.
	if whole.used(n) <= m.width {
		return whole.fit(m.width)
	}
	// No cut wider than the terminal fits a row, so the search runs over the
	// description cut two columns past the terminal: that cut stands in for the
	// one a character shorter, itself too wide for the row, and a draw then
	// costs the terminal's width, not the description's. When that cut is no
	// wider than the terminal, because the description is short or
	// ansi.Truncate counted it wider than lipgloss.Width measures it, the
	// description stays whole.
	lo, hi, best := descriptionFloor, lipgloss.Width(desc)-1, floored
	if short := cut(desc, m.width+2); lipgloss.Width(short) > m.width {
		desc, hi = short, min(hi, m.width+2)
	}
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if r := draw(mid); r.used(n) <= m.width {
			lo, best = mid, r
		} else {
			hi = mid - 1
		}
	}
	return best.fit(m.width)
}

// workflowDialog is the progress dialog of one workflow run, drawn in the
// composer's slot: its agents grouped by phase, or while watching one agent
// only the key hint, its transcript showing in the rows above.
type workflowDialog struct {
	m  *model
	d  *dialog
	id string
	// stale is set when an event may have changed the run; the next dialog call
	// reads it again.
	stale  bool
	run    app.WorkflowStatus
	agents []app.WorkflowAgent
	// order is the index in agents of each option; options' drawn rows are
	// subslices of rows.
	order         []int
	rows          []line
	running       []runningAgentRow
	head          [2]line
	headerElapsed time.Duration
	cache         map[int]drawnAgent
	width         int
	th            theme
	frame         string
	// nextElapsed is the first elapsed-second boundary of the run or a live agent.
	nextElapsed time.Time

	watching bool
	// prev is the view shown before watching began.
	prev string
	// hint is the dialog shown while watching, and watchWhat the watched
	// agent's agentWhat.
	hint      *dialog
	watchWhat string
	// watchID is the watched agent's session.
	watchID string
}

// runningAgentRow locates a running agent and its row shared by an option.
type runningAgentRow struct{ agent, row int }

// drawnAgent keeps a row for the agent's state, elapsed seconds and frame.
type drawnAgent struct {
	a       app.WorkflowAgent
	elapsed time.Duration
	frame   string
	row     line
}

// openWorkflow opens the progress dialog of run id on the agent last selected
// in it; false when the Controller does not know the run.
func (m *model) openWorkflow(id string) bool {
	run, agents, ok := m.c.Workflow(id)
	if !ok {
		return false
	}
	w := &workflowDialog{
		m: m, d: &dialog{}, id: id, run: run, agents: agents,
		cache: map[int]drawnAgent{}, hint: &dialog{},
	}
	m.open(promptWorkflow, w)
	return true
}

func (w *workflowDialog) dialog(width int, th theme) *dialog {
	if w.watching {
		w.hint.note = cut("watching "+w.watchWhat, dialogContentWidth(width))
		return w.hint
	}
	w.sync(width, th)
	w.d.hints = w.foot()
	return w.d
}

// read takes a new snapshot of the run.
func (w *workflowDialog) read() {
	w.stale = false
	run, agents, ok := w.m.c.Workflow(w.id)
	if !ok {
		return
	}
	w.run, w.agents = run, agents
}

// findAgent is the index of call n in agents, -1 when there is none.
func findAgent(agents []app.WorkflowAgent, n int) int {
	return slices.IndexFunc(agents, func(a app.WorkflowAgent) bool { return a.N == n })
}

// sync rebuilds the options only for a fresh snapshot or a width or theme change.
func (w *workflowDialog) sync(width int, th theme) {
	resized := width != w.width || th != w.th
	if !resized && !w.stale {
		if len(w.running) > 0 || !w.nextElapsed.IsZero() {
			w.refreshLive(time.Now(), w.m.spinnerFrame())
		}
		return
	}
	if resized {
		clear(w.cache)
		w.width, w.th = width, th
	}
	if w.stale {
		w.read()
	}
	w.frame = w.m.spinnerFrame()
	w.build(time.Now())
}

// liveElapsed measures from the exact start and records when to check again.
func (w *workflowDialog) liveElapsed(now, start time.Time) time.Duration {
	elapsed := max(0, now.Sub(start)).Truncate(time.Second)
	next := start.Add(elapsed + time.Second)
	if w.nextElapsed.IsZero() || next.Before(w.nextElapsed) {
		w.nextElapsed = next
	}
	return elapsed
}

// refreshLive replaces only changed agent rows, in the backing array shared
// with the options. The run's elapsed time can advance without running agents.
func (w *workflowDialog) refreshLive(now time.Time, frame string) {
	due := !w.nextElapsed.IsZero() && !now.Before(w.nextElapsed)
	if !due && (frame == w.frame || len(w.running) == 0) {
		return
	}
	w.frame = frame
	if due {
		w.nextElapsed = time.Time{}
		if w.run.Ended.IsZero() {
			if elapsed := w.liveElapsed(now, w.run.Started); elapsed != w.headerElapsed {
				w.header(elapsed)
			}
		}
	}
	for _, pos := range w.running {
		a := w.agents[pos.agent]
		c := w.cache[a.N]
		elapsed := c.elapsed
		if due && !a.Started.IsZero() {
			elapsed = w.liveElapsed(now, a.Started)
		}
		if c.frame != frame || c.elapsed != elapsed {
			c.frame, c.elapsed, c.row = frame, elapsed, w.drawAgent(a, elapsed)
			w.cache[a.N], w.rows[pos.row] = c, c.row
		}
	}
}

// build draws the header and the agents' rows that changed, and groups them:
// agents with no phase, then each phase in the order of its first agent.
func (w *workflowDialog) build(now time.Time) {
	w.nextElapsed = time.Time{}
	type group struct {
		phase string
		idx   []int
		done  int
	}
	var phases []*group
	byPhase := map[string]*group{}
	var plain []int
	for i, a := range w.agents {
		running := a.State == tool.TaskRunning
		var elapsed time.Duration
		if !a.Started.IsZero() {
			if running {
				elapsed = w.liveElapsed(now, a.Started)
			} else {
				elapsed = max(0, a.Ended.Sub(a.Started))
			}
		}
		if c, ok := w.cache[a.N]; !ok || c.a != a || (running && (c.elapsed != elapsed || c.frame != w.frame)) {
			w.cache[a.N] = drawnAgent{a: a, elapsed: elapsed, frame: w.frame, row: w.drawAgent(a, elapsed)}
		}
		if a.Phase == "" {
			plain = append(plain, i)
			continue
		}
		g := byPhase[a.Phase]
		if g == nil {
			g = &group{phase: a.Phase}
			byPhase[a.Phase], phases = g, append(phases, g)
		}
		g.idx = append(g.idx, i)
		if a.State == tool.TaskCompleted {
			g.done++
		}
	}

	w.rows, w.order, w.running = w.rows[:0], w.order[:0], w.running[:0]
	var starts []int
	add := func(i int, heading string) {
		starts = append(starts, len(w.rows))
		if heading != "" {
			w.rows = append(w.rows, inset(heading, dialogInset))
		}
		a := w.agents[i]
		if a.State == tool.TaskRunning {
			w.running = append(w.running, runningAgentRow{agent: i, row: len(w.rows)})
		}
		w.rows = append(w.rows, w.cache[a.N].row)
		w.order = append(w.order, i)
	}
	for _, i := range plain {
		add(i, "")
	}
	for _, g := range phases {
		for j, i := range g.idx {
			heading := ""
			if j == 0 {
				heading = w.heading(g.phase, g.done, len(g.idx))
			}
			add(i, heading)
		}
	}
	d := w.d
	d.options = slices.Grow(d.options[:0], len(w.order))[:len(w.order)]
	for j := range d.options {
		end := len(w.rows)
		if j+1 < len(starts) {
			end = starts[j+1]
		}
		d.options[j] = option{drawn: w.rows[starts[j]:end:end]}
	}
	d.sel = 0
	sel := w.m.rows.workflowSel[w.id]
	if j := slices.IndexFunc(w.order, func(i int) bool { return w.agents[i].N == sel }); j >= 0 {
		d.sel = j
	}
	if len(w.order) > 0 {
		w.m.rows.workflowSel[w.id] = w.agents[w.order[d.sel]].N
	}
	var elapsed time.Duration
	if w.run.Ended.IsZero() {
		elapsed = w.liveElapsed(now, w.run.Started)
	} else {
		elapsed = max(0, w.run.Ended.Sub(w.run.Started))
	}
	w.header(elapsed)
}

// header draws the title with the bar, counts, outcome and elapsed time beside
// it when they fit, or below it otherwise.
func (w *workflowDialog) header(elapsed time.Duration) {
	const title, sep, commonClock = "Workflow › ", " · ", "59m 59s"
	w.headerElapsed = elapsed
	run := w.run
	desc, clock := oneLine(run.Description), formatDuration(elapsed)
	text := fg(w.th.text)
	counts, separator := text.Render(workflowCounts(run)), text.Render(sep)
	summary := counts
	if run.State == tool.TaskFailed || run.State == tool.TaskStopped {
		_, word := taskTone(run.State).styles(w.th)
		summary += separator + word.Render(string(run.State))
	}
	clockPart := separator + text.Render(clock)
	progress := progressBar(run, w.th) + "  " + summary + clockPart

	// Leave room for counts to change within this total, the longest outcome,
	// and common clock formats, so the header does not jump on ordinary ticks.
	total := workflowCalls(run)
	reserved := barCells + 2 + 2*len(strconv.Itoa(total)) + 1 + ansi.StringWidth(failedSuffix(total)) +
		2*ansi.StringWidth(sep) + max(len(tool.TaskFailed), len(tool.TaskStopped)) + max(len(commonClock), len(clock))
	rowWidth := dialogRowWidth(w.width)
	room := dialogContentWidth(w.width) - ansi.StringWidth(title) - minFlushGap
	if room-reserved >= min(ansi.StringWidth(desc), descriptionFloor) {
		left := inset(dialogGutter+text.Bold(true).Render(title+cut(desc, room-ansi.StringWidth(progress))), dialogInset)
		if row, ok := flushRight(left, progress, rowWidth); ok {
			w.head[0], w.d.head = row, w.head[:1]
			return
		}
	}
	clockWidth := len(clock)
	if run.Ended.IsZero() {
		clockWidth = max(clockWidth, len(commonClock))
	}
	summaryWidth := dialogInset + ansi.StringWidth(summary)
	fullWidth := summaryWidth + ansi.StringWidth(sep) + clockWidth
	stacked := counts
	switch {
	case fullWidth+barCells+2 <= rowWidth:
		stacked = progress
	case fullWidth <= rowWidth:
		stacked = summary + clockPart
	case summaryWidth <= rowWidth:
		stacked = summary
	}
	w.head[0] = inset(dialogGutter+text.Bold(true).Render(cut(title+desc, dialogContentWidth(w.width))), dialogInset)
	w.head[1] = inset(ansi.Truncate(dialogGutter+stacked, rowWidth, ""), dialogInset)
	w.d.head = w.head[:]
}

func (w *workflowDialog) heading(phase string, done, total int) string {
	suffix := fmt.Sprintf(" · %d/%d", done, total)
	name := cut(oneLine(phase), dialogContentWidth(w.width)-ansi.StringWidth(suffix))
	row := dialogGutter + fg(w.th.text).Bold(true).Render(name) + fg(w.th.muted).Render(suffix)
	return ansi.Truncate(row, dialogRowWidth(w.width), "…")
}

// agentWhat is what agent a is: "reviewer › label", or "reviewer #3" without a label.
func agentWhat(a app.WorkflowAgent) string {
	name := cmp.Or(oneLine(a.Agent), "agent")
	if label := oneLine(a.Description); label != "" {
		return name + " › " + label
	}
	return name + " #" + strconv.Itoa(a.N)
}

// stateBullet is the bullet of a list row in the colour of state, a spinner
// frame while it runs.
func stateBullet(state tool.TaskStatus, frame string, th theme) string {
	t := taskTone(state)
	bullet, _ := t.styles(th)
	return bullet.Render(t.marker("•", frame))
}

// drawAgent is agent a's row: its bullet in the colour of its state, what it
// is, and flush right its state, elapsed time and context.
func (w *workflowDialog) drawAgent(a app.WorkflowAgent, elapsed time.Duration) line {
	indent := dialogInset
	if a.Phase != "" {
		indent = 4
	}
	what := agentWhat(a)
	var meta []string
	if a.State != tool.TaskRunning && a.State != tool.TaskCompleted {
		meta = append(meta, string(a.State))
	}
	if !a.Started.IsZero() {
		meta = append(meta, formatDuration(elapsed))
	}
	if a.ContextTokens > 0 {
		meta = append(meta, compactCount(a.ContextTokens))
	}
	lead := strings.Repeat(" ", indent) + stateBullet(a.State, w.frame, w.th) + " "
	return stateRow(lead, what, strings.Join(meta, " · "), dialogRowWidth(w.width), w.th)
}

// selected is the selected agent, false without agents.
func (w *workflowDialog) selected() (app.WorkflowAgent, bool) {
	if len(w.order) == 0 {
		return app.WorkflowAgent{}, false
	}
	return w.agents[w.order[w.d.sel]], true
}

func (w *workflowDialog) foot() []string {
	km := &w.m.keys
	var parts []string
	a, ok := w.selected()
	if ok {
		parts = append(parts, binding(km.submit, "view"))
	}
	if ok && (a.State == tool.TaskRunning || a.State == app.WorkflowQueued) {
		parts = append(parts, binding(km.stopAgent, "stop agent"))
	}
	return append(parts, binding(km.dismiss, "close"))
}

// key goes to the list: dismiss closes it, the stop key stops the selected
// agent while it is queued or running, and Enter shows the agent. Watching, only
// dismiss, which returns to the list, and the expand-all key act.
func (w *workflowDialog) key(m *model, msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if w.watching {
		switch {
		case key.Matches(msg, m.keys.dismiss):
			w.leave(m)
			return nil, true
		case key.Matches(msg, m.keys.expandAll):
			m.holdTop(m.view().folds.toggleAll)
		}
		return nil, true
	}
	a, ok := w.selected()
	switch {
	case key.Matches(msg, m.keys.dismiss):
		return nil, false
	case !ok:
		return nil, true
	case key.Matches(msg, m.keys.stopAgent):
		if a.State == tool.TaskRunning || a.State == app.WorkflowQueued {
			m.c.StopWorkflowAgent(w.id, a.N)
		}
		return nil, true
	}
	picked, cmd := w.d.key(msg, &m.keys)
	a, _ = w.selected()
	m.rows.workflowSel[w.id] = a.N
	if picked {
		return w.watchSelected(m), true
	}
	return cmd, true
}

// watchSelected shows the selected agent's transcript, read again for its
// current state: the live view of a running agent, a restored one of an ended
// agent. An agent that never opened a session flashes why.
func (w *workflowDialog) watchSelected(m *model) tea.Cmd {
	w.read()
	w.stale = true
	i := findAgent(w.agents, m.rows.workflowSel[w.id])
	if i < 0 {
		return nil
	}
	a := w.agents[i]
	switch {
	case a.ID == "" && a.State == tool.TaskStopped:
		return m.flash("stopped before it started")
	case a.ID == "":
		return m.flash(cmp.Or(a.Reason, "not started yet"))
	case a.State == tool.TaskRunning:
		m.viewOf(a.ID)
	default:
		events, err := m.c.WorkflowHistory(w.id, a.N)
		if err != nil {
			m.showError(err)
			return nil
		}
		v := newView()
		v.tr.Restore(events)
		v.closed = true
		m.views[a.ID] = v
	}
	w.watching, w.prev = true, m.shown
	w.watchWhat = agentWhat(a)
	w.watchID = a.ID
	w.hint.hints = []string{binding(m.keys.dismiss, "go back")}
	m.show(a.ID)
	return nil
}

// leave ends watching: the view shown before comes back, and the watched one
// goes if its session had closed.
func (w *workflowDialog) leave(m *model) {
	id := w.watchID
	w.watching, w.stale, w.watchID = false, true, ""
	m.show(w.prev)
	if v := m.views[id]; v != nil && v.closed {
		delete(m.views, id)
	}
}

// seen has a change of session close the dialog. A change of the run has it
// read the run again, and a plan, which the model shows in the main view, ends
// watching.
func (w *workflowDialog) seen(m *model, msg tea.Msg) bool {
	switch msg.(type) {
	case event.SessionChanged:
		return false
	case event.TasksChanged, event.ToolEnd, event.TurnEnd:
		w.stale = true
	case event.PlanRequested:
		if w.watching {
			w.leave(m)
		}
	}
	return true
}
