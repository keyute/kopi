package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/event"
)

func btwOf(m *model) *btwDialog { return promptOf[*btwDialog](m) }

func asked(m *model, id int, q string) { send(m, event.SideQuestionAsked{ID: id, Question: q}) }

func TestBtwOpensOnAskedAndAnswersInPlace(t *testing.T) {
	m, _ := newTestModel(t, 72, 30)
	rule := strings.Repeat("─", 72)

	asked(m, 1, "what was the name of that config file again?")

	const title, status = "  Side question", "Answering…"
	assert.Equal(t, []string{
		rule,
		title + strings.Repeat(" ", 70-lipgloss.Width(title+status)) + status,
		"",
		"  what was the name of that config file again?",
		"",
		"  esc to cancel",
		rule,
	}, dialogRows(t, m))

	send(m, event.SideQuestionEnded{ID: 1, Answer: "`internal/config/ui.go`. The key map is in `Defaults()`."})

	assert.Equal(t, []string{
		rule,
		"  Side question",
		"",
		"  what was the name of that config file again?",
		"",
		"  internal/config/ui.go. The key map is in Defaults().",
		"",
		"  esc to close",
		rule,
	}, dialogRows(t, m))
	assert.Empty(t, btwOf(m).d.head)
}

func TestBtwPendingHeaderResizesAtTheFitThreshold(t *testing.T) {
	const exact = 29 // 15 for the indented title, 2 for the gap, 10 for the status, 2 for the margin.
	m, _ := newTestModel(t, exact, 30)
	asked(m, 1, "why?")
	rule := strings.Repeat("─", exact)
	wide := []string{rule, "  Side question  Answering…", "", "  why?", "", "  esc to cancel", rule}
	assert.Equal(t, wide, dialogRows(t, m))

	m.Update(tea.WindowSizeMsg{Width: exact - 1, Height: 30})
	rule = strings.Repeat("─", exact-1)
	assert.Equal(t, []string{rule, "  Side question", "  Answering…", "", "  why?", "", "  esc to cancel", rule}, dialogRows(t, m))

	m.Update(tea.WindowSizeMsg{Width: exact, Height: 30})
	assert.Equal(t, wide, dialogRows(t, m))
}

func TestBtwKeepsTheQuestionWhenSqueezed(t *testing.T) {
	m, _ := newTestModel(t, minWidth, 30)
	asked(m, 1, "why?")
	rule := strings.Repeat("─", minWidth)

	m.Update(tea.WindowSizeMsg{Width: minWidth, Height: 4})
	assert.Equal(t, []string{rule, "  Side question", "  why?", rule}, dialogRows(t, m))
	m.Update(tea.WindowSizeMsg{Width: minWidth, Height: 3})
	assert.Equal(t, []string{rule, "  why?", rule}, dialogRows(t, m))
}

func TestBtwPendingHeaderCopyOmitsPadding(t *testing.T) {
	for _, tc := range []struct {
		name  string
		width int
		want  string
	}{
		{"combined", 80, "Side question Answering…"},
		{"stacked", minWidth, "Side question\nAnswering…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newTestModel(t, tc.width, 30)
			asked(m, 1, "why?")
			first := rowWith(t, m, "Side question")
			last := rowWith(t, m, "Answering…")

			assertCopied(t, m, dragBetween(m, 0, first, 0, last+1), tc.want)
		})
	}
}

func TestBtwShowsAnError(t *testing.T) {
	m, _ := newTestModel(t, 26, 30)
	asked(m, 1, "why?")
	require.Len(t, btwOf(m).d.head, 2)

	send(m, event.SideQuestionEnded{ID: 1, Err: errors.New("failed to answer: boom")})

	rule := strings.Repeat("─", 26)
	assert.Equal(t, []string{
		rule,
		"  Side question",
		"",
		"  why?",
		"",
		"  failed to answer: boom",
		"",
		"  esc to close",
		rule,
	}, dialogRows(t, m))
	assert.Empty(t, btwOf(m).d.head)
}

func TestBtwIgnoresAnotherIDsEnd(t *testing.T) {
	m, _ := newTestModel(t, 72, 30)
	asked(m, 2, "why?")
	before := dialogRows(t, m)

	send(m, event.SideQuestionEnded{ID: 1, Answer: "old"})

	assert.Equal(t, before, dialogRows(t, m))
	assert.False(t, btwOf(m).ended)
}

func TestBtwIgnoresACancelledEnd(t *testing.T) {
	m, _ := newTestModel(t, 72, 30)
	asked(m, 1, "why?")

	send(m, event.SideQuestionEnded{ID: 1, Err: fmt.Errorf("failed to answer: %w", context.Canceled)})

	assert.False(t, btwOf(m).ended)
}

func TestBtwDismissWhileAnsweringStopsTheRequest(t *testing.T) {
	for name, k := range map[string]tea.KeyPressMsg{"esc": escape, "ctrl+c": ctrlC} {
		t.Run(name, func(t *testing.T) {
			m, c := newTestModel(t, 72, 30)
			asked(m, 7, "why?")

			press(m, k)

			assert.Equal(t, []int{7}, c.sideStops)
			assert.Nil(t, btwOf(m))
		})
	}
}

func TestBtwDismissAfterTheAnswerOnlyCloses(t *testing.T) {
	m, c := newTestModel(t, 72, 30)
	asked(m, 7, "why?")
	send(m, event.SideQuestionEnded{ID: 7, Answer: "because"})

	press(m, escape)

	assert.Empty(t, c.sideStops)
	assert.Nil(t, btwOf(m))
}

