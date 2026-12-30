package tui

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/quota"
)

// usageFixture is a session on a plan-limited model with everything to show,
// read now. Run it inside usageBubble.
func usageFixture() app.Usage {
	now := time.Now()
	return app.Usage{
		SessionID: "0195c2d4", Messages: 42, ToolCalls: 128, Model: "openai-codex/gpt-5-codex",
		ContextTokens: 84_200, ContextWindow: 1_000_000,
		Context:   app.Context{SystemPrompt: 1_900, Tools: 8_100, Instructions: 6_200, Skills: 1_800, Agents: 1_300, MCP: 3_000, Messages: 61_900},
		CompactAt: 983_616, Compactions: 2, CompactedFrom: 152_000, Summary: 3_100, ModelTime: 12*time.Minute + 40*time.Second, ToolTime: 3*time.Minute + 5*time.Second,
		Limits: quota.Limits{Provider: "openai-codex", At: now, Windows: []quota.Window{
			{Label: "5h", UsedPercent: 23, ResetsAt: now.Add(3*time.Hour + 40*time.Minute)},
			{Label: "wk", UsedPercent: 52, ResetsAt: now.Add(4*24*time.Hour + 21*time.Hour)},
		}},
		Tokens: app.Tokens{Input: 502_000, Output: 58_000, CacheRead: 940_000, CacheWrite: 12_000},
		Models: []app.ModelUsage{
			{Model: "openai-codex/gpt-5-codex", Tokens: 1_200_000, Cost: 3.90},
			{Model: "openai-codex/gpt-5-mini", Tokens: 310_000, Cost: 0.41},
		},
		Split: app.Split{Agents: 0.80, Classifier: 0.21, Web: 0.12, Other: 0.03},
		Cache: app.Cache{Reported: true, Hit: 91, Misses: 2, MissedCost: 0.42, Expires: now.Add(3*time.Hour + 42*time.Minute)},
	}
}

// usageBubble runs f in a synctest bubble with the clock moved to noon local
// time, so a few hours either way stay in the day.
func usageBubble(t *testing.T, f func(t *testing.T)) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().Local()
		noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.Local)
		if noon.Before(now) {
			noon = noon.AddDate(0, 0, 1)
		}
		time.Sleep(noon.Sub(now))
		f(t)
	})
}

// usageRows is a screen tall enough to show the whole fixture unscrolled.
const usageRows = 210

// usageModel has /usage ready to open on u, or on usageFixture when u is nil.
func usageModel(t *testing.T, width int, u *app.Usage) (*model, *fakeController) {
	t.Helper()
	m, c := newTestModel(t, width, usageRows)
	c.usage = usageFixture()
	if u != nil {
		c.usage = *u
	}
	c.submitErr = app.ErrShowUsage
	return m, c
}

// clock is the local time d from now, in layout.
func clock(d time.Duration, layout string) string {
	return time.Now().Add(d).Local().Format(layout)
}

func openUsage(t *testing.T, m *model) []string {
	t.Helper()
	submitText(m, "/usage")
	return receiptRows(m)
}

func receiptRows(m *model) []string {
	box := m.geo.floating
	rows := screen(m)[box.Min.Y:box.Max.Y]
	for i, row := range rows {
		rows[i] = strings.TrimRight(ansi.Cut(row, box.Min.X, box.Max.X), " ")
	}
	return rows
}

func receiptText(rows []string) string {
	var text []string
	for _, row := range rows {
		text = append(text, strings.Trim(row, " │"))
	}
	return strings.Join(text, "\n")
}

func usageText(rows []line, width int) string {
	copy := selection{anchor: point{0, 0}, head: point{len(rows) - 1, width}}
	return strings.Join(strings.Fields(copy.text(rows)), " ")
}

func usageOpen(t *testing.T, m *model) *usageDialog {
	t.Helper()
	for _, h := range m.prompts {
		if u, ok := h.prompt.(*usageDialog); ok {
			return u
		}
	}
	require.FailNow(t, "no /usage dialog is open")
	return nil
}

