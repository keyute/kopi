package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/config"
)

func plainRows(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = strings.TrimRight(ansi.Strip(r), " ")
	}
	return out
}

// fieldDialog has a plain option, then an option with a field, then labels
// more plain options.
func fieldDialog(more ...string) *dialog {
	km := newKeyMap(config.DefaultKeys())
	f := newField(mocha(), km.newline, "What should change?")
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}, {label: "No", field: &f}}}
	for _, l := range more {
		d.options = append(d.options, option{label: l})
	}
	return d
}

// optionRows are d's option rows at width.
func optionRows(d *dialog, width int) []string {
	rows := d.rows(width, 100, 5, mocha())
	return rows[3 : len(rows)-1]
}

func TestDialogRows(t *testing.T) {
	th := mocha()
	rule20 := strings.Repeat("─", 20)
	d := dialog{title: "Pick", body: plain([]string{"- a"}), note: "why", options: []option{{label: "Yes"}, {label: "No"}}, sel: 1}
	rows := d.rows(20, 100, 1, th)
	assert.Equal(t, []string{rule20, "  Pick", "  - a", "  why", "", "  1. Yes", "❭ 2. No", rule20}, plainRows(rows))
	assert.Equal(t, fg(th.frame).Render(rule20), rows[0])

	d.note = ""
	assert.Equal(t, []string{rule20, "  Pick", "  - a", "", "  1. Yes", "❭ 2. No", rule20}, plainRows(d.rows(20, 100, 1, th)))

	d.options = []option{{label: "a long option that has to wrap"}}
	d.sel = 0
	for _, r := range d.rows(20, 100, 1, th) {
		assert.LessOrEqual(t, ansi.StringWidth(r), 20, r)
	}
}

func TestDialogReservesTwoCellsOnEachSideBetweenFullWidthRules(t *testing.T) {
	const width = 80
	text := strings.Repeat("界", 38) // 76 cells.
	d := &dialog{
		title: text + "!", note: text, warn: text + "!",
		options: []option{{label: strings.Repeat("x", 73)}},
	}
	rule := strings.Repeat("─", width)
	rows := d.lines(width, 100, 5, mocha())
	assert.Equal(t, []string{
		rule, "  " + text, "  !", "  " + text, "",
		"❭ 1. " + strings.Repeat("x", 73), "", "  " + text, "  !", rule,
	}, plainRows(texts(rows)))
	assert.Equal(t, []span{{from: 2, to: 78}}, rows[1].spans)
	assert.Empty(t, rows[0].spans)
	assert.Empty(t, rows[len(rows)-1].spans)
}

func TestDialogReceiptFitsCenteredHintsInsideTheFrame(t *testing.T) {
	th := mocha()
	d := dialog{
		presentation: receiptPresentation,
		body:         plain([]string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}),
		scrollHint:   "pgup to scroll", hints: []string{"esc to close"},
	}
	rows := d.lines(24, 10, 2, th)
	assert.Equal(t, []string{
		strings.Repeat("╱╲", 12),
		"  one", "  two", "  three", "  four", "  five", "  … 4 more lines",
		"     pgup to scroll", "      esc to close",
		strings.Repeat("╲╱", 12),
	}, plainRows(texts(rows)))
	assert.Equal(t, fg(th.frame).Faint(true).Render(strings.Repeat("╱╲", 12)), rows[0].text)
	assert.Equal(t, [][]string{nil, {"one"}, {"two"}, {"three"}, {"four"}, {"five"}, {"… 4 more lines"}, {"pgup to scroll"}, {"esc to close"}, nil}, spanTexts(rows))
	assert.Equal(t, []span{{from: 2, to: 5}}, rows[1].spans)
	assert.Equal(t, []span{{from: 6, to: 18}}, rows[len(rows)-2].spans)
	assert.Equal(t, []span{{to: 3}}, d.body[0].spans, "the cached span stays in body coordinates")

	assert.Contains(t, plainRows(d.rows(24, 12, 2, th)), "  nine", "the body gets all rows after chrome")
	assert.False(t, d.scroll.cut())
	assert.NotContains(t, plainRows(d.rows(24, 10, 0, th)), "  one", "an explicit zero still hides the body")

	rows = d.lines(21, 2, 2, th)
	assert.Equal(t, []string{strings.Repeat("╱╲", 10) + "╱", strings.Repeat("╲╱", 10) + "╲"}, plainRows(texts(rows)))
	assert.False(t, d.scroll.cut())

	d.head = []line{{text: "Logo"}, inset("Usage", 0)}
	rows = d.lines(24, 4, 2, th)
	assert.Equal(t, [][]string{nil, {"Usage"}, {"one"}, nil}, spanTexts(rows), "keep the title, not the logo")
	assert.Contains(t, plainRows(d.rows(24, 3, 2, th)), "  one")
	require.True(t, d.scroll.cut())
	d.scroll.page(1)
	assert.Contains(t, plainRows(d.rows(24, 3, 2, th)), "  two")
}

func TestReceiptContentWidthDoesNotShrinkAsPaddingAppears(t *testing.T) {
	d := dialog{presentation: receiptPresentation}
	last := d.dimensions(48).contentWidth
	for screen := 49; screen <= 62; screen++ {
		dims := d.dimensions(screen)
		width, left, content := dims.frameWidth, dims.bodyInset, dims.contentWidth
		assert.GreaterOrEqual(t, content, last, "terminal width %d", screen)
		if width >= wideReceipt {
			assert.GreaterOrEqual(t, screen-width, 2, "outside the side edges")
			assert.InDelta(t, left, width-left-content, 1)
		}
		last = content
	}
	assert.Equal(t, 52, last, "three cells of padding inside each side edge at the width cap")
}

func TestDialogReceiptSidesFrameContentButAreNotSelectable(t *testing.T) {
	th := mocha()
	full := strings.Repeat("x", 52)
	d := dialog{
		presentation: receiptPresentation,
		body:         plain([]string{full, "second group"}),
		bodyBreaks:   []int{1},
		hints:        []string{"esc to close"},
	}
	rows := d.lines(62, 12, 4, th)
	require.Len(t, rows, 9)
	assert.Equal(t, fg(th.frame).Faint(true).Render(strings.Repeat("╱╲", 30)), rows[0].text)
	edge := fg(th.frame).Faint(true).Render("│")
	for _, row := range rows[1:8] {
		assert.True(t, strings.HasPrefix(row.text, edge), "left edge: %q", row.text)
		assert.True(t, strings.HasSuffix(row.text, edge), "right edge: %q", row.text)
		assert.Equal(t, 60, ansi.StringWidth(row.text))
	}
	assert.Equal(t, edge+"   "+full+"   "+edge, rows[2].text)
	assert.Equal(t, []span{{from: 4, to: 56}}, rows[2].spans)
	assert.Empty(t, rows[1].spans)
	assert.Empty(t, rows[3].spans)
	assert.Empty(t, rows[5].spans)
	assert.Empty(t, rows[7].spans)
	assert.Equal(t, strings.Repeat("╲╱", 30), ansi.Strip(rows[8].text))
	assert.Equal(t, "│"+strings.Repeat(" ", 23)+"esc to close"+strings.Repeat(" ", 23)+"│", ansi.Strip(rows[6].text))
	assert.Equal(t, full+"\nsecond group", (selection{anchor: point{0, 0}, head: point{5, 60}}).text(rows))

	tight := d.lines(62, 5, 4, th)
	assert.Len(t, tight, 5)
	assert.False(t, d.scroll.cut(), "decorative gaps never make content scroll")
	assert.Equal(t, full+" second group esc to close", usageText(tight, 62))
}

