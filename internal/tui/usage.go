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
	m.open(promptUsage, &usageDialog{d: &dialog{title: "Usage"}, km: &m.keys, u: m.c.Usage()})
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
	now := time.Now()
	expired := !u.u.Cache.Expires.IsZero() && !now.Before(u.u.Cache.Expires)
	if u.bodyWidth != width || u.bodyTheme != th || u.expired != expired {
		u.body, u.bodyWidth, u.bodyTheme, u.expired = usageBody(u.u, dialogContentWidth(width), th, now), width, th, expired
	}
	u.d.body, u.d.hints = u.body, []string{binding(u.km.dismiss, "close")}
	return u.d
}

// usageBody is the dialog's rows for width: the bars, the context's categories,
// the models, the split of their cost and the facts, a group with no rows left out.
func usageBody(u app.Usage, width int, th theme, now time.Time) []line {
	bars := usageBars(u)
	facts := usageFacts(u, th, now)
	col, pctWidth := 0, 0
	for _, b := range bars {
		col = max(col, lipgloss.Width(b.label))
		pctWidth = max(pctWidth, len(percentText(b.pct)))
	}
	for _, f := range facts {
		col = max(col, lipgloss.Width(f.label))
	}
	col += 2
	label := func(s string, col int) string {
		return fg(th.muted).Render(s) + strings.Repeat(" ", col-lipgloss.Width(s))
	}
	text := fg(th.text)

	barCol := min(col, max(3, width-pctWidth))
	withBar := width-barCol >= barCells+1+pctWidth
	var bar, fact []string
	for _, b := range bars {
		row := label(cut(b.label, barCol-2), barCol)
		if withBar {
			row += percentBar(b.pct, b.warn, th)
		} else {
			row += percentStyle(b.warn, th).Render(fmt.Sprintf("%*s", pctWidth, percentText(b.pct)))
		}
		if b.tail != "" && lipgloss.Width(row)+2+lipgloss.Width(b.tail) <= width {
			row += "  " + text.Render(b.tail)
		}
		bar = append(bar, row)
	}
	for _, f := range facts {
		fact = append(fact, label(f.label, col)+f.value)
	}
	body := []line{blank()}
	for _, group := range [][]string{bar, usageContext(u, width, th), usageModels(u, width, th), usageSplit(u, width, th), fact} {
		if len(group) == 0 {
			continue
		}
		if len(body) > 1 {
			body = append(body, blank())
		}
		for _, row := range group {
			body = append(body, inset(cut(row, width), 0))
		}
	}
	return body
}

type usageBar struct {
	label string
	pct   float64
	// warn is judged as the footer judges the same figure: a context bar warns
	// near compaction, a plan window from limitWarnPercent.
	warn bool
	tail string
}

// usageBars is the context and, when the plan limits are the session model's
// provider's, a bar for each window.
func usageBars(u app.Usage) []usageBar {
	var bars []usageBar
	if u.ContextWindow > 0 {
		pct := float64(u.ContextTokens) * 100 / float64(u.ContextWindow)
		bars = append(bars, usageBar{
			label: "Context", pct: pct, warn: nearCompaction(u.ContextTokens, u.CompactAt),
			tail: compactCount(u.ContextTokens) + " / " + compactCount(u.ContextWindow),
		})
	}
	if l := u.Limits; l.Provider == modelProvider(u.Model) {
		for _, w := range l.Windows {
			b := usageBar{label: w.Label, pct: w.UsedPercent, warn: math.Round(w.UsedPercent) >= limitWarnPercent}
			if text := resetText(w.ResetsAt, l.At); text != "" {
				b.tail = "resets " + text
			}
			bars = append(bars, b)
		}
	}
	return bars
}

// percentBar is pct as a bar of barCells cells and the rounded percent in at
// least four cells, both in the warning colour when warn; over 100 fills the bar.
func percentBar(pct float64, warn bool, th theme) string {
	style := percentStyle(warn, th)
	filled := min(barCells, max(0, int(math.Round(pct*barCells/100))))
	return style.Render(strings.Repeat("▰", filled)) + fg(th.dim).Render(strings.Repeat("▱", barCells-filled)) +
		" " + style.Render(percentText(pct))
}

func percentText(pct float64) string {
	return fmt.Sprintf("%4s", fmt.Sprintf("%.0f%%", pct))
}

func percentStyle(warn bool, th theme) lipgloss.Style {
	if warn {
		return fg(th.warning)
	}
	return fg(th.text)
}

// usageContext is a row for each category that holds some of the context, with
// its tokens and its share of the model's window.
func usageContext(u app.Usage, width int, th theme) []string {
	if u.ContextTokens <= 0 || u.ContextWindow <= 0 {
		return nil
	}
	c := u.Context
	var rows [][3]string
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
		rows = append(rows, [3]string{part.name, compactCount(part.tokens), share})
	}
	return usageColumns(rows, width, fg(th.muted), th)
}

