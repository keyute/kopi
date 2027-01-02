package app

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/keyute/kopi/internal/skill"
)

func testSkills() *skill.Set {
	set, _ := skill.NewSet("skill", []skill.Skill{{Name: "a"}, {Name: "b"}}, nil)
	return set
}

func TestQueryAt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		text      string
		line, col int
		want      Query
		ok        bool
	}{
		{name: "slash", text: "/", col: 1, want: Query{Kind: KindCommand, End: 1}, ok: true},
		{name: "partial name", text: "/re", col: 3, want: Query{Kind: KindCommand, End: 3, Text: "re"}, ok: true},
		{name: "mid name", text: "/resume x", col: 3, want: Query{Kind: KindCommand, End: 7, Text: "re"}, ok: true},
		{name: "argument", text: "/resume a", col: 9, want: Query{Kind: KindArgument, Command: "resume", Start: 8, End: 9, Text: "a"}, ok: true},
		{name: "argument before more words", text: "/resume ab cd  ", col: 9, want: Query{Kind: KindArgument, Command: "resume", Start: 8, End: 13, Text: "a"}, ok: true},
		{name: "empty argument", text: "/resume ", col: 8, want: Query{Kind: KindArgument, Command: "resume", Start: 8, End: 8}, ok: true},
		{name: "indented", text: "  /pl", col: 5, want: Query{Kind: KindCommand, Start: 2, End: 5, Text: "pl"}, ok: true},
		{name: "escaped slash", text: "//x", col: 3},
		{name: "command on later line", text: "hi\n/pl", line: 1, col: 3},
		{name: "after blank lines", text: "\n /pl", line: 1, col: 4, want: Query{Kind: KindCommand, Line: 1, Start: 1, End: 4, Text: "pl"}, ok: true},
		{name: "bare at", text: "@", col: 1, want: Query{Kind: KindReference, End: 1}, ok: true},
		{name: "mid reference", text: "see @src/main.go", col: 11, want: Query{Kind: KindReference, Start: 4, End: 16, Text: "src/ma"}, ok: true},
		{name: "at inside word", text: "a@b", col: 3},
		{name: "escaped space", text: `@my\ di`, col: 7, want: Query{Kind: KindReference, End: 7, Text: "my di"}, ok: true},
		{name: "escaped tab", text: "@a\\\tb", col: 2, want: Query{Kind: KindReference, End: 3, Text: "a"}, ok: true},
		{name: "reference in argument", text: "/resume @x", col: 10, want: Query{Kind: KindArgument, Command: "resume", Start: 8, End: 10, Text: "@x"}, ok: true},
		{name: "before slash", text: "  /plan", col: 2},
		{name: "argument of plan", text: "/plan x", col: 7, want: Query{Kind: KindArgument, Command: "plan", Start: 6, End: 7, Text: "x"}, ok: true},
		{name: "reference on second line", text: "hi\nsee @a", line: 1, col: 6, want: Query{Kind: KindReference, Line: 1, Start: 4, End: 6, Text: "a"}, ok: true},
		{name: "line after command", text: "/plan\n@a", line: 1, col: 2},
		{name: "prose", text: "hello", col: 3},
		{name: "reference after skill", text: "/skill:a @x", col: 11, want: Query{Kind: KindReference, Start: 9, End: 11, Text: "x"}, ok: true},
		{name: "reference on line after skill", text: "/skill:a\n@x", line: 1, col: 2, want: Query{Kind: KindReference, Line: 1, End: 2, Text: "x"}, ok: true},
		{name: "reference after unknown command", text: "/nope @x", col: 8, want: Query{Kind: KindReference, Start: 6, End: 8, Text: "x"}, ok: true},
		{name: "inside skill", text: "/skill:a x", col: 4, want: Query{Kind: KindCommand, End: 8, Text: "ski"}, ok: true},
		{name: "past skill", text: "/skill:a x", col: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, ok := QueryAt(tc.text, tc.line, tc.col)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, q)
		})
	}
}

func TestSpans(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []Span
	}{
		{text: "/plan x", want: []Span{{Start: 0, End: 5, Kind: KindCommand}}},
		{text: "  /plan", want: []Span{{Start: 2, End: 7, Kind: KindCommand}}},
		{text: "/nope"},
		{text: "x /plan"},
		{text: "/plan\nx"},
		{text: "@a and @b", want: []Span{{Start: 0, End: 2, Kind: KindReference}, {Start: 7, End: 9, Kind: KindReference}}},
		{text: "/resume @x", want: []Span{{Start: 0, End: 7, Kind: KindCommand}}},
		{text: "/nope @x"},
		{text: "\n\u3000/plan @x\n@y", want: []Span{{Line: 1, Start: 1, End: 6, Kind: KindCommand}}},
		{text: "\n\u3000/nope @x\n@y"},
		{text: "hi\nsee @a\\ b", want: []Span{{Line: 1, Start: 4, End: 9, Kind: KindReference}}},
		{text: "a @ b"},
		{text: "!ls @x", want: []Span{{End: 1, Kind: KindShell}}},
		{text: "!", want: []Span{{End: 1, Kind: KindShell}}},
		{text: " !ls"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.want, Spans(tc.text, nil, false, false))
		})
	}
}