func TestUsageShowsEveryRow(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, c := usageModel(t, 70, nil)
		c.usage.SessionID = "0195c2d4-7a3e-7b1c-9d2f-4e5a6b7c8d9e"
		resets, warm := clock(3*time.Hour+40*time.Minute, "15:04"), clock(3*time.Hour+42*time.Minute, "15:04")
		week := clock(4*24*time.Hour+21*time.Hour, "Mon 15:04")
		typeText(m, "/usage")
		assert.NotNil(t, press(m, enter), "the cache's wake")

		rows := receiptRows(m)
		t.Log("\n" + strings.Join(rows, "\n"))
		var got []string
		for _, row := range strings.Split(receiptText(rows), "\n") {
			got = append(got, strings.Join(strings.Fields(row), " "))
		}
		assert.Equal(t, []string{
			strings.Repeat("╱╲", 30),
			"",
			"K O P I",
			"Session usage",
			"Context 84.2k / 1.0m 8%",
			"5h resets " + resets + " 23%",
			"wk resets " + week + " 52%",
			"Cache hit warm until " + warm + " 91%",
			"2 misses $0.42",
			"Compaction next at 983.6k",
			"2 done · last 152.0k → 3.1k",
			"",
			"System prompt 1.9k 0.2%",
			"Tools 8.1k 0.8%",
			"Instructions 6.2k 0.6%",
			"Skills 1.8k 0.2%",
			"Agents 1.3k 0.1%",
			"MCP 3.0k 0.3%",
			"Messages 61.9k 6.2%",
			"",
			"openai-codex/gpt-5-codex 1.2m $3.90",
			"openai-codex/gpt-5-mini 310.0k $0.41",
			"─────────────",
			"Est. at list prices 1.5m $4.31",
			"",
			"Main $3.15 73%",
			"Agents $0.80 19%",
			"Classifier $0.21 5%",
			"Web $0.12 3%",
			"Other $0.03 1%",
			"",
			"Input 502.0k Output 58.0k",
			"Cache read 940.0k Cache write 12.0k",
			"Model time 12m 40s Messages 42",
			"Tool time 3m 5s Tool calls 128",
			c.usage.SessionID,
			"",
			"esc to close",
			strings.Repeat("╲╱", 30),
		}, got)
		assert.Empty(t, m.composer.value(), "the draft is accepted")
		assert.Equal(t, 1, c.usageReads)
		s := screen(m)
		assert.Len(t, s, usageRows)
		assert.Equal(t, "│"+strings.Repeat(" ", 25)+"K O P I"+strings.Repeat(" ", 26)+"│", rows[2])
		assert.Equal(t, "│"+strings.Repeat(" ", 23)+"esc to close"+strings.Repeat(" ", 23)+"│", rows[len(rows)-2], "the hint is centered inside the frame")
		assert.Equal(t, strings.Repeat(" ", 5)+strings.Repeat("╱╲", 30), s[m.geo.floating.Min.Y])
		assert.Contains(t, s[len(s)-1], "model-1", "the status line still shows")
		for _, row := range m.prompt[len(rows)-8 : len(rows)-4] {
			require.Len(t, row.spans, 7)
			assert.Equal(t, 4, row.spans[0].from, "left labels align")
			assert.Equal(t, 28, row.spans[2].to, "left values align")
			assert.Equal(t, 32, row.spans[4].from, "right labels align")
			assert.Equal(t, 56, row.spans[6].to, "right values align")
		}
		id := m.prompt[len(rows)-4]
		assert.Contains(t, id.text, fg(m.th.dim).Render(c.usage.SessionID))
		assert.Equal(t, []span{{from: 12, to: 48}}, id.spans, "the full session ID is centered and selectable")
	})
}

func TestUsageLeavesOutWhatItHasNothingFor(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(u *app.Usage)
		absent []string
	}{
		"no context window":          {func(u *app.Usage) { u.ContextWindow = 0 }, []string{"Context", "System prompt", "Messages 61.9k"}},
		"limits of another provider": {func(u *app.Usage) { u.Limits.Provider = "xai" }, []string{"5h ", "wk "}},
		"no models":                  {func(u *app.Usage) { u.Models = nil }, []string{"Est. at list prices", "gpt-5"}},
		"no tokens":                  {func(u *app.Usage) { u.Tokens = app.Tokens{} }, []string{"Input", "Output", "Cache read", "Cache write"}},
		"no cache parts":             {func(u *app.Usage) { u.Cache = app.Cache{} }, []string{"Cache hit", "warm until", "expired", "misses"}},
		"zero counts":                {func(u *app.Usage) { u.Messages, u.ToolCalls = 0, 0 }, []string{"Messages 42", "Tool calls"}},
		"no context tokens":          {func(u *app.Usage) { u.ContextTokens, u.Context = 0, app.Context{} }, []string{"System prompt", "Messages 61.9k"}},
		"an empty category":          {func(u *app.Usage) { u.Context.MCP = 0 }, []string{"MCP"}},
		"no compaction parts":        {func(u *app.Usage) { u.CompactAt, u.Compactions, u.CompactedFrom, u.Summary = 0, 0, 0, 0 }, []string{"Compaction"}},
		"no compaction yet":          {func(u *app.Usage) { u.Compactions, u.CompactedFrom, u.Summary = 0, 0, 0 }, []string{"done", "last"}},
		"no time":                    {func(u *app.Usage) { u.ModelTime, u.ToolTime = 0, 0 }, []string{"Model time", "Tool time"}},
		"no tool time":               {func(u *app.Usage) { u.ToolTime = 999 * time.Millisecond }, []string{"Tool time"}},
	} {
		t.Run(name, func(t *testing.T) {
			usageBubble(t, func(t *testing.T) {
				u := usageFixture()
				tc.change(&u)
				m, _ := usageModel(t, 60, &u)

				text := receiptText(openUsage(t, m))

				flat := strings.Join(strings.Fields(text), " ")
				for _, s := range tc.absent {
					assert.NotContains(t, flat, s)
				}
				assert.NotContains(t, text, "\n\n\n", "no group leaves its blank behind")
			})
		})
	}
}