func TestDialogReceiptUsesSpareRowsForGapsAndPairedEdgePadding(t *testing.T) {
	d := dialog{
		presentation: receiptPresentation,
		head:         plain([]string{"Usage"}),
		body:         plain([]string{"first group", "second group"}),
		bodyBreaks:   []int{1},
		hints:        []string{"esc to close"},
	}
	for _, tc := range []struct {
		height int
		want   []string
	}{
		{6, []string{"Usage", "first group", "second group", "esc to close"}},
		{10, []string{"Usage", "", "first group", "", "second group", "", "esc to close"}},
		{20, []string{"", "Usage", "", "first group", "", "second group", "", "esc to close", ""}},
	} {
		rows := d.lines(24, tc.height, 2, mocha())
		require.Len(t, rows, len(tc.want)+2, "height %d", tc.height)
		got := plainRows(texts(rows[1 : len(rows)-1]))
		for i := range got {
			got[i] = strings.TrimSpace(got[i])
		}
		assert.Equal(t, tc.want, got, "height %d", tc.height)
		assert.False(t, d.scroll.cut())
	}
}

func TestDialogRowsDrawPlainTextInTheTextColour(t *testing.T) {
	th := mocha()
	d := dialog{title: "Pick", options: []option{{label: "Yes"}, {label: "No"}}}
	rows := d.rows(20, 100, 1, th)
	assert.Equal(t, "  "+fg(th.text).Bold(true).Render("Pick"), rows[1])
	assert.Equal(t, fg(th.accent).Render("  ")+fg(th.text).Render("2. No"), rows[4])
}

func TestHintRowsDrawTheKeysMuted(t *testing.T) {
	th := mocha()
	dim, muted := fg(th.dim), fg(th.muted)

	assert.Equal(t, []string{"  " + muted.Render("enter") + dim.Render(" to view") + dim.Render(" · ") + muted.Render("esc") + dim.Render(" to close")},
		texts(hintRows("", []string{"enter to view", "esc to close"}, "", 40, th)))
	assert.Equal(t, []string{"  " + dim.Render("watching reviewer › pay.ts") + dim.Render(" · ") + muted.Render("←/→") + dim.Render(" to switch questions")},
		texts(hintRows("", []string{"watching reviewer › pay.ts", "←/→ to switch questions"}, "", 80, th)), "a part that names no key is dim")
	assert.Equal(t, []string{"  " + dim.Render("denied: push to main") + dim.Render(" · ") + muted.Render("esc") + dim.Render(" to close")},
		texts(hintRows("denied: push to main", []string{"esc to close"}, "", 40, th)), "the text before the hints names no key")
	assert.Equal(t, []string{"  " + muted.Render("pgup/pgdown") + dim.Render(" to"), "  " + dim.Render("scroll"), "  " + muted.Render("esc") + dim.Render(" to close")},
		texts(hintRows("", []string{"pgup/pgdown to scroll", "esc to close"}, "", 18, th)), "a part wider than a row wraps on words, the next starts a row")
	assert.Equal(t, []string{"  " + muted.Render("enter") + dim.Render(" to choose"), "  " + muted.Render("esc") + dim.Render(" to decide later")},
		texts(hintRows("", []string{"enter to choose", "esc to decide later"}, "", 30, th)), "rows break between hints, with no separator at the break")
	assert.Equal(t, []string{"  " + dim.Render("a · b")}, texts(hintRows("", []string{"a · b"}, "", 40, th)), "a hint holding the separator is one part")
	assert.Equal(t, []string{"  " + muted.Render("esc") + dim.Render(" to close") + dim.Render(" · ") + dim.Render("failed to x")},
		texts(hintRows("", []string{"esc to close"}, "failed to x", 40, th)), "the notice is dim whole")
}

func TestDialogNoteWrapsAHyphenInsideTheMargin(t *testing.T) {
	d := dialog{note: "asked by Bash(cat - file)"}
	rows := d.lines(21, 10, 5, mocha())
	rule := strings.Repeat("─", 21)
	assert.Equal(t, []string{rule, "  asked by Bash(cat", "  - file)", "", rule}, plainRows(texts(rows)))
	s := selection{anchor: point{1, 0}, head: point{2, 21}}
	assert.Equal(t, d.note, s.text(rows))
}

func TestDialogRowsOrderTheHintRow(t *testing.T) {
	th := mocha()
	dim, muted := fg(th.dim), fg(th.muted)

	d := dialog{title: "Pick", note: "why", scrollHint: "pgup to scroll", hints: []string{"enter to choose", "", "esc to close"}, notice: "copied", options: []option{{label: "Yes"}}}
	for i := range 10 {
		d.body = append(d.body, plain([]string{fmt.Sprintf("l%d", i+1)})...)
	}
	rows := d.rows(60, 100, 4, th)
	assert.Equal(t, "  "+dim.Render("why"), rows[len(rows)-6], "the note is text only")
	assert.Equal(t, "  "+muted.Render("pgup")+dim.Render(" to scroll")+dim.Render(" · ")+muted.Render("enter")+dim.Render(" to choose")+dim.Render(" · ")+muted.Render("esc")+dim.Render(" to close")+dim.Render(" · ")+dim.Render("copied"),
		rows[len(rows)-2], "scroll hint, hints without the empty one, notice")

	d.body = d.body[:2]
	rows = plainRows(d.rows(60, 100, 4, th))
	assert.Equal(t, "  enter to choose · esc to close · copied", rows[len(rows)-2], "no scroll hint while the body is whole")
}

func TestDialogRowsWarnReplacesTheHintRow(t *testing.T) {
	th := mocha()
	d := dialog{title: "Pick", hints: []string{"esc to close"}, notice: "copied", warn: "denied", options: []option{{label: "Yes"}}}
	rows := d.rows(40, 100, 1, th)
	assert.Equal(t, "  "+fg(th.warning).Render("denied"), rows[len(rows)-2])
}