func TestSpansWithSkills(t *testing.T) {
	cmd := func(line, start, end int) Span { return Span{Line: line, Start: start, End: end, Kind: KindCommand} }
	ref := func(line, start, end int) Span { return Span{Line: line, Start: start, End: end, Kind: KindReference} }
	for _, tc := range []struct {
		text string
		want []Span
	}{
		{text: "/skill:a @x /skill:b", want: []Span{cmd(0, 0, 8), ref(0, 9, 11), cmd(0, 12, 20)}},
		{text: "x /skill:a", want: []Span{cmd(0, 2, 10)}},
		{text: "//skill:a"},
		{text: "//skill:a /skill:b", want: []Span{cmd(0, 10, 18)}},
		{text: "/skill:a\nx /skill:b", want: []Span{cmd(0, 0, 8), cmd(1, 2, 10)}},
		{text: "/nope x /skill:a"},
		{text: "/plan /skill:a", want: []Span{cmd(0, 0, 5)}},
		{text: `@a\ /skill:a`, want: []Span{ref(0, 0, 12)}},
		{text: "/skill:c"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.want, Spans(tc.text, testSkills(), false, false))
		})
	}
}

func TestSpansWithKeyword(t *testing.T) {
	cmd := func(line, start, end int) Span { return Span{Line: line, Start: start, End: end, Kind: KindCommand} }
	for _, tc := range []struct {
		text string
		want []Span
	}{
		{text: "ultracode", want: []Span{cmd(0, 0, 9)}},
		{text: "Ultracode.", want: []Span{cmd(0, 0, 9)}},
		{text: "x ULTRACODE y\nultracode", want: []Span{cmd(0, 2, 11), cmd(1, 0, 9)}},
		{text: "(ultracode)", want: []Span{cmd(0, 1, 10)}},
		{text: "ultracoder"},
		{text: "myultracode"},
		{text: "ultracode_x"},
		{text: "see @ultracode", want: []Span{{Start: 4, End: 14, Kind: KindReference}}},
		{text: "@a/ultracode ultracode", want: []Span{
			{Start: 0, End: 12, Kind: KindReference}, cmd(0, 13, 22),
		}},
		{text: "/plan ultracode", want: []Span{cmd(0, 0, 5)}},
		{text: "/nope ultracode"},
		{text: "//plan ultracode", want: []Span{cmd(0, 7, 16)}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.want, Spans(tc.text, nil, true, false))
		})
	}
	assert.Nil(t, Spans("ultracode", nil, false, false), "not offered")

	set, _ := skill.NewSet("skill", []skill.Skill{{Name: "ultracode-review"}}, nil)
	assert.Equal(t, []Span{cmd(0, 0, 23)}, Spans("/skill:ultracode-review now", set, true, false), "keyword inside a skill command")
}

func TestSpansWithUltrathink(t *testing.T) {
	cmd := func(line, start, end int) Span { return Span{Line: line, Start: start, End: end, Kind: KindCommand} }
	for _, tc := range []struct {
		text string
		want []Span
	}{
		{text: "ultrathink", want: []Span{cmd(0, 0, 10)}},
		{text: "Ultrathink.", want: []Span{cmd(0, 0, 10)}},
		{text: "x ULTRATHINK y\nultrathink", want: []Span{cmd(0, 2, 12), cmd(1, 0, 10)}},
		{text: "ultrathinker"},
		{text: "myultrathink"},
		{text: "see @ultrathink", want: []Span{{Start: 4, End: 15, Kind: KindReference}}},
		{text: "/plan ultrathink", want: []Span{cmd(0, 0, 5)}},
		{text: "/nope ultrathink"},
		{text: "ultracode ultrathink", want: []Span{cmd(0, 10, 20)}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.want, Spans(tc.text, nil, false, true))
		})
	}
	assert.Nil(t, Spans("ultrathink", nil, false, false), "not in effect")
	assert.Equal(t, []Span{cmd(0, 0, 9), cmd(0, 10, 20)}, Spans("ultracode ultrathink", nil, true, true))

	set, _ := skill.NewSet("skill", []skill.Skill{{Name: "ultrathink-review"}}, nil)
	assert.Equal(t, []Span{cmd(0, 0, 24)}, Spans("/skill:ultrathink-review now", set, false, true), "keyword inside a skill command")
}

