package tui

import (
	"log/slog"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
)

const (
	wheelStep = 3
	// autoScrollEvery is how often a drag held at a transcript edge scrolls
	// one line.
	autoScrollEvery = 50 * time.Millisecond
)

// autoScrollMsg is a tick of a drag held at a transcript edge.
type autoScrollMsg struct{}

// region is where a drag began; it keeps the drag until release.
type region int

const (
	regionNone region = iota
	regionTranscript
	// regionRows is the rows below the transcript, selected by their spans.
	regionRows
	// regionPane is a dialog's preview beside its options, which keeps its own
	// selection.
	regionPane
	// regionFloating is a floating dialog's rows, selected by their spans.
	regionFloating
	// regionField is an editable text area, which keeps its own selection.
	regionField
)

// drag is the left press being held.
type drag struct {
	region region
	field  *composer
	// at is the press, which a single click acts on at release.
	at    tea.Mouse
	press point
	count int
	hit   hit
	// unit is what the press selected; a drag extends from it.
	unit  selection
	moved bool
	// x is the pointer's last column and y its last screen row in the transcript; edge is -1 or 1
	// while it is held at the transcript's top or bottom row, else 0.
	x, y, edge int
	// top holds the first visible transcript line until the drag ends.
	top int
}

// pointer is the mouse's state: the drag held, the selection it makes and the
// clicks that count toward a word or line.
type pointer struct {
	// sel is the selection in the space selIn names, drawn in reverse video.
	sel    selection
	selIn  region
	drag   drag
	clicks clicks
	// ticking is set while an autoScrollMsg is due, so one chain runs at a
	// time.
	ticking bool
	// stale is set when relayout was held back by a drag in the transcript.
	stale bool
}

// clearSelection also discards the transcript or lower-row drag's
// coordinates. A pending auto-scroll tick will stop when it finds no
// transcript drag.
func (p *pointer) clearSelection() {
	p.sel, p.selIn = selection{}, regionNone
	if p.drag.region == regionTranscript || p.drag.region == regionRows || p.drag.region == regionPane || p.drag.region == regionFloating {
		p.drag = drag{}
	}
}

// deselect clears every selection, the text areas' included, so only one is
// ever live.
func (m *model) deselect() {
	m.ptr.clearSelection()
	m.composer.ta.ClearSelection()
	if d := m.frontDialog(); d != nil {
		for _, o := range d.options {
			if o.field != nil {
				o.field.ta.ClearSelection()
			}
		}
	}
}

// space is the lines a selection in r indexes, and shift, which takes a line
// index to its screen row.
func (m *model) space(r region) (lines []line, shift int) {
	switch r {
	case regionRows:
		return m.below, m.geo.transcript
	case regionPane:
		return m.side, m.geo.transcript
	case regionFloating:
		return m.prompt, m.geo.floating.Min.Y
	}
	return m.view().lines, -m.top()
}

// area is where field c is drawn, if it is on screen.
func (m *model) area(c *composer) (fieldArea, bool) {
	for _, a := range m.geo.fields {
		if a.c == c {
			return a, true
		}
	}
	return fieldArea{}, false
}

func (m *model) mouse(msg tea.MouseMsg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		return m.press(msg.Mouse())
	case tea.MouseMotionMsg:
		return m.motion(msg.Mouse())
	case tea.MouseReleaseMsg:
		return m.release()
	case tea.MouseWheelMsg:
		var delta int
		switch msg.Button {
		case tea.MouseWheelUp:
			delta = -wheelStep
		case tea.MouseWheelDown:
			delta = wheelStep
		default:
			return nil
		}
		if box := m.geo.floating; !box.Empty() {
			if uv.Pos(msg.X, msg.Y).In(box) {
				m.scrollFront(m.frontDialog(), delta, false)
			}
			return nil
		}
		if msg.Y >= m.geo.composerTop-1 && msg.Y < m.geo.composerTop-1+len(m.prompt) && m.scrollFront(m.frontDialog(), delta, false) {
			return nil
		}
		top := m.top()
		m.scroll(delta)
		if m.top() != top && m.ptr.drag.region == regionTranscript {
			switch {
			case m.ptr.drag.count == 1 && !m.ptr.drag.moved:
				m.ptr.drag.hit = hit{}
			case m.ptr.drag.moved:
				m.extend(min(max(0, m.ptr.drag.y), m.transcriptHeight()-1))
			}
		}
	}
	return nil
}