func TestUsageWithNothingUsedShowsTheSession(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, _ := usageModel(t, 60, &app.Usage{SessionID: "0195c2d4", Model: "openai-codex/gpt-5-codex"})

		rows := openUsage(t, m)
		assert.Equal(t, []string{
			strings.Repeat("╱╲", 29), "", "K O P I", "Session usage", "0195c2d4", "",
			"esc to close", strings.Repeat("╲╱", 29),
		}, strings.Split(receiptText(rows), "\n"))
	})
}

func TestUsageWithoutLimitsOrCacheLifetime(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := usageFixture()
		u.Model, u.Limits, u.Cache.Expires = "mock/model-1", quota.Limits{}, time.Time{}
		u.Models = []app.ModelUsage{{Model: "mock/model-1", Tokens: 1_500, Cost: 0.0049}, {Model: "", Tokens: 20, Cost: 0}}
		u.Split = app.Split{}
		u.Context, u.CompactAt, u.Compactions, u.ModelTime, u.ToolTime = app.Context{Messages: 84_200}, 0, 0, 0, 0
		u.CompactedFrom, u.Summary = 0, 0
		m, _ := usageModel(t, 62, &u)

		openUsage(t, m)
		text := usageText(m.prompt, m.width)
		for _, want := range []string{
			"Context 84.2k / 1.0m 8%", "Cache hit 2 misses $0.42 91%", "Messages 84.2k 8.4%",
			"mock/model-1 1.5k <$0.01", "summaries 20 —", "Est. at list prices 1.5k <$0.01",
			"Cost excludes unpriced models.", "Input 502.0k Output 58.0k Cache read 940.0k Cache write 12.0k",
			"Messages 42 Tool calls 128 0195c2d4",
		} {
			assert.Contains(t, text, want)
		}
		for _, absent := range []string{"resets", "warm until", "expired", "Compaction", "Time", "Classifier"} {
			assert.NotContains(t, text, absent)
		}
	})
}

func TestUsageSplitTableNamesOnlyWhatWasSpent(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := usageFixture()
		u.Split = app.Split{Classifier: 0.21, Other: 0.004}
		m, _ := usageModel(t, 80, &u)

		openUsage(t, m)
		text := usageText(m.prompt, m.width)
		assert.Contains(t, text, "Est. at list prices 1.5m $4.31 Main $4.10 95% Classifier $0.21 5% Other <$0.01 <1% Input")
	})
}

func TestUsageSplitTableIsLeftOutWhenAllCostIsTheMainSessions(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := usageFixture()
		u.Split = app.Split{}
		m, _ := usageModel(t, 80, &u)

		text := receiptText(openUsage(t, m))

		assert.NotContains(t, text, "Main")
		assert.NotContains(t, text, "Classifier")
		assert.NotContains(t, text, "\n\n\n", "no group leaves its blank behind")
	})
}

func TestUsageWindowOmitsAnUnknownReset(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := usageFixture()
		u.Limits.Windows[0].ResetsAt = time.Time{}
		m, _ := usageModel(t, 60, &u)

		assert.Contains(t, strings.Join(strings.Fields(receiptText(openUsage(t, m))), " "), "Context 84.2k / 1.0m 8% 5h 23% wk resets")
	})
}

func TestUsageContextShowsATinyShareAsUnderATenth(t *testing.T) {
	u := app.Usage{ContextTokens: 84_200, ContextWindow: 1_000_000, Context: app.Context{Agents: 400, Messages: 83_800}}
	rows := usageContext(u, 60, mocha())
	require.Len(t, rows, 2)
	assert.Equal(t, "Agents 400 <0.1% Messages 83.8k 8.4%", usageText(rows, 60))
}

func TestUsagePercentWarnsWhenAsked(t *testing.T) {
	th := mocha()
	assert.Equal(t, fg(th.text).Render("90%"), usagePercent(89.5, false, th))
	assert.Equal(t, fg(th.warning).Render("90%"), usagePercent(89.5, true, th))
	assert.Equal(t, fg(th.warning).Render("150%"), usagePercent(150, true, th))
	assert.Equal(t, fg(th.text).Render("0%"), usagePercent(0, false, th))
}

func TestUsagePercentagesWarnAsTheFooterDoes(t *testing.T) {
	u := usageFixture()
	u.ContextTokens, u.ContextWindow, u.CompactAt = 899, 1000, 1000
	u.Limits.Windows[0].UsedPercent = 89.4
	u.Limits.Windows[1].UsedPercent = 89.5
	th := mocha()
	draw := func() []string { return texts(usageCapacity(u, 44, th, time.Now())) }

	rows := draw()
	assert.Contains(t, rows[0], fg(th.text).Render("90%"), "899 is under 90% of the compaction point")
	assert.Contains(t, rows[1], fg(th.text).Render("89%"), "89.4% rounds to 89%")
	assert.Contains(t, rows[2], fg(th.warning).Render("90%"), "89.5% rounds to 90%, as limitSegment does")

	u.ContextTokens = 900
	assert.Contains(t, draw()[0], fg(th.warning).Render("90%"), "context warns from 90% of the compaction point")
	u.CompactAt = 0
	assert.Contains(t, draw()[0], fg(th.text).Render("90%"), "and never while the point is unknown")
}

