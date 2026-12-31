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
	paneBorders  = 2 // top and bottom rows of a preview frame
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

// dialog fits content and key hints between two edges.
type dialog struct {
	presentation dialogPresentation
	// head is positioned rows under the top rule. A receipt centers unpadded
	// head rows; a leading row without spans is an optional logo.
	head    []line
	headGap bool // optional spacer after the head
	title   string
	body    []line // rendered for the content width; lines indents them
	// bodyBreaks are the rows before which a group may have a gap. A compact
	// body, when supplied, replaces the full one before rows are scrolled out.
	bodyBreaks  []int
	compactBody struct {
		rows   []line
		breaks []int
	}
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

type dialogPresentation int

const (
	inlinePresentation dialogPresentation = iota
	receiptPresentation
)

const (
	wideReceipt     = 50
	maxReceiptWidth = 60
)

func (p dialogPresentation) floating() bool { return p == receiptPresentation }

type dialogDimensions struct {
	frameWidth, rowWidth, contentWidth, bodyInset int
}

func (d *dialog) dimensions(screenWidth int) dialogDimensions {
	width, extra := screenWidth, 0
	if d.presentation == receiptPresentation {
		// Hold the frame width while the outer margin gains a cell on each side.
		width = min(maxReceiptWidth, max(screenWidth-2, min(screenWidth, wideReceipt-2)))
		// Add at most one cell of padding per additional cell of frame width.
		extra = min(4, max(0, width-wideReceipt))
	}
	return dialogDimensions{
		frameWidth: width, rowWidth: dialogRowWidth(width),
		contentWidth: dialogContentWidth(width) - extra, bodyInset: dialogInset + extra/2,
	}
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

// lines draws d between two rules within maxRows. The body and pane each get
// at least one content row when they fit, before any field gets extra rows.
// Gaps and the whole footer yield to that minimum. When the fixed rows still
// do not fit, squeeze keeps the selected control and active field first, then
// makes room for content before the remaining rows.
//
// Each row records the cells that hold text; the gutter, cursor, rules, frame
// and padding are decoration.
func (d *dialog) lines(screenWidth, maxRows, limit int, th theme) []line {
	d.areas, d.optionStarts, d.side = nil, nil, side{}
	if maxRows <= 0 {
		return nil
	}
	dims := d.dimensions(screenWidth)
	width := dims.frameWidth
	frame := fg(th.frame)
	var top, bottom line
	var edge string
	if d.presentation == receiptPresentation {
		frame = frame.Faint(true)
		tear := func(pair string) line {
			return line{text: frame.Render(ansi.Truncate(strings.Repeat(pair, (width+1)/2), width, ""))}
		}
		top, bottom = tear("╱╲"), tear("╲╱")
		if width >= wideReceipt {
			edge = frame.Render("│")
		}
		if limit > 0 {
			limit = maxRows
		}
	} else {
		top = line{text: frame.Render(strings.Repeat("─", width))}
		bottom = top
	}
	if maxRows <= 2 {
		d.scroll = scroller{}
		return []line{top, bottom}[:maxRows]
	}
	none := lipgloss.NewStyle()
	s := &shape{
		dialogDimensions: dims, col: dims.rowWidth,
		top: top, bottom: bottom, head: d.head, edge: edge,
	}
	if d.presentation == receiptPresentation {
		s.head = make([]line, len(d.head))
		for i, row := range d.head {
			s.head[i] = centerDialogRow(row, 0, width)
		}
	}
	if d.pane != nil && d.pane.list > 0 {
		s.col = d.pane.list
	}
	if d.title != "" {
		s.title = hangLines(dialogGutter, none, d.title, fg(th.text).Bold(true), s.rowWidth)
	}
	s.opts = d.blocks(s.col, th)
	scroll := d.scroll
	rows, cut := d.fit(s, "", maxRows, limit, th)
	if cut && d.scrollHint != "" && d.warn == "" {
		bare, areas, starts, scrolled, boxed := rows, d.areas, d.optionStarts, d.scroll, d.side
		d.scroll = scroll
		rows, cut = d.fit(s, d.scrollHint, maxRows, limit, th)
		if !cut {
			// The hint did not fit with the scrollable content.
			rows, d.areas, d.optionStarts, d.scroll, d.side = bare, areas, starts, scrolled, boxed
		}
	}
	return rows
}

// centerDialogRow centers a positioned row, replacing its left gutter.
func centerDialogRow(row line, gutter, width int) line {
	w := lipgloss.Width(row.text) - gutter
	pad := (width - w) / 2
	row.text = strings.Repeat(" ", pad) + row.text[gutter:]
	return shiftLine(row, pad-gutter)
}

func (d *dialog) finish(rows, foot []line, s *shape, edgePad bool) []line {
	if d.presentation == inlinePresentation {
		return append(append(rows, foot...), s.bottom)
	}
	width := s.frameWidth
	for _, row := range foot {
		rows = append(rows, centerDialogRow(row, dialogInset, width))
	}
	if edgePad {
		rows = append(rows, line{spacer: true})
	}
	if s.edge != "" {
		for i := 1; i < len(rows); i++ {
			inner := strings.TrimPrefix(rows[i].text, " ")
			rows[i].text = s.edge + inner + strings.Repeat(" ", width-2-lipgloss.Width(inner)) + s.edge
		}
	}
	return append(rows, s.bottom)
}

// shape is a dialog's title and options rendered for one width, before a
// height is applied.
type shape struct {
	dialogDimensions
	col         int
	edge        string // receipt sides, absent on narrow screens
	top, bottom line
	head        []line
	title       []line
	opts        []optionBlock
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

// fit draws d within maxRows, reporting whether content is cut and the
// scroll hint, if requested, fits with it.
func (d *dialog) fit(s *shape, scrollHint string, maxRows, limit int, th theme) ([]line, bool) {
	d.areas, d.optionStarts, d.side = nil, make([]int, 0, len(s.opts)+1), side{}
	var noteRows, footRows []line
	if d.note != "" {
		noteRows = hintRows(d.note, nil, "", s.rowWidth, th)
	}
	if d.warn != "" {
		footRows = hangLines(dialogGutter, lipgloss.NewStyle(), d.warn, fg(th.warning), s.rowWidth)
	} else if hints := slices.DeleteFunc(slices.Concat([]string{scrollHint}, d.hints), isEmpty); len(hints) > 0 || d.notice != "" {
		footRows = hintRows("", hints, d.notice, s.rowWidth, th)
	}
	bodyMin, paneMin := d.contentMinimum(limit)
	under := paneMin > 0 && d.pane.list == 0
	var headGap, paneGap, footGap int
	optionGap := d.optionGap()
	receipt := d.presentation == receiptPresentation
	if !receipt && d.headGap {
		headGap = 1
	}
	if under {
		paneGap = 1
	}
	// Inline dialogs without options already have a blank row after the body.
	if !receipt && len(footRows) > 0 && len(s.opts) > 0 {
		footGap = 1
	}
	fixed := 2 + len(s.title) + len(noteRows) + len(footRows) + headGap + optionGap + paneGap + footGap
	plain, optsMin := 0, 0
	for _, o := range s.opts {
		plain += len(o.rows)
		if o.slot.f != nil && (o.slot.head != "" || o.slot.selected) {
			optsMin++
		}
	}
	optsMin += plain
	controls := optsMin + d.pane.extraRows(optsMin, paneMin)
	head := d.fitHead(s.head, maxRows-fixed-controls, limit)
	fixed += len(head)
	need := bodyMin + controls
	if bodyMin+paneMin > 0 {
		for _, gap := range []*int{&footGap, &optionGap, &headGap, &paneGap} {
			if fixed+need <= maxRows {
				break
			}
			fixed -= *gap
			*gap = 0
		}
	}
	if fixed+need > maxRows {
		if fixed+need-len(footRows) > maxRows || bodyMin+paneMin == 0 {
			return d.squeeze(s, head, noteRows, footRows, maxRows, limit, scrollHint != "", th)
		}
		if scrollHint != "" {
			return nil, false
		}
		fixed -= len(footRows)
		footRows = nil
	}

	room := maxRows - fixed - bodyMin
	if under {
		room -= paneMin
	}
	all, areas, starts := d.expand(s, min(limit, room-plain), th)
	if len(all) > room {
		all, areas, starts = d.expand(s, 0, th)
	}
	bodyRoom := maxRows - fixed - len(all) - d.pane.extraRows(len(all), paneMin)
	body, breaks := d.bodyRows(s, min(limit, bodyRoom), th)
	paneRoom := maxRows - fixed - len(body) - paneBorders
	if under {
		paneRoom -= len(all)
	}
	paneRoom = min(limit, paneRoom)
	frame := 0
	if paneMin > 0 && paneRoom > 0 {
		frame = paneBorders + min(paneRoom, len(d.pane.lines))
	}

	size := fixed + len(body) + len(all) + d.pane.extraRows(len(all), frame)
	edgePad := false
	if receipt {
		// Decoration gets only the space left after fitting the content.
		space := maxRows - size
		if space > 0 && len(head) > 0 && len(body) > 0 {
			headGap = 1
			space--
		}
		if space > 0 && len(body) > 0 && len(footRows) > 0 {
			footGap = 1
			space--
		}
		breaks = breaks[:min(len(breaks), space)]
		edgePad = space-len(breaks) >= 2
		size += headGap + footGap
		if edgePad {
			size += 2
		}
	}
	rows := make([]line, 0, size+len(breaks))
	rows = append(rows, s.top)
	if edgePad {
		rows = append(rows, line{spacer: true})
	}
	rows = append(rows, head...)
	gap := line{spacer: true}
	if !receipt && headGap+footGap > 0 {
		gap = blank()
	}
	if headGap == 1 {
		rows = append(rows, gap)
	}
	rows = append(rows, s.title...)
	start := 0
	for _, at := range breaks {
		rows = append(append(rows, body[start:at]...), line{spacer: true})
		start = at
	}
	rows = append(append(rows, body[start:]...), noteRows...)
	if optionGap == 1 {
		rows = append(rows, blank())
	}
	first := len(rows)
	if len(body) == 0 && (paneMin == 0 || paneRoom < 1) {
		d.scroll = scroller{}
	}
	rows = d.withPane(s, rows, all, paneRoom, paneGap == 1, th)
	d.placeOptions(areas, starts, first, 0, len(all))
	if footGap == 1 {
		rows = append(rows, gap)
	}
	return d.finish(rows, footRows, s, edgePad), d.scroll.cut()
}

// fitHead keeps the receipt logo only if the head and body fit together,
// using the compact body if needed.
func (d *dialog) fitHead(head []line, room, limit int) []line {
	if d.presentation != receiptPresentation || len(head) == 0 || len(head[0].spans) > 0 {
		return head
	}
	body := 0
	if limit > 0 {
		body = len(d.body)
		if d.compactBody.rows != nil {
			body = min(body, len(d.compactBody.rows))
		}
	}
	if len(head)+body > room {
		return head[1:]
	}
	return head
}

func (d *dialog) optionGap() int {
	if d.presentation == receiptPresentation {
		return 0
	}
	return 1
}

// contentMinimum is the cost of one body row and one framed preview row.
func (d *dialog) contentMinimum(limit int) (body, frame int) {
	if limit > 0 && len(d.body) > 0 {
		body = 1
	}
	if limit > 0 && d.pane != nil && len(d.pane.lines) > 0 {
		frame = paneBorders + 1
	}
	return body, frame
}

// extraRows is the part of the frame not already paid for by the options.
func (p *pane) extraRows(options, frame int) int {
	if frame > 0 && p.list > 0 {
		return max(0, frame-options)
	}
	return frame
}

func (d *dialog) bodyRows(s *shape, room int, th theme) (rows []line, breaks []int) {
	if len(d.body) == 0 || room < 1 {
		return nil, nil
	}
	body, breaks := d.body, d.bodyBreaks
	if len(body) > room && d.compactBody.rows != nil {
		body, breaks = d.compactBody.rows, d.compactBody.breaks
	}
	if len(body) > room {
		breaks = nil
	}
	var omitted int
	if room <= 2 && len(body) > room && body[0].spacer && !body[1].spacer {
		// A leading spacer shares the viewport unless it would be its only content.
		omitted = 1
	}
	body = body[omitted:]
	scroll := &d.scroll
	follow := d.tail && scroll.atEnd()
	if delta := scroll.omitted - omitted; delta != 0 {
		// Keep the top pinned and translate scrolled offsets into this window's rows.
		if scroll.off > 0 {
			scroll.off += delta
		}
		if scroll.last > 0 {
			scroll.last += delta
		}
		scroll.omitted = omitted
	}
	if follow {
		scroll.off = len(body)
	}
	return shift(scroll.window(body, room, s.contentWidth, th), s.bodyInset), breaks
}

// withPane appends options and any preview, sharing rows in the beside layout.
func (d *dialog) withPane(s *shape, rows, all []line, room int, gap bool, th theme) []line {
	p := d.pane
	if p == nil || len(p.lines) == 0 || room < 1 {
		return append(rows, all...)
	}
	if p.list == 0 {
		rows = append(rows, all...)
		if gap {
			rows = append(rows, blank())
		}
		return append(rows, d.previewBox(p.lines, s.contentWidth, room, dialogInset, th)...)
	}
	cw := p.width
	if p.most > room {
		cw = max(cw, ansi.StringWidth(elided(p.most, "earlier")))
	}
	box := min(max(cw+4, minPreviewBox), s.rowWidth-p.list-previewGap)
	first := len(rows)
	rows = append(rows, all...)
	boxed := d.previewBox(p.lines, box, room, previewGap, th)
	for i, b := range boxed {
		y := first + i
		if y == len(rows) {
			rows = append(rows, line{})
		}
		// An option row wider than the list pushes its box row right.
		w := ansi.StringWidth(rows[y].text)
		at := max(p.list, w)
		rows[y].text += strings.Repeat(" ", at-w) + b.text
		b = shiftLine(b, at)
		b.text = rows[y].text
		boxed[i] = b
	}
	d.side = side{rows: boxed, at: first, col: p.list + previewGap}
	return rows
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
func (d *dialog) previewBox(lines []line, bw, room, indent int, th theme) []line {
	inner := bw - 2
	text := inner - 2
	frame, pad := fg(th.frame), strings.Repeat(" ", indent)
	bar := strings.Repeat("─", inner)
	out := []line{{text: pad + frame.Render("┌"+bar+"┐")}}
	for _, l := range d.scroll.window(lines, room, text, th) {
		if ansi.StringWidth(l.text) > text {
			l = cutPieces(l, text)[0]
		}
		row := shiftLine(l, indent+2)
		row.text = pad + frame.Render("│") + " " + l.text + strings.Repeat(" ", text-ansi.StringWidth(l.text)+1) + frame.Render("│")
		out = append(out, row)
	}
	return append(out, line{text: pad + frame.Render("└"+bar+"┘")})
}

// squeeze keeps the selected control and its editable row even when the
// options have to be windowed. Content gets the next claim on the height.
func (d *dialog) squeeze(s *shape, head, noteRows, footRows []line, maxRows, limit int, hint bool, th theme) ([]line, bool) {
	all, areas, starts := d.expand(s, 0, th)
	room := maxRows - 2
	body, frame := d.contentMinimum(limit)
	var sel, span, primary, fieldRow int
	field := -1
	if len(all) > 0 {
		sel, span = starts[d.sel], starts[d.sel+1]-starts[d.sel]
		primary = 1
		if active := d.field(); active != nil && room > 1 {
			for i, a := range areas {
				if a.c == active && a.y > sel {
					primary, field, fieldRow = 2, i, a.y
					break
				}
			}
		}
	}
	if body > room-primary {
		body = 0
	}
	if d.pane.extraRows(primary, frame) > room-primary-body {
		frame = 0
	}
	if field >= 0 {
		// Keep the label and the editable row; detail between them may yield.
		throughField := fieldRow - sel + 1
		drop := max(0, throughField+body+d.pane.extraRows(throughField, frame)-room)
		if drop > 0 {
			all = slices.Delete(all, fieldRow-drop, fieldRow)
			span -= drop
			for i := field; i < len(areas); i++ {
				areas[i].y -= drop
			}
			for i := d.sel + 1; i < len(starts); i++ {
				starts[i] -= drop
			}
		}
		primary = throughField - drop
	}
	var beside int
	if frame > 0 && d.pane.list > 0 {
		beside = frame
	}
	w := len(all)
	overflow := w+body+d.pane.extraRows(w, frame) > room
	if overflow {
		w = primary
	}
	room -= w + body + d.pane.extraRows(w, frame)
	take := func(n int) int {
		n = min(n, room)
		room -= n
		return n
	}
	kh := take(len(head))
	var kept, pos int
	if overflow {
		shared := min(span-w, max(0, beside-w))
		w += shared + take(span-w-shared)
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
	if hint && kf == 0 {
		return nil, false
	}
	kb, kg := take(d.optionGap()), 0
	if kf > 0 && len(s.opts) > 0 {
		kg = take(1)
	}
	start := 0
	if overflow {
		w = min(len(all), w+room+max(0, beside-w))
		at := sel
		if len(d.options[d.sel].drawn) > 0 {
			// Drawn options carry the cursor on their last row, below any heading.
			at = starts[d.sel+1] - kept
		}
		start = around(at, kept, w, len(all))
	}

	rows := append([]line{s.top}, head[:kh]...)
	rows = append(rows, s.title[:kt]...)
	bodyRows, _ := d.bodyRows(s, body, th)
	rows = append(append(rows, bodyRows...), noteRows[:kn]...)
	if kb == 1 {
		rows = append(rows, blank())
	}
	first := len(rows)
	if start > 0 && w > 0 {
		// The window may begin inside a wrapped row.
		all[start] = startsLine(all[start])
	}
	if len(bodyRows) == 0 && frame == 0 {
		d.scroll = scroller{}
	}
	rows = d.withPane(s, rows, all[start:start+w], frame-paneBorders, false, th)
	if pos == 1 {
		rows = append(rows, inset(positionRow(d.sel, len(d.options), s.rowWidth, th), dialogInset))
	}
	if kg == 1 {
		rows = append(rows, blank())
	}
	d.placeOptions(areas, starts, first, start, w)
	return d.finish(rows, footRows[:kf], s, false), d.scroll.cut()
}

// placeOptions offsets option geometry by the first visible row and clips it
// to the option window, independent of any preview sharing its rows.
func (d *dialog) placeOptions(areas []fieldArea, starts []int, first, start, w int) {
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
	omitted                   int // leading spacer rows not in the last body window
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
// left out above and below. At least one row goes to content before markers.
// The first row of cut content starts a line.
func (s *scroller) window(lines []line, room, width int, th theme) []line {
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
	up := s.off < s.last
	end := len(lines) - max(1, room-1)
	s.off = min(max(0, s.off), end)
	contentAt := func(off int) int {
		content := room
		if off > 0 && room > 1 {
			content--
		}
		if off+content < len(lines) && content > 1 {
			content--
		}
		return content
	}
	content := contentAt(s.off)
	if content == 1 && s.off > 0 && s.off < end &&
		lines[s.off].spacer && !lines[s.off-1].spacer && !lines[s.off+1].spacer {
		// A spacer alone yields in the direction of travel, forward on resize.
		if up {
			s.off--
		} else {
			s.off++
		}
		content = contentAt(s.off)
	}
	s.below = len(lines) - s.off - content
	var rows []line
	if s.off > 0 && room > 1 {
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