// press starts a drag. A floating dialog takes presses only within its bounds;
// otherwise a preview takes the press first, then a field, then the session
// rows. A double click selects a word and a triple click its line; in a field
// that is the logical line across soft wraps.
func (m *model) press(mo tea.Mouse) tea.Cmd {
	box := m.geo.floating
	floating := !box.Empty()
	if floating && !uv.Pos(mo.X, mo.Y).In(box) {
		return nil
	}
	displayed := m.foldHit(mo)
	m.deselect()
	m.ptr.drag = drag{}
	if m.ptr.stale {
		m.relayout()
	}
	if mo.Button != tea.MouseLeft {
		return nil
	}
	n := m.ptr.clicks.press(time.Now(), mo.X, mo.Y)
	s := m.geo.side
	inSide := mo.Y >= s.y && mo.Y < s.y+s.h && mo.X >= s.x
	for _, a := range m.geo.fields {
		if !floating && !inSide && mo.Y >= a.y && mo.Y < a.y+a.h && mo.X >= a.x {
			if a.c == &m.composer {
				m.rows.focus = agentFocus{}
			}
			var cmd tea.Cmd
			if d := m.frontDialog(); d != nil {
				cmd = d.pick(a.c)
			}
			m.ptr.drag = drag{region: regionField, field: a.c}
			a.c.press(mo.X-a.x, mo.Y-a.y, n)
			return cmd
		}
	}
	r, x := regionTranscript, mo.X
	switch {
	case floating:
		r, x = regionFloating, x-box.Min.X
	case inSide:
		r = regionPane
	case mo.Y >= m.geo.transcript:
		r = regionRows
	}
	lines, shift := m.space(r)
	if mo.Y < 0 || (r != regionTranscript && mo.Y-shift >= len(lines)) {
		return nil
	}
	p := point{line: mo.Y - shift, col: x}
	unit := unitAt(lines, p, n)
	m.ptr.sel, m.ptr.selIn = unit, r
	h := m.foldHit(mo)
	if h != displayed {
		h = hit{}
	}
	m.ptr.drag = drag{region: r, at: mo, press: p, count: n, hit: h, unit: unit, x: x, y: mo.Y, top: m.top()}
	return nil
}

// holding reports a drag held in the composer; the menu holds still until the
// button is released.
func (m *model) holding() bool {
	return m.ptr.drag.region == regionField && m.ptr.drag.field == &m.composer
}

// motion extends the drag in the region it began in. In the transcript, the
// lower rows, preview or floating dialog the pointer is clamped to them; holding it on
// the transcript's top or bottom row scrolls.
func (m *model) motion(mo tea.Mouse) tea.Cmd {
	switch m.ptr.drag.region {
	case regionTranscript:
		h := m.transcriptHeight()
		m.ptr.drag.x, m.ptr.drag.y = max(0, mo.X), mo.Y
		m.extend(min(max(0, mo.Y), h-1))
		switch {
		case mo.Y <= 0:
			m.ptr.drag.edge = -1
		case mo.Y >= h-1:
			m.ptr.drag.edge = 1
		default:
			m.ptr.drag.edge = 0
		}
		if m.ptr.drag.edge != 0 && !m.ptr.ticking {
			return m.ptr.armAutoScroll()
		}
	case regionRows:
		m.ptr.drag.x = max(0, mo.X)
		m.extend(min(max(m.geo.transcript, mo.Y), m.geo.transcript+len(m.below)-1))
	case regionPane:
		m.ptr.drag.x = max(0, mo.X)
		s := m.geo.side
		m.extend(min(max(s.y, mo.Y), s.y+s.h-1))
	case regionFloating:
		box := m.geo.floating
		m.ptr.drag.x = min(max(0, mo.X-box.Min.X), box.Dx())
		m.extend(min(max(box.Min.Y, mo.Y), box.Max.Y-1))
	case regionField:
		a, ok := m.area(m.ptr.drag.field)
		if !ok {
			m.ptr.drag = drag{}
			return nil
		}
		a.c.drag(mo.X-a.x, mo.Y-a.y)
	}
	return nil
}

