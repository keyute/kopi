package tui

import (
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/assert"
)

// paragraph is a wrapped paragraph after a glyph, a rule, a blank row and a
// line.
func paragraph() []line {
	return []line{
		{text: "• alpha beta", spans: []span{{from: 2, to: 12}}},
		{text: "  gamma", spans: []span{{from: 2, to: 7, join: joinSpace}}},
		{text: "  cut", spans: []span{{from: 2, to: 5, join: joinNone}}},
		{text: "──────"},
		{text: "", spans: []span{{}}},
		{text: "next", spans: []span{{to: 4}}},
	}
}

// grid is a table whose last row is two rows tall in its first cell and one in
// its second:
//
//	0 ┌──────┐
//	1 │ ab │ cd │
//	2 │ ef │ gh │
//	3 │ ij │ kl │
//	4 │ mn │    │
func grid() []line {
	row := func(text string, r int, a, b span, extra ...span) line {
		a.cell, b.cell = cell{r, 1}, cell{r, 2}
		a.edge, b.edge = 5, 10
		return line{text: text, spans: append([]span{a, b}, extra...)}
	}
	return []line{
		{text: "┌────┬────┐"},
		row("│ ab │ cd │", 1, span{from: 2, to: 4}, span{from: 7, to: 9}),
		row("│ ef │ gh │", 2, span{from: 2, to: 4}, span{from: 7, to: 9}),
		row("│ ij │ kl │", 3, span{from: 2, to: 4}, span{from: 7, to: 9}),
		row("│ mn │    │", 3, span{from: 2, to: 4, join: joinSpace}, span{from: 7, to: 7, join: joinNone}),
	}
}

func TestSameSelectable(t *testing.T) {
	a := line{text: "• one │ two", spans: []span{{from: 2, to: 5}, {from: 8, to: 11}}}
	for _, tc := range []struct {
		name string
		row  line
		same bool
	}{
		{"decoration and style", line{text: "⠋ \x1b[1mone\x1b[0m ┆ two", spans: a.spans}, true},
		{"different text", line{text: "• one │ too", spans: a.spans}, false},
		{"span moved", line{text: "• one │  two", spans: []span{a.spans[0], {from: 9, to: 12}}}, false},
		{"join changed", line{text: a.text, spans: []span{{from: 2, to: 5, join: joinSpace}, a.spans[1]}}, false},
		{"missing text spans", line{text: a.text}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.same, sameSelectable(a, tc.row))
		})
	}
	assert.True(t, sameSelectable(line{text: "─"}, line{text: "═"}))
}

func TestSelectionPiecesClipRawPointsToSpans(t *testing.T) {
	type cover struct{ line, from, to int }
	covers := func(s selection, lines []line) []cover {
		var out []cover
		for _, p := range s.pieces(lines) {
			out = append(out, cover{p.line, p.from, p.to})
		}
		return out
	}
	lines := paragraph()
	for _, tc := range []struct {
		name string
		s    selection
		want []cover
	}{
		{"anchor on the glyph", selection{point{0, 0}, point{1, 5}}, []cover{{0, 2, 12}, {1, 2, 5}}},
		{"anchor inside the text", selection{point{0, 5}, point{0, 9}}, []cover{{0, 5, 9}}},
		{"head before the text", selection{point{0, 5}, point{1, 1}}, []cover{{0, 5, 12}}},
		{"only decoration", selection{point{0, 0}, point{0, 2}}, nil},
		{"reversed points", selection{point{1, 5}, point{0, 0}}, []cover{{0, 2, 12}, {1, 2, 5}}},
		{"anchor on a rule and the blank row below", selection{point{3, 2}, point{5, 2}}, []cover{{4, 0, 0}, {5, 0, 2}}},
		{"anchor on a blank row", selection{point{4, 0}, point{5, 2}}, []cover{{4, 0, 0}, {5, 0, 2}}},
		{"empty", selection{point{0, 4}, point{0, 4}}, nil},
		{"past the lines", selection{point{4, 0}, point{9, 3}}, []cover{{4, 0, 0}, {5, 0, 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, covers(tc.s, lines))
		})
	}
}