func TestBtwSwallowsOtherKeys(t *testing.T) {
	m, c := newTestModel(t, 72, 30)
	asked(m, 1, "why?")

	typeText(m, "x")
	press(m, enter)

	assert.NotNil(t, btwOf(m))
	assert.Empty(t, c.sideStops)
	assert.Empty(t, c.submitted)
}

func TestBtwClosesWithASessionChange(t *testing.T) {
	m, _ := newTestModel(t, 72, 30)
	asked(m, 1, "why?")

	send(m, event.SessionChanged{})

	assert.Nil(t, btwOf(m))
}

func TestBtwNewerQuestionReplacesTheOlder(t *testing.T) {
	m, _ := newTestModel(t, 72, 30)
	asked(m, 1, "first?")

	asked(m, 2, "second?")

	assert.Len(t, m.prompts, 1)
	assert.Equal(t, 2, btwOf(m).id)
}

func TestBtwYieldsToAnApproval(t *testing.T) {
	m, _ := newTestModel(t, 72, 30)
	asked(m, 1, "why?")

	send(m, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "ls"})

	require.NotNil(t, approvalOf(m))
	assert.Equal(t, promptApproval, m.front().kind)
	assert.NotNil(t, btwOf(m), "covered, not closed")
	assert.False(t, promptBtw.waits())
	assert.Empty(t, promptBtw.programKind())

	send(m, event.ApprovalEnded{Token: 1})

	assert.Equal(t, promptBtw, m.front().kind)
}

func TestBtwScrollsALongAnswer(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	asked(m, 1, "list them")
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("- item %d", i))
	}
	send(m, event.SideQuestionEnded{ID: 1, Answer: strings.Join(lines, "\n")})
	require.True(t, btwOf(m).d.scroll.cut())
	before := dialogRows(t, m)
	require.Len(t, before, 11, "the leading gap shares the six-row body cap")
	assert.Empty(t, before[2])
	assert.Contains(t, before[9], "to scroll")

	press(m, pgDown)
	after := dialogRows(t, m)
	require.Len(t, after, 11)
	assert.Equal(t, "  … 4 earlier lines", after[2])
	press(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	assert.Equal(t, before, dialogRows(t, m))
}

func TestBtwResizeKeepsContentWhenTheSeparatorWouldBeAlone(t *testing.T) {
	m, _ := newTestModel(t, 60, 8)
	asked(m, 1, "list them")
	send(m, event.SideQuestionEnded{ID: 1, Answer: "```\nfirst answer\nsecond answer\nthird answer\n```"})
	press(m, pgDown)
	require.Equal(t, 2, btwOf(m).d.scroll.off)
	require.Contains(t, dialogRows(t, m), "  first answer")

	for _, height := range []int{9, 8} {
		m.Update(tea.WindowSizeMsg{Width: 60, Height: height})
		assert.Contains(t, dialogRows(t, m), "  first answer", "height %d", height)
	}
}

func TestBtwCachesItsRowsByWidthAndTheme(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	asked(m, 1, "why?")
	b := btwOf(m)
	d := m.frontDialog()
	firstHead, firstBody := d.head, d.body
	require.Len(t, firstHead, 1)
	require.Len(t, firstBody, 2)
	assert.Empty(t, d.title)
	assert.Empty(t, d.note)

	m.frontDialog()
	assert.Same(t, &firstHead[0], &d.head[0])
	assert.Same(t, &firstBody[0], &d.body[0])

	const narrow = 26
	b.dialog(narrow, m.th)
	require.Len(t, d.head, 2)
	assert.NotSame(t, &firstHead[0], &d.head[0])
	assert.NotSame(t, &firstBody[0], &d.body[0])
	firstHead, firstBody = d.head, d.body

	th := latte()
	b.dialog(narrow, th)
	assert.NotSame(t, &firstHead[0], &d.head[0])
	assert.NotSame(t, &firstBody[0], &d.body[0])
	assert.Equal(t, []string{"  " + fg(th.text).Bold(true).Render("Side question"), "  " + fg(th.dim).Render("Answering…")}, texts(d.head))
	assert.Contains(t, d.body[1].text, fg(th.muted).Render("why?"))

	send(m, event.SideQuestionEnded{ID: 1, Answer: "because"})
	answered := d.body
	m.frontDialog()
	assert.Same(t, &answered[0], &d.body[0])
}

func TestStatusRefreshesOnASideAnswer(t *testing.T) {
	m, c := newTestModel(t, 40, 20)
	asked(m, 1, "why?")

	c.status.TotalCost = 1.5
	send(m, event.SideQuestionEnded{ID: 1, Answer: "because"})

	assert.InDelta(t, 1.5, m.status.TotalCost, 0)
}

func TestBtwBodyCarriesTheAnswersSpans(t *testing.T) {
	m, _ := newTestModel(t, 28, 60)
	asked(m, 1, "what is a long question that wraps")
	send(m, event.SideQuestionEnded{ID: 1, Answer: "| name | value |\n|---|---|\n| a | 1 |"})
	body := btwOf(m).dialog(28, m.th).body

	assert.Equal(t, [][]string{{""}, {"what is a long question"}, {"that wraps"}, {""}}, spanTexts(body[:4]))
	assert.Equal(t, joinSpace, body[2].spans[0].join)
	assert.Equal(t, map[cell]string{{1, 1}: "name", {1, 2}: "value", {2, 1}: "a", {2, 2}: "1"}, cellTexts(body[4:]), "the answer's table cells")
}
