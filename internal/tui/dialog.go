package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// cursorMark marks the selected row in the menu and in dialogs.
const cursorMark = "❭ "

const (
	dialogGutter = "  "
	dialogInset  = len(dialogGutter)
)

// dialogRowWidth includes the left gutter or cursor, but not the right inset.
func dialogRowWidth(screenWidth int) int { return screenWidth - dialogInset }

// dialogContentWidth excludes both insets.
func dialogContentWidth(screenWidth int) int { return dialogRowWidth(screenWidth) - dialogInset }

// option is a dialog choice; one with a field takes text, and selecting it
// focuses the field. One with no label draws its field in place of the label:
// numbered after mark, or alone and unnumbered when it is the dialog's sole
// option.
type option struct {
	label string
	field *composer
	// chosen draws the label bold; a label-less field with no mark also ends
	// with a ✔ while unselected.
	chosen bool
	// mark is drawn between a label-less field's number and the field.
	mark string
	// fieldPrefix, when set, puts the field below the detail instead of beside
	// the label, after this muted prefix.
	fieldPrefix string
	// detail is rendered for the options column minus its left gutter,
	// drawn under the label; a field below the label comes after them.
	detail []line
	// drawn, when set, is the option as rows the caller rendered for the
	// dialog row width, their first two cells blank, in place of the numbered
	// label: the last is the choice, where the cursor goes, and those before it
	// a heading. No digit picks it.
	drawn []line
}

// dialog is a choice drawn in the composer's slot. It is drawn between two
// rules; its bottom rule is the last row of its screen, so a session's status
// line is hidden while it is open.
type dialog struct {
	// head is positioned rows for the dialog row width under the top rule.
	head  []line
	title string
	body  []line // rendered for the content width; lines indents them
	// note is text, never key hints.
	note string
	// scrollHint is the first part of the hint row while the body or pane is
	// cut.
	scrollHint string
	options    []option
	sel        int
	// tail starts the body at its end and keeps it there until scrolled off it.
	tail bool
	// pane is the selected option's preview.
	pane *pane
	// hints is the dialog's own key hints, Enter's first and the way out last;
	// empty entries are dropped.
	hints []string
	// notice is the last part of the hint row, hidden while warn shows.
	notice string
	// warn is drawn in place of the hint row; the next key clears it.
	warn string
	// areas is where the last rows call drew each field, y counting from its
	// first row.
	areas []fieldArea
	// optionStarts includes the row after the last option.
	optionStarts []int
	// scroll is the offset rows windows the body or pane from.
	scroll scroller
	// side is the preview beside the options as the last lines call drew it.
	side side
}

// side is a preview beside the options, which is selected apart from them: the
// dialog's rows that hold the box, from row at, each with the preview's spans
// in place of the options' and a frame row with none. col is where the frames
// start.
type side struct {
	rows    []line
	at, col int
}

// pane is a framed preview: beside the options when list is set, else under
// them. Without lines only the column for the options is kept.
type pane struct {
	lines []line
	// width is the widest line of any option's preview and most the most lines
	// any has, so the frame keeps its width as the selection moves.
	width, most int
	// list is the options column's width, including the gutter.
	list int
}

// rows is the text of lines.
func (d *dialog) rows(width, maxRows, limit int, th theme) []string {
	return texts(d.lines(width, maxRows, limit, th))
}