func TestNearestSpan(t *testing.T) {
	l := line{spans: []span{{from: 0, to: 2}, {from: 5, to: 8}, {from: 8, to: 8}}}
	for col, want := range map[int]int{0: 0, 1: 0, 2: 0, 3: 0, 4: 1, 6: 1, 8: 2, 12: 2} {
		assert.Equal(t, want, l.nearest(col), "col %d", col)
	}
	assert.Equal(t, -1, line{text: "───"}.nearest(1), "decoration has none")
	assert.Equal(t, 0, line{spans: []span{{from: 0, to: 2}, {from: 5, to: 7}}}.nearest(3), "a tie goes left")
	cells := line{spans: []span{{from: 2, to: 4, cell: cell{1, 1}, edge: 5}, {from: 7, to: 9, cell: cell{1, 2}, edge: 10}}}
	for col, want := range map[int]int{0: 0, 4: 0, 5: 0, 6: 1, 10: 1, 20: 1} {
		assert.Equal(t, want, cells.nearest(col), "table col %d", col)
	}
}

func TestUnitAtReadsSpans(t *testing.T) {
	lines := paragraph()
	for _, tc := range []struct {
		name string
		p    point
		n    int
		want selection
	}{
		{"click", point{0, 1}, 1, selection{point{0, 1}, point{0, 1}}},
		{"word", point{0, 9}, 2, selection{point{0, 8}, point{0, 12}}},
		{"word on the glyph", point{0, 0}, 2, selection{point{0, 0}, point{0, 0}}},
		{"word on a rule", point{3, 2}, 2, selection{point{3, 2}, point{3, 2}}},
		{"word on a space", point{0, 7}, 2, selection{point{0, 7}, point{0, 7}}},
		{"line from the middle row", point{1, 3}, 3, selection{point{0, 2}, point{2, 5}}},
		{"line from its first row", point{0, 4}, 3, selection{point{0, 2}, point{2, 5}}},
		{"line from its last row", point{2, 3}, 3, selection{point{0, 2}, point{2, 5}}},
		{"line on a rule", point{3, 2}, 3, selection{point{3, 2}, point{3, 2}}},
		{"blank line", point{4, 1}, 3, selection{point{4, 0}, point{4, 0}}},
		{"past the lines", point{9, 1}, 3, selection{point{9, 1}, point{9, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, unitAt(lines, tc.p, tc.n))
		})
	}

	t.Run("a list item with its marker", func(t *testing.T) {
		list := []line{
			{text: "- item that", spans: []span{{from: 0, to: 2}, {from: 2, to: 11}}},
			{text: "  wrap", spans: []span{{from: 2, to: 6, join: joinSpace}}},
			{text: "- next", spans: []span{{from: 0, to: 2}, {from: 2, to: 6}}},
		}
		assert.Equal(t, selection{point{0, 0}, point{1, 6}}, unitAt(list, point{1, 3}, 3))
	})
	t.Run("a table cell", func(t *testing.T) {
		g := grid()
		assert.Equal(t, selection{point{3, 2}, point{4, 4}}, unitAt(g, point{4, 3}, 3), "both rows of the cell")
		assert.Equal(t, selection{point{3, 7}, point{4, 7}}, unitAt(g, point{3, 8}, 3), "its filler row")
		assert.Equal(t, selection{point{2, 2}, point{2, 4}}, unitAt(g, point{2, 3}, 3))
	})
}