func TestDialogKey(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	for _, tt := range []struct {
		name      string
		sel       int
		draft     string
		msg       tea.KeyPressMsg
		want      int
		wantPick  bool
		wantDraft string
	}{
		{name: "up at the top", sel: 0, msg: up, want: 0},
		{name: "up", sel: 1, msg: up, want: 0},
		{name: "down", sel: 0, msg: down, want: 1},
		{name: "down at the bottom", sel: 2, msg: down, want: 2},
		{name: "enter", sel: 2, msg: enter, want: 2, wantPick: true},
		{name: "plain digit answers", sel: 0, msg: digit('3'), want: 2, wantPick: true},
		{name: "field digit focuses", sel: 0, msg: digit('2'), want: 1},
		{name: "zero", sel: 2, msg: digit('0'), want: 2},
		{name: "digit past n", sel: 2, msg: digit('4'), want: 2},
		{name: "other key", sel: 2, msg: digit('x'), want: 2},
		{name: "digits are text in the field", sel: 1, msg: digit('3'), want: 1, wantDraft: "3"},
		{name: "enter in the field picks", sel: 1, draft: "why", msg: enter, want: 1, wantPick: true, wantDraft: "why"},
		{name: "up leaves from the first row", sel: 1, draft: "why", msg: up, want: 0, wantDraft: "why"},
		{name: "up stays below the first row", sel: 1, draft: "a\nb", msg: up, want: 1, wantDraft: "a\nb"},
		{name: "down leaves from the last row", sel: 1, draft: "why", msg: down, want: 2, wantDraft: "why"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := fieldDialog("Later")
			d.move(tt.sel)
			d.paste(tt.draft)
			picked, _ := d.key(tt.msg, &km)
			assert.Equal(t, tt.want, d.sel)
			assert.Equal(t, tt.wantPick, picked)
			assert.Equal(t, tt.wantDraft, d.options[1].field.value())
			assert.Equal(t, tt.want == 1, d.options[1].field.ta.Focused())
		})
	}
}

func TestDialogDownFromFieldNeedsAnOptionBelow(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	d := fieldDialog()
	d.move(1)
	d.paste("a")
	d.key(down, &km)
	assert.Equal(t, 1, d.sel)
	assert.Equal(t, "a", d.options[1].field.value())
}

func TestDialogUpReturnsFromTheFirstVisualRow(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	d := fieldDialog()
	d.move(1)
	d.paste("a\nb")
	optionRows(d, 30)
	d.key(up, &km)
	assert.Equal(t, 1, d.sel, "the first press moves to the first row")
	d.key(up, &km)
	assert.Equal(t, 0, d.sel)
	assert.Equal(t, "a\nb", d.options[1].field.value(), "the draft is kept")
}

func TestDialogFieldLayout(t *testing.T) {
	const width = 30
	// "❭ 2. No  " takes 9 cells, and 2 cells are reserved at the right.
	inline := width - 2 - 9
	km := newKeyMap(config.DefaultKeys())
	d := fieldDialog()
	assert.Equal(t, []string{"❭ 1. Yes", "  2. No  What should change?"}, plainRows(optionRows(d, width)), "the placeholder sits beside the label")

	d.move(1)
	fits := strings.Repeat("x", inline-1)
	d.paste(fits)
	assert.Equal(t, []string{"  1. Yes", "❭ 2. No  " + fits}, plainRows(optionRows(d, width)))

	d.key(digit('y'), &km)
	assert.Equal(t, []string{"  1. Yes", "❭ 2. No", "  " + fits + "y"}, plainRows(optionRows(d, width)), "a draft that fills the row moves below")

	d.key(tea.KeyPressMsg{Code: tea.KeyBackspace}, &km)
	assert.Equal(t, []string{"  1. Yes", "❭ 2. No  " + fits}, plainRows(optionRows(d, width)), "shortening returns it beside the label")

	d.key(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift}, &km)
	d.key(digit('z'), &km)
	assert.Equal(t, []string{"  1. Yes", "❭ 2. No", "  " + fits, "  z"}, plainRows(optionRows(d, width)), "a newline moves it below")
}

func TestDialogRowsRecordFieldAreas(t *testing.T) {
	d := fieldDialog()
	d.rows(30, 100, 5, mocha())
	f := d.options[1].field
	// "  2. No  " takes 9 cells.
	assert.Equal(t, []fieldArea{{c: f, x: 9, y: 4, h: 1}}, d.areas, "beside its label")

	d.move(1)
	d.paste("a\nb")
	rows := plainRows(d.rows(30, 100, 5, mocha()))
	require.Equal(t, "❭ 2. No", rows[4])
	assert.Equal(t, []fieldArea{{c: f, x: 2, y: 5, h: 2}}, d.areas, "below its label")
}

func TestDialogRowsRecordOptionBoundaries(t *testing.T) {
	d := fieldDialog("Later")
	d.rows(30, 100, 5, mocha())
	assert.Equal(t, []int{3, 4, 5, 6}, d.optionStarts)

	d.move(1)
	d.paste("a\nb")
	d.rows(30, 100, 5, mocha())
	assert.Equal(t, []int{3, 4, 7, 8}, d.optionStarts)
}

func TestDialogFieldNarrowStacks(t *testing.T) {
	d := fieldDialog()
	d.move(1)
	assert.Equal(t, []string{"  1. Yes", "❭ 2. No", "  What"}, plainRows(optionRows(d, 10)))
}

func TestDialogFieldRowsFitTheWidth(t *testing.T) {
	for _, draft := range []string{"", "short", strings.Repeat("word ", 30), "a\nb\nc", strings.Repeat("界", 40)} {
		for _, width := range []int{8, 12, 20, 30, 60} {
			for sel := range 2 {
				d := fieldDialog()
				d.move(1)
				d.paste(draft)
				d.move(sel)
				for _, r := range d.rows(width, 100, 5, mocha()) {
					assert.LessOrEqual(t, ansi.StringWidth(r), width, "%q at %d: %q", draft, width, r)
				}
			}
		}
	}
}

func TestDialogFieldDrawsNoCursorWhenBlurred(t *testing.T) {
	d := fieldDialog()
	d.move(1)
	d.paste("ab")
	_, focused, ok := strings.Cut(optionRows(d, 30)[1], "No  ")
	require.True(t, ok)
	const reversed = "\x1b[7"
	assert.Contains(t, focused, reversed, "a focused field draws its cursor")
	d.move(0)
	_, blurred, ok := strings.Cut(optionRows(d, 30)[1], "No  ")
	require.True(t, ok)
	assert.NotContains(t, blurred, reversed, "a blurred field draws none")
	assert.Equal(t, "ab", strings.TrimRight(ansi.Strip(blurred), " "))
}

func TestDialogPaste(t *testing.T) {
	d := fieldDialog()
	assert.Nil(t, d.paste("text"))
	assert.Empty(t, d.options[1].field.value(), "nothing is pasted without a field")
	assert.Empty(t, d.text())

	d.move(1)
	big := strings.Repeat("line\n", 20)
	d.paste(big)
	assert.Equal(t, "[paste #1 +20 lines]", d.options[1].field.value())
	assert.Equal(t, big, d.text())
	require.Len(t, d.options[1].field.blocks, 1)
}

func TestDialogDetailSitsUnderTheLabelAndBeforeABelowField(t *testing.T) {
	d := fieldDialog("Later")
	d.options[0].detail = plain([]string{"says yes"})
	d.options[1].detail = plain([]string{"says no", "twice"})
	assert.Equal(t, []string{"❭ 1. Yes", "  says yes", "  2. No  What should change?", "  says no", "  twice", "  3. Later"}, plainRows(optionRows(d, 40)), "a field beside its label stays on the label row")
	assert.Equal(t, []int{3, 5, 8, 9}, d.optionStarts)

	d.move(1)
	d.paste("a\nb")
	assert.Equal(t, []string{"  1. Yes", "  says yes", "❭ 2. No", "  says no", "  twice", "  a", "  b", "  3. Later"}, plainRows(optionRows(d, 40)), "a field below the label follows the detail")
	assert.Equal(t, []int{3, 5, 10, 11}, d.optionStarts)
	require.Len(t, d.areas, 1)
	assert.Equal(t, 8, d.areas[0].y)
}