// lines draws d between two rules within maxRows, never more. Below the rules:
// the head, the title, the body windowed from scroll, the note, a blank row,
// the numbered options with the cursor on sel, the pane, a blank row and the
// hint row: the scroll hint while the body or pane is cut, hints and notice,
// joined with " · ". A field shows the rows maxRows leaves after every row but
// the body's and pane's, at most limit; with none left, the selected option's
// field still shows one row and a field below an unselected label shows none,
// so it never pushes the selected row out. The body or pane takes what is left,
// at most limit.
//
// When even the fixed rows do not fit, the body and pane go first, then fields
// shrink to those rules. If the options still fit they all stay, and the rows
// left go to the head, title, note, hint row and blanks in that order. If not,
// the rows go to the selected option's first row, the head, the rest of the
// selected option, an "n of m" row, the title, note, hint row and blanks, and
// then to the options around the selected one.
//
// Each row records the cells that hold text; the gutter, cursor, rules, frame
// and padding are decoration.
func (d *dialog) lines(screenWidth, maxRows, limit int, th theme) []line {
	d.areas, d.optionStarts, d.side = nil, nil, side{}
	rule := line{text: fg(th.frame).Render(strings.Repeat("─", screenWidth))}
	switch {
	case maxRows <= 0:
		return nil
	case maxRows <= 2:
		d.scroll = scroller{}
		return slices.Repeat([]line{rule}, maxRows)
	}
	none := lipgloss.NewStyle()
	rowWidth := dialogRowWidth(screenWidth)
	s := &shape{rowWidth: rowWidth, contentWidth: dialogContentWidth(screenWidth), col: rowWidth, rule: rule, head: d.head}
	if d.pane != nil && d.pane.list > 0 {
		s.col = d.pane.list
	}
	if d.title != "" {
		s.title = hangLines(dialogGutter, none, d.title, fg(th.text).Bold(true), s.rowWidth)
	}
	s.opts = d.blocks(s.col, th)
	scroll := d.scroll
	rows, cut := d.fit(s, "", maxRows, limit, th)
	if !cut || d.scrollHint == "" {
		return rows
	}
	bare, areas, starts, scrolled, boxed := rows, d.areas, d.optionStarts, d.scroll, d.side
	d.scroll = scroll
	rows, cut = d.fit(s, d.scrollHint, maxRows, limit, th)
	if !cut {
		// The hint cost the body or pane its last row, so it would advertise
		// nothing.
		rows, d.areas, d.optionStarts, d.scroll, d.side = bare, areas, starts, scrolled, boxed
	}
	return rows
}

// shape is a dialog's title and options rendered for one width, before a
// height is applied.
type shape struct {
	rowWidth, contentWidth, col int
	rule                        line
	head                        []line
	title                       []line
	opts                        []optionBlock
}

// optionBlock is an option's rows without its field's, which go in at slot.at.
type optionBlock struct {
	rows []line
	slot fieldSlot
}

// blocks renders the options for col cells.
func (d *dialog) blocks(col int, th theme) []optionBlock {
	opts := make([]optionBlock, len(d.options))
	for i, o := range d.options {
		prefix, st := dialogGutter, fg(th.text)
		if i == d.sel {
			prefix, st = cursorMark, fg(th.accent)
		}
		if o.chosen {
			st = st.Bold(true)
		}
		or := &opts[i]
		if len(o.drawn) > 0 {
			or.rows = o.drawn
			if i == d.sel {
				or.rows = slices.Clone(o.drawn)
				last := len(or.rows) - 1
				or.rows[last].text = fg(th.accent).Render(cursorMark) + ansi.TruncateLeft(or.rows[last].text, dialogInset, "")
			}
			continue
		}
		if o.field != nil && o.label == "" {
			if len(d.options) == 1 {
				or.slot = fieldSlot{f: o.field, head: fg(th.accent).Render(prefix), indent: lipgloss.Width(prefix)}
				continue
			}
			head := fmt.Sprintf("%d. %s", i+1, o.mark)
			or.slot = fieldSlot{f: o.field, head: fg(th.accent).Render(prefix) + st.Render(head), indent: lipgloss.Width(prefix + head), selected: i == d.sel}
			if o.chosen && o.mark == "" {
				or.slot.tail = " ✔"
			}
			continue
		}
		label := fmt.Sprintf("%d. %s", i+1, o.label)
		beside := false
		if o.field != nil && o.fieldPrefix == "" {
			head := label + "  "
			indent := lipgloss.Width(prefix + head)
			if beside = fitsBeside(o.field.value(), col-indent); beside {
				or.slot = fieldSlot{f: o.field, head: fg(th.accent).Render(prefix) + st.Render(head), indent: indent}
			}
		}
		if !beside {
			or.rows = hangLines(prefix, fg(th.accent), label, st, col)
		}
		or.rows = append(or.rows, shift(o.detail, dialogInset)...)
		switch {
		case o.field == nil || beside:
		case o.fieldPrefix != "":
			or.slot = fieldSlot{f: o.field, head: dialogGutter + fg(th.muted).Render(o.fieldPrefix), indent: dialogInset + lipgloss.Width(o.fieldPrefix), at: len(or.rows)}
		default:
			or.slot = fieldSlot{f: o.field, indent: dialogInset, selected: i == d.sel, at: len(or.rows)}
		}
	}
	return opts
}