// extend stretches the selection to the drag's column on screen row y, by
// the unit the press selected: characters, words or lines.
func (m *model) extend(y int) {
	lines, shift := m.space(m.ptr.selIn)
	p := point{line: y - shift, col: m.ptr.drag.x}
	m.ptr.sel = stretch(m.ptr.drag.unit, unitAt(lines, p, m.ptr.drag.count))
	if p != m.ptr.drag.press {
		m.ptr.drag.moved = true
	}
}

func (p *pointer) armAutoScroll() tea.Cmd {
	p.ticking = true
	return tea.Tick(autoScrollEvery, func(time.Time) tea.Msg { return autoScrollMsg{} })
}

// autoScroll scrolls one line toward the edge the drag is held at and moves
// the selection's head onto the line revealed. The chain stops once the drag
// ends, leaves the edge or cannot scroll further.
func (m *model) autoScroll() tea.Cmd {
	m.ptr.ticking = false
	if m.ptr.drag.region != regionTranscript || m.ptr.drag.edge == 0 {
		return nil
	}
	top := m.top()
	m.scroll(m.ptr.drag.edge)
	if m.top() == top {
		return nil
	}
	y := 0
	if m.ptr.drag.edge > 0 {
		y = m.transcriptHeight() - 1
	}
	m.extend(y)
	return m.ptr.armAutoScroll()
}

// release ends the drag. A single click that never moved toggles the fold
// under it in the transcript and only clears below it; any other drag copies
// what it selected, a field's only while the field is on screen.
func (m *model) release() tea.Cmd {
	d := m.ptr.drag
	if d.region == regionTranscript && d.count == 1 && !d.moved && d.at.Y < m.transcriptHeight() && d.hit.kind != hitNone && !m.view().folds.all {
		var reveal hit
		if m.view().folds.click(d.hit) && m.canReveal(d) {
			reveal = d.hit
		}
		m.foldAt(d.top, reveal)
		return nil
	}
	m.ptr.drag = drag{}
	switch d.region {
	case regionTranscript:
		if d.count == 1 && !d.moved {
			m.ptr.clearSelection()
			return nil
		}
		if m.ptr.sel.empty() {
			return nil
		}
		return m.copy(m.ptr.sel.text(m.view().lines))
	case regionRows, regionPane, regionFloating:
		if d.count == 1 && !d.moved {
			m.ptr.clearSelection()
			return nil
		}
		if m.ptr.sel.empty() {
			return nil
		}
		lines, _ := m.space(d.region)
		return m.copy(m.ptr.sel.text(lines))
	case regionField:
		if _, ok := m.area(d.field); !ok {
			return nil
		}
		if text, ok := d.field.release(); ok {
			return m.copy(text)
		}
	}
	return nil
}

// canReveal checks the held view: only the final item with a visible title
// can move the top, and only while following.
func (m *model) canReveal(d drag) bool {
	v := m.view()
	startsItem := func(l line) bool { return l.itemStart }
	return v.follow &&
		!slices.ContainsFunc(v.lines[d.press.line+1:], startsItem) &&
		slices.ContainsFunc(v.lines[d.top:d.press.line+1], startsItem)
}

// copy puts text on the clipboard both through the terminal (OSC 52, which
// reaches the local machine over SSH and tmux) and through the system
// clipboard, for terminals that ignore OSC 52.
func (m *model) copy(text string) tea.Cmd {
	if text == "" {
		return nil
	}
	clip := m.clip
	write := func() tea.Msg {
		if err := clip.WriteText(text); err != nil {
			slog.Warn("failed to copy to the system clipboard", "err", err)
		}
		return nil
	}
	return tea.Batch(tea.Batch(tea.SetClipboard(text), write), m.flash("copied"))
}

// foldHit identifies the fold displayed at the pointer.
func (m *model) foldHit(mo tea.Mouse) hit {
	if mo.Button != tea.MouseLeft || mo.Y < 0 || mo.Y >= m.transcriptHeight() || !m.geo.floating.Empty() {
		return hit{}
	}
	i := m.top() + mo.Y
	if i >= len(m.view().lines) {
		return hit{}
	}
	return m.view().lines[i].hit
}