func TestDialogLabellessFieldIsNumberedUnlessSole(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	f := newField(mocha(), km.newline, "Type something.")
	sole := &dialog{title: "Pick", options: []option{{field: &f}}}
	assert.Equal(t, []string{"❭ Type something."}, plainRows(optionRows(sole, 30)), "a sole option is alone and unnumbered")

	g := newField(mocha(), km.newline, "Type something.")
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}, {field: &g, mark: "[ ] "}}}
	assert.Equal(t, []string{"❭ 1. Yes", "  2. [ ] Type something."}, plainRows(optionRows(d, 30)))
	d.move(1)
	g.paste("a\nb")
	assert.Equal(t, []string{"  1. Yes", "❭ 2. [ ] a", "         b"}, plainRows(optionRows(d, 30)), "rows hang under the field's text")
	require.Len(t, d.areas, 1)
	assert.Equal(t, 9, d.areas[0].x)
}

func TestDialogChosenBoldsTheLabel(t *testing.T) {
	th := mocha()
	d := &dialog{title: "Pick", options: []option{{label: "Yes", chosen: true}, {label: "No"}}}
	rows := optionRows(d, 30)
	assert.Equal(t, fg(th.accent).Render("❭ ")+fg(th.accent).Bold(true).Render("1. Yes"), rows[0])
	d.move(1)
	rows = optionRows(d, 30)
	assert.Equal(t, fg(th.accent).Render("  ")+fg(th.text).Bold(true).Render("1. Yes"), rows[0])
}

func TestDialogChosenLabellessFieldEndsWithATickUnlessSelected(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	f := newField(mocha(), km.newline, "Type something.")
	f.ta.SetValue("mine")
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}, {field: &f, chosen: true}}}
	assert.Equal(t, []string{"❭ 1. Yes", "  2. mine ✔"}, plainRows(optionRows(d, 30)))
	d.move(1)
	assert.Equal(t, []string{"  1. Yes", "❭ 2. mine"}, plainRows(optionRows(d, 30)))
}

func TestDialogChosenFieldLeavesRoomForItsTickAndTheMargin(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	f := newField(mocha(), km.newline, "Type something.")
	f.ta.SetValue(strings.Repeat("x", 73))
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}, {field: &f, chosen: true}}}
	rows := plainRows(optionRows(d, 80))
	require.True(t, strings.HasSuffix(rows[len(rows)-1], " ✔"))
	for _, row := range rows {
		assert.LessOrEqual(t, ansi.StringWidth(row), 78, row)
	}
	require.Len(t, d.areas, 1)
	assert.Equal(t, 5, d.areas[0].x)
	area, fieldWidth := d.areas[0], f.ta.Width()

	d.move(1)
	focused := plainRows(optionRows(d, 80))
	assert.Equal(t, fieldWidth, f.ta.Width(), "focusing a chosen answer does not reflow it")
	assert.Equal(t, []fieldArea{area}, d.areas)
	assert.NotContains(t, strings.Join(focused, "\n"), "✔")
}

func TestDialogFieldPrefixDrawsTheFieldBelowTheDetail(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	f := newField(mocha(), km.newline, "Add a note")
	d := &dialog{title: "Pick", options: []option{{label: "Yes", detail: plain([]string{"says yes"}), field: &f, fieldPrefix: "↳ note: "}, {label: "No"}}}
	assert.Equal(t, []string{"❭ 1. Yes", "  says yes", "  ↳ note: Add a note", "  2. No"}, plainRows(optionRows(d, 40)))
	require.Len(t, d.areas, 1)
	assert.Equal(t, fieldArea{c: &f, x: 10, y: 5, h: 1}, d.areas[0])
	assert.Equal(t, []int{3, 6, 7}, d.optionStarts)

	f.ta.SetValue("one\ntwo")
	assert.Equal(t, []string{"❭ 1. Yes", "  says yes", "  ↳ note: one", "          two", "  2. No"}, plainRows(optionRows(d, 40)))
}

func TestScrollerWindow(t *testing.T) {
	var lines []string
	for i := range 10 {
		lines = append(lines, fmt.Sprintf("l%d", i+1))
	}
	th := mocha()
	for _, tt := range []struct {
		name        string
		off, room   int
		want        []string
		below       int
		cut         bool
		wantOff     int
		wantVisible int
	}{
		{name: "fits", room: 10, want: lines, wantVisible: 10},
		{name: "fits from a stale offset", off: 4, room: 12, want: lines, wantVisible: 10},
		{name: "no room", room: 0},
		{name: "top", room: 4, want: []string{"l1", "l2", "l3", "… 7 more lines"}, below: 7, cut: true, wantVisible: 2},
		{name: "middle", off: 4, room: 4, want: []string{"… 4 earlier lines", "l5", "l6", "… 4 more lines"}, below: 4, cut: true, wantOff: 4, wantVisible: 2},
		{name: "end", off: 100, room: 4, want: []string{"… 7 earlier lines", "l8", "l9", "l10"}, wantOff: 7, cut: true, wantVisible: 2},
		{name: "last row left out", off: 6, room: 4, want: []string{"… 6 earlier lines", "l7", "l8", "… 2 more lines"}, below: 2, wantOff: 6, cut: true, wantVisible: 2},
		{name: "one row at top", off: -100, room: 1, want: []string{"l1"}, below: 9, cut: true, wantVisible: 1},
		{name: "one row at end", off: 100, room: 1, want: []string{"l10"}, cut: true, wantOff: 9, wantVisible: 1},
		{name: "two rows in middle", off: 4, room: 2, want: []string{"… 4 earlier lines", "l5"}, below: 5, cut: true, wantOff: 4, wantVisible: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := scroller{off: tt.off, below: 99}
			got := plainRows(texts(s.window(plain(lines), tt.room, 80, th)))
			if tt.want == nil {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, tt.want, got)
			}
			assert.Equal(t, tt.below, s.below)
			assert.Equal(t, tt.wantOff, s.off)
			assert.Equal(t, tt.wantVisible, s.visible)
			assert.Equal(t, tt.cut || tt.below > 0, s.cut())
		})
	}
}

func TestScrollerWindowSingularMarkers(t *testing.T) {
	s := scroller{off: 1}
	assert.Equal(t, []string{"… 1 earlier line", "b", "… 2 more lines"}, plainRows(texts(s.window(plain([]string{"a", "b", "c", "d"}), 3, 80, mocha()))))
}

func TestScrollerPagesPastASpacerButKeepsItInMultirowWindows(t *testing.T) {
	lines := plain([]string{"a", "", "b", "c", "d"})
	lines[1] = blank()
	s := scroller{}
	draw := func(room int) []line { return s.window(lines, room, 80, mocha()) }
	top := draw(3)
	assert.Equal(t, []string{"a", "", "… 3 more lines"}, plainRows(texts(top)))

	s.page(1)
	next := draw(3)
	assert.Equal(t, []string{"… 2 earlier lines", "b", "… 2 more lines"}, plainRows(texts(next)))
	assert.Equal(t, next, draw(3), "redrawing does not move the view again")

	s.page(-1)
	assert.Equal(t, top, draw(3))
	s.off++ // one row, as with a wheel step
	assert.Equal(t, lines[1:3], draw(4)[1:3], "a visible blank and its spans stay with other content")
}