// fit draws d within maxRows, reporting whether the body or pane is cut.
func (d *dialog) fit(s *shape, scrollHint string, maxRows, limit int, th theme) ([]line, bool) {
	none := lipgloss.NewStyle()
	d.areas, d.optionStarts, d.side = nil, make([]int, 0, len(s.opts)+1), side{}
	var noteRows, footRows []line
	// gap is 1 when a blank row separates the options from the foot.
	gap := 0
	if d.note != "" {
		noteRows = hintRows(d.note, nil, "", s.rowWidth, th)
	}
	hinted := scrollHint != "" && d.warn == ""
	if d.warn != "" {
		footRows = hangLines(dialogGutter, none, d.warn, fg(th.warning), s.rowWidth)
	} else if hints := slices.DeleteFunc(slices.Concat([]string{scrollHint}, d.hints), isEmpty); len(hints) > 0 || d.notice != "" {
		footRows = hintRows("", hints, d.notice, s.rowWidth, th)
	}
	// Without options the blank row after the body already separates the foot.
	if len(footRows) > 0 && len(s.opts) > 0 {
		gap = 1
	}
	above := 1 + len(s.head) + len(s.title) + len(noteRows) + 1
	fixed := above + gap + len(footRows) + 1
	smallest, plain := fixed, 0
	for _, o := range s.opts {
		plain += len(o.rows)
		if o.slot.f != nil && (o.slot.head != "" || o.slot.selected) {
			smallest++
		}
	}
	if smallest+plain > maxRows {
		return d.squeeze(s, noteRows, footRows, gap, maxRows, th), false
	}

	all, areas, starts := d.expand(s, min(limit, maxRows-fixed-plain), th)
	if fixed+len(all) > maxRows {
		all, areas, starts = d.expand(s, 0, th)
	}
	rest := maxRows - fixed - len(all)
	if rest == 0 && gap > 0 && hinted && len(d.body) > 0 {
		ordinary := slices.DeleteFunc(slices.Clone(d.hints), isEmpty)
		if len(hintRows("", ordinary, d.notice, s.rowWidth, th)) > 1 {
			// Give the last body row priority over the gap when the footer already wraps.
			gap, rest = 0, 1
		}
	}
	var body []line
	cut, windowed := false, false
	if len(d.body) > 0 {
		// The view follows the end until it is scrolled off it.
		if d.tail && d.scroll.atEnd() {
			d.scroll.off = len(d.body)
		}
		body = shift(d.scroll.window(d.body, min(limit, rest), s.contentWidth, hinted, th), dialogInset)
		cut, windowed = d.scroll.cut(), true
	}
	first := above + len(body)
	n := len(all)
	var under, boxed []line
	if p := d.pane; p != nil && len(p.lines) > 0 {
		beside := p.list > 0
		room := min(limit, maxRows-first-n-gap-len(footRows)-1-3)
		if beside {
			room = min(limit, maxRows-first-len(footRows)-4)
		}
		box := s.contentWidth
		if beside {
			cw := p.width
			if p.most > room {
				cw = max(cw, ansi.StringWidth(elided(p.most, "earlier")))
			}
			box = min(max(cw+4, minPreviewBox), s.rowWidth-p.list-previewGap)
		}
		if room >= 1 {
			cut, windowed = len(p.lines) > room, true
			switch {
			case !beside:
				under = append([]line{blank()}, d.previewBox(p.lines, box, room, dialogInset, hinted, th)...)
			default:
				for i, b := range d.previewBox(p.lines, box, room, previewGap, hinted, th) {
					if i == len(all) {
						all = append(all, line{})
					}
					// An option row wider than the list pushes its box row right.
					at := max(p.list, ansi.StringWidth(all[i].text))
					all[i].text += strings.Repeat(" ", at-ansi.StringWidth(all[i].text)) + b.text
					b = shiftLine(b, at)
					b.text = all[i].text
					boxed = append(boxed, b)
				}
			}
		}
	}
	if !windowed {
		// A stale offset or cut would take page keys the transcript should get.
		d.scroll = scroller{}
	}
	rows := make([]line, 0, first+len(all)+len(under)+gap+len(footRows)+1)
	rows = append(append(append(append(rows, s.rule), s.head...), s.title...), body...)
	rows = append(append(rows, noteRows...), blank())
	rows = append(append(rows, all...), under...)
	if gap == 1 {
		rows = append(rows, blank())
	}
	rows = append(append(rows, footRows...), s.rule)
	for _, a := range areas {
		a.y += first
		d.areas = append(d.areas, a)
	}
	for _, at := range starts {
		d.optionStarts = append(d.optionStarts, first+at)
	}
	if len(boxed) > 0 {
		d.side = side{rows: boxed, at: first, col: d.pane.list + previewGap}
	}
	return rows, cut
}