func TestSelectionInOneCellStaysInIt(t *testing.T) {
	g := grid()
	for _, tc := range []struct {
		name string
		s    selection
		want string
	}{
		{"inside a cell", selection{point{2, 7}, point{2, 9}}, "gh"},
		{"from a cell's gap to its far end", selection{point{3, 6}, point{4, 20}}, "kl"},
		{"a short cell beside a taller one", selection{point{3, 7}, point{4, 9}}, "kl"},
		{"to a cell's padding past its text", selection{point{3, 2}, point{3, 6}}, "ij"},
		{"a tall cell", selection{point{3, 2}, point{4, 4}}, "ij mn"},
		{"out of the cell sideways", selection{point{2, 8}, point{2, 3}}, "f\tg"},
		{"out of the cell downwards", selection{point{2, 8}, point{3, 3}}, "h\ni"},
		{"over the whole table", selection{point{0, 0}, point{4, 12}}, "ab\tcd\nef\tgh\nij mn\tkl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.s.text(g))
		})
	}
}

func TestSelectionTextJoinsRows(t *testing.T) {
	bold := lipgloss.NewStyle().Bold(true)
	lines := paragraph()
	for _, tc := range []struct {
		name string
		s    selection
		want string
	}{
		{"space and cut", selection{point{0, 0}, point{2, 5}}, "alpha beta gammacut"},
		{"clipped styled text", selection{point{0, 5}, point{0, 9}}, "ha b"},
		{"decoration only", selection{point{0, 0}, point{0, 2}}, ""},
		{"a rule and a blank row", selection{point{3, 2}, point{5, 2}}, "\nne"},
		{"a new line", selection{point{2, 0}, point{5, 4}}, "cut\n\nnext"},
		{"the first row joined to nothing", selection{point{1, 3}, point{2, 5}}, "ammacut"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.s.text(lines))
		})
	}

	t.Run("styled and trimmed per line", func(t *testing.T) {
		rows := []line{
			{text: bold.Render("first") + " line   ", spans: []span{{to: 13}}},
			{text: "middle  ", spans: []span{{to: 8}}},
			{text: "", spans: []span{{}}},
			{text: "last " + bold.Render("row"), spans: []span{{to: 8}}},
		}
		assert.Equal(t, "rst line\nmiddle\n\nlast r", selection{anchor: point{3, 6}, head: point{0, 2}}.text(rows))
		assert.Equal(t, "ddl", selection{anchor: point{1, 2}, head: point{1, 5}}.text(rows))
	})
	t.Run("trailing spaces go from the line, not the row", func(t *testing.T) {
		rows := []line{
			{text: "foo   ", spans: []span{{to: 6}}},
			{text: "bar", spans: []span{{to: 3, join: joinSpace}}},
			{text: "baz  ", spans: []span{{to: 5}}},
		}
		assert.Equal(t, "foo    bar\nbaz", selection{point{0, 0}, point{2, 5}}.text(rows))
	})
	t.Run("a list keeps its indent and marker", func(t *testing.T) {
		list := []line{
			{text: "- item that", spans: []span{{from: 0, to: 2}, {from: 2, to: 11}}},
			{text: "  wrap", spans: []span{{from: 2, to: 6, join: joinSpace}}},
			{text: "  - nested", spans: []span{{from: 0, to: 2}, {from: 2, to: 4}, {from: 4, to: 10}}},
			{text: "  ", spans: []span{{from: 0, to: 2}, {from: 2, to: 2}}},
			{text: "    code", spans: []span{{from: 0, to: 2}, {from: 2, to: 4}, {from: 4, to: 8}}},
		}
		assert.Equal(t, "- item that wrap\n  - nested\n\n    code", selection{point{0, 0}, point{4, 8}}.text(list))
		assert.Equal(t, "  - nested", selection{point{2, 0}, point{2, 10}}.text(list))
		assert.Equal(t, "nested", selection{point{2, 4}, point{2, 10}}.text(list))
	})
	t.Run("a table is tabs and newlines with an empty cell as a field", func(t *testing.T) {
		g := grid()
		g[2].spans = []span{{from: 2, to: 2, cell: cell{2, 1}}, {from: 5, to: 5, cell: cell{2, 2}}, {from: 7, to: 9, cell: cell{2, 3}}}
		assert.Equal(t, "ab\tcd\n\t\tgh", selection{point{0, 0}, point{3, 0}}.text(g))
	})
	t.Run("two tables apart", func(t *testing.T) {
		rows := append(grid(), grid()...)
		assert.Equal(t, "ab\tcd\nef\tgh\nij mn\tkl\nab\tcd\nef\tgh\nij mn\tkl", selection{point{0, 0}, point{9, 12}}.text(rows))
	})
	t.Run("a table among text", func(t *testing.T) {
		rows := append(append([]line{{text: "above", spans: []span{{to: 5}}}}, grid()...), line{text: "below", spans: []span{{to: 5}}})
		assert.Equal(t, "above\nab\tcd\nef\tgh\nij mn\tkl\nbelow", selection{point{0, 0}, point{6, 5}}.text(rows))
	})
}

