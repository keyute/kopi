package tui

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// multiClick is how soon a press on the same cell must follow the previous
// one to count as a double or triple click.
const multiClick = 400 * time.Millisecond

// point is a place in the text. In the transcript it is an index into
// the shown view's lines and a cell column; indices rather than screen rows keep a
// selection on its text while the view scrolls. In the lower rows it is an
// index into model.below and a cell column, in a dialog's preview beside its
// options an index into model.side. In a floating dialog it is a row and
// column relative to the dialog's bounds. In the composer it is a logical
// line and a rune index into it.
type point struct{ line, col int }

func (p point) before(q point) bool {
	if p.line != q.line {
		return p.line < q.line
	}
	return p.col < q.col
}

// selection is the transcript's or the lower rows' text from anchor to head,
// half-open in cells: the cell at the later point is not included. It is empty
// when they are equal.
type selection struct{ anchor, head point }

func (s selection) ordered() (from, to point) {
	if s.head.before(s.anchor) {
		return s.head, s.anchor
	}
	return s.anchor, s.head
}

func (s selection) empty() bool { return s.anchor == s.head }

// sameSelectable compares the cells that can be copied and how they join,
// ignoring styling and decoration outside the spans.
func sameSelectable(a, b line) bool {
	if !slices.Equal(a.spans, b.spans) {
		return false
	}
	if len(a.spans) == 0 || a.text == b.text {
		return true
	}
	x, y := ansi.Strip(a.text), ansi.Strip(b.text)
	for _, sp := range a.spans {
		if ansi.Cut(x, sp.from, sp.to) != ansi.Cut(y, sp.from, sp.to) {
			return false
		}
	}
	return true
}

// stretch is the selection of a drag that began on unit (the word or line a
// double or triple press took, else the pressed point) and is now over under,
// the same kind of unit at the pointer: both whole, anchored at unit's far
// end. Both are ordered, anchor no later than head.
func stretch(unit, under selection) selection {
	if under.anchor.before(unit.anchor) {
		return selection{anchor: unit.head, head: under.anchor}
	}
	if unit.head.before(under.head) {
		return selection{anchor: unit.anchor, head: under.head}
	}
	return unit
}

// unitAt is what an n-th press at p selects in lines: the point itself, the
// word inside the span under it, or the logical line of the span nearest it.
// Decoration has no word and no line.
func unitAt(lines []line, p point, n int) selection {
	if n == 1 || p.line >= len(lines) {
		return selection{anchor: p, head: p}
	}
	if n == 3 {
		return lineAt(lines, p)
	}
	l := lines[p.line]
	for _, sp := range l.spans {
		if sp.from <= p.col && p.col < sp.to {
			from, to := wordAt(l.text, p.col)
			if from, to = max(from, sp.from), min(to, sp.to); from < to {
				return selection{anchor: point{p.line, from}, head: point{p.line, to}}
			}
		}
	}
	return selection{anchor: p, head: p}
}

// lineAt is the logical line of the span nearest p: the rows that join, from
// the one that starts it. In a table it is the cell's own spans.
func lineAt(lines []line, p point) selection {
	i := lines[p.line].nearest(p.col)
	if i < 0 {
		return selection{anchor: p, head: p}
	}
	in := lines[p.line].spans[i].cell
	// row is the text of row r that belongs to the line: a cell's span, or
	// all of a row outside a table.
	row := func(r int) (sp span, ok bool) {
		if r < 0 || r >= len(lines) {
			return span{}, false
		}
		for _, s := range lines[r].spans {
			if s.cell == in {
				if in != (cell{}) {
					return s, true
				}
				sp = span{from: lines[r].spans[0].from, to: lines[r].spans[len(lines[r].spans)-1].to, join: lines[r].spans[0].join}
				return sp, true
			}
		}
		return span{}, false
	}
	first, last := p.line, p.line
	for sp, _ := row(first); sp.join != joinLine; sp, _ = row(first) {
		if _, ok := row(first - 1); !ok {
			break
		}
		first--
	}
	for {
		next, ok := row(last + 1)
		if !ok || next.join == joinLine {
			break
		}
		last++
	}
	head, _ := row(last)
	start, _ := row(first)
	return selection{anchor: point{first, start.from}, head: point{last, head.to}}
}

// nearest is the span of l nearest cell col, the left one on a tie, or -1 when
// l has none. On a table row it is the cell whose column holds col, the last
// one past the table.
func (l line) nearest(col int) int {
	if len(l.spans) > 0 && l.spans[0].cell != (cell{}) {
		for i, s := range l.spans {
			// The rule that ends a column counts as that column.
			if col <= s.edge {
				return i
			}
		}
		return len(l.spans) - 1
	}
	best, dist := -1, 0
	for i, s := range l.spans {
		last := max(s.to-1, s.from)
		d := 0
		switch {
		case col < s.from:
			d = s.from - col
		case col > last:
			d = col - last
		}
		if best < 0 || d < dist {
			best, dist = i, d
		}
	}
	return best
}

// piece is the part of a span that a selection covers, cells [from, to) of
// line.
type piece struct {
	line     int
	span     span
	from, to int
}

