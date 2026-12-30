package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
)

// usageDialog is the /usage dialog, drawn in the composer's slot.
type usageDialog struct {
	d  *dialog
	km *keyMap
	u  app.Usage
	// body is u as rows for bodyWidth and bodyTheme, kept across renders;
	// expired is the answer about the cache's lifetime it was built with.
	body      []line
	bodyWidth int
	bodyTheme theme
	expired   bool
	// wakeAt is the cache expiry the last usageWakeMsg was armed for.
	wakeAt time.Time
}

// showUsage opens the dialog on what the session has used.
func (m *model) showUsage() tea.Cmd {
	d := &dialog{presentation: &dialogPresentation{maxWidth: 48, top: "╱╲", bottom: "╲╱"}}
	m.open(promptUsage, &usageDialog{d: d, km: &m.keys, u: m.c.Usage()})
	return nil
}

// usageWakeMsg arrives when the cache an open /usage dialog shows goes cold;
// the redraw that follows any message is what flips its row.
type usageWakeMsg struct{}

// usageWake arms one usageWakeMsg for the cache expiry an open /usage dialog
// shows, since nothing else redraws an idle screen. A tick armed for an earlier
// reading only redraws.
func (m *model) usageWake() tea.Cmd {
	for _, h := range m.prompts {
		u, ok := h.prompt.(*usageDialog)
		if !ok {
			continue
		}
		at := u.u.Cache.Expires
		if at.Equal(u.wakeAt) || !time.Now().Before(at) {
			return nil
		}
		u.wakeAt = at
		return tea.Tick(time.Until(at), func(time.Time) tea.Msg { return usageWakeMsg{} })
	}
	return nil
}

// key closes on dismiss; every other key is swallowed.
func (u *usageDialog) key(m *model, msg tea.KeyPressMsg) (tea.Cmd, bool) {
	return nil, !key.Matches(msg, m.keys.dismiss)
}

// seen ends the dialog with a session switch. Anything that changes what it shows
// has it read the usage again.
func (u *usageDialog) seen(m *model, msg tea.Msg) bool {
	switch msg.(type) {
	case event.SessionChanged:
		return false
	case event.TurnStart, event.ModeChanged, event.TurnEnd, event.ToolEnd, event.TasksChanged, event.LimitsChanged, event.ModelChanged, event.SessionNamed, event.SideQuestionEnded:
		u.u, u.bodyWidth = m.c.Usage(), 0
	}
	return true
}

func (u *usageDialog) dialog(width int, th theme) *dialog {
	width = u.d.presentation.width(width)
	now := time.Now()
	expired := !u.u.Cache.Expires.IsZero() && !now.Before(u.u.Cache.Expires)
	if u.bodyWidth != width || u.bodyTheme != th || u.expired != expired {
		u.body, u.bodyWidth, u.bodyTheme, u.expired = usageBody(u.u, dialogContentWidth(width), th, now), width, th, expired
		u.d.head = []line{
			centerDialogRow(line{text: fg(th.accent).Bold(true).Render("K O P I")}, 0, width),
			centerDialogRow(inset(fg(th.muted).Render("Session usage"), 0), 0, width),
		}
	}
	u.d.body, u.d.hints = u.body, []string{binding(u.km.dismiss, "close")}
	return u.d
}

func usageBody(u app.Usage, width int, th theme, now time.Time) []line {
	var body []line
	for _, group := range [][]line{
		usageCapacity(u, width, th, now), usageContext(u, width, th),
		usageModels(u, width, th), usageSplit(u, width, th), usageFacts(u, width, th),
	} {
		if len(group) == 0 {
			continue
		}
		if len(body) > 0 {
			body = append(body, blank())
		}
		body = append(body, group...)
	}
	return body
}

