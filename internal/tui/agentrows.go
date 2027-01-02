package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/transcript"
)

const (
	// maxAgentRows is the most entry rows drawn; the rest scroll behind the
	// "more" rows.
	maxAgentRows = 5
	// descriptionWidth is the most columns of a subagent's description to show.
	descriptionWidth = 36
)

// entry is one row of the agent rows: what it opens and what its segments show.
type entry struct {
	app.AgentStatus
	shells int
	// busy is whether a turn runs in this session, as its view saw it.
	busy bool
	// since is when the running turn or workflow agent started, zero before start or between turns.
	since   time.Time
	elapsed time.Duration
	// activity is the title of the tool call running in this session, "" when none.
	activity string
}

// rowLayout holds the parsed entries on each side of a row and the separator
// between them.
type rowLayout struct {
	left, right               []config.Format
	separator                 string
	usesActivity, usesElapsed bool
	usesState                 bool
}

func newRowLayout(line config.Line) rowLayout {
	layout := rowLayout{left: parseFormats(line.Left), right: parseFormats(line.Right), separator: line.Separator}
	for _, f := range slices.Concat(layout.left, layout.right) {
		names := f.Segments()
		layout.usesActivity = layout.usesActivity || slices.Contains(names, "activity")
		layout.usesElapsed = layout.usesElapsed || slices.Contains(names, "elapsed")
		layout.usesState = layout.usesState || slices.Contains(names, "state")
	}
	return layout
}

func (l rowLayout) clocked() bool { return l.usesActivity || l.usesElapsed }

// agentTitle is a subagent's or workflow's name and, cut to a width, what it was
// started for.
func agentTitle(agent, description string) string {
	name, desc := oneLine(agent), subagentDescription(description)
	if desc == "" {
		return name
	}
	return name + " › " + desc
}

func subagentDescription(description string) string {
	return cutWords(strings.Join(strings.Fields(oneLine(description)), " "), descriptionWidth)
}

// agentRowSegments formats the segments of main, subagent and workflow agent rows.
var agentRowSegments = map[string]func(entry, theme) (string, bool){
	"agent":       func(e entry, _ theme) (string, bool) { return e.Agent, e.Agent != "" },
	"description": func(e entry, _ theme) (string, bool) { return e.Description, e.Description != "" },
	"shells":      func(e entry, _ theme) (string, bool) { return countText(e.shells, "shell"), e.shells > 0 },
	"tokens":      func(e entry, _ theme) (string, bool) { return tokensText(e.ContextTokens), e.ContextTokens > 0 },
	"model":       func(e entry, _ theme) (string, bool) { return modelID(e.Model), e.Model != "" },
	"elapsed": func(e entry, _ theme) (string, bool) {
		return formatDuration(e.elapsed), !e.since.IsZero()
	},
	"state": func(e entry, _ theme) (string, bool) {
		return string(e.State), e.State != ""
	},
	"activity": func(e entry, _ theme) (string, bool) { return oneLine(e.activity), e.activity != "" },
	"id":       func(e entry, _ theme) (string, bool) { return e.ID, true },
	"effort":   func(e entry, _ theme) (string, bool) { return e.Effort, e.Effort != "" },
	"context": func(e entry, th theme) (string, bool) {
		text, ok := contextText(e.ContextTokens, e.ContextWindow)
		if nearCompaction(e.ContextTokens, e.CompactAt) {
			text = fg(th.warning).Render(text)
		}
		return text, ok
	},
	"tools": func(e entry, _ theme) (string, bool) { t := toolsText(e.ToolCalls); return t, t != "" },
	"cost":  func(e entry, _ theme) (string, bool) { t := costText(e.Cost); return t, t != "" },
}

// agentRowsState is what the model keeps for the agent and workflow rows: their
// layouts, the key focus, the window and the workflow dialogs' selections.
type agentRowsState struct {
	mainLayout          rowLayout
	subagentLayout      rowLayout
	workflowLayout      rowLayout
	workflowAgentLayout rowLayout
	// workflowSel is the number of the agent last selected in each workflow's
	// dialog.
	workflowSel map[string]int
	// focus is the agent rows' key focus.
	focus agentFocus
	// agentFrom is the index of the first entry the agent rows' window shows.
	agentFrom int
}

func (s *agentRowsState) agentLayout(id string) rowLayout {
	if id == app.Main {
		return s.mainLayout
	}
	return s.subagentLayout
}

// agentFocus is whether the agent rows have the keys and the session id of the
// entry the cursor is on. at is the cursor's last index, which finds the
// nearest entry when its own has gone.
type agentFocus struct {
	on bool
	id string
	at int
}