// usageModels is a row for each model and the total.
func usageModels(u app.Usage, width int, th theme) []string {
	if len(u.Models) == 0 {
		return nil
	}
	var rows [][3]string
	total, totalCost := 0, 0.0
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
		}
		rows = append(rows, [3]string{name, compactCount(m.Tokens), price})
	}
	rows = append(rows, [3]string{"Total cost", compactCount(total), dollars(totalCost)})
	return usageColumns(rows, width, fg(th.text), th)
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
func usageSplit(u app.Usage, width int, th theme) []string {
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
	var rows [][3]string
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
		rows = append(rows, [3]string{p.name, dollars(p.cost), share})
	}
	return usageColumns(rows, width, fg(th.muted), th)
}

// usageColumns aligns rows of a name and two right-aligned figures, cutting the
// names to leave the figures whole within width; name styles a name.
func usageColumns(rows [][3]string, width int, name lipgloss.Style, th theme) []string {
	var w, a, b int
	for _, r := range rows {
		w, a, b = max(w, lipgloss.Width(r[0])), max(a, lipgloss.Width(r[1])), max(b, lipgloss.Width(r[2]))
	}
	room := width - a - b
	gaps := 2 * max(1, min(2, (room-1)/2))
	// Widen the gaps one cell at a time after reserving a cell and an ellipsis for the label.
	gaps = min(6, max(gaps, room-min(w, 2)))
	w = min(w, max(1, room-gaps))
	left, right := strings.Repeat(" ", (gaps+1)/2), strings.Repeat(" ", gaps/2)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		n := cut(r[0], w)
		out = append(out, name.Render(n)+strings.Repeat(" ", w-lipgloss.Width(n))+
			fg(th.text).Render(left+fmt.Sprintf("%*s", a, r[1])+right+fmt.Sprintf("%*s", b, r[2])))
	}
	return out
}

type usageFact struct{ label, value string }

// usageFacts is the Tokens, Cache, Compaction, Time and Session rows that have
// something to say.
func usageFacts(u app.Usage, th theme, now time.Time) []usageFact {
	sep, text := fg(th.muted).Render(" · "), fg(th.text)
	join := func(parts []string) string {
		var b strings.Builder
		for i, p := range parts {
			if i > 0 {
				b.WriteString(sep)
			}
			b.WriteString(text.Render(p))
		}
		return b.String()
	}
	var facts []usageFact
	if t := u.Tokens; t != (app.Tokens{}) {
		facts = append(facts, usageFact{"Tokens", join([]string{
			compactCount(t.Input) + " in", compactCount(t.Output) + " out", compactCount(t.CacheRead) + " read", compactCount(t.CacheWrite) + " write",
		})})
	}
	var cache []string
	c := u.Cache
	if c.Reported {
		cache = append(cache, text.Render(fmt.Sprintf("%.0f%% hit", c.Hit)))
	}
	if !c.Expires.IsZero() {
		if now.Before(c.Expires) {
			cache = append(cache, text.Render("warm until "+clockText(c.Expires, now)))
		} else {
			cache = append(cache, fg(th.warning).Render("expired "+clockText(c.Expires, now)))
		}
	}
	if c.Misses > 0 {
		noun := "misses"
		if c.Misses == 1 {
			noun = "miss"
		}
		cache = append(cache, text.Render(fmt.Sprintf("%d %s $%.2f", c.Misses, noun, c.MissedCost)))
	}
	if len(cache) > 0 {
		facts = append(facts, usageFact{"Cache", strings.Join(cache, sep)})
	}
	var compaction []string
	if u.Compactions > 0 {
		compaction = append(compaction, fmt.Sprintf("%d done", u.Compactions))
	}
	if u.Summary > 0 {
		compaction = append(compaction, "last "+compactCount(u.CompactedFrom)+" → "+compactCount(u.Summary))
	}
	if u.CompactAt > 0 {
		compaction = append(compaction, "next at "+compactCount(u.CompactAt))
	}
	if len(compaction) > 0 {
		facts = append(facts, usageFact{"Compaction", join(compaction)})
	}
	var spent []string
	if u.ModelTime >= time.Second {
		spent = append(spent, formatDuration(u.ModelTime)+" model")
	}
	if u.ToolTime >= time.Second {
		spent = append(spent, formatDuration(u.ToolTime)+" tools")
	}
	if len(spent) > 0 {
		facts = append(facts, usageFact{"Time", join(spent)})
	}
	var session []string
	if u.SessionID != "" {
		session = append(session, u.SessionID)
	}
	if u.Messages > 0 {
		session = append(session, countText(u.Messages, "message"))
	}
	if u.ToolCalls > 0 {
		session = append(session, countText(u.ToolCalls, "tool call"))
	}
	if len(session) > 0 {
		facts = append(facts, usageFact{"Session", join(session)})
	}
	return facts
}

// clockText is t as a local time of day when it is today, else with the date.
func clockText(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}