func TestDialogKeepsSourceBlanksInAOneRowWindow(t *testing.T) {
	th := mocha()
	d := &dialog{body: newMarkdown(40, th).rows("", "```\n\na\n\nb\n```")}
	s := &shape{dialogDimensions: dialogDimensions{contentWidth: 40, bodyInset: dialogInset}}
	for _, want := range []string{"", "  a", "", "  b"} {
		rows, _ := d.bodyRows(s, 1, th)
		assert.Equal(t, []string{want}, plainRows(texts(rows)))
		d.scroll.page(1)
	}
}

func TestScrollerWindowWithoutRoomResetsTheOffset(t *testing.T) {
	s := scroller{off: 3}
	assert.Nil(t, s.window(plain([]string{"a", "b", "c", "d", "e"}), 0, 80, mocha()))
	assert.False(t, s.cut())
}

func scrollDialog(n int) *dialog {
	d := &dialog{title: "Pick", note: "why", options: []option{{label: "Yes"}}}
	for i := range n {
		d.body = append(d.body, plain([]string{fmt.Sprintf("l%d", i+1)})...)
	}
	return d
}

func TestDialogScrollRowsPutsTheHintInTheHintRowWhenCut(t *testing.T) {
	const hint = "pgup/pgdn to scroll"
	d := scrollDialog(10)
	d.scrollHint = hint
	body := d.body
	rows := plainRows(d.rows(40, 100, 4, mocha()))
	assert.Contains(t, rows, "  why")
	assert.Contains(t, rows, "  pgup/pgdn to scroll")
	assert.Contains(t, rows, "  … 7 more lines")
	assert.Equal(t, body, d.body)
	assert.Equal(t, "why", d.note)

	d = scrollDialog(2)
	d.scrollHint = hint
	assert.NotContains(t, strings.Join(plainRows(d.rows(40, 100, 4, mocha())), "\n"), "pgup")

	d = scrollDialog(10)
	d.scrollHint = hint
	d.note = ""
	assert.Contains(t, plainRows(d.rows(40, 100, 4, mocha())), "  pgup/pgdn to scroll")
	assert.Empty(t, d.note)
}

func TestDialogScrollRowsWithNoBodyIsRows(t *testing.T) {
	d := scrollDialog(0)
	want := d.rows(40, 100, 4, mocha())
	d.scrollHint = "pgup/pgdn to scroll"
	assert.Equal(t, want, d.rows(40, 100, 4, mocha()))
}

func TestDialogScrollRowsKeepContentEvenWhenTheFooterDoesNotFit(t *testing.T) {
	d := scrollDialog(10)
	d.note = ""
	d.scrollHint = "pgup/pgdn to scroll"
	d.hints = []string{"enter to choose", "esc to close"}
	for height := 3; height <= 8; height++ {
		rows := plainRows(d.rows(40, height, 4, mocha()))
		assert.Contains(t, rows, "❭ 1. Yes", "height %d", height)
		if height == 3 {
			assert.False(t, d.scroll.cut())
			continue
		}
		assert.Contains(t, rows, "  l1", "height %d", height)
		assert.True(t, d.scroll.cut())
		if height < 7 {
			assert.NotContains(t, strings.Join(rows, "\n"), "pgup")
		} else {
			assert.Contains(t, strings.Join(rows, "\n"), d.scrollHint)
		}
	}
}

func TestDialogRowsResetTheScrollWhenNothingIsWindowed(t *testing.T) {
	lines := make([]line, 30)
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}}, pane: &pane{lines: lines}}
	d.rows(40, 100, 6, mocha())
	require.True(t, d.scroll.cut())

	d.rows(40, 5, 6, mocha())
	assert.Equal(t, scroller{}, d.scroll, "the pane has no room")

	d.rows(40, 100, 6, mocha())
	require.True(t, d.scroll.cut())
	d.pane.lines = nil
	d.rows(40, 100, 6, mocha())
	assert.Equal(t, scroller{}, d.scroll, "the pane has no lines")
}

func TestDialogScrollRowsReachesTheEndWhenTheBudgetBinds(t *testing.T) {
	d := scrollDialog(10)
	d.note = "" // the hint takes a row of its own, and the blank row above it
	d.scrollHint = "pgup/pgdn to scroll"
	d.scroll.off = 100
	rows := plainRows(d.rows(40, 9, 100, mocha()))
	assert.LessOrEqual(t, len(rows), 9)
	assert.Contains(t, rows, "  l10")
	assert.Equal(t, 9, d.scroll.off)
}

func TestDialogRowsDrawOnlyRulesWhenTheHeightIsTiny(t *testing.T) {
	d := scrollDialog(3)
	rule := strings.Repeat("─", 20)
	assert.Empty(t, d.rows(20, 0, 5, mocha()))
	assert.Equal(t, []string{rule}, plainRows(d.rows(20, 1, 5, mocha())))
	assert.Equal(t, []string{rule, rule}, plainRows(d.rows(20, 2, 5, mocha())))
	assert.Empty(t, d.areas)
}

func TestDialogRowsReserveTheLastBodyRowBeforeExtraDraftRows(t *testing.T) {
	d := fieldDialog()
	d.move(1)
	d.paste("a\nb\nc")
	full := len(d.rows(30, 100, 5, mocha()))
	d.body = plain([]string{"l1", "l2", "l3", "l4", "l5", "l6"})

	rows := plainRows(d.rows(30, full, 5, mocha()))
	assert.Len(t, rows, full)
	assert.Contains(t, rows, "  l1")
	assert.Equal(t, []string{"❭ 2. No", "  b", "  c"}, rows[len(rows)-4:len(rows)-1])

	assert.Contains(t, plainRows(d.rows(30, full+3, 5, mocha())), "  l1")

	rows = plainRows(d.rows(30, full-1, 5, mocha()))
	assert.Len(t, rows, full-1)
	assert.Contains(t, rows, "  l1")
	assert.Equal(t, []string{"❭ 2. No", "  c"}, rows[len(rows)-3:len(rows)-1])
	assert.Equal(t, "a\nb\nc", d.text(), "the draft is never trimmed")
}

func TestDialogRowsKeepEveryOptionThatFitsAndGiveTheRestToTheText(t *testing.T) {
	d := &dialog{head: []line{inset("tabs", 2)}, title: "Title", note: "note", hints: []string{"foot"}, options: []option{{label: "A"}, {label: "B"}, {label: "C"}}}
	rule := strings.Repeat("─", 20)
	opts := []string{"❭ 1. A", "  2. B", "  3. C"}
	for height, want := range map[int][]string{
		5:  {rule, opts[0], opts[1], opts[2], rule},
		6:  {rule, "tabs", opts[0], opts[1], opts[2], rule},
		7:  {rule, "tabs", "  Title", opts[0], opts[1], opts[2], rule},
		8:  {rule, "tabs", "  Title", "  note", opts[0], opts[1], opts[2], rule},
		9:  {rule, "tabs", "  Title", "  note", opts[0], opts[1], opts[2], "  foot", rule},
		10: {rule, "tabs", "  Title", "  note", "", opts[0], opts[1], opts[2], "  foot", rule},
		11: {rule, "tabs", "  Title", "  note", "", opts[0], opts[1], opts[2], "", "  foot", rule},
	} {
		assert.Equal(t, want, plainRows(d.rows(20, height, 5, mocha())), "height %d", height)
	}
}