// hintRows packs text, the key hints after it and the notice last into rows
// for rowWidth, two columns in, breaking between parts and never inside one; a
// part wider than a row is wrapped on words. All of it is dim but the key of
// each hint, written "<key> to <verb>" as binding writes it, which is muted. A
// hint holding " · " is still one hint; the notice is dim whole. The text, the
// hints and the notice are text; the two columns are not.
func hintRows(text string, hints []string, notice string, rowWidth int, th theme) []line {
	dim, muted := fg(th.dim), fg(th.muted)
	var parts []string
	if text = clean(text); text != "" {
		parts = append(parts, dim.Render(text))
	}
	for _, hint := range hints {
		hint = clean(hint)
		if k, rest, ok := strings.Cut(hint, " "); ok && strings.HasPrefix(rest, "to ") {
			parts = append(parts, muted.Render(k)+dim.Render(" "+rest))
		} else {
			parts = append(parts, dim.Render(hint))
		}
	}
	if notice = clean(notice); notice != "" {
		parts = append(parts, dim.Render(notice))
	}
	sep, w := dim.Render(" · "), max(1, rowWidth-dialogInset)
	var rows []string
	row := ""
	for _, p := range parts {
		switch {
		case row == "":
			row = p
		case lipgloss.Width(row)+lipgloss.Width(sep)+lipgloss.Width(p) <= w:
			row += sep + p
		default:
			rows = append(rows, row)
			row = p
		}
	}
	rows = append(rows, row)
	var out []line
	for _, r := range rows {
		out = append(out, shift(wrapRows(r, w), dialogInset)...)
	}
	return out
}

// binding is "<first key> to <verb>", empty when the binding has no keys.
// hintRows finds the key by this form.
func binding(b key.Binding, verb string) string {
	if ks := b.Keys(); len(ks) > 0 {
		return ks[0] + " to " + verb
	}
	return ""
}

// scrollHint is "<page up>/<page down> to scroll", empty unless both are bound.
func scrollHint(km *keyMap) string {
	if up, down := km.pageUp.Keys(), km.pageDown.Keys(); len(up) > 0 && len(down) > 0 {
		return up[0] + "/" + down[0] + " to scroll"
	}
	return ""
}

func isEmpty(s string) bool { return s == "" }