func TestStretch(t *testing.T) {
	at := func(p point) selection { return selection{anchor: p, head: p} }
	word := selection{anchor: point{0, 6}, head: point{0, 10}}
	line := selection{anchor: point{2, 0}, head: point{2, 8}}
	for _, tc := range []struct {
		name              string
		unit, under, want selection
	}{
		{"point, pointer after", at(point{0, 3}), at(point{1, 2}), selection{point{0, 3}, point{1, 2}}},
		{"point, pointer before", at(point{1, 2}), at(point{0, 3}), selection{point{1, 2}, point{0, 3}}},
		{"word, pointer on a later word", word, selection{point{0, 11}, point{0, 15}}, selection{point{0, 6}, point{0, 15}}},
		{"word, pointer on an earlier word", word, selection{point{0, 0}, point{0, 5}}, selection{point{0, 10}, point{0, 0}}},
		{"pointer inside the unit", word, word, word},
		{"pointer in a gap after the unit", word, at(point{0, 12}), selection{point{0, 6}, point{0, 12}}},
		{"line, pointer on a later line", line, selection{point{3, 0}, point{3, 4}}, selection{point{2, 0}, point{3, 4}}},
		{"line, pointer on an earlier line", line, selection{point{1, 0}, point{1, 5}}, selection{point{2, 8}, point{1, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, stretch(tc.unit, tc.under))
		})
	}
}

func TestWordAt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		text     string
		col      int
		from, to int
	}{
		{"ascii", "foo bar.baz qux", 6, 4, 11},
		{"first cell", "foo bar", 0, 0, 3},
		{"styled", lipgloss.NewStyle().Bold(true).Render("foo") + " bar", 1, 0, 3},
		{"wide runes", "ab 漢字x yz", 5, 3, 8},
		{"second cell of a wide rune", "漢字 x", 1, 0, 4},
		{"joined emoji first cell", "👩‍💻 next", 0, 0, 2},
		{"joined emoji second cell", "👩‍💻 next", 1, 0, 2},
		{"space after joined emoji", "👩‍💻 next", 2, 2, 2},
		{"word after joined emoji", "👩‍💻 next", 3, 3, 7},
		{"last cell after joined emoji", "👩‍💻 next", 6, 3, 7},
		{"embedded joined emoji", "a👩‍💻b next", 2, 0, 4},
		{"word after embedded emoji", "a👩‍💻b next", 5, 5, 9},
		{"on a space", "foo  bar", 4, 4, 4},
		{"past the end", "foo", 7, 7, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to := wordAt(tc.text, tc.col)
			assert.Equal(t, [2]int{tc.from, tc.to}, [2]int{from, to})
		})
	}
}

func TestClicksCountQuickPressesOnOneCell(t *testing.T) {
	var c clicks
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	assert.Equal(t, 1, c.press(at, 3, 4))
	assert.Equal(t, 2, c.press(at.Add(multiClick), 3, 4))
	assert.Equal(t, 3, c.press(at.Add(multiClick+time.Millisecond), 3, 4))
	assert.Equal(t, 1, c.press(at.Add(multiClick+2*time.Millisecond), 3, 4), "a fourth starts over")
	assert.Equal(t, 1, c.press(at.Add(2*multiClick+3*time.Millisecond), 3, 4), "too late")
	assert.Equal(t, 1, c.press(at.Add(2*multiClick+4*time.Millisecond), 4, 4), "another cell")
}