func TestDialogRowsDrawTheFootWholeOrNotAtAll(t *testing.T) {
	d := &dialog{title: "Pick", hints: []string{strings.Repeat("hint ", 4)}, sel: 3}
	for i := range 8 {
		d.options = append(d.options, option{label: fmt.Sprintf("o%d", i+1)})
	}
	for height := 3; height < 14; height++ {
		rows := strings.Join(plainRows(d.rows(12, height, 5, mocha())), "\n")
		if n := strings.Count(rows, "hint"); n != 0 {
			assert.Equal(t, 4, n, "height %d", height)
		}
	}
}

func TestDialogRowsKeepTheSelectionAndCountWhenTheOptionsDoNotFit(t *testing.T) {
	d := &dialog{title: "Pick", sel: 3}
	for i := range 8 {
		d.options = append(d.options, option{label: fmt.Sprintf("o%d", i+1)})
	}
	rule := strings.Repeat("─", 20)
	for height, want := range map[int][]string{
		3: {rule, "❭ 4. o4", rule},
		4: {rule, "❭ 4. o4", "  4 of 8", rule},
		5: {rule, "  Pick", "❭ 4. o4", "  4 of 8", rule},
		8: {rule, "  Pick", "", "  3. o3", "❭ 4. o4", "  5. o5", "  4 of 8", rule},
	} {
		assert.Equal(t, want, plainRows(d.rows(20, height, 5, mocha())), "height %d", height)
	}
	d.rows(20, 8, 5, mocha())
	assert.Equal(t, []int{-1, -1, 3, 4, 5, -1, -1, -1, 6}, d.optionStarts, "options left out have no row")
}

func TestDialogRowsKeepTheFirstAndLastSelectionWhenTheOptionsDoNotFit(t *testing.T) {
	for _, sel := range []int{0, 7} {
		d := &dialog{title: "Pick", sel: sel}
		for i := range 8 {
			d.options = append(d.options, option{label: fmt.Sprintf("o%d", i+1)})
		}
		for height := 3; height <= 8; height++ {
			rows := plainRows(d.rows(20, height, 5, mocha()))
			require.LessOrEqual(t, len(rows), height, "sel %d height %d", sel, height)
			assert.Contains(t, rows, fmt.Sprintf("❭ %d. o%d", sel+1, sel+1), "sel %d height %d", sel, height)
			if height >= 4 {
				assert.Contains(t, rows, fmt.Sprintf("  %d of 8", sel+1), "sel %d height %d", sel, height)
			}
		}
	}
}

func TestDialogRowsNeverPassTheHeightAndRecordWhatIsDrawn(t *testing.T) {
	th := mocha()
	rule := strings.Repeat("─", 30)
	for name, d := range map[string]*dialog{
		"field beside":  fieldDialog("Later", "More"),
		"field below":   fieldDialog("Later", "More"),
		"body and note": scrollDialog(20),
	} {
		d.title = strings.Repeat("Long title ", 4)
		d.head, d.hints = []line{inset("tabs", 2)}, []string{"enter to choose"}
		if name != "body and note" {
			d.move(1)
		}
		if name == "field below" {
			d.paste("a\nb")
		}
		for height := range 20 {
			rows := plainRows(d.rows(30, height, 5, th))
			require.LessOrEqual(t, len(rows), height, "%s at %d", name, height)
			if height >= 2 {
				assert.Equal(t, rule, rows[0])
				assert.Equal(t, rule, rows[len(rows)-1])
			}
			for _, a := range d.areas {
				require.Positive(t, a.y)
				require.LessOrEqual(t, a.y+a.h, len(rows)-1)
				for _, row := range rows[a.y : a.y+a.h] {
					assert.Contains(t, []string{"What should change?", "a", "b"}, strings.TrimSpace(row[min(a.x, len(row)):]), "%s at %d", name, height)
				}
			}
			for i, at := range d.optionStarts[:max(0, len(d.optionStarts)-1)] {
				if at >= 0 {
					assert.Contains(t, rows[at], fmt.Sprintf("%d. ", i+1), "%s at %d", name, height)
				}
			}
		}
	}
}

func TestDialogRowsWithAPaneNeverPassTheHeight(t *testing.T) {
	th := mocha()
	rule := strings.Repeat("─", 30)
	lines := make([]line, 30)
	for i := range lines {
		lines[i] = plain([]string{fmt.Sprintf("p%d", i+1)})[0]
	}
	for _, list := range []int{0, 12} {
		d := fieldDialog("Later", "More")
		d.head, d.hints = []line{inset("tabs", 2)}, []string{"enter to choose"}
		d.pane = &pane{lines: lines, width: 10, most: 30, list: list}
		for height := 2; height < 40; height++ {
			rows := plainRows(d.rows(30, height, 5, th))
			require.LessOrEqual(t, len(rows), height, "list %d at %d", list, height)
			assert.Equal(t, rule, rows[0], "list %d at %d", list, height)
			assert.Equal(t, rule, rows[len(rows)-1], "list %d at %d", list, height)
		}
	}
}

func TestDialogTailFollowsTheEndUntilScrolledOffIt(t *testing.T) {
	th := mocha()
	d := scrollDialog(30)
	d.tail, d.note = true, ""
	rows := func() []string { return plainRows(d.rows(40, 10, 5, th)) }
	assert.Contains(t, rows(), "  l30")

	d.scroll.off -= d.scroll.visible
	assert.NotContains(t, rows(), "  l30")
	d.body = append(d.body, plain([]string{"l31"})...)
	assert.NotContains(t, rows(), "  l31", "scrolled up it stays put")

	d.scroll.off += 100
	rows()
	d.body = append(d.body, plain([]string{"l32"})...)
	assert.Contains(t, rows(), "  l32", "back at the end it follows again")
}

func TestDialogRowsKeepTheCursorRowOfAHeadedDrawnOptionWhenHeadRowsFillTheHeight(t *testing.T) {
	d := drawnDialog(5)
	d.head = []line{inset("  head 0", 2), inset("  head 1", 2)}
	d.sel = 4

	rows := plainRows(d.rows(20, 5, 5, mocha()))

	require.LessOrEqual(t, len(rows), 5)
	assert.Contains(t, rows, "❭   • w4")
}

func TestDialogRowsSecondFrameAllocationsDoNotGrowWithTheBody(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool randomly drops items under -race, so allocation counts vary")
	}
	allocs := func(n int) float64 {
		d := scrollDialog(n)
		d.scrollHint = "pgup/pgdn to scroll"
		d.rows(40, 20, 5, mocha())
		return testing.AllocsPerRun(10, func() { d.rows(40, 20, 5, mocha()) })
	}
	assert.LessOrEqual(t, allocs(5000), allocs(50)+2)
}

// drawnDialog has a heading over every fourth option, as the caller renders
// them.
func drawnDialog(n int) *dialog {
	d := &dialog{title: "Pick"}
	for i := range n {
		var rows []line
		if i%4 == 0 {
			rows = append(rows, inset(fmt.Sprintf("  H%d", i/4), 2))
		}
		d.options = append(d.options, option{drawn: append(rows, inset(fmt.Sprintf("    • w%d", i), 2))})
	}
	return d
}