func TestSpansManyReferences(t *testing.T) {
	text := strings.Repeat("界 "+strings.Repeat("@é ", 16)+"\n", 16)
	var want []Span
	for line := 0; line < 16; line++ {
		for ref := 0; ref < 16; ref++ {
			start := 2 + 3*ref
			want = append(want, Span{Line: line, Start: start, End: start + 2, Kind: KindReference})
		}
	}
	assert.Equal(t, want, Spans(text, nil, false, false))
}

func TestMatch(t *testing.T) {
	cs := []Candidate{{Value: "planner"}, {Value: "plan"}, {Value: "execute"}}
	assert.Equal(t, cs, Match(Query{Kind: KindCommand}, cs))
	assert.Equal(t, []Candidate{{Value: "plan"}, {Value: "planner"}}, Match(Query{Kind: KindCommand, Text: "plan"}, cs))
	assert.Equal(t, []Candidate{{Value: "plan"}, {Value: "planner"}}, Match(Query{Kind: KindCommand, Text: "PLAN"}, cs))

	files := []Candidate{{Value: "docs/main-notes.md"}, {Value: "src/domain/"}, {Value: "cmd/main.go"}, {Value: "src/main/"}}
	assert.Equal(t, []Candidate{{Value: "src/main/"}, {Value: "cmd/main.go"}, {Value: "docs/main-notes.md"}, {Value: "src/domain/"}},
		Match(Query{Kind: KindReference, Text: "Main"}, files))

	dirs := []Candidate{{Value: "src/"}, {Value: "src/a.go"}}
	assert.Equal(t, []Candidate{{Value: "src/a.go"}}, Match(Query{Kind: KindReference, Text: "src/"}, dirs))

	args := []Candidate{{Value: "x-id", Label: "first", Description: "add tests"}}
	assert.Equal(t, args, Match(Query{Kind: KindArgument, Text: "tests"}, args))
	assert.Empty(t, Match(Query{Kind: KindArgument, Text: "x-id"}, args), "the hidden ID does not match")
	assert.Empty(t, Match(Query{Kind: KindCommand, Text: "tests"}, args))
}

func TestMatchResume(t *testing.T) {
	sessions := []Candidate{
		{Value: "4e5f6a7b", Label: "add tests", Modified: time.Date(2026, 11, 2, 11, 12, 23, 0, time.Local).UTC()},
		{Value: "0a1b2c3d", Label: "fix the parser", Modified: time.Date(2026, 11, 1, 10, 0, 0, 0, time.Local).UTC()},
	}
	for _, tc := range []struct {
		text string
		want []Candidate
	}{
		{"", sessions},
		{"tsts", sessions[:1]},
		{"parser", sessions[1:]},
		{"2026-11-02 11:12:23", sessions[:1]},
		{"4e5f", []Candidate{}},
	} {
		assert.Equal(t, tc.want, Match(Query{Kind: KindArgument, Command: "resume", Text: tc.text}, sessions), tc.text)
	}
}

func TestReference(t *testing.T) {
	assert.Equal(t, "@src/main.go", Reference("src/main.go"))
	assert.Equal(t, `@my\ dir/a\ b.txt`, Reference("my dir/a b.txt"))
}

func TestPromptSpans(t *testing.T) {
	cmd := func(line, start, end int) Span { return Span{Line: line, Start: start, End: end, Kind: KindCommand} }
	for _, tc := range []struct {
		text string
		want []Span
	}{
		{text: "/plan x"},
		{text: "/nope ultracode", want: []Span{cmd(0, 6, 15)}},
		{text: "x\ny /skill:a @r ultracode", want: []Span{cmd(1, 2, 10), {Line: 1, Start: 11, End: 13, Kind: KindReference}, cmd(1, 14, 23)}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.want, promptSpans(tc.text, testSkills(), true, false))
		})
	}
}

func TestShellInput(t *testing.T) {
	for _, tc := range []struct {
		text, command string
		ok            bool
	}{
		{"!ls @x", "ls @x", true},
		{"!  ls  \n", "ls", true},
		{"!", "", true},
		{" !ls", "", false},
		{"ls", "", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			command, ok := shellInput(tc.text)
			assert.Equal(t, tc.command, command)
			assert.Equal(t, tc.ok, ok)
		})
	}
}

func TestQueryAtShellInputOpensNoMenu(t *testing.T) {
	for _, text := range []string{"!ls @x", "!/pl", "!"} {
		_, ok := QueryAt(text, 0, len([]rune(text)))
		assert.False(t, ok, text)
	}
	_, ok := QueryAt(" !ls @x", 0, 7)
	assert.True(t, ok, "a leading space makes it a prompt")
}

func TestAsPrompt(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"!ls", " !ls"},
		{"![x](y)\n", " ![x](y)\n"},
		{"!", " !"},
		{" !ls", " !ls"},
		{"hello", "hello"},
		{"", ""},
	} {
		got := AsPrompt(tc.in)
		assert.Equal(t, tc.want, got, tc.in)
		_, ok := shellInput(got)
		assert.False(t, ok, tc.in)
	}
}