// usageCapacity is the context and plan limits, then the state of the cache
// and compaction, with all percentages in the same column.
func usageCapacity(u app.Usage, width int, th theme, now time.Time) []line {
	label, text := fg(th.muted), fg(th.text)
	var rows []usageRow
	if u.ContextWindow > 0 {
		pct := float64(u.ContextTokens) * 100 / float64(u.ContextWindow)
		rows = append(rows, usageRow{
			label.Render("Context"), text.Render(compactCount(u.ContextTokens) + " / " + compactCount(u.ContextWindow)),
			usagePercent(pct, nearCompaction(u.ContextTokens, u.CompactAt), th),
		})
	}
	if l := u.Limits; l.Provider == modelProvider(u.Model) {
		for _, w := range l.Windows {
			var reset string
			if at := resetText(w.ResetsAt, l.At); at != "" {
				reset = text.Render("resets " + at)
			}
			rows = append(rows, usageRow{label.Render(oneLine(w.Label)), reset, usagePercent(w.UsedPercent, math.Round(w.UsedPercent) >= limitWarnPercent, th)})
		}
	}
	var cache usageRow
	c := u.Cache
	if c.Reported {
		cache.label = label.Render("Cache hit")
		cache.figure = usagePercent(c.Hit, false, th)
	}
	if !c.Expires.IsZero() {
		at := clockText(c.Expires, now)
		if now.Before(c.Expires) {
			cache.detail = text.Render("warm until " + at)
		} else {
			cache.detail = fg(th.warning).Render("expired " + at)
		}
	}
	var misses string
	if c.Misses == 1 {
		misses = text.Render(fmt.Sprintf("1 miss $%.2f", c.MissedCost))
	} else if c.Misses > 1 {
		misses = text.Render(fmt.Sprintf("%d misses $%.2f", c.Misses, c.MissedCost))
	}
	if cache.detail == "" {
		cache.detail, misses = misses, ""
	}
	if cache.figure != "" || cache.detail != "" {
		if cache.label == "" {
			cache.label = label.Render("Cache")
		}
		rows = append(rows, cache)
	}
	if misses != "" {
		rows = append(rows, usageRow{detail: misses})
	}
	var compaction []string
	if u.Compactions > 0 {
		compaction = append(compaction, fmt.Sprintf("%d done", u.Compactions))
	}
	if u.Summary > 0 {
		compaction = append(compaction, "last "+compactCount(u.CompactedFrom)+" → "+compactCount(u.Summary))
	}
	compactionLabel := label.Render("Compaction")
	if u.CompactAt > 0 {
		rows = append(rows, usageRow{compactionLabel, text.Render("next at " + compactCount(u.CompactAt)), ""})
		compactionLabel = ""
	}
	if len(compaction) > 0 {
		rows = append(rows, usageRow{compactionLabel, usageParts(compaction, th), ""})
	}
	return usageColumns(rows, nil, width, th)
}

func usagePercent(pct float64, warn bool, th theme) string {
	st := fg(th.text)
	if warn {
		st = fg(th.warning)
	}
	return st.Render(fmt.Sprintf("%.0f%%", pct))
}

// usageContext is a row for each category that holds some of the context, with
// its tokens and its share of the model's window.
func usageContext(u app.Usage, width int, th theme) []line {
	if u.ContextTokens <= 0 || u.ContextWindow <= 0 {
		return nil
	}
	c := u.Context
	var rows []usageRow
	for _, part := range []struct {
		name   string
		tokens int
	}{
		{"System prompt", c.SystemPrompt},
		{"Tools", c.Tools},
		{"Instructions", c.Instructions},
		{"Skills", c.Skills},
		{"Agents", c.Agents},
		{"MCP", c.MCP},
		{"Messages", c.Messages},
	} {
		if part.tokens <= 0 {
			continue
		}
		share := fmt.Sprintf("%.1f%%", float64(part.tokens)*100/float64(u.ContextWindow))
		if share == "0.0%" {
			share = "<0.1%"
		}
		rows = append(rows, usageRow{fg(th.muted).Render(part.name), fg(th.text).Render(compactCount(part.tokens)), fg(th.text).Render(share)})
	}
	return usageColumns(rows, nil, width, th)
}

// usageModels is a row for each model and the total.
func usageModels(u app.Usage, width int, th theme) []line {
	if len(u.Models) == 0 {
		return nil
	}
	var rows []usageRow
	total, totalCost := 0, 0.0
	var unpriced bool
	text := fg(th.text)
	for _, m := range u.Models {
		name := m.Model
		if name == "" {
			name = "summaries"
		}
		total += m.Tokens
		totalCost += m.Cost
		price := dollars(m.Cost)
		if m.Tokens > 0 && m.Cost == 0 {
			price = "—"
			unpriced = true
		}
		rows = append(rows, usageRow{text.Render(oneLine(name)), text.Render(compactCount(m.Tokens)), text.Render(price)})
	}
	bold := text.Bold(true)
	sum := usageRow{bold.Render("Est. at list prices"), bold.Render(compactCount(total)), bold.Render(dollars(totalCost))}
	out := usageColumns(rows, &sum, width, th)
	if unpriced {
		out = append(out, wrapRows(fg(th.dim).Render("Cost excludes unpriced models."), width)...)
	}
	return out
}

// dollars is cost as two decimals, or <$0.01 where that would show a cost as none.
func dollars(cost float64) string {
	if cost > 0 && cost < 0.005 {
		return "<$0.01"
	}
	return fmt.Sprintf("$%.2f", cost)
}

