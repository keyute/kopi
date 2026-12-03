package tui

import (
	"bytes"
	"fmt"
	"html"
	"image/color"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
	gmtext "github.com/yuin/goldmark/text"

	"github.com/keyute/kopi/internal/event"
)

func stripped(ls []string) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = ansi.Strip(l)
	}
	return out
}

func renderMarkdown(text string, width int) []string {
	return stripped(texts(newMarkdown(width, mocha()).rows("k", text)))
}

func TestMarkdownHeadingAndParagraphAtEdge(t *testing.T) {
	assert.Equal(t, []string{"Title", "", "Some text."}, renderMarkdown("## Title\n\nSome text.\n", 40))
}

func TestMarkdownSelectionInWrappedCellStaysInIt(t *testing.T) {
	rows := newMarkdown(30, mocha()).rows("k", "| name | note |\n|---|---|\n| one two three four five six seven eight nine | zz |\n| b | y |\n")
	got := selection{point{3, 6}, point{4, 20}}.text(rows)
	assert.Equal(t, "two three four five six seven", got)
}

func TestMarkdownListUsesDash(t *testing.T) {
	assert.Equal(t, []string{"- one", "- two"}, renderMarkdown("* one\n* two", 40))
}

func TestMarkdownInlineCodeAndLinkKeepText(t *testing.T) {
	got := strings.Join(renderMarkdown("Call `Load` per [the docs](https://example.com).", 80), "\n")
	assert.Contains(t, got, "Call Load per the docs")
	assert.Contains(t, got, "https://example.com")
}

func TestMarkdownANSIThemesUsePaletteColors(t *testing.T) {
	for _, name := range []string{"ansi-dark", "ansi-light"} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name, source, visible, palette string
			}{
				{"heading", "## Title", "Title", "33"},
				{"inline code", "Call `Load` now.", "Call Load now.", "36"},
				{"fenced code", "```go\nfunc main() {}\n```", "func main() {}", "(?:3[0-7]|9[0-7])"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					lines := texts(newMarkdown(80, builtinThemes[name]()).rows("k", tc.source))
					got := strings.Join(lines, "\n")
					assert.Equal(t, tc.visible, ansi.Strip(got))
					assert.Regexp(t, `\x1b\[(?:[0-9]+;)*`+tc.palette+`(?:;[0-9]+)*m`, got)
					assert.NotRegexp(t, `\x1b\[[0-9;:]*(?:38|48|58)[;:]2[;:]`, got)
				})
			}
		})
	}
}

func TestMarkdownBodyTextUsesThemeText(t *testing.T) {
	r, g, b, _ := mocha().text.RGBA()
	got := strings.Join(texts(newMarkdown(80, mocha()).rows("k", "Some text.")), "\n")
	assert.Equal(t, "Some text.", ansi.Strip(got))
	assert.Contains(t, got, fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r>>8, g>>8, b>>8))

	got = strings.Join(texts(newMarkdown(80, builtinThemes["ansi-dark"]()).rows("k", "Some text.")), "\n")
	assert.Equal(t, "Some text.", got)
}

func TestMarkdownLinesCarryNoPaddingEscapes(t *testing.T) {
	const text = "Some text.\n\n- item one\n\n> quote"
	got := texts(newMarkdown(200, mocha()).rows("k", text))

	require.Equal(t, []string{"Some text.", "", "- item one", "", "│ quote"}, stripped(got))
	assert.Equal(t, "", got[1])
	for _, l := range got {
		assert.NotRegexp(t, `(?:\x1b\[[0-9;:]*m){2,}$`, l)
		if strings.Contains(l, "\x1b") {
			assert.True(t, strings.HasSuffix(l, "\x1b[m"), "%q", l)
		}
	}
}

func TestMarkdownReferenceLinksAcrossBlankLines(t *testing.T) {
	for _, text := range []string{
		"Read [the docs][docs].\n\nAnother paragraph.\n\n[docs]: https://example.com/docs",
		"[docs]: https://example.com/docs\n\nAnother paragraph.\n\nRead [the docs][docs].",
	} {
		got := strings.Join(renderMarkdown(text, 80), "\n")
		assert.Contains(t, got, "Read the docs")
		assert.Contains(t, got, "https://example.com/docs")
		assert.NotContains(t, got, "[docs]")
	}
}

func TestMarkdownStreamingReferenceDefinitionResolvesEarlierLink(t *testing.T) {
	md := newMarkdown(80, mocha())
	text := "Read [the docs][docs].\n\nAnother paragraph."
	got := strings.Join(stripped(texts(md.rows("k", text))), "\n")
	assert.Contains(t, got, "[the docs][docs]")

	text += "\n\n[docs]: https://example.com/docs"
	got = strings.Join(stripped(texts(md.rows("k", text))), "\n")

	assert.Contains(t, got, "Read the docs")
	assert.Contains(t, got, "https://example.com/docs")
	assert.NotContains(t, got, "[docs]")
	assert.Equal(t, renderMarkdown(text, 80), stripped(texts(md.rows("k", text))))
}

func TestMarkdownFenceIsVerbatim(t *testing.T) {
	src := "```go\nfunc A() {}\n\nfunc B() {}\n```"
	assert.Equal(t, []string{"func A() {}", "", "func B() {}"}, renderMarkdown(src, 40))
}

const streamDoc = "## Plan\n\nRead **two** files with `Read`.\n\n- first\n- second\n\n> note\n\n```go\nfunc main() {\n\n}\n```\n\nDone."

func TestMarkdownStreamingEndsLikeWholeRender(t *testing.T) {
	md := newMarkdown(40, mocha())
	var text string
	var got []string
	for _, r := range streamDoc {
		text += string(r)
		got = texts(md.rows("k", text))
	}

	assert.Equal(t, texts(newMarkdown(40, mocha()).rows("k", streamDoc)), got)
}