func TestUsageDrawsAWarningWindowInTheWarningColour(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := usageFixture()
		u.Limits.Windows[1].UsedPercent = 91
		m, _ := usageModel(t, 60, &u)
		submitText(m, "/usage")

		rows := strings.Split(m.View().Content, "\n")
		var wk string
		for _, r := range rows {
			if strings.Contains(ansi.Strip(r), "wk ") {
				wk = r
			}
		}
		assert.Contains(t, wk, fg(m.th.warning).Render("91%"))
	})
}

func TestUsagePagesBetweenItsFacts(t *testing.T) {
	m, _ := usageModel(t, 60, nil)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	reply(m, strings.Repeat("earlier answer\n\n", 40))
	before := openUsage(t, m)
	top := m.top()
	require.Greater(t, top, wheelStep)
	assert.Contains(t, before[3], "Context")
	assert.Contains(t, before[len(before)-2], "to scroll")
	assert.Contains(t, before[len(before)-2], "esc to close")
	assert.Contains(t, before[len(before)-1], "╲╱")

	press(m, pgDown)
	after := receiptRows(m)
	assert.Len(t, after, len(before))
	assert.Contains(t, after[3], "… 8 earlier lines")
	press(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	assert.Equal(t, before, receiptRows(m))

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: m.width / 2, Y: m.geo.floating.Min.Y})
	assert.Contains(t, receiptRows(m)[3], "earlier")
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: m.width / 2, Y: m.geo.floating.Min.Y})
	assert.Equal(t, before, receiptRows(m))
	assert.Equal(t, top, m.top(), "paging and wheeling inside leave the transcript in place")

	outside := tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: m.geo.floating.Min.X - 1, Y: m.geo.floating.Min.Y}
	m.Update(outside)
	assert.Equal(t, top, m.top(), "wheeling beside the receipt does not scroll the background")
	assert.Equal(t, before, receiptRows(m), "wheeling beside the receipt does not scroll the receipt")
	press(m, escape)
	assert.Equal(t, top, m.top(), "dismissing keeps the background scroll position")
	m.Update(outside)
	assert.Equal(t, top-wheelStep, m.top(), "wheeling scrolls the transcript again once dismissed")
}

func TestUnscrollableUsageBlocksBackgroundInput(t *testing.T) {
	m, _ := usageModel(t, 80, &app.Usage{SessionID: "demo"})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	paragraphs := strings.Repeat("conversation\n\n", 30)
	reply(m, paragraphs)
	send(m, sealedGroup()...)
	send(m, event.TurnEnd{})
	reply(m, paragraphs)
	openUsage(t, m)
	require.False(t, usageOpen(t, m).d.scroll.cut())
	box := m.geo.floating
	const group = "▸ Read 2 files"
	idx := slices.IndexFunc(m.view().lines, func(r line) bool { return strings.Contains(ansi.Strip(r.text), group) })
	y := box.Min.Y + 1
	top := idx - y
	require.Positive(t, top)
	m.scroll(top - m.top())
	require.Equal(t, top, m.top())
	require.NotContains(t, screen(m)[y], group, "the receipt hides the folded row")

	pressAt(m, box.Min.X, y)
	require.Equal(t, regionFloating, m.ptr.drag.region)
	assert.Nil(t, releaseAt(m, box.Min.X, y))
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: box.Max.X - 1, Y: y})
	press(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	press(m, pgDown)
	assert.Equal(t, top, m.top(), "no scroll through an unscrollable receipt")

	x := box.Min.X - 1
	for range 3 {
		pressAt(m, x, y)
		assert.Nil(t, releaseAt(m, x, y), "outside clicks cannot fold or select the background")
	}
	pressAt(m, x, y)
	assert.Equal(t, regionNone, m.ptr.drag.region)
	assert.Nil(t, moveTo(m, box.Max.X-1, 0), "an outside drag cannot arm transcript auto-scroll")
	assert.Nil(t, releaseAt(m, box.Max.X-1, 0), "an outside drag cannot copy covered rows")
	assert.Equal(t, regionNone, m.ptr.selIn)
	assert.Equal(t, top, m.top())

	press(m, ctrlC)
	assert.Contains(t, screen(m)[y], group, "the covered fold did not open")
}

func TestUsageWithoutSidesStillCoversTheBackground(t *testing.T) {
	m, _ := usageModel(t, 49, &app.Usage{SessionID: "demo"})
	m.Update(tea.WindowSizeMsg{Width: 49, Height: 24})
	openUsage(t, m)
	box := m.geo.floating
	require.Equal(t, 48, box.Dx())
	y := box.Min.Y + 1
	require.Empty(t, m.prompt[1].text, "the padding row has no side edges")
	under := strings.Repeat("x", box.Dx()) + "!"
	m.view().lines[m.top()+y] = line{text: under}

	assert.Equal(t, strings.Repeat(" ", box.Dx())+"!", screen(m)[y])
	press(m, escape)
	assert.Equal(t, under, screen(m)[y])
}