// usageSplit is a row for each purpose the models' total cost went to, with its
// share of it; nil when all of it is the main session's.
func usageSplit(u app.Usage, width int, th theme) []line {
	total := 0.0
	for _, m := range u.Models {
		total += m.Cost
	}
	s := u.Split
	main := total - (s.Agents + s.Classifier + s.Web + s.Other)
	if main <= 1e-9 {
		main = 0
	}
	if total <= 0 || main == total {
		return nil
	}
	var rows []usageRow
	for _, p := range []struct {
		name string
		cost float64
	}{{"Main", main}, {"Agents", s.Agents}, {"Classifier", s.Classifier}, {"Web", s.Web}, {"Other", s.Other}} {
		if p.cost <= 0 {
			continue
		}
		share := fmt.Sprintf("%.0f%%", p.cost*100/total)
		if share == "0%" {
			share = "<1%"
		}
		rows = append(rows, usageRow{fg(th.muted).Render(p.name), fg(th.text).Render(dollars(p.cost)), fg(th.text).Render(share)})
	}
	return usageColumns(rows, nil, width, th)
}

type usageRow struct{ label, detail, figure string }

// usageColumns right-aligns details and figures, wrapping any part that needs
// more space. The total's underline spans only its table's numeric columns.
func usageColumns(rows []usageRow, total *usageRow, width int, th theme) []line {
	a, b := 0, 0
	measure := func(r usageRow) {
		a, b = max(a, lipgloss.Width(r.detail)), max(b, lipgloss.Width(r.figure))
	}
	for _, r := range rows {
		measure(r)
	}
	if total != nil {
		measure(*total)
	}
	var out []line
	for _, r := range rows {
		out = append(out, r.lines(width, b)...)
	}
	if total != nil {
		n := a + minFlushGap + b
		if n > width {
			n = min(width, max(a, b))
		}
		out = append(out, line{text: strings.Repeat(" ", width-n) + fg(th.dim).Render(strings.Repeat("─", n)), spacer: true})
		out = append(out, total.lines(width, b)...)
	}
	return out
}

func (r usageRow) lines(width, figureWidth int) []line {
	rows := wrapRows(r.label, width)
	if len(rows) > 1 {
		rows = append(rows, line{})
	}
	if r.detail != "" {
		edge := width
		if r.figure != "" && lipgloss.Width(r.detail)+minFlushGap+figureWidth <= width {
			edge -= minFlushGap + figureWidth
		}
		rows = usagePlace(rows, r.detail, edge)
		if r.figure != "" && edge == width {
			rows = append(rows, line{})
		}
	}
	if r.figure != "" {
		rows = usagePlace(rows, r.figure, width)
	}
	return rows
}

// usagePlace puts a value on the last row when there is room, or right aligns
// it below without making its padding selectable.
func usagePlace(rows []line, value string, edge int) []line {
	i := len(rows) - 1
	if rows[i].text == "" {
		rows = rows[:i]
	} else if joined, ok := flushRight(rows[i], value, edge); ok {
		rows[i] = joined
		return rows
	}
	for _, part := range wrapRows(value, edge) {
		n := edge - lipgloss.Width(part.text)
		part.text = strings.Repeat(" ", n) + part.text
		rows = append(rows, shiftLine(part, n))
	}
	return rows
}

func usageParts(parts []string, th theme) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteString(fg(th.muted).Render(" · "))
		}
		b.WriteString(fg(th.text).Render(p))
	}
	return b.String()
}

// usageFacts is the Tokens, Time and Session rows that have something to say.
func usageFacts(u app.Usage, width int, th theme) []line {
	label := fg(th.muted)
	var facts []usageRow
	if t := u.Tokens; t != (app.Tokens{}) {
		facts = append(facts,
			usageRow{label.Render("Tokens"), usageParts([]string{compactCount(t.Input) + " in", compactCount(t.Output) + " out"}, th), ""},
			usageRow{detail: usageParts([]string{compactCount(t.CacheRead) + " read", compactCount(t.CacheWrite) + " write"}, th)},
		)
	}
	var spent []string
	if u.ModelTime >= time.Second {
		spent = append(spent, formatDuration(u.ModelTime)+" model")
	}
	if u.ToolTime >= time.Second {
		spent = append(spent, formatDuration(u.ToolTime)+" tools")
	}
	if len(spent) > 0 {
		facts = append(facts, usageRow{label.Render("Time"), usageParts(spent, th), ""})
	}
	sessionLabel := label.Render("Session")
	if u.SessionID != "" {
		facts = append(facts, usageRow{sessionLabel, fg(th.text).Render(oneLine(u.SessionID)), ""})
		sessionLabel = ""
	}
	var session []string
	if u.Messages > 0 {
		session = append(session, countText(u.Messages, "message"))
	}
	if u.ToolCalls > 0 {
		session = append(session, countText(u.ToolCalls, "tool call"))
	}
	if len(session) > 0 {
		facts = append(facts, usageRow{sessionLabel, usageParts(session, th), ""})
	}
	return usageColumns(facts, nil, width, th)
}

// clockText is t as a local time of day when it is today, else with the date.
func clockText(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}