func TestDialogDrawnOptionsAreUnnumberedWithTheCursorOnTheLastRow(t *testing.T) {
	th := mocha()
	d := drawnDialog(5)
	d.sel = 4
	rule := strings.Repeat("─", 20)
	rows := d.rows(20, 100, 5, th)
	assert.Equal(t, []string{
		rule, "  Pick", "",
		"  H0", "    • w0", "    • w1", "    • w2", "    • w3",
		"  H1", "❭   • w4", rule,
	}, plainRows(rows))
	assert.Equal(t, "  H1", rows[8], "a heading is as given")
	assert.Equal(t, fg(th.accent).Render(cursorMark)+"  • w4", rows[9])
	assert.Equal(t, []int{3, 5, 6, 7, 8, 10}, d.optionStarts)
}

func TestDialogKeyDoesNotPickADrawnOptionByDigit(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	d := drawnDialog(3)
	d.options = append(d.options, option{label: "Close"})
	picked, _ := d.key(digit('1'), &km)
	assert.False(t, picked)
	assert.Equal(t, 0, d.sel)
	picked, _ = d.key(digit('4'), &km)
	assert.True(t, picked)
	assert.Equal(t, 3, d.sel)

	d.sel = 0
	_, _ = d.key(down, &km)
	assert.Equal(t, 1, d.sel)
	_, _ = d.key(up, &km)
	assert.Equal(t, 0, d.sel)
	picked, _ = d.key(enter, &km)
	assert.True(t, picked)
}

func TestDialogRowsKeepTheSelectedDrawnOptionAndItsHeadingWithinTheHeight(t *testing.T) {
	for _, sel := range []int{0, 4, 5, 12, 13} {
		d := drawnDialog(14)
		d.sel = sel
		for height := 4; height <= 30; height++ {
			rows := plainRows(d.rows(20, height, 5, mocha()))
			require.LessOrEqual(t, len(rows), height, "sel %d height %d", sel, height)
			assert.Contains(t, rows, fmt.Sprintf("❭   • w%d", sel), "sel %d height %d", sel, height)
			if height >= 5 && height < 20 {
				assert.Contains(t, rows, fmt.Sprintf("  %d of 14", sel+1), "sel %d height %d", sel, height)
			}
			if sel%4 == 0 {
				assert.Contains(t, rows, fmt.Sprintf("  H%d", sel/4), "sel %d height %d", sel, height)
			}
		}
	}
}

func TestDialogRowsSecondFrameAllocationsDoNotGrowWithTheOptions(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool randomly drops items under -race, so allocation counts vary")
	}
	allocs := func(n int) float64 {
		d := drawnDialog(n)
		d.sel = n / 2
		d.rows(40, 20, 5, mocha())
		return testing.AllocsPerRun(10, func() { d.rows(40, 20, 5, mocha()) })
	}
	assert.LessOrEqual(t, allocs(1000), allocs(50)+2)
}

func TestInset(t *testing.T) {
	assert.Equal(t, line{text: "  ab", spans: []span{{from: 2, to: 4}}}, inset("  ab", 2))
	assert.Equal(t, []span{{from: 4, to: 4}}, inset("abcd", 9).spans, "a col past the end is clamped to it")
	assert.Equal(t, line{spans: []span{{}}}, inset("", 2), "empty source text is not a spacer")
}

// textDialog has every part that places text: title, body, note, options with
// detail, a field and hints.
func textDialog(th theme) *dialog {
	km := newKeyMap(config.DefaultKeys())
	f := newField(th, km.newline, "why")
	muted := fg(th.muted)
	return &dialog{
		title: "Pick a thing", note: "because", hints: []string{"enter to choose", "esc to close"},
		body: hangLines("", muted, "first line\nsecond", muted, 38),
		options: []option{
			{label: "Yes", detail: hangLines("", muted, "says yes", muted, 36)},
			{label: "No", field: &f},
		},
	}
}

func TestDialogLinesRecordTheTextOnly(t *testing.T) {
	th := mocha()
	d := textDialog(th)
	rows := d.lines(40, 100, 5, th)

	assert.Equal(t, [][]string{nil, {"Pick a thing"}, {"first line"}, {"second"}, {"because"}, {""}, {"1. Yes"}, {"says yes"}}, spanTexts(rows)[:8])
	assert.Equal(t, []span{{from: 2, to: 8}}, rows[6].spans, "the cursor is not text")
	assert.Equal(t, []span{{from: 2, to: 10}}, rows[7].spans, "a detail row is shifted past the gutter")
	require.Len(t, rows[8].spans, 1)
	assert.Equal(t, 2, rows[8].spans[0].from, "a field's row with its label is text from the label")
	assert.Equal(t, []span{{from: 2, to: 2 + ansi.StringWidth("enter to choose · esc to close")}}, rows[len(rows)-2].spans)
	assert.Empty(t, rows[len(rows)-1].spans, "a rule is decoration")
}

func TestDialogLinesKeepRenderedHeadSpans(t *testing.T) {
	row := line{text: "  left    right", spans: []span{{from: 2, to: 6}, {from: 10, to: 15}}}
	d := dialog{head: []line{row}, options: []option{{label: "Yes"}}}
	for _, height := range []int{4, 10} {
		assert.Equal(t, row, d.lines(20, height, 5, mocha())[1])
	}
}

func TestDialogLinesKeepTheSpansOfADrawnOptionUnderTheCursor(t *testing.T) {
	th := mocha()
	d := drawnDialog(2)
	d.sel = 1
	rows := d.lines(20, 100, 5, th)
	i := slices.IndexFunc(rows, func(r line) bool { return strings.Contains(ansi.Strip(r.text), "w1") })
	require.GreaterOrEqual(t, i, 0)

	assert.Equal(t, "❭   • w1", ansi.Strip(rows[i].text))
	assert.Equal(t, [][]string{{"  • w1"}}, spanTexts(rows[i:i+1]), "the cursor swap leaves the span")
	assert.Equal(t, []span{{from: 2, to: 8}}, d.options[1].drawn[0].spans)
	assert.Equal(t, "    • w1", d.options[1].drawn[0].text, "the option's own rows are shared and not changed")
}

func TestDialogLinesStartALineUnderTheMarkerOfACutBody(t *testing.T) {
	th := mocha()
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}}, body: wrapLines("aaa bbb ccc ddd eee fff ggg hhh iii jjj", 3)}
	d.scroll.off = 2
	rows := d.lines(30, 20, 6, th)

	i := slices.IndexFunc(rows, func(r line) bool { return strings.Contains(r.text, "earlier") })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, joinLine, rows[i+1].spans[0].join, "the row under the marker starts a line")
	assert.Equal(t, joinSpace, d.body[2].spans[0].join, "the prompt's rows are not changed")
	assert.Equal(t, joinSpace, rows[i+2].spans[0].join)
}