const streamTrickyDoc = " Results:\n| a | b |\n|---|---|\n| 1 | 2 |\n\nSee [docs][r].\n\n> quoted [q][r]\n>\n> [r]: http://example.com/long/path\n\n[r]: http://example.com/long/path\n\nTail."

func TestMarkdownStreamingTableAndDefinitionsEndLikeWholeRender(t *testing.T) {
	md := newMarkdown(40, mocha())
	var text string
	var got []string
	for _, r := range streamTrickyDoc {
		text += string(r)
		got = texts(md.rows("k", text))
	}

	assert.Equal(t, texts(newMarkdown(40, mocha()).rows("k", streamTrickyDoc)), got)
	assert.Contains(t, strings.Join(stripped(got), "\n"), "See docs (http://example.com/long/path).")
}

func TestMarkdownReplacedTextIsDrawnAfresh(t *testing.T) {
	md := newMarkdown(40, mocha())
	md.rows("k", "> # H\n> text")

	replaced := "> # H\n>\n> text"
	assert.Equal(t, renderMarkdown(replaced, 40), stripped(texts(md.rows("k", replaced))))
}

func TestMarkdownTableDirectlyAfterParagraphDraws(t *testing.T) {
	got := renderMarkdown(" Results:\n| a | b |\n|---|---|\n| 1 | 2 |", 20)

	assert.Equal(t, []string{"Results:", "", "┌───┬───┐", "│ a │ b │", "├───┼───┤", "│ 1 │ 2 │", "└───┴───┘"}, got)
}

func TestMarkdownDrawsNoControlBytesFromReferences(t *testing.T) {
	got := strings.Join(renderMarkdown("x &#27;c y\n\n&#155;2J", 40), "\n")

	assert.NotContains(t, got, "\x1b")
	assert.NotContains(t, got, "\u009b")
	assert.Contains(t, got, "2J")
}

func TestMarkdownSmallTableIsDrawnAtItsContentWidth(t *testing.T) {
	got := renderMarkdown("| a | b |\n|---|---|\n| 1 | 2 |", 60)

	assert.Equal(t, []string{"┌───┬───┐", "│ a │ b │", "├───┼───┤", "│ 1 │ 2 │", "└───┴───┘"}, got)
}

func TestMarkdownTableWiderThanTheWidthWrapsItsCells(t *testing.T) {
	const src = "| Name | Description | Default | Type | Notes |\n|---|---|---|---|---|\n| timeout | How long to wait before giving up | 30s | duration | applies per call |\n| retries | How many times | 3 | int | |"
	got := renderMarkdown(src, 82)

	assert.Equal(t, []string{
		"┌─────────┬─────────────────────────┬─────────┬──────────┬──────────────────┐",
		"│ Name    │ Description             │ Default │ Type     │ Notes            │",
		"├─────────┼─────────────────────────┼─────────┼──────────┼──────────────────┤",
		"│ timeout │ How long to wait before │ 30s     │ duration │ applies per call │",
		"│         │ giving up               │         │          │                  │",
		"├─────────┼─────────────────────────┼─────────┼──────────┼──────────────────┤",
		"│ retries │ How many times          │ 3       │ int      │                  │",
		"└─────────┴─────────────────────────┴─────────┴──────────┴──────────────────┘",
	}, got)
	assert.NotContains(t, strings.Join(got, ""), "…")
}

func TestMarkdownHTMLBlockKeepsItsClosingLine(t *testing.T) {
	assert.Equal(t, []string{"<!--", "note", "-->"}, renderMarkdown("<!--\nnote\n-->", 40))
	assert.Equal(t, []string{"<pre>", "x", "</pre>"}, renderMarkdown("<pre>\nx\n</pre>", 40))
}

func TestMarkdownDeltaRerendersOnlyLastChunk(t *testing.T) {
	md := newMarkdown(40, mocha())
	md.rows("k", "one\n\ntwo\n\nthr")
	before := md.renders

	md.rows("k", "one\n\ntwo\n\nthree")

	assert.Equal(t, 1, md.renders-before)
}

func TestMarkdownReusesListsAndOpenFences(t *testing.T) {
	md := newMarkdown(40, mocha())
	md.rows("k", "- a\n- b\n\npa")
	before := md.renders

	md.rows("k", "- a\n- b\n\npar")

	assert.Equal(t, 1, md.renders-before)
	assert.Equal(t, []string{"code", "", "more"}, renderMarkdown("```\ncode\n\nmore", 40))

	md.rows("k", "- a\n\n```\ncode")
	before = md.renders

	md.rows("k", "- a\n\n```\ncode\nmo")

	assert.Equal(t, 1, md.renders-before)
}

func TestMarkdownInlineStylesEmitTheirSGRCode(t *testing.T) {
	for src, code := range map[string]string{"**b**": "1", "*i*": "3", "~~s~~": "9"} {
		got := texts(newMarkdown(40, mocha()).rows("k", src))
		require.Len(t, got, 1)
		assert.Regexp(t, `\x1b\[(?:[0-9]+;)*`+code+`(?:;[0-9]+)*m`, got[0], src)
	}
}

func TestAssistantMarkdownReflowsOnWidthAndTheme(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.TextDelta{Text: "alpha beta gamma delta"})
	require.Equal(t, []string{"", "alpha beta gamma delta"}, body(m))

	m.Update(tea.WindowSizeMsg{Width: 20, Height: 30})
	assert.Equal(t, []string{"", "alpha beta gamma", "delta"}, body(m))
	for _, l := range m.view().lines[len(header(m.version, m.width, m.th)):] {
		assert.LessOrEqual(t, ansi.StringWidth(l.text), 20)
	}

	m.Update(tea.WindowSizeMsg{Width: 40, Height: 30})
	send(m, event.TextDelta{Text: " `code`"})
	dark := m.view().lines[len(m.view().lines)-1].text
	m.Update(tea.BackgroundColorMsg{Color: color.White})
	assert.NotEqual(t, dark, m.view().lines[len(m.view().lines)-1].text, "a new theme re-renders")
}

