package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/transcript"
)

const (
	// maxAgentRows is the most entry rows drawn; the rest scroll behind the
	// "more" rows.
	maxAgentRows = 5
	// descriptionWidth is the columns of a subagent's description the agent
	// segment shows.
	descriptionWidth = 36
)

// entry is one row of the agent rows: what it opens and what its segments show.
type entry struct {
	app.AgentStatus
	// busy is whether a turn runs in the subagent, as its view saw it.
	busy bool
	// since is when the subagent's running turn started, zero when none runs.
	since time.Time
	// activity is the title of the tool call running in the subagent, "" when none.
	activity string
}

// rowLayout holds the parsed entries on each side of a row and the separator
// between them.
type rowLayout struct {
	left, right []config.Format
	separator   string
}

func newRowLayout(line config.Line) rowLayout {
	return rowLayout{left: parseFormats(line.Left), right: parseFormats(line.Right), separator: line.Separator}
}

// agentTitle is a subagent's or workflow's name and, cut to a width, what it was
// started for.
func agentTitle(agent, description string) string {
	name, desc := oneLine(agent), strings.Join(strings.Fields(oneLine(description)), " ")
	if desc == "" {
		return name
	}
	return name + " › " + cutWords(desc, descriptionWidth)
}

// subagentSegment renders one part of a subagent row; false draws nothing.
type subagentSegment func(entry, theme) (string, bool)

// subagentSegments is keyed by the config's subagent segment names.
var subagentSegments = map[string]subagentSegment{
	"agent": func(e entry, _ theme) (string, bool) {
		return agentTitle(e.Agent, e.Description), true
	},
	"tokens": func(e entry, _ theme) (string, bool) { return tokensText(e.ContextTokens), e.ContextTokens > 0 },
	"model":  func(e entry, _ theme) (string, bool) { return modelID(e.Model), e.Model != "" },
	"elapsed": func(e entry, _ theme) (string, bool) {
		return formatDuration(time.Since(e.since)), !e.since.IsZero()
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
	subagentLayout rowLayout
	workflowLayout rowLayout
	// usesActivity and usesElapsed report whether the subagent row shows those segments.
	usesActivity, usesElapsed bool
	// workflowSel is the number of the agent last selected in each workflow's
	// dialog.
	workflowSel map[string]int
	// focus is the agent rows' key focus.
	focus agentFocus
	// agentFrom is the index of the first entry the agent rows' window shows.
	agentFrom int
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
	now := time.Now()
	for _, a := range m.agents {
		if a.ID == app.Main {
			es = append(es, entry{AgentStatus: a})
			continue
		}
		e := entry{AgentStatus: a}
		held := false
		if v := m.views[a.ID]; v != nil {
			if e.busy = v.busy; e.busy {
				e.since = v.turnStart
			}
			if m.rows.usesActivity {
				e.activity, _ = v.tr.Running(func(c transcript.Call) bool { return due(c.ActiveSince, now) })
			}
			held = len(v.unsent) > 0
		}
		if !e.busy && !held && a.ID != m.shown {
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
	if !m.rows.usesElapsed && !m.rows.usesActivity {
		return false
	}
	return slices.ContainsFunc(m.entries(), func(e entry) bool { return !e.since.IsZero() })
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
	if e.ID == app.Main {
		gutter, paint := m.cursorStyle(e.ID)
		return ansi.Truncate(paint(gutter+glyph+" main"), m.width, "")
	}
	return m.row(e.ID, glyph, m.rows.subagentLayout, func(name string) (string, bool) {
		return subagentSegments[name](e, m.th)
	}).fit(m.width)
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

// row is a row's entries drawn under a layout, before they are fitted to a
// width.
type row struct {
	head  string
	left  []string
	sep   string
	right string
}

// row draws the entries of layout for the row id, indented two from the left
// edge, with lookup giving each segment's text.
func (m *model) row(id, glyph string, layout rowLayout, lookup func(string) (string, bool)) row {
	gutter, paint := m.cursorStyle(id)
	paintedLookup := func(name string) (string, bool) {
		text, ok := lookup(name)
		return paint(text), ok
	}
	render := func(fs []config.Format) []string { return renderEntries(fs, paintedLookup, paint) }
	r := row{head: paint(gutter + glyph + " "), left: render(layout.left), sep: paint(layout.separator)}
	if parts := render(layout.right); len(parts) > 0 {
		r.right = strings.Join(parts, r.sep) + "  "
	}
	return r
}

// leftOf is the head and the first n left entries.
func (r row) leftOf(n int) string { return r.head + strings.Join(r.left[:n], r.sep) }

// used is the columns the row takes with its first n left entries and, when it
// has a right side, the gap before it.
func (r row) used(n int) int {
	w := lipgloss.Width(r.leftOf(n)) + lipgloss.Width(r.right)
	if r.right != "" {
		w++
	}
	return w
}

// count is how many left entries fit width, which is none when not even the
// first does.
func (r row) count(width int) int {
	n := len(r.left)
	for ; n > 0 && r.used(n) > width; n-- {
	}
	return n
}

// fit draws the row in width columns: left entries that do not fit are dropped
// from their right end, then the row is truncated.
func (r row) fit(width int) string {
	left := r.leftOf(r.count(width))
	gap := max(1, width-lipgloss.Width(left)-lipgloss.Width(r.right))
	if r.right == "" {
		gap = 0
	}
	return ansi.Truncate(left+strings.Repeat(" ", gap)+r.right, width, "")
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