// pieces are the spans s covers in lines in reading order, each clipped to the
// points on the end rows. When both points are in one table cell only that
// cell's spans are covered.
func (s selection) pieces(lines []line) []piece {
	a, b := s.ordered()
	if s.empty() {
		return nil
	}
	only := within(lines, a, b)
	var out []piece
	for i := max(a.line, 0); i <= b.line && i < len(lines); i++ {
		for _, sp := range lines[i].spans {
			if only != (cell{}) && sp.cell != only {
				continue
			}
			from, to := sp.from, sp.to
			if i == a.line {
				from = max(from, a.col)
			}
			if i == b.line {
				to = min(to, b.col)
			}
			// An empty span is an empty line, which a clip to nothing is not.
			if from > to || (from == to && sp.from != sp.to) {
				continue
			}
			out = append(out, piece{line: i, span: sp, from: from, to: to})
		}
	}
	return out
}

// within is the table cell that holds both ends of a selection from a to b
// and every row between, else the zero cell.
func within(lines []line, a, b point) cell {
	if a.line < 0 || b.line >= len(lines) {
		return cell{}
	}
	i, j := lines[a.line].nearest(a.col), lines[b.line].nearest(b.col)
	if i < 0 || j < 0 {
		return cell{}
	}
	c := lines[a.line].spans[i].cell
	if c == (cell{}) || c != lines[b.line].spans[j].cell {
		return cell{}
	}
	for r := a.line + 1; r < b.line; r++ {
		if !slices.ContainsFunc(lines[r].spans, func(s span) bool { return s.cell == c }) {
			return cell{}
		}
	}
	return c
}

// text is the plain text s covers in lines. A row the wrap joined to the one
// above is joined to its line by a space or nothing, and a table's cells are
// put in a row by tabs and newlines. Trailing spaces are trimmed per line.
func (s selection) text(lines []line) string {
	cut := func(p piece) string { return ansi.Cut(ansi.Strip(lines[p.line].text), p.from, p.to) }
	ps := s.pieces(lines)
	var out []string
	for k := 0; k < len(ps); {
		if ps[k].span.cell != (cell{}) {
			// A rule always lies between two tables, so a gap in the rows ends
			// the run; inside one table it only splits rows that come out in order.
			end := k + 1
			for end < len(ps) && ps[end].span.cell != (cell{}) && ps[end].line <= ps[end-1].line+1 {
				end++
			}
			out = append(out, tableRows(ps[k:end], cut)...)
			k = end
			continue
		}
		p, t := ps[k], cut(ps[k])
		switch last := len(out) - 1; {
		case k > 0 && ps[k-1].line == p.line:
			out[last] += t
		case last < 0 || p.span.join == joinLine:
			out = append(out, t)
		case p.span.join == joinSpace:
			out[last] += " " + t
		default:
			out[last] += t
		}
		k++
	}
	for i := range out {
		out[i] = strings.TrimRight(out[i], " ")
	}
	return strings.Join(out, "\n")
}

// tableRows is the lines of a table's covered spans: its cells ordered by
// row, column and screen row, a cell's rows joined by their joins, columns by
// a tab.
func tableRows(ps []piece, cut func(piece) string) []string {
	ps = slices.Clone(ps)
	slices.SortStableFunc(ps, func(x, y piece) int {
		return cmp.Or(cmp.Compare(x.span.cell.row, y.span.cell.row), cmp.Compare(x.span.cell.col, y.span.cell.col), cmp.Compare(x.line, y.line))
	})
	var rows []string
	for k, p := range ps {
		t := cut(p)
		last := len(rows) - 1
		switch {
		case k == 0 || p.span.cell.row != ps[k-1].span.cell.row:
			rows = append(rows, t)
		case p.span.cell.col != ps[k-1].span.cell.col:
			rows[last] += "\t" + t
		case p.span.join != joinNone && t != "":
			rows[last] += " " + t
		default:
			rows[last] += t
		}
	}
	return rows
}

// wordAt is the cells [from, to) of the maximal run of non-space runes in
// text covering cell col; from == to == col when col is on a space or past
// the end.
func wordAt(text string, col int) (from, to int) {
	type cell struct {
		from, to int
		space    bool
	}
	var cells []cell
	x := 0
	for rest := ansi.Strip(text); rest != ""; {
		cluster, w := ansi.FirstGraphemeCluster(rest, ansi.GraphemeWidth)
		r, _ := utf8.DecodeRuneInString(cluster)
		cells = append(cells, cell{x, x + w, unicode.IsSpace(r)})
		x += w
		rest = rest[len(cluster):]
	}
	at := -1
	for i, c := range cells {
		if c.from <= col && col < c.to {
			at = i
			break
		}
	}
	if at < 0 || cells[at].space {
		return col, col
	}
	from, to = cells[at].from, cells[at].to
	for i := at - 1; i >= 0 && !cells[i].space; i-- {
		from = cells[i].from
	}
	for i := at + 1; i < len(cells) && !cells[i].space; i++ {
		to = cells[i].to
	}
	return from, to
}

// clicks counts presses on one cell in quick succession: 1, 2, 3, then 1
// again.
type clicks struct {
	at   time.Time
	x, y int
	n    int
}

func (c *clicks) press(now time.Time, x, y int) int {
	if c.n > 0 && c.n < 3 && x == c.x && y == c.y && now.Sub(c.at) <= multiClick {
		c.n++
	} else {
		c.n = 1
	}
	c.at, c.x, c.y = now, x, y
	return c.n
}