// expand is the options' rows with each field's, a field at most room rows;
// with none, only a field beside its label or selected shows, at one row. It
// also gives the field areas and where each option starts, counted from the
// first option row, the last start being the end of the options.
func (d *dialog) expand(s *shape, room int, th theme) (all []line, areas []fieldArea, starts []int) {
	plain := 0
	for _, o := range s.opts {
		plain += len(o.rows)
	}
	all, starts = make([]line, 0, plain), make([]int, 0, len(s.opts)+1)
	for _, o := range s.opts {
		starts = append(starts, len(all))
		sl := o.slot
		if sl.f == nil || (room < 1 && sl.head == "" && !sl.selected) {
			all = append(all, o.rows...)
			continue
		}
		fr := sl.rows(s.col, max(1, room), th)
		areas = append(areas, fieldArea{c: sl.f, x: sl.indent, y: len(all) + sl.at, h: len(fr)})
		all = append(append(append(all, o.rows[:sl.at]...), fr...), o.rows[sl.at:]...)
	}
	return all, areas, append(starts, len(all))
}

// previewBox is lines in a frame bw wide, a column of padding inside each
// side, with at most room rows of content, the markers of what is cut inside
// it; every row is indented by indent.
func (d *dialog) previewBox(lines []line, bw, room, indent int, hinted bool, th theme) []line {
	inner := bw - 2
	text := inner - 2
	frame, pad := fg(th.frame), strings.Repeat(" ", indent)
	bar := strings.Repeat("─", inner)
	out := []line{{text: pad + frame.Render("┌"+bar+"┐")}}
	for _, l := range d.scroll.window(lines, room, text, hinted, th) {
		if ansi.StringWidth(l.text) > text {
			l = cutPieces(l, text)[0]
		}
		row := shiftLine(l, indent+2)
		row.text = pad + frame.Render("│") + " " + l.text + strings.Repeat(" ", text-ansi.StringWidth(l.text)+1) + frame.Render("│")
		out = append(out, row)
	}
	return append(out, line{text: pad + frame.Render("└"+bar+"┘")})
}

// squeeze draws d within maxRows of 3 or more when its fixed rows do not fit.
func (d *dialog) squeeze(s *shape, noteRows, footRows []line, gap, maxRows int, th theme) []line {
	d.scroll = scroller{}
	all, areas, starts := d.expand(s, 0, th)
	room := maxRows - 2
	take := func(n int) int {
		n = min(n, room)
		room -= n
		return n
	}
	overflow := len(all) > room
	var sel, span, kept, pos int
	w := len(all)
	if overflow {
		sel, span = starts[d.sel], starts[d.sel+1]-starts[d.sel]
		// A drawn option carries the cursor on its last row, which is the row kept
		// first; the rows above it follow as room allows.
		w = take(1)
	} else {
		room -= len(all)
	}
	kh := take(len(s.head))
	if overflow {
		w += take(span - 1)
		kept = w
		if len(s.opts) > 1 {
			pos = take(1)
		}
	}
	kt, kn := take(len(s.title)), take(len(noteRows))
	// The foot is drawn whole or left out, so key hints are never cut mid-sentence.
	kf := 0
	if len(footRows) <= room {
		kf = take(len(footRows))
	}
	kb, kg := take(1), take(gap)
	start := 0
	if overflow {
		w += room
		at := sel
		if len(d.options[d.sel].drawn) > 0 {
			at = starts[d.sel+1] - kept
		}
		start = around(at, kept, w, len(all))
	}

	rows := append([]line{s.rule}, s.head[:kh]...)
	rows = append(append(rows, s.title[:kt]...), noteRows[:kn]...)
	if kb == 1 {
		rows = append(rows, blank())
	}
	first := len(rows)
	rows = append(rows, all[start:start+w]...)
	if start > 0 && w > 0 {
		// The window may begin inside a wrapped row.
		rows[first] = startsLine(rows[first])
	}
	if pos == 1 {
		rows = append(rows, inset(positionRow(d.sel, len(d.options), s.rowWidth, th), dialogInset))
	}
	if kg == 1 {
		rows = append(rows, blank())
	}
	rows = append(append(rows, footRows[:kf]...), s.rule)

	for _, a := range areas {
		if top, bottom := max(a.y, start), min(a.y+a.h, start+w); top < bottom {
			a.y, a.h = top-start+first, bottom-top
			d.areas = append(d.areas, a)
		}
	}
	for _, at := range starts[:len(starts)-1] {
		if at >= start && at < start+w {
			at += first - start
		} else {
			at = -1
		}
		d.optionStarts = append(d.optionStarts, at)
	}
	d.optionStarts = append(d.optionStarts, first+w)
	return rows
}