// cutWords cuts text to width columns, at a word boundary where there is one,
// ending in "…" when it cut.
func cutWords(text string, width int) string {
	if ansi.StringWidth(text) <= width {
		return text
	}
	cut := ansi.Truncate(text, width-1, "")
	if !strings.HasPrefix(text[len(cut):], " ") {
		if i := strings.LastIndexByte(cut, ' '); i > 0 {
			cut = cut[:i]
		}
	}
	return strings.TrimRight(cut, " ") + "…"
}

// tokensText is the context size as "22.1k tokens".
func tokensText(n int) string { return compactCount(n) + " tokens" }

// compactCount is n with one decimal and a lowercase unit: "850", "22.1k", "1.2m".
func compactCount(n int) string {
	switch {
	case n >= 999_950:
		return fmt.Sprintf("%.1fm", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return strconv.Itoa(n)
}

// entries is the agent rows' entries: main, then each subagent that is busy,
// shown or holding handed-back input. Without a subagent entry there are none.
func (m *model) entries() []entry {
	var es []entry
	for _, a := range m.agents {
		e := entry{AgentStatus: a, shells: m.status.ShellsByOwner[a.ID]}
		held := false
		if v := m.views[a.ID]; v != nil {
			if e.busy = v.busy; e.busy {
				e.since = v.turnStart
			}
			held = len(v.unsent) > 0
		}
		if a.ID != app.Main && !e.busy && !held && a.ID != m.shown {
			continue
		}
		es = append(es, e)
	}
	if len(es) < 2 {
		return nil
	}
	return es
}

// entryTicks reports whether an entry's elapsed time or activity, which is held
// back until it is due, can change with the clock.
func (m *model) entryTicks() bool {
	if !m.rows.mainLayout.clocked() && !m.rows.subagentLayout.clocked() {
		return false
	}
	return slices.ContainsFunc(m.entries(), func(e entry) bool {
		return !e.since.IsZero() && m.rows.agentLayout(e.ID).clocked()
	})
}

// tickWanted reports whether anything on screen changes with the spinner's
// ticks.
func (m *model) tickWanted() bool {
	_, working := m.workingText()
	return working || m.entryTicks() || len(m.workflows) > 0 || m.queuedRunning() || m.view().tr.Live() || m.taskReading()
}

// queuedRunning reports whether the shown view's queue holds a running user
// command, whose elapsed time and output tail change while the agent is idle.
func (m *model) queuedRunning() bool {
	return hasRunning(m.view().queued)
}

// rowTargets are the agent rows' entries and the ids of every row: the entries'
// then the running workflows'. Task ids are unique across both.
func (m *model) rowTargets() ([]entry, []string) {
	es := m.entries()
	ids := make([]string, 0, len(es)+len(m.workflows))
	for _, e := range es {
		ids = append(ids, e.ID)
	}
	for _, w := range m.workflows {
		ids = append(ids, w.ID)
	}
	return es, ids
}

// agentRows draws the entries and workflows, a window of at most maxAgentRows
// of them. The window moves only when the cursor, or without one the shown
// entry, would leave it, so rows keep their place as the cursor moves. It
// shrinks to limit lines, more rows included, and no rows draw when not even
// one fits.
func (m *model) agentRows(limit int) []string {
	es, ids := m.rowTargets()
	if len(ids) == 0 {
		return nil
	}
	at := slices.Index(ids, m.shown)
	if m.rows.focus.on {
		at = slices.Index(ids, m.rows.focus.id)
	}
	for size := min(maxAgentRows, len(ids)); size > 0; size-- {
		from := min(max(m.rows.agentFrom, 0), len(ids)-size)
		if at >= 0 {
			from = min(max(from, at-size+1), at)
		}
		to := from + size
		lines := size
		if from > 0 {
			lines++
		}
		if to < len(ids) {
			lines++
		}
		if lines > limit {
			continue
		}
		var rows []string
		if from > 0 {
			rows = append(rows, fg(m.th.dim).Render(fmt.Sprintf("  ↑ %d more", from)))
		}
		for i := from; i < to; i++ {
			if i < len(es) {
				rows = append(rows, m.agentRow(es[i]))
			} else {
				rows = append(rows, m.workflowRow(m.workflows[i-len(es)]))
			}
		}
		if to < len(ids) {
			rows = append(rows, fg(m.th.dim).Render(fmt.Sprintf("  ↓ %d more", len(ids)-to)))
		}
		m.rows.agentFrom = from
		return rows
	}
	return nil
}

// agentRow is a subagent's or main's row.
func (m *model) agentRow(e entry) string {
	glyph := "○"
	if e.ID == m.shown {
		glyph = "●"
	}
	layout := m.rows.agentLayout(e.ID)
	now := time.Now()
	if e.ID == app.Main {
		e.Agent = "main"
	} else {
		e.Agent, e.Description = oneLine(e.Agent), subagentDescription(e.Description)
	}
	if layout.usesActivity {
		e.activity = m.agentActivity(e.ID, now)
	}
	if layout.usesElapsed && !e.since.IsZero() {
		e.elapsed = now.Sub(e.since)
	}
	return m.row(e.ID, glyph, layout, func(name string) (string, bool) {
		return agentRowSegments[name](e, m.th)
	}, "agent", "description", "activity").fit(m.width)
}

func (m *model) agentActivity(id string, now time.Time) string {
	if v := m.views[id]; v != nil && !v.closed {
		title, _ := v.tr.Running(func(c transcript.Call) bool { return due(c.ActiveSince, now) })
		return title
	}
	return ""
}

// cursorStyle is the gutter of the row id and the painter of its text: plain,
// or in the accent on the cursor row. A part that carries its own colour keeps
// it.
func (m *model) cursorStyle(id string) (string, func(string) string) {
	if !m.rows.focus.on || id != m.rows.focus.id {
		return "  ", func(s string) string { return s }
	}
	return cursorMark, func(s string) string {
		if s == "" || strings.Contains(s, "\x1b") {
			return s
		}
		return fg(m.th.accent).Render(s)
	}
}

// row draws the entries of layout for the row id, indented two from the left
// edge, with lookup giving each segment's text.
func (m *model) row(id, glyph string, layout rowLayout, lookup func(string) (string, bool), shrinkable ...string) row {
	gutter, paint := m.cursorStyle(id)
	paintedLookup := func(name string) (string, bool) {
		text, ok := lookup(name)
		return paint(text), ok
	}
	return row{
		head: paint(gutter + glyph + " "), sep: paint(layout.separator),
		left:  renderEntries(layout.left, paintedLookup, paint, shrinkable...),
		right: renderEntries(layout.right, paintedLookup, paint, shrinkable...),
	}
}

// syncFocus drops the focus while a dialog is open or no rows show, and moves a
// cursor whose row has gone to the nearest remaining one.
func (m *model) syncFocus() {
	if !m.rows.focus.on {
		return
	}
	_, ids := m.rowTargets()
	if m.geo.agents == 0 || len(ids) == 0 || m.front() != nil {
		m.rows.focus = agentFocus{}
		return
	}
	i := slices.Index(ids, m.rows.focus.id)
	if i < 0 {
		i = min(m.rows.focus.at, len(ids)-1)
	}
	m.rows.focus.id, m.rows.focus.at = ids[i], i
}

// focusRows gives the rows the keys with the cursor on the first row, false
// when no rows show.
func (m *model) focusRows() bool {
	_, ids := m.rowTargets()
	if m.geo.agents == 0 || len(ids) == 0 {
		return false
	}
	m.rows.focus = agentFocus{on: true, id: ids[0]}
	return true
}

// agentKey handles a key while the rows have focus; false leaves the rows and
// lets the key be handled normally.
func (m *model) agentKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	es, ids := m.rowTargets()
	at := slices.Index(ids, m.rows.focus.id)
	if at < 0 {
		m.rows.focus = agentFocus{}
		return nil, false
	}
	km := &m.keys
	switch {
	case key.Matches(msg, km.menuDown):
		m.rows.focus.at = min(at+1, len(ids)-1)
		m.rows.focus.id = ids[m.rows.focus.at]
		return nil, true
	case key.Matches(msg, km.menuUp):
		if at == 0 {
			m.rows.focus = agentFocus{}
			return nil, true
		}
		m.rows.focus.at = at - 1
		m.rows.focus.id = ids[at-1]
		return nil, true
	case key.Matches(msg, km.submit):
		m.rows.focus.at = at
		if at < len(es) {
			m.show(ids[at])
			return nil, true
		}
		m.openWorkflow(ids[at])
		return nil, true
	case key.Matches(msg, km.stopAgent):
		if at >= len(es) {
			if err := m.c.StopTask(ids[at]); err != nil {
				m.showError(err)
			}
			return nil, true
		}
		if e := es[at]; e.ID != app.Main && e.busy && e.ID != m.shown {
			m.c.Interrupt(e.ID)
			return nil, true
		}
	case key.Matches(msg, km.menuClose), key.Matches(msg, km.interrupt):
		m.rows.focus = agentFocus{}
		return nil, true
	}
	m.rows.focus = agentFocus{}
	return nil, false
}