func TestMarkdownWrapsLongCodeLines(t *testing.T) {
	ls := texts(newMarkdown(10, mocha()).rows("k", "```\n"+strings.Repeat("x", 25)+"\n```"))
	require.Len(t, ls, 3)
	for _, l := range ls {
		assert.LessOrEqual(t, ansi.StringWidth(l), 10)
	}
}

func TestMarkdownCodeBlocksUseCodeColourForPlainText(t *testing.T) {
	r, g, b, _ := mocha().code.RGBA()
	truecolor := fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r>>8, g>>8, b>>8)
	for _, src := range []string{"```\n! gcloud auth login\n```", "```sh\n! gcloud auth login\n```"} {
		got := strings.Join(texts(newMarkdown(80, mocha()).rows("k", src)), "\n")
		assert.Equal(t, "! gcloud auth login", ansi.Strip(got))
		assert.Contains(t, got, truecolor, src)
	}

	got := strings.Join(texts(newMarkdown(80, builtinThemes["ansi-dark"]()).rows("k", "```\nplain\n```")), "\n")
	assert.Regexp(t, `\x1b\[(?:[0-9]+;)*36(?:;[0-9]+)*m`, got)

	got = strings.Join(texts(newMarkdown(80, mocha()).rows("k", "```go\nfunc main() {}\n```")), "\n")
	assert.Equal(t, "func main() {}", ansi.Strip(got))
	assert.NotContains(t, strings.SplitN(got, "func", 2)[0], truecolor, "a keyword keeps the style's colour")
}

func TestMarkdownLooseListItemKeepsItsBlocksUnderItsText(t *testing.T) {
	got := renderMarkdown("1. one\n\n   para in one\n\n   ```\n   code\n   ```\n2. two", 40)
	assert.Equal(t, []string{"1. one", "", "   para in one", "", "   code", "", "2. two"}, got)
}

func TestMarkdownResolvesEscapesAndEntities(t *testing.T) {
	assert.Equal(t, []string{"a * b & <tag>"}, renderMarkdown(`a \* b &amp; &lt;tag&gt;`, 40))
}

func TestMarkdownHardBreakStartsANewRow(t *testing.T) {
	assert.Equal(t, []string{"one", "two"}, renderMarkdown("one\\\ntwo", 40))
}

func TestMarkdownTableAlignsColumnsPerSource(t *testing.T) {
	got := renderMarkdown("| name | n |\n|:--|--:|\n| x | 1 |\n| y | 22 |", 40)
	assert.Equal(t, []string{"┌──────┬────┐", "│ name │  n │", "├──────┼────┤", "│ x    │  1 │", "│ y    │ 22 │", "└──────┴────┘"}, got)
}

func TestMarkdownTableCentresColumnsPerSource(t *testing.T) {
	got := renderMarkdown("| name | n |\n|:-:|:-:|\n| x | 1 |", 40)
	assert.Equal(t, []string{"┌──────┬───┐", "│ name │ n │", "├──────┼───┤", "│  x   │ 1 │", "└──────┴───┘"}, got)
}

func TestMarkdownEmptyHeadingIsNotTheHeadingABlockSitsUnder(t *testing.T) {
	assert.Equal(t, []string{"before", "", "after"}, renderMarkdown("before\n\n#\nafter", 30))
}

func TestMarkdownRowWithAHangingDashStaysInsideTheWidth(t *testing.T) {
	assert.Equal(t, []string{"the gate returns", "- keeps a long", "row"}, renderMarkdown("the gate returns - keeps a long row", 16))
}

func TestMarkdownLeadingDashesAreNeverSplit(t *testing.T) {
	assert.Equal(t, []string{"a --flag", "and", "--mode"}, renderMarkdown("a --flag and --mode", 8))
	want := []string{"a --flag", "and", "--mode"}
	assert.Equal(t, want, renderMarkdown("a --flag and **--mode**", 8))
	assert.Equal(t, want, renderMarkdown("# a --flag and --mode", 8))
	assert.Equal(t, want, renderMarkdown("a --flag and ~~--mode~~", 8))
}

func TestMarkdownTextHoldingThePrivateUseRuneIsNotAltered(t *testing.T) {
	got := renderMarkdown("a \ue000 b - c", 40)
	assert.Equal(t, []string{"a \ue000 b - c"}, got)
}

func TestMarkdownMultiLineCommentKeepsItsColourOnEachRow(t *testing.T) {
	got := texts(newMarkdown(40, mocha()).rows("k", "```go\n/* one\ntwo */\n```"))
	require.Len(t, got, 2)
	for _, l := range got {
		assert.Regexp(t, `^\x1b\[[0-9;]*m`, l)
	}
}

func TestMarkdownCutRowsCarryTheirStyle(t *testing.T) {
	got := texts(newMarkdown(10, mocha()).rows("k", "```go\n// "+strings.Repeat("comment ", 6)+"\n```"))
	require.Greater(t, len(got), 1)
	for _, l := range got {
		assert.Regexp(t, `^\x1b\[[0-9;]*m`, l)
		assert.Regexp(t, `\x1b\[0?m$`, l)
	}
}