func TestUsageClearsWideGlyphsCrossingItsEdgesWithoutShiftingStyledText(t *testing.T) {
	m, _ := usageModel(t, 80, &app.Usage{SessionID: "demo"})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	openUsage(t, m)
	box := m.geo.floating
	y := box.Min.Y + 1 // the receipt's blank padding row
	require.Less(t, y, m.transcriptHeight())
	left, right := fg(m.th.warning).Bold(true), fg(m.th.accent).Underline(true)
	prefix := "e\u0301漢" + strings.Repeat("l", box.Min.X-4)
	suffix := "R" + strings.Repeat("r", m.width-box.Max.X-2)
	under := left.Render(prefix+"界") + strings.Repeat("*", box.Dx()-2) + right.Render("🧪"+suffix)
	require.Equal(t, m.width, ansi.StringWidth(under))
	m.view().lines[m.top()+y] = line{text: under}

	got := strings.Split(m.View().Content, "\n")[y]
	want := left.Render(prefix+" ") + m.prompt[1].text + right.Render(" "+suffix)
	assert.Equal(t, m.width, ansi.StringWidth(got))
	assert.Equal(t, uv.NewStyledString(want).Lines(ansi.GraphemeWidth), uv.NewStyledString(got).Lines(ansi.GraphemeWidth))
}

func singleModelUsage() app.Usage {
	u := usageFixture()
	u.Context = app.Context{Tools: 300, Messages: u.ContextTokens - 300}
	u.Limits = quota.Limits{}
	u.Cache.Misses, u.Cache.MissedCost = 0, 0
	u.Compactions, u.CompactedFrom, u.Summary = 0, 0, 0
	u.Models, u.Split = u.Models[:1], app.Split{}
	return u
}

func TestUsageShowsASingleModelEstimateOnTheFirstPageAt80x24(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := singleModelUsage()
		u.Context.MCP = 1_000
		u.Context.Messages -= u.Context.MCP
		m, _ := usageModel(t, 80, &u)
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

		openUsage(t, m)
		first := usageText(m.prompt, m.width)
		assert.Contains(t, first, "Context 84.2k / 1.0m 8% Cache hit warm until 15:42 91% Compaction next at 983.6k")
		assert.Contains(t, first, "Tools 300 <0.1% MCP 1.0k 0.1% Messages 82.9k 8.3% openai-codex/gpt-5-codex 1.2m $3.90 Est. at list prices 1.2m $3.90")
		assert.Contains(t, first, "Input 502.0k Output 58.0k")
		assert.NotContains(t, receiptText(receiptRows(m)), "─", "the rule yields even when facts still need paging")
		assert.NotContains(t, first, "0195c2d4")

		press(m, pgDown)
		second := usageText(m.prompt, m.width)
		assert.Contains(t, second, "Model time 12m 40s Messages 42 Tool time 3m 5s Tool calls 128 0195c2d4")
		assert.NotContains(t, receiptText(receiptRows(m)), "─")
		press(m, pgDown)
		assert.Equal(t, second, usageText(m.prompt, m.width), "two pages reach the end")
	})
}

func TestUsageDoesNotPageForOnlyTheUnderline(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := singleModelUsage()
		m, _ := usageModel(t, 80, &u)
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

		rows := receiptText(openUsage(t, m))
		assert.False(t, usageOpen(t, m).d.scroll.cut())
		assert.NotContains(t, rows, "to scroll")
		assert.NotContains(t, rows, "─")
		assert.Contains(t, rows, u.SessionID)
		assert.Contains(t, usageText(m.prompt, m.width), "Est. at list prices 1.2m $3.90")

		m.Update(tea.WindowSizeMsg{Width: 80, Height: 26})
		assert.False(t, usageOpen(t, m).d.scroll.cut())
		assert.Contains(t, receiptText(receiptRows(m)), "───────────")
	})
}

func TestUsagePairsSparseFacts(t *testing.T) {
	for _, tc := range []struct {
		usage app.Usage
		want  string
	}{
		{app.Usage{ToolTime: 3 * time.Second, Messages: 1}, "Tool time 3s Messages 1"},
		{app.Usage{ModelTime: 2 * time.Second, ToolCalls: 3}, "Model time 2s Tool calls 3"},
		{app.Usage{ToolCalls: 1}, "Tool calls 1"},
		{app.Usage{Tokens: app.Tokens{Output: 300}}, "Input 0 Output 300"},
	} {
		rows := usageFacts(tc.usage, 52, mocha())
		if tc.usage.Tokens != (app.Tokens{}) {
			require.Len(t, rows, 2)
			assert.Equal(t, "Cache read 0 Cache write 0", usageText(rows[1:], 52))
		} else {
			require.Len(t, rows, 1)
		}
		assertSpansInside(t, rows, tc.want)
		assert.Equal(t, tc.want, usageText(rows[:1], 52))
	}
}