func TestDialogLinesRecordAPreviewUnderTheOptions(t *testing.T) {
	th := mocha()
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}}, pane: &pane{lines: plain([]string{"func main()", strings.Repeat("x", 30)})}}
	rows := d.lines(20, 100, 5, th)

	i := slices.IndexFunc(rows, func(r line) bool { return strings.Contains(r.text, "func main") })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []span{{from: 4, to: 15}}, rows[i].spans, "the frame and padding are not text")
	assert.Equal(t, [][]string{{"func main()"}, {strings.Repeat("x", 12)}}, spanTexts(rows[i:i+2]), "a wider row is cut to the box")
	assert.Empty(t, rows[i-1].spans, "the frame is decoration")
	assert.Empty(t, rows[i+2].spans)
}

func TestDialogLinesKeepTheOptionsSpansBesideAPreview(t *testing.T) {
	th := mocha()
	d := &dialog{title: "Pick", options: []option{{label: "Yes"}}, pane: &pane{lines: plain([]string{"a", "b", "c", "d"}), width: 1, most: 4, list: 12}}
	rows := d.lines(30, 100, 5, th)

	i := slices.IndexFunc(rows, func(r line) bool { return strings.Contains(ansi.Strip(r.text), "1. Yes") })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []span{{from: 2, to: 8}}, rows[i].spans, "the box's text is not the option row's")
	assert.Contains(t, ansi.Strip(rows[i].text), "┌")
	last := slices.IndexFunc(rows, func(r line) bool { return strings.Contains(ansi.Strip(r.text), "└") })
	assert.Empty(t, rows[last].spans, "a row that only pads the preview has none")
}

// assertSpansInside checks that rows' spans lie inside their rows, in order
// and without overlap.
func assertSpansInside(t *testing.T, rows []line, where string) {
	t.Helper()
	for i, r := range rows {
		w, end := ansi.StringWidth(r.text), 0
		for _, s := range r.spans {
			require.LessOrEqual(t, end, s.from, "%s row %d", where, i)
			require.LessOrEqual(t, s.from, s.to, "%s row %d", where, i)
			require.LessOrEqual(t, s.to, w, "%s row %d", where, i)
			end = s.to
		}
	}
}

func TestDialogLinesSpansStayInsideTheirRowsAtEveryWidth(t *testing.T) {
	th := mocha()
	for width := minWidth; width <= 80; width++ {
		for _, p := range []*pane{nil, {lines: wrapLines("one two three four five six seven", 12), width: 12, most: 6}, {lines: plain([]string{"a", "b", "c"}), width: 3, most: 3, list: 20}} {
			if p != nil && p.list > 0 && width < besideWidth {
				continue
			}
			for _, height := range []int{3, 4, 5, 6, 8, 10, 14, 30} {
				d := textDialog(th)
				d.head, d.pane = []line{inset("  tabs", 2)}, p
				d.options = append(d.options, option{label: "A long label that has to wrap around", detail: wrapLines("detail text that wraps too", width-4)})
				d.options = append(d.options, drawnDialog(3).options...)
				d.body = wrapLines("alpha beta gamma delta epsilon zeta eta theta iota", width-4)
				for sel := range d.options {
					d.sel = sel
					where := fmt.Sprintf("width %d height %d sel %d", width, height, sel)
					assertSpansInside(t, d.lines(width, height, 4, th), where)
					assertSpansInside(t, d.side.rows, where+" side")
				}
			}
		}
	}
}

func TestDialogSideRecordsTheBoxAtScreenColumns(t *testing.T) {
	th := mocha()
	d := &dialog{
		title:   "Pick",
		options: []option{{label: "Yes", detail: plain([]string{strings.Repeat("x", 20)})}},
		pane:    &pane{lines: plain([]string{"a", "b", "c", "d"}), width: 1, most: 4, list: 12},
	}
	rows := d.lines(40, 100, 5, th)

	top := slices.IndexFunc(rows, func(r line) bool { return strings.Contains(r.text, "┌") })
	require.GreaterOrEqual(t, top, 0)
	assert.Equal(t, top, d.side.at)
	assert.Equal(t, 12+previewGap, d.side.col, "the frames start past the list column and the gap")
	require.Len(t, d.side.rows, 6)
	assert.Empty(t, d.side.rows[0].spans, "a frame row has no text")
	assert.Empty(t, d.side.rows[5].spans)
	assert.Equal(t, []span{{from: 30, to: 31}}, d.side.rows[1].spans, "an option row wider than the list pushes its box right")
	assert.Equal(t, []span{{from: 20, to: 21}}, d.side.rows[2].spans, "a row of the box that only pads is at the list column")
	for j, want := range []string{"a", "b"} {
		assert.Equal(t, want, ansi.Strip(ansi.Cut(rows[top+1+j].text, d.side.rows[1+j].spans[0].from, d.side.rows[1+j].spans[0].to)))
	}
	assert.Equal(t, []span{{from: 2, to: 8}}, rows[top].spans, "the shared rows keep the options' spans")
}

func TestDialogSideStaysWithTheRowsWhenTheScrollHintPassIsDiscarded(t *testing.T) {
	th := mocha()
	d := &dialog{
		title: "Pick", options: []option{{label: "Yes"}}, hints: []string{"esc to close"},
		pane: &pane{lines: plain([]string{"p1", "p2", "p3"}), width: 2, most: 3, list: 12},
	}
	d.scroll.off = 1
	bare := d.lines(30, 7, 4, th)
	boxed, scrolled, starts := d.side, d.scroll, d.optionStarts
	require.Len(t, boxed.rows, 3)
	require.True(t, scrolled.cut())
	assert.Contains(t, bare[boxed.at+1].text, "p2")
	assert.Contains(t, ansi.Strip(bare[len(bare)-2].text), "esc to close")

	d.scrollHint = "pgup/pgdn to scroll"
	d.scroll.off = 1
	assert.Equal(t, bare, d.lines(30, 7, 4, th))
	assert.Equal(t, boxed, d.side)
	assert.Equal(t, scrolled, d.scroll)
	assert.Equal(t, starts, d.optionStarts)
}

func TestDialogSideIsEmptyWithoutABoxBesideTheOptions(t *testing.T) {
	th := mocha()
	d := textDialog(th)
	d.lines(40, 100, 5, th)
	assert.Empty(t, d.side.rows, "no pane")

	d.pane = &pane{lines: plain([]string{"a"}), width: 1, most: 1}
	d.lines(40, 100, 5, th)
	assert.Empty(t, d.side.rows, "a preview under the options")

	d.pane.list = 12
	d.lines(40, 100, 5, th)
	require.NotEmpty(t, d.side.rows)
	d.lines(40, 5, 5, th)
	assert.Empty(t, d.side.rows, "squeezed")
	d.lines(40, 100, 5, th)
	require.NotEmpty(t, d.side.rows)
	d.lines(40, 2, 5, th)
	assert.Empty(t, d.side.rows, "no room for more than the rules")
}

func TestFieldSlotRowOfASecretHasNoSpan(t *testing.T) {
	km := newKeyMap(config.DefaultKeys())
	f := newField(mocha(), km.newline, "key")
	f.secret = true
	f.paste("sk-secret")
	for _, head := range []string{"", "❭ "} {
		rows := fieldSlot{f: &f, head: head, indent: 2}.rows(40, 3, mocha())
		require.Len(t, rows, 1)
		assert.Empty(t, rows[0].spans, "head %q", head)
	}
}