func TestMarkdownTextAndLists(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"text under a heading", "## H\ntext", []string{"H", "text"}},
		{"ordered list from 3", "3. a\n4. b", []string{"3. a", "4. b"}},
		{"list item that wraps", "- one two three four five six seven\n- b", []string{"- one two three four", "  five six seven", "- b"}},
		{"ordered list from 9 to 10", "9. a b c d e f g h\n1. i j k l m n o p q r", []string{"9. a b c d e f g h", "10. i j k l m n o p", "    q r"}},
		{"quote that wraps with an empty line", "> " + strings.Repeat("word ", 8) + "\n>\n> tail", []string{"│ word word word", "│ word word word", "│ word word", "│", "│ tail"}},
		{"inline html across a line that would fit", "a <span\nid=x> b", []string{"a <span", "id=x> b"}},
		{"inline html across a line", "x <span\nclass=\"y\">z</span> w", []string{"x <span", "class=\"y\">z</span> w"}},
		{"empty heading", "#\n\nb", []string{"b"}},
		{"nested list", "- a\n  - b\n- c", []string{"- a", "  - b", "- c"}},
		{"empty items keep their marker", "1.\n2. two", []string{"1.", "2. two"}},
		{"empty bullet", "-\n- b", []string{"-", "- b"}},
		{"task checkbox", "- [x] done\n- [ ] todo", []string{"- [x] done", "- [ ] todo"}},
		{"indented code", "    a := 1\n    b := 2", []string{"a := 1", "b := 2"}},
		{"thematic break", "a\n\n---\n\nb", []string{"a", "", strings.Repeat("─", 20), "", "b"}},
		{"inline html as written", "a <b>bold</b> c", []string{"a <b>bold</b> c"}},
		{"image as text and URL", "![alt](https://e.com/i)", []string{"alt", "(https://e.com/i)"}},
		{"code span across a line", "a `b\nc` d", []string{"a b c d"}},
		{"footnote read as a link reference", "a[^1]\n\n[^1]: note", []string{"a^1 (note)"}},
		{"escaped entity", `\&amp; &amp;`, []string{"&amp; &"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, renderMarkdown(tc.src, 20))
		})
	}
}

func TestMarkdownLinksDrawOnceWithTheirTarget(t *testing.T) {
	for _, tc := range []struct {
		name, src, want, target string
	}{
		{"autolink", "<https://e.com/a>", "https://e.com/a", "https://e.com/a"},
		{"link text equal to the URL", "[https://e.com/a](https://e.com/a)", "https://e.com/a", "https://e.com/a"},
		{"escaped target", "[https://e.com/a_b](https://e.com/a\\_b)", "https://e.com/a_b", "https://e.com/a_b"},
		{"reference in target", "[a](https://e.com/?x=1&amp;y=2)", "a (https://e.com/?x=1&y=2)", "https://e.com/?x=1&y=2"},
		{"empty text", "[](https://e.com)", "https://e.com", "https://e.com"},
		{"empty image text", "![](https://e.com/i.png)", "https://e.com/i.png", "https://e.com/i.png"},
		{"email autolink", "<me@e.com>", "me@e.com", "mailto:me@e.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := texts(newMarkdown(60, mocha()).rows("k", tc.src))
			require.Len(t, got, 1)
			assert.Equal(t, tc.want, ansi.Strip(got[0]))
			assert.Contains(t, got[0], "\x1b]8;;"+tc.target)
		})
	}
}

func TestMarkdownWideTableFitsTheWidthInsideAList(t *testing.T) {
	const src = "- | a | b |\n  |---|---|\n  | " + "xxxxxxxxxxxxxxxxxxxx | yyyyyyyyyyyyyyyyyyyy |"
	for _, l := range renderMarkdown(src, 20) {
		assert.LessOrEqual(t, ansi.StringWidth(l), 20)
	}
}

func TestMarkdownGruvboxDiffLinesAreNotDrawnInThePageColour(t *testing.T) {
	got := texts(newMarkdown(40, builtinThemes["gruvbox-dark"]()).rows("k", "```diff\n-old\n+new\n```"))
	require.Len(t, got, 2)
	assert.Contains(t, got[0], "\x1b[38;2;251;73;52m-old")
	assert.Contains(t, got[1], "\x1b[38;2;184;187;38m+new")

	got = texts(newMarkdown(40, mocha()).rows("k", "```diff\n-old\n+new\n```"))
	assert.Contains(t, got[0], "\x1b[38;2;243;139;168m-old")
	assert.Contains(t, got[1], "\x1b[38;2;166;227;161m+new")
}

func TestMarkdownCodeStylesNeverUseTheirPageColour(t *testing.T) {
	for name, mk := range builtinThemes {
		th := mk()
		page := styles.Get(th.codeTheme).Get(chroma.Background).Background
		style := codeStyle(th.codeTheme, th.code)
		for _, tt := range style.Types() {
			if tt != chroma.Background {
				assert.NotEqual(t, page, style.Get(tt).Colour, "%s: %v", name, tt)
			}
		}
	}
}

func TestMarkdownCodeWithoutAKnownLanguageUsesTheCodeColour(t *testing.T) {
	r, g, b, _ := mocha().code.RGBA()
	truecolor := fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r>>8, g>>8, b>>8)
	for _, src := range []string{"```\nx := 1\n```", "```nosuchlanguage\nx := 1\n```"} {
		for range 2 {
			got := texts(newMarkdown(40, mocha()).rows("k", src))
			require.Len(t, got, 1)
			assert.Contains(t, got[0], truecolor, src)
		}
	}
	lexersMu.Lock()
	defer lexersMu.Unlock()
	l, ok := lexerFor["nosuchlanguage"]
	assert.True(t, ok)
	assert.Nil(t, l)
	assert.NotContains(t, lexerFor, "")
}

func TestMarkdownTableWithoutRoomForACellPerColumnIsPipeText(t *testing.T) {
	const src = "| a | b | c |\n|---|---|---|\n| 1 | 2 | 3 |"
	assert.Equal(t, []string{"| a | b | c", "|", "|---|---|---", "|", "| 1 | 2 | 3", "|"}, renderMarkdown(src, 12))
}

func TestMarkdownParagraphNewlineIsARowBreak(t *testing.T) {
	assert.Equal(t, []string{"one", "two three"}, renderMarkdown("one\ntwo three", 40))
}