func TestUsagePairsFactsByFitRatherThanFrameWidth(t *testing.T) {
	m, _ := usageModel(t, 51, &app.Usage{ToolTime: 3 * time.Second, Messages: 1})
	openUsage(t, m)
	assert.NotContains(t, strings.Join(receiptRows(m), "\n"), "│", "the receipt is narrower than the side-edge threshold")
	assert.Contains(t, usageText(m.prompt, m.width), "Tool time 3s Messages 1")
	u := usageOpen(t, m)
	require.Len(t, u.body, 1)

	m.Update(tea.WindowSizeMsg{Width: 24, Height: usageRows})
	assert.Contains(t, usageText(m.prompt, m.width), "Time 3s tools Session 1 message")
	require.Len(t, u.body, 2)
}

func TestUsageKeepsTheFirstFactWhenSqueezed(t *testing.T) {
	m, _ := usageModel(t, minWidth, &app.Usage{SessionID: "demo"})
	openUsage(t, m)
	m.Update(tea.WindowSizeMsg{Width: minWidth, Height: 3})
	assert.Equal(t, []string{strings.Repeat("╱╲", 10), "        demo", strings.Repeat("╲╱", 10)}, receiptRows(m))
}

func TestUsagePagesThroughModelFactsWhenOnlyOneBodyRowFits(t *testing.T) {
	u := app.Usage{Models: []app.ModelUsage{{Model: "provider/model", Tokens: 128, Cost: 0.01}}}
	m, _ := usageModel(t, 60, &u)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 3})
	first := openUsage(t, m)
	require.Len(t, first, 3)
	assert.Contains(t, first[1], "provider/model")

	press(m, pgDown)
	second := receiptRows(m)
	require.Len(t, second, 3)
	assert.Contains(t, second[1], "Est. at list prices")
	press(m, pgDown)
	assert.Equal(t, second, receiptRows(m), "there is no separate page for the rule")
	press(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	assert.Equal(t, first, receiptRows(m))
}

func TestUsageReflowsCapacityAndAlignsPercentages(t *testing.T) {
	for _, width := range []int{20, 24, 32, 34, 47, 48, 49, 50, 51, 52, 53, 54, 55, 60, 80} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			usageBubble(t, func(t *testing.T) {
				u := usageFixture()
				longLabel := strings.Repeat("週", 20)
				u.Limits.Windows[0].Label = longLabel
				u.Limits.Windows[0].UsedPercent, u.Limits.Windows[1].UsedPercent = 89.5, 100
				m, _ := usageModel(t, width, &u)

				rows := openUsage(t, m)
				uDialog := usageOpen(t, m)
				body := uDialog.body
				bodyWidth := uDialog.d.dimensions(width).contentWidth
				assert.Equal(t, bodyWidth, uDialog.bodyWidth)
				text := usageText(body, width)
				assert.Contains(t, text, "Context 84.2k / 1.0m 8%")
				assert.Contains(t, text, longLabel+" resets 15:40 90%")
				assert.Contains(t, text, "wk resets "+clock(4*24*time.Hour+21*time.Hour, "Mon 15:04")+" 100%")
				assert.Contains(t, text, "Cache hit warm until 15:42 91%")
				for _, row := range rows {
					assert.LessOrEqual(t, lipgloss.Width(row), width, row)
				}
				for _, pct := range []string{fg(m.th.text).Render("8%"), fg(m.th.warning).Render("90%"), fg(m.th.warning).Render("100%"), fg(m.th.text).Render("91%")} {
					found := false
					for _, row := range body {
						if strings.HasSuffix(row.text, pct) {
							assert.Equal(t, bodyWidth, lipgloss.Width(row.text))
							found = true
						}
					}
					assert.True(t, found, "percentage %q", ansi.Strip(pct))
				}
			})
		})
	}
}

func TestUsageCacheRow(t *testing.T) {
	for name, tc := range map[string]struct {
		cache func(now time.Time) app.Cache
		want  string
	}{
		"warm":        {func(now time.Time) app.Cache { return app.Cache{Expires: now.Add(time.Minute)} }, "Cache warm until 12:01"},
		"expired":     {func(now time.Time) app.Cache { return app.Cache{Expires: now.Add(-2 * time.Minute)} }, "Cache expired 11:58"},
		"no lifetime": {func(time.Time) app.Cache { return app.Cache{Reported: true, Hit: 40.4} }, "Cache hit 40%"},
		"one miss":    {func(time.Time) app.Cache { return app.Cache{Misses: 1, MissedCost: 1.234} }, "Cache 1 miss $1.23"},
		"two misses":  {func(time.Time) app.Cache { return app.Cache{Misses: 2, MissedCost: 0.5} }, "Cache 2 misses $0.50"},
		"hit and no misses": {func(now time.Time) app.Cache {
			return app.Cache{Reported: true, Hit: 100, Expires: now.Add(time.Minute)}
		}, "Cache hit warm until 12:01 100%"},
	} {
		t.Run(name, func(t *testing.T) {
			usageBubble(t, func(t *testing.T) {
				u := app.Usage{SessionID: "s", Cache: tc.cache(time.Now())}
				m, _ := usageModel(t, 60, &u)

				openUsage(t, m)

				assert.Contains(t, usageText(m.prompt, m.width), tc.want)
			})
		})
	}
}

