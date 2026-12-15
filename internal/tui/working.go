package tui

import (
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"

	"github.com/keyute/kopi/internal/app"
)

// hintDelay holds back tool call details, activity and a user command's
// elapsed time and key hints so short-lived work does not flash them. Only due
// compares against it.
const hintDelay = 2 * time.Second

// due reports whether what became active at since has lasted hintDelay at now.
func due(since, now time.Time) bool {
	return !since.IsZero() && now.Sub(since) >= hintDelay
}

// newSpinner uses MiniDot, whose frames are one column wide, so the text
// after it starts two in.
func newSpinner() spinner.Model {
	return spinner.New(spinner.WithSpinner(spinner.MiniDot))
}

// workingRow is the row above the composer while a turn runs, its text cut to
// width.
func workingRow(frame, text string, width int, th theme) string {
	return fg(th.accent).Render(frame) + " " + fg(th.muted).Render(cut(text, width-2))
}

// workingText is the working row's text, false when it is not shown. A
// pending request wins, and says when the draft holds it back; then the shown
// view's running turn, then, in the main view only, the Controller's activity,
// then idle waiting on background work.
func (m *model) workingText() (string, bool) {
	v, first := m.view(), m.first()
	switch {
	case first != nil && first.kind.waits() && first != m.front():
		text := "Waiting for you… send or clear your message to answer"
		if hint := binding(m.keys.cancel, "clear"); hint != "" && m.front() == nil {
			text += " · " + hint
		}
		return text, true
	case first != nil && first.kind.waits():
		return "Waiting for you…", true
	case v.busy:
		return v.verb.ing + "… " + formatDuration(time.Since(v.turnStart)), true
	case m.shown != app.Main:
		return "", false
	case m.activity != "" && due(m.activitySince, time.Now()):
		return m.activity, true
	case m.waiting():
		return m.waitingOn() + " still running", true
	}
	return "", false
}

// waiting reports whether the root is idle while background work runs.
func (m *model) waiting() bool {
	return !m.views[app.Main].busy && m.status.Agents+m.status.Workflows+m.status.Shells > 0
}

// waitingOn is the running work as "2 agents, 1 workflow, 1 shell".
func (m *model) waitingOn() string {
	return taskCounts(m.status.Agents, m.status.Workflows, m.status.Shells)
}

// taskCounts joins the nonzero counts as "2 agents, 1 workflow, 1 shell", "" when all are zero.
func taskCounts(agents, workflows, shells int) string {
	var parts []string
	if agents > 0 {
		parts = append(parts, countText(agents, "agent"))
	}
	if workflows > 0 {
		parts = append(parts, countText(workflows, "workflow"))
	}
	if shells > 0 {
		parts = append(parts, countText(shells, "shell"))
	}
	return strings.Join(parts, ", ")
}

// countText is n and noun, pluralised: "1 shell", "2 shells".
func countText(n int, noun string) string {
	s := strconv.Itoa(n) + " " + noun
	if n > 1 {
		s += "s"
	}
	return s
}