func TestMarkdownTableHeaderIsBold(t *testing.T) {
	const src = "| aa bb | x |\n|---|---|\n| cc dd | y |"
	for _, width := range []int{40, 10} {
		got := texts(newMarkdown(width, mocha()).rows("k", src))
		var head, cell string
		for _, l := range got {
			if strings.Contains(l, "aa") {
				head = l
			}
			if strings.Contains(l, "cc") {
				cell = l
			}
		}
		assert.Regexp(t, `\x1b\[1;[0-9;]*maa`, head, width)
		assert.NotRegexp(t, `\x1b\[1;[0-9;]*mcc`, cell, width)
	}
}

func TestMarkdownNarrowingKeepsAColumnsLongestWord(t *testing.T) {
	const src = "| File | Change | Why |\n|---|---|---|\n| `internal/tui/markdown.go` | rewritten over goldmark with a long text | glamour had no hook for tables at all |"
	got := renderMarkdown(src, 60)
	assert.Contains(t, got[3], "│ internal/tui/markdown.go │")
	assert.Equal(t, "│                          │ over goldmark │ no hook for   │", got[4])
}

func TestMarkdownLinkIsItsTextAndThenItsURLInDim(t *testing.T) {
	th := mocha()
	got := texts(newMarkdown(60, th).rows("k", "[a](https://e.com)"))
	require.Len(t, got, 1)
	assert.Equal(t, "a (https://e.com)", ansi.Strip(got[0]))
	r, g, b, _ := th.dim.RGBA()
	assert.Contains(t, got[0], fmt.Sprintf("\x1b[38;2;%d;%d;%dm (https://e.com)", r>>8, g>>8, b>>8))
	assert.Equal(t, 1, strings.Count(got[0], "\x1b]8;;https://e.com\a"))

	assert.Equal(t, []string{"a"}, renderMarkdown("[a]()", 60))
}

func TestMarkdownQuoteBreakAndTableBordersHaveTheirColours(t *testing.T) {
	th := mocha()
	seq := func(c color.Color) string {
		r, g, b, _ := c.RGBA()
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r>>8, g>>8, b>>8)
	}
	quote := texts(newMarkdown(40, th).rows("k", "> quoted"))
	require.Len(t, quote, 1)
	assert.Contains(t, quote[0], seq(th.muted)+"quoted")

	rule := texts(newMarkdown(40, th).rows("k", "---"))
	require.Len(t, rule, 1)
	assert.Contains(t, rule[0], seq(th.dim)+"─")

	for _, row := range texts(newMarkdown(40, th).rows("k", "| a |\n|---|\n| 1 |")) {
		assert.Contains(t, row, seq(th.dim))
	}
}

func TestMarkdownHeadingLevelsDifferInSGR(t *testing.T) {
	got := texts(newMarkdown(40, mocha()).rows("k", "# a b\n\n## c d\n\n### e f"))
	require.Len(t, got, 5)
	h, tx := "38;2;250;179;135", "38;2;205;214;244"
	assert.Equal(t, "\x1b[1;4;"+h+";4ma\x1b[m\x1b["+h+";4m \x1b[m\x1b[1;4;"+h+";4mb\x1b[m", got[0])
	assert.Equal(t, "\x1b[1;"+h+"mc\x1b[m\x1b[1;"+h+"m d\x1b[m", got[2])
	assert.Equal(t, "\x1b[1;"+tx+"me\x1b[m\x1b[1;"+tx+"m f\x1b[m", got[4])
}

var markdownTags = regexp.MustCompile(`(?s)<[^>]*>`)

var markdownImageAlt = regexp.MustCompile(`<img [^>]*?alt="([^"]*)"[^>]*>`)

// inOrder reports whether want is a subsequence of got.
func inOrder(want, got string) bool {
	g := []rune(got)
	j := 0
	for _, r := range want {
		for j < len(g) && g[j] != r {
			j++
		}
		if j == len(g) {
			return false
		}
		j++
	}
	return true
}

func squashSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

func runeCounts(s string) map[rune]int {
	m := map[rune]int{}
	for _, r := range s {
		m[r]++
	}
	return m
}