func TestUsageCacheRowNamesTheDateWhenNotToday(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := app.Usage{SessionID: "s", Cache: app.Cache{Expires: time.Now().Add(13 * time.Hour)}}
		m, _ := usageModel(t, 60, &u)

		openUsage(t, m)
		assert.Contains(t, usageText(m.prompt, m.width), "Cache warm until "+clock(13*time.Hour, "Jan 2")+" 01:00")
	})
}

func TestUsageCacheTurnsExpiredWithTheClock(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := app.Usage{SessionID: "s", Cache: app.Cache{Expires: time.Now().Add(time.Minute)}}
		m, c := usageModel(t, 60, &u)
		openUsage(t, m)
		assert.Contains(t, usageText(m.prompt, m.width), "Cache warm until 12:01")
		assert.Equal(t, u.Cache.Expires, usageOpen(t, m).wakeAt, "opening arms the wake")
		assert.Nil(t, m.usageWake(), "one wake per expiry")

		time.Sleep(2 * time.Minute)
		m.Update(usageWakeMsg{})

		assert.Contains(t, usageText(m.prompt, m.width), "Cache expired 12:01")
		assert.Contains(t, strings.Join(texts(m.prompt), "\n"), fg(m.th.warning).Render("expired 12:01"))
		assert.Equal(t, 1, c.usageReads, "the clock alone reads nothing")
		assert.Nil(t, m.usageWake(), "an expired cache arms nothing")
	})
}

func TestUsageWakeFollowsAnExpiryReadAfterOpening(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, c := usageModel(t, 60, &app.Usage{SessionID: "s"})
		openUsage(t, m)
		assert.True(t, usageOpen(t, m).wakeAt.IsZero(), "no cache lifetime: nothing to wake for")

		c.usage.Cache.Expires = time.Now().Add(5 * time.Minute)
		send(m, event.TurnEnd{})

		assert.Equal(t, c.usage.Cache.Expires, usageOpen(t, m).wakeAt)
	})
}

func TestUsageWakeTicksAtTheExpiry(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, _ := usageModel(t, 60, &app.Usage{SessionID: "s"})
		openUsage(t, m)
		expires := time.Now().Add(5 * time.Minute)
		usageOpen(t, m).u.Cache.Expires = expires

		wake := m.usageWake()
		require.NotNil(t, wake)

		assert.Equal(t, usageWakeMsg{}, wake())
		assert.True(t, time.Now().Equal(expires), "woke at %v, not %v", time.Now(), expires)
	})
}

func TestUsageWrapsModelNamesAndLargeNumbers(t *testing.T) {
	for _, width := range []int{20, 21, 22, 40, 48} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			u := usageFixture()
			u.Models[0] = app.ModelUsage{Model: "a-provider/" + strings.Repeat("界", 30) + "-large-model-name", Tokens: 9_123_456_789_000, Cost: 1e20}
			m, _ := usageModel(t, width, &u)
			for _, row := range openUsage(t, m) {
				assert.LessOrEqual(t, lipgloss.Width(row), width, row)
			}
			text := usageText(m.prompt, width)
			assert.Contains(t, text, u.Models[0].Model+" 9123456.8m "+dollars(1e20))
			assert.Contains(t, text, "openai-codex/gpt-5-mini 310.0k $0.41")
			assert.Contains(t, text, "Est. at list prices 9123457.1m "+dollars(1e20))
		})
	}
}

func TestUsageReadsAgainOnWhatChangesIt(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := usageFixture()
		u.Limits = quota.Limits{}
		m, c := usageModel(t, 60, &u)
		assert.NotContains(t, receiptText(openUsage(t, m)), "5h")

		for i, ev := range []event.Event{event.TurnStart{}, event.ModeChanged{}, event.LimitsChanged{}, event.TurnEnd{}, event.ToolEnd{}, event.TasksChanged{}, event.ModelChanged{Model: "openai-codex/gpt-5-codex"}, event.SessionNamed{Name: "usage"}, event.SideQuestionEnded{}} {
			c.usage = usageFixture()
			c.usage.Tokens.Input = 1_000 * (i + 1)
			send(m, ev)

			assert.NotNil(t, usageOf(m), "%T keeps it open", ev)
			assert.Equal(t, i+2, c.usageReads)
			assert.Contains(t, usageText(m.prompt, m.width), "Input "+compactCount(1_000*(i+1))+" Output")
		}
		assert.Contains(t, usageText(m.prompt, m.width), "5h resets 15:40 23%")
	})
}

func TestUsageKeys(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, _ := usageModel(t, 60, nil)
		rows := openUsage(t, m)

		for _, k := range []tea.KeyPressMsg{enter, {Code: 'x'}, {Code: tea.KeyDown}, {Code: '1'}} {
			press(m, k)
			assert.NotNil(t, usageOf(m), "%v is swallowed", k)
			assert.Equal(t, rows, receiptRows(m))
		}
		assert.Empty(t, m.composer.value())

		press(m, escape)

		assert.Nil(t, usageOf(m))
		assert.NotContains(t, strings.Join(screen(m), "\n"), "Session usage")
	})
}