// around is where a window of room rows out of total starts so that the keep
// rows from row at stay in it, centred on at as far as that allows.
func around(at, keep, room, total int) int {
	return min(max(at-room/2, at+keep-room, 0), min(at, total-room))
}

// positionRow is the dim row naming item sel, counted from 0, of total, cut to
// width.
func positionRow(sel, total, width int, th theme) string {
	return fg(th.dim).Render(ansi.Truncate(dialogGutter+fmt.Sprintf("%d of %d", sel+1, total), width, ""))
}

// fitsBeside reports whether draft v fits one row of inline cells. The
// textarea wraps a row that fills its width, as it keeps a cell for the
// cursor, so this is decided here rather than by setting a trial width,
// which would move a scrolled view.
func fitsBeside(v string, inline int) bool {
	return !strings.Contains(v, "\n") && lipgloss.Width(v) < inline && inline >= 2
}

// fieldSlot is where a field's rows go among a dialog's rows: beside its
// label, which head draws, or below it when head is empty.
type fieldSlot struct {
	// at is the row of its option's rows the field's rows go in at.
	at       int
	f        *composer
	head     string
	indent   int
	selected bool
	// tail always reserves space, but only draws after bold text when unselected.
	tail string
}

// rows are the field's rows. A row with the head starts its text at the label,
// after the gutter; the others at indent.
func (s fieldSlot) rows(width, fieldMax int, th theme) []line {
	s.f.fieldStyle(th)
	s.f.ta.MaxHeight = fieldMax
	room := width - s.indent - lipgloss.Width(s.tail)
	s.f.ta.SetWidth(room)
	if s.f.secret {
		row := secretRow(s.f, room, th)
		if s.head != "" {
			return []line{{text: s.head + row}}
		}
		return []line{{text: strings.Repeat(" ", s.indent) + row}}
	}
	rows := strings.Split(s.f.ta.View(), "\n")
	if s.tail != "" && !s.selected {
		bold := fg(th.text).Bold(true)
		for i := range rows {
			rows[i] = bold.Render(strings.TrimRight(ansi.Strip(rows[i]), " "))
		}
		rows[len(rows)-1] += s.tail
	}
	out := make([]line, len(rows))
	for i := range rows {
		col := s.indent
		if i == 0 && s.head != "" {
			rows[i], col = s.head+rows[i], dialogInset
		} else {
			rows[i] = strings.Repeat(" ", s.indent) + rows[i]
		}
		out[i] = inset(rows[i], col)
	}
	return out
}

// field is the selected option's field, nil when it has none.
func (d *dialog) field() *composer {
	if len(d.options) == 0 {
		return nil
	}
	return d.options[d.sel].field
}

// key applies msg and reports whether it picks the selected option. On an
// option with a field, the menu keys leave only from the draft's edge rows and
// digits are text.
func (d *dialog) key(msg tea.KeyPressMsg, km *keyMap) (picked bool, cmd tea.Cmd) {
	if f := d.field(); f != nil {
		switch {
		case key.Matches(msg, km.submit):
			return true, nil
		case key.Matches(msg, km.menuUp) && f.atTop():
			return false, d.move(max(0, d.sel-1))
		case key.Matches(msg, km.menuDown) && f.atBottom() && d.sel < len(d.options)-1:
			return false, d.move(d.sel + 1)
		}
		return false, f.update(msg)
	}
	switch {
	case key.Matches(msg, km.menuUp):
		return false, d.move(max(0, d.sel-1))
	case key.Matches(msg, km.menuDown):
		return false, d.move(min(len(d.options)-1, d.sel+1))
	case key.Matches(msg, km.submit):
		return true, nil
	}
	if n, err := strconv.Atoi(msg.String()); err == nil && n >= 1 && n <= len(d.options) && len(d.options[n-1].drawn) == 0 {
		if d.options[n-1].field != nil {
			return false, d.move(n - 1)
		}
		d.sel = n - 1
		return true, nil
	}
	return false, nil
}