func TestMarkdownProperties(t *testing.T) {
	const hyphens = "The well-known read-only plan-mode profile - which is chosen from the mode the gate returns - keeps a long-running renderer from being re-drawn on every key-press - end"
	const wide3 = "| File | Change | Why |\n|---|---|---|\n| `tui/markdown.go` | rewritten over goldmark | glamour had no hook |"
	const wide5 = "| Name | Description | Default | Type | Notes |\n|---|---|---|---|---|\n| timeout | How long to wait | 30s | duration | per call |"
	const cjk = "| 名前 | 説明 |\n|---|---|\n| タイムアウト | 待機する **bold** [l](https://x.io) |"
	corpus := []string{
		"# Title\n\nSome text.", "a paragraph\nover two lines",
		"> quoted text\n> over two lines", "- one\n- two\n  - nested",
		"- [ ] todo\n- [x] done", "```go\nfunc main() {}\n```", "```\nplain fence long line\n```",
		"    indented", "above\n\n---\n\nbelow", "| a | b |\n|---|---|\n| 1 | 2 |", "<div>\nhtml block\n</div>",
		"`code`, *em*, **strong**, ~~strike~~, [link](https://x.io/a-b), ![alt](a.png), <https://x.io> <b>raw</b>",
		"hard\\\nbreak and a \\* escape &amp; &lt;entity&gt;",
		"- `c` **s** [l](https://x.io)\n- > quoted\n- ```\n  fenced\n  ```",
		"> - ~~struck~~ ![i](a.png)\n>\n> ```\n> fenced\n> ```",
		hyphens, "- " + hyphens, "> " + hyphens,
		"| a | b |\n|:-:|--:|\n| x | 1 |", "| a&#10;bee | c |\n|---|---|\n| 1 | 2 |", wide3, wide5, cjk,
		"- item\n\n  | a | b |\n  |---|---|\n  | one two three | four five six |", "> | k | v |\n> |---|---|\n> | key | a value long enough to wrap |",
		"one paragraph\n\n#\n\nanother paragraph", "first line\nsecond line with a --flag\nthird - line",
		"| a | b | c | d | e | f | g |\n|---|---|---|---|---|---|---|\n| 1 | 2 | 3 | 4 | five words | 6 | 7 |",
		"1. **First**\n\n   Explained here.\n\n   ```sh\n   ! kopi login --flag=value\n   ```\n\n2. **Second**\n   - nested bullet\n     > and a quote",
	}
	th := mocha()
	for _, src := range corpus {
		var buf bytes.Buffer
		require.NoError(t, markdownEngine.Convert([]byte(clean(src)), &buf))
		text := squashSpace(html.UnescapeString(markdownTags.ReplaceAllString(markdownImageAlt.ReplaceAllString(buf.String(), "$1"), "")))
		want := runeCounts(text)
		// A wrapped table's cells interleave, so a table's runes are only counted.
		ordered := !strings.Contains(buf.String(), "<table>")
		cells := tableCells(src)
		boxed := strings.ContainsAny(src, boxGlyphs)

		for width := 1; width <= 120; width++ {
			marked := newMarkdown(width, th).rows("k", src)
			rows := texts(marked)
			for _, r := range rows {
				if ansi.StringWidth(r) > rowLimit(width, r) {
					require.FailNowf(t, "row too wide", "width %d for %q: %q", width, src, ansi.Strip(r))
				}
			}

			drawn := squashSpace(ansi.Strip(strings.Join(rows, "\n")))
			if ordered && !inOrder(text, drawn) {
				require.FailNowf(t, "text out of order", "at width %d for %q: %q", width, src, drawn)
			}
			got := runeCounts(drawn)
			for r, n := range want {
				if got[r] < n {
					require.FailNowf(t, "text dropped", "rune %q at width %d for %q", r, width, src)
				}
			}

			var inSpans []string
			for r, row := range marked {
				w, end := ansi.StringWidth(row.text), 0
				for _, s := range row.spans {
					require.True(t, end <= s.from && s.from <= s.to && s.to <= w, "span %v out of place in row %d (width %d) at width %d for %q: %q", s, r, w, width, src, ansi.Strip(row.text))
					end = s.to
					inSpans = append(inSpans, ansi.Strip(ansi.Cut(row.text, s.from, s.to)))
				}
			}
			held := squashSpace(strings.Join(inSpans, "\n"))
			if ordered && !inOrder(text, held) {
				require.FailNowf(t, "spans out of order", "at width %d for %q: %q", width, src, held)
			}
			for r, n := range want {
				if runeCounts(held)[r] < n {
					require.FailNowf(t, "text outside the spans", "rune %q at width %d for %q", r, width, src)
				}
			}
			all := selection{anchor: point{0, 0}, head: point{len(marked) - 1, ansi.StringWidth(marked[len(marked)-1].text)}}
			copied := squashSpace(all.text(marked))
			for r, n := range want {
				if runeCounts(copied)[r] < n {
					require.FailNowf(t, "text missing from the copy", "rune %q at width %d for %q", r, width, src)
				}
			}
			if !boxed {
				require.False(t, strings.ContainsAny(copied, boxGlyphs), "a rule or a bar is copied at width %d for %q: %q", width, src, copied)
				require.False(t, strings.ContainsAny(held, boxGlyphs), "a rule or a bar is in a span at width %d for %q: %q", width, src, held)
			}
			inCells := cellTexts(marked)
			if !boxed && slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(ansi.Strip(r), "┌") }) {
				require.NotEmpty(t, inCells, "a drawn table has no cell spans at width %d for %q", width, src)
			}
			if len(inCells) > 0 {
				for c, want := range cells {
					require.Equal(t, want, strings.Join(strings.Fields(inCells[c]), " "), "cell %v at width %d for %q", c, width, src)
				}
			}

			if width != 80 && width != 24 {
				continue
			}
			md := newMarkdown(width, th)
			var streamed []line
			for i := range len(src) + 1 {
				streamed = md.rows("k", src[:i])
			}
			require.Equal(t, marked, streamed, "streamed reply differs at width %d for %q", width, src)
		}
	}
}

const boxGlyphs = "│┌┬┐├┼┤└┴┘─"

// tableCells is the text of each cell of the one table in src, by position, as
// the reply draws it.
func tableCells(src string) map[cell]string {
	text := []byte(clean(src))
	doc := markdownEngine.Parser().Parse(gmtext.NewReader(text))
	md := newMarkdown(80, mocha())
	out := map[cell]string{}
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || (n.Kind() != east.KindTableHeader && n.Kind() != east.KindTableRow) {
			return ast.WalkContinue, nil
		}
		r := 1
		for p := n.PreviousSibling(); p != nil; p = p.PreviousSibling() {
			r++
		}
		c := 0
		for td := n.FirstChild(); td != nil; td = td.NextSibling() {
			c++
			out[cell{r, c}] = strings.Join(strings.Fields(ansi.Strip(md.inline(td, text, lipgloss.NewStyle()))), " ")
		}
		return ast.WalkSkipChildren, nil
	})
	return out
}

// rowLimit is width, except that at width 1 a rune of two columns cannot be split.
func rowLimit(width int, row string) int {
	if width == 1 && strings.ContainsFunc(ansi.Strip(row), func(r rune) bool { return ansi.StringWidth(string(r)) > 1 }) {
		return 2
	}
	return width
}