func TestUsageHintUsesTheDismissBinding(t *testing.T) {
	m, _ := usageModel(t, 60, &app.Usage{SessionID: "demo"})
	m.keys.dismiss.SetKeys("x")
	rows := openUsage(t, m)
	assert.Equal(t, "x to close", strings.Trim(rows[len(rows)-2], " │"))
	assert.Equal(t, strings.Repeat("╲╱", 29), strings.TrimSpace(rows[len(rows)-1]))

	press(m, escape)
	assert.NotNil(t, usageOf(m))
	press(m, digit('x'))
	assert.Nil(t, usageOf(m))
}

func TestSessionChangeClosesUsage(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, _ := usageModel(t, 60, nil)
		submitText(m, "/usage")

		send(m, event.SessionChanged{SessionID: "s2"})

		assert.Nil(t, usageOf(m))
		assert.NotContains(t, strings.Join(screen(m), "\n"), "Session usage")
	})
}

func TestUsageYieldsToAnApproval(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		m, _ := usageModel(t, 60, nil)
		submitText(m, "/usage")

		send(m, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "ls"})

		require.NotNil(t, approvalOf(m))
		assert.NotNil(t, usageOf(m), "covered, not closed")
		assert.True(t, m.geo.floating.Empty())
		send(m, event.ApprovalEnded{Token: 1})
		assert.False(t, m.geo.floating.Empty(), "the receipt returns when the approval closes")
	})
}

func TestReturningUsageCancelsABackgroundDrag(t *testing.T) {
	m, _ := usageModel(t, 80, &app.Usage{SessionID: "demo"})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	reply(m, strings.Repeat("conversation\n\n", 30))
	openUsage(t, m)
	send(m, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "ls"})
	require.True(t, m.geo.floating.Empty())
	require.Positive(t, m.transcriptHeight())
	pressAt(m, 3, 1)
	require.Equal(t, regionTranscript, m.ptr.drag.region)
	require.NotNil(t, moveTo(m, 8, 0), "the background drag arms auto-scroll")

	send(m, event.ApprovalEnded{Token: 1})
	require.False(t, m.geo.floating.Empty())
	assert.Equal(t, regionNone, m.ptr.drag.region)
	assert.Equal(t, regionNone, m.ptr.selIn)
	top := m.top()
	_, cmd := m.Update(autoScrollMsg{})
	assert.Nil(t, cmd, "the pending tick does not rearm")
	assert.Equal(t, top, m.top())
	assert.Nil(t, releaseAt(m, 8, 0), "the old drag cannot copy once the receipt returns")
}

func TestUsageCopiesTheIDAfterResizingAScrolledReceipt(t *testing.T) {
	m, c := usageModel(t, 20, nil)
	c.usage.SessionID = "界0195c2d4-7a3e-7b1c-9d2f-4e5a6b7c8d9e"
	m.Update(tea.WindowSizeMsg{Width: 20, Height: 16})
	openUsage(t, m)
	press(m, pgDown)
	require.Positive(t, usageOpen(t, m).d.scroll.off)

	box := m.geo.floating
	pressAt(m, box.Min.X+2, box.Min.Y+3)
	moveTo(m, box.Max.X, box.Max.Y)
	require.Equal(t, regionFloating, m.ptr.drag.region)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 60})
	assert.Nil(t, releaseAt(m, box.Max.X, box.Max.Y), "resize cancels the held drag")
	assert.Equal(t, regionNone, m.ptr.selIn)
	assert.False(t, usageOpen(t, m).d.scroll.cut())
	idRow := slices.IndexFunc(screen(m), func(row string) bool { return strings.Contains(row, c.usage.SessionID) })
	require.GreaterOrEqual(t, idRow, 0)
	assertCopied(t, m, dragRow(m, m.geo.floating.Min.X, m.width-1, idRow), c.usage.SessionID)
}

func TestUsageWrapsSessionDetailsAndLeavesDecorationOutOfSelection(t *testing.T) {
	usageBubble(t, func(t *testing.T) {
		u := usageFixture()
		u.SessionID = "0195c2d4-7a3e-7b1c-9d2f-4e5a6b7c8d9e"
		m, _ := usageModel(t, 20, &u)

		rows := openUsage(t, m)
		for _, r := range rows {
			assert.LessOrEqual(t, lipgloss.Width(r), 20, r)
		}
		assertSpansInside(t, m.prompt, "narrow receipt")
		text := usageText(m.prompt, m.width)
		assert.Contains(t, text, "Tokens 502.0k in · 58.0k out 940.0k read · 12.0k write")
		assert.Contains(t, text, "Time 12m 40s model · 3m 5s tools Session 42 messages · 128 tool calls "+u.SessionID)
		assert.NotContains(t, strings.Join(rows, "\n"), "│", "narrow receipts leave the side cells to content")
		assert.Contains(t, text, "openai-codex/gpt-5-codex 1.2m $3.90")
		assert.Contains(t, text, "Est. at list prices 1.5m $4.31")
		assert.NotContains(t, text, "╱")
		assert.NotContains(t, text, "╲")
		assert.NotContains(t, text, "─")
		assert.NotContains(t, text, "K O P I")
	})
}