func (d *dialog) pick(f *composer) tea.Cmd {
	for i, o := range d.options {
		if o.field == f {
			return d.move(i)
		}
	}
	return nil
}

// move selects option i, moving the focus to its field.
func (d *dialog) move(i int) tea.Cmd {
	if i == d.sel {
		return nil
	}
	if f := d.field(); f != nil {
		f.ta.ClearSelection()
		f.ta.Blur()
	}
	d.sel = i
	if f := d.field(); f != nil {
		return f.ta.Focus()
	}
	return nil
}

// paste goes to the selected option's field only; a blurred textarea would
// ignore the insertion and the paste would collapse the whole draft.
func (d *dialog) paste(text string) tea.Cmd {
	if f := d.field(); f != nil {
		return f.paste(newlines.Replace(text))
	}
	return nil
}

// text is the selected option's draft as sent, "" without a field.
func (d *dialog) text() string {
	if f := d.field(); f != nil {
		text, _ := f.expanded()
		return text
	}
	return ""
}

// scroller is the offset into rows that do not all fit their dialog.
type scroller struct {
	// off is the first row shown, visible the rows of content the last window
	// gave a cut body and below the rows it left out under it; last is the
	// offset the last window left.
	off, visible, below, last int
}

// cut reports whether the last window left rows out.
func (s *scroller) cut() bool { return s.off > 0 || s.below > 0 }

// atEnd reports that nothing is below the last window and it has not been
// scrolled up since.
func (s *scroller) atEnd() bool { return s.below == 0 && s.off >= s.last }

// page moves the offset n pages, a page being the rows of content the last
// window gave.
func (s *scroller) page(n int) { s.off += n * s.visible }

// window is lines within room rows from the offset, with markers for rows
// left out above and below. With a paging hint, at least one row goes to
// content instead of a marker. The first row of cut content starts a line.
func (s *scroller) window(lines []line, room, width int, hinted bool, th theme) []line {
	defer func() { s.last = s.off }()
	s.below = 0
	if room < 1 {
		s.off, s.visible = 0, 0
		return nil
	}
	if len(lines) <= room {
		s.off, s.visible = 0, len(lines)
		return lines
	}
	s.visible = max(1, room-2)
	s.off = min(max(0, s.off), len(lines)-max(1, room-1))
	content := room
	earlier := s.off > 0 && (!hinted || room > 1)
	if earlier {
		content--
	}
	if s.off+content < len(lines) && (!hinted || content > 1) {
		content--
	}
	content = max(0, content)
	s.below = len(lines) - s.off - content
	var rows []line
	if earlier {
		rows = append(rows, plain([]string{ansi.Truncate(fg(th.dim).Render(elided(s.off, "earlier")), width, "")})...)
	}
	first := len(rows)
	rows = append(rows, lines[s.off:s.off+content]...)
	if s.off > 0 && content > 0 {
		rows[first] = startsLine(rows[first])
	}
	if s.below > 0 && len(rows) < room {
		rows = append(rows, plain([]string{ansi.Truncate(fg(th.dim).Render(elided(s.below, "more")), width, "")})...)
	}
	return rows
}

// startsLine is r as a row that starts a line; r is left as it was, being
// shared with the cache of the prompt that drew it.
func startsLine(r line) line {
	if len(r.spans) > 0 {
		r.spans = slices.Clone(r.spans)
		r.spans[0].join = joinLine
	}
	return r
}

func elided(n int, what string) string {
	if n == 1 {
		return "… 1 " + what + " line"
	}
	return fmt.Sprintf("… %d %s lines", n, what)
}