func FuzzMarkdown(f *testing.F) {
	for _, s := range []string{
		"| a |\n|---|\n| 1 | 2 | 3 |", "| a | b |\n|---|---|\n| 1 |", "- a\n  - b\n\n    c\n> q\n```go\nx\n", "1. a\n\n   | x | y |\n   |:-:|--:|\n   | 日本 | `c` |",
		"[a][b]\n\n[b]: <u> \"t\"", "a  \nb\\\nc &#10; d", "<div>\n*x*\n</div>\n\n<!-- c", "***a** b* ~~c~~ `d` <https://e.com> ![i](u)", "# h\n===\n---\n- [ ] t\n- [x] u",
		"> > - 1. ```\n> > - 1. x", "|a|\n|-|\n|\\||", "\t- tab\n\t\tcode", "a\n-", "a \ue000 b - c", "| a | b |\n|---|---|\n| [l](https://e.com/x-y) | **b** - c |",
	} {
		f.Add(s, uint8(20))
	}
	f.Fuzz(func(t *testing.T, src string, w uint8) {
		if len(src) > 400 {
			return
		}
		width := int(w%100) + 1
		rows := texts(newMarkdown(width, mocha()).rows("k", src))
		for _, r := range rows {
			require.LessOrEqual(t, ansi.StringWidth(r), rowLimit(width, r), "row %q", ansi.Strip(r))
		}

		var buf bytes.Buffer
		require.NoError(t, markdownEngine.Convert([]byte(clean(src)), &buf))
		want := runeCounts(squashSpace(clean(html.UnescapeString(markdownTags.ReplaceAllString(markdownImageAlt.ReplaceAllString(buf.String(), "$1"), "")))))
		got := runeCounts(squashSpace(ansi.Strip(strings.Join(rows, "\n"))))
		for r, n := range want {
			require.GreaterOrEqual(t, got[r], n, "rune %q missing from %q", r, rows)
		}

		md := newMarkdown(width, mocha())
		var streamed []string
		for i := range len(src) + 1 {
			streamed = texts(md.rows("k", src[:i]))
		}
		require.Equal(t, rows, streamed, "streamed reply differs")
	})
}

func TestCodeBlocks(t *testing.T) {
	text := "```go\nfunc main() {\n\treturn\n}\n```\n\n```\nplain\n```\n\n    indented\n\n- item\n\n  ```sh\n  task test\n  ```\n\n```\n```\n"
	assert.Equal(t, []codeBlock{
		{"go", "func main() {\n\treturn\n}"},
		{"", "plain"},
		{"", "indented"},
		{"sh", "task test"},
	}, codeBlocks(text))
	assert.Empty(t, codeBlocks("no code `inline`"))
	assert.Equal(t, []codeBlock{{"", "first\r\n\r\nsecond"}}, codeBlocks("```\r\nfirst\r\n\r\nsecond\r\n```\r\n"))
	assert.Empty(t, codeBlocks("```\r\n\r\n```\r\n"))
}

// cellTexts is the text under the spans of each table cell, put together by
// their joins.
func cellTexts(rows []line) map[cell]string {
	out := map[cell]string{}
	started := map[cell]bool{}
	for _, r := range rows {
		for _, s := range r.spans {
			if s.cell == (cell{}) {
				continue
			}
			switch {
			case s.join == joinSpace:
				out[s.cell] += " "
			case s.join == joinLine && started[s.cell]:
				out[s.cell] += "\n"
			}
			started[s.cell] = true
			out[s.cell] += ansi.Strip(ansi.Cut(r.text, s.from, s.to))
		}
	}
	return out
}

func TestMarkdownQuoteSpansSkipTheBar(t *testing.T) {
	rows := newMarkdown(16, mocha()).rows("k", "> quoted that is long enough to wrap\n>\n> second")
	assert.Equal(t, [][]string{{"quoted that is"}, {"long enough to"}, {"wrap"}, {""}, {"second"}}, spanTexts(rows))
	assert.Equal(t, "quoted that is long enough to wrap\n\nsecond", spanText(rows))
}

func TestMarkdownListSpansKeepTheTextsIndent(t *testing.T) {
	src := "- one two three four five six\n\n  second para\n\n  - nested\n  ```\n  code  x\n  ```\n- two"
	rows := newMarkdown(16, mocha()).rows("k", src)
	assert.Equal(t, [][]string{
		{"- ", "one two three"},
		{"four five six"},
		{""},
		{"  ", "second para"},
		{""},
		{"  ", "- ", "nested"},
		{""},
		{"  ", "code  x"},
		{""},
		{"- ", "two"},
	}, spanTexts(rows), "a marker and an indent in front of a line are text; the wrap's indent is not")
	assert.Equal(t, joinSpace, rows[1].spans[0].join)
}

func TestMarkdownNestedBlockSpans(t *testing.T) {
	th := mocha()
	rows := newMarkdown(16, th).rows("k", "- > quoted text that wraps around\n- b")
	assert.Equal(t, [][]string{{"- ", "quoted text"}, {"that wraps"}, {"around"}, {"- ", "b"}}, spanTexts(rows), "the quote's bar is in no span")

	rows = newMarkdown(16, th).rows("k", "> - item text that wraps around\n>   more")
	assert.Equal(t, [][]string{{"- ", "item text"}, {"that wraps"}, {"around"}, {"  ", "more"}}, spanTexts(rows), "the list's marker is text, the bar is not")
}

func TestMarkdownTableSpans(t *testing.T) {
	th := mocha()
	for name, tc := range map[string]struct {
		src   string
		width int
		want  map[cell]string
	}{
		"fitting": {"| a | b |\n|---|---|\n| x | 1 |", 40, map[cell]string{{1, 1}: "a", {1, 2}: "b", {2, 1}: "x", {2, 2}: "1"}},
		"narrowed with cells of different heights": {
			"| a | b |\n|---|---|\n| one two three four | five six seven eight |", 20,
			map[cell]string{{1, 1}: "a", {1, 2}: "b", {2, 1}: "one two three four", {2, 2}: "five six seven eight"},
		},
		"right and centre aligned": {
			"| l | c | r |\n|:--|:-:|--:|\n| a | b | c |\n| long | longer | longest |", 60,
			map[cell]string{{1, 1}: "l", {1, 2}: "c", {1, 3}: "r", {2, 1}: "a", {2, 2}: "b", {2, 3}: "c", {3, 1}: "long", {3, 2}: "longer", {3, 3}: "longest"},
		},
		"aligned and narrowed": {
			"| l | c | r |\n|:--|:-:|--:|\n| a | b | c |\n| long words here | longer words | longest words ever |", 30,
			map[cell]string{{1, 1}: "l", {1, 2}: "c", {1, 3}: "r", {2, 1}: "a", {2, 2}: "b", {2, 3}: "c", {3, 1}: "long words here", {3, 2}: "longer words", {3, 3}: "longest words ever"},
		},
		"empty cell": {"| a | b |\n|---|---|\n| | x |", 40, map[cell]string{{1, 1}: "a", {1, 2}: "b", {2, 1}: "", {2, 2}: "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			rows := newMarkdown(tc.width, th).rows("k", tc.src)
			got := cellTexts(rows)
			for c, want := range tc.want {
				assert.Equal(t, want, strings.Join(strings.Fields(got[c]), " "), "cell %v", c)
			}
			assert.Len(t, got, len(tc.want))
			for _, r := range rows {
				if strings.ContainsAny(ansi.Strip(r.text), "┌├└") {
					assert.Nil(t, r.spans, "a rule is decoration: %q", ansi.Strip(r.text))
				}
			}
		})
	}

	rows := newMarkdown(40, th).rows("k", "| a | b |\n|---|---|\n| | x |")
	n := 0
	for _, r := range rows {
		for _, s := range r.spans {
			if s.cell == (cell{2, 1}) {
				n++
				assert.Equal(t, s.from, s.to, "an empty cell is an empty span")
			}
		}
	}
	assert.Equal(t, 1, n, "an empty cell can still be found")

	rows = newMarkdown(20, th).rows("k", "| a | b |\n|---|---|\n| one two three four | five |")
	for _, r := range rows {
		if len(r.spans) > 0 {
			assert.Len(t, r.spans, 2, "every cell has a span on every row of its table row: %q", ansi.Strip(r.text))
		}
	}
}

func TestMarkdownMermaid(t *testing.T) {
	const sequence = "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```"
	const er = "```mermaid\nerDiagram\n  CUSTOMER ||--o{ ORDER : places\n```"
	const flow = "```mermaid\ngraph LR\n  A --> B;\n```"
	drawn := strings.Join(renderMarkdown(sequence, 80), "\n")
	assert.Contains(t, drawn, "│ Alice │")
	assert.Contains(t, drawn, "│ Bob │")
	assert.NotContains(t, drawn, "->>")
	assert.Contains(t, strings.Join(renderMarkdown(er, 80), "\n"), "│ CUSTOMER │")

	source := []string{"sequenceDiagram", "  Alice->>Bob: Hi"}
	assert.Equal(t, source, renderMarkdown(strings.TrimSuffix(sequence, "\n```"), 80), "an open fence shows its source")
	assert.Equal(t, []string{"graph LR", "  A --> B;"}, renderMarkdown(flow, 80), "a flowchart shows its source")
	assert.Equal(t, []string{"classDiagram", "  A <|-- B"}, renderMarkdown("```mermaid\nclassDiagram\n  A <|-- B\n```", 80), "a type it cannot draw shows its source")
	narrow := renderMarkdown(sequence, 16)
	assert.Equal(t, "sequenceDiagram", narrow[0], "a diagram wider than the width shows its source")
	assert.NotContains(t, strings.Join(narrow, ""), "│")

	for _, c := range []struct{ open, closed string }{
		{"> ```mermaid\n> sequenceDiagram\n> Alice->>Bob: Hi\n> ", "> ```mermaid\n> sequenceDiagram\n> Alice->>Bob: Hi\n> ```"},
		{"- ```mermaid\n  sequenceDiagram\n  Alice->>Bob: Hi\n  ", "- ```mermaid\n  sequenceDiagram\n  Alice->>Bob: Hi\n  ```"},
	} {
		shown := strings.Join(renderMarkdown(c.open, 80), "\n")
		assert.Contains(t, shown, "Alice->>Bob: Hi", "an open fence in a container shows its source: %q", c.open)
		assert.NotContains(t, shown, "│ Alice │", "%q", c.open)
		assert.Contains(t, strings.Join(renderMarkdown(c.closed, 80), "\n"), "│ Alice │", "%q", c.closed)
	}

	for width := 1; width <= 120; width++ {
		for _, row := range renderMarkdown(sequence+"\n\n"+er, width) {
			assert.LessOrEqual(t, lipgloss.Width(row), width, "width %d", width)
		}
	}
}

func TestMarkdownMermaidStreamingEndsLikeWholeRender(t *testing.T) {
	const doc = "Here:\n\n```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```\n\nDone."
	md := newMarkdown(80, mocha())
	var got []line
	// A prefix ending at a line break is the fence open with the same HTML as
	// the closed one, so one growth step is only the closing fence.
	for end := range len(doc) {
		if doc[end] == '\n' {
			md.rows("k", doc[:end+1])
		}
	}
	got = md.rows("k", doc)
	want := newMarkdown(80, mocha()).rows("k", doc)

	assert.Equal(t, want, got)
	assert.Contains(t, strings.Join(stripped(texts(got)), "\n"), "│ Alice │")
}

func TestMarkdownMermaidSelectionCopiesTheDrawing(t *testing.T) {
	rows := newMarkdown(80, mocha()).rows("k", "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```")
	copied := selection{point{0, 0}, point{len(rows), 0}}.text(rows)

	assert.Contains(t, copied, "│ Alice │")
	assert.Contains(t, copied, "│ Bob │")
	for _, r := range rows {
		require.Len(t, r.spans, 1)
		assert.Equal(t, span{to: lipgloss.Width(r.text), join: joinLine}, r.spans[0])
		assert.Equal(t, strings.TrimRight(ansi.Strip(r.text), " "), ansi.Strip(r.text), "no padding on the right")
	}
}
