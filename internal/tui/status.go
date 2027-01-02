package tui

import (
	"fmt"
	"image/color"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/quota"
)

// contextWarnPercent is the share of the compaction point from which the
// context warns.
const contextWarnPercent = 90

// limitWarnPercent is the plan limit use from which a window warns.
const limitWarnPercent = 90

// statusInput is what a segment draws from: the session status with the open
// view's effort, tool calls, cost in dollars and own background shell count,
// the transient hint, the home directory shown as "~" and the last cleaned
// output of each command segment.
type statusInput struct {
	app.Status
	Effort    string
	ToolCalls int
	Cost      float64
	ownShells int
	// added and removed are the lines changed against HEAD.
	added, removed int
	notice         string
	home           string
	commands       map[string]string
}

// segment renders one part of the status line; false draws nothing.
type segment func(statusInput, theme) (string, bool)

// segments is keyed by the config's status segment names.
var segments = withLimitSegments(map[string]segment{
	"model": func(s statusInput, th theme) (string, bool) {
		return fg(th.accent).Render(modelID(s.Model)), s.Model != ""
	},
	"effort": func(s statusInput, th theme) (string, bool) {
		return fg(th.accent).Render(s.Effort), s.Effort != ""
	},
	"context": func(s statusInput, th theme) (string, bool) {
		text, ok := contextText(s.ContextTokens, s.ContextWindow)
		c := th.text
		if nearCompaction(s.ContextTokens, s.CompactAt) {
			c = th.warning
		}
		return fg(c).Render(text), ok
	},
	"compaction": func(s statusInput, th theme) (string, bool) {
		if !nearCompaction(s.ContextTokens, s.CompactAt) || s.ContextWindow <= 0 {
			return "", false
		}
		return fg(th.warning).Render(fmt.Sprintf("compacts at %.1f%%", float64(s.CompactAt)*100/float64(s.ContextWindow))), true
	},
	"tools": func(s statusInput, th theme) (string, bool) {
		text := toolsText(s.ToolCalls)
		return fg(th.text).Render(text), text != ""
	},
	"cost": func(s statusInput, th theme) (string, bool) {
		text := costText(s.Cost)
		return fg(th.text).Render(text), text != ""
	},
	"total": func(s statusInput, th theme) (string, bool) {
		text := costText(s.TotalCost)
		return fg(th.text).Render(text), text != ""
	},
	"branch": func(s statusInput, th theme) (string, bool) {
		return fg(th.accent).Render(s.Branch), s.Branch != ""
	},
	"mode": func(s statusInput, th theme) (string, bool) {
		c := th.warning
		if s.Mode == policy.Execute {
			c = th.success
		}
		return fg(c).Render(s.Mode.String()), true
	},
	"notice": func(s statusInput, th theme) (string, bool) {
		return fg(th.dim).Render(s.notice), s.notice != ""
	},
	"sandbox": func(s statusInput, th theme) (string, bool) {
		if s.Sandboxed {
			return fg(th.dim).Render("sandboxed"), s.Shell
		}
		return fg(th.warning).Render("unsandboxed"), s.Shell
	},
	"cwd": func(s statusInput, th theme) (string, bool) {
		return fg(th.muted).Render(tildePath(s.Workspace, s.home)), s.Workspace != ""
	},
	"agents": func(s statusInput, th theme) (string, bool) {
		return fg(th.dim).Render(countText(s.Agents, "agent")), s.Agents > 0
	},
	"shells": func(s statusInput, th theme) (string, bool) {
		return fg(th.dim).Render(countText(s.Shells, "shell")), s.Shells > 0
	},
	"own_shells": func(s statusInput, th theme) (string, bool) {
		return fg(th.dim).Render(countText(s.ownShells, "shell")), s.ownShells > 0
	},
	"ultracode": func(s statusInput, th theme) (string, bool) {
		return fg(th.accent).Render("ultracode"), s.Ultracode
	},
	"workflows": func(s statusInput, th theme) (string, bool) {
		return fg(th.dim).Render(countText(s.Workflows, "workflow")), s.Workflows > 0
	},
	"tokens": func(s statusInput, th theme) (string, bool) {
		return fg(th.text).Render(tokensText(s.ContextTokens)), s.ContextTokens > 0
	},
	"changes": func(s statusInput, th theme) (string, bool) {
		var parts []string
		if s.added > 0 {
			parts = append(parts, fg(th.success).Render(fmt.Sprintf("+%d", s.added)))
		}
		if s.removed > 0 {
			parts = append(parts, fg(th.error).Render(fmt.Sprintf("-%d", s.removed)))
		}
		return strings.Join(parts, " "), len(parts) > 0
	},
})

// withLimitSegments adds the limit and reset segments of every plan window.
func withLimitSegments(m map[string]segment) map[string]segment {
	for _, label := range config.LimitWindows {
		suffix := strings.ReplaceAll(label, " ", "_")
		m["limit_"+suffix] = limitSegment(label)
		m["reset_"+suffix] = resetSegment(label)
	}
	return m
}

// contextText is the share of the window the context fills; ok is false while
// the usage is unknown.
func contextText(tokens, window int) (text string, ok bool) {
	if window <= 0 {
		return "", false
	}
	return fmt.Sprintf("%.1f%%", float64(tokens)*100/float64(window)), true
}

// nearCompaction reports whether tokens is at or over contextWarnPercent of
// compactAt; false while compactAt is unknown or not above zero.
func nearCompaction(tokens, compactAt int) bool {
	return compactAt > 0 && float64(tokens)*100 >= float64(compactAt)*contextWarnPercent
}

// toolsText is the tool call count, "" for none.
func toolsText(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1 tool"
	}
	return fmt.Sprintf("%d tools", n)
}

// costText is the cost in dollars, "" for none.
func costText(cost float64) string {
	if cost <= 0 {
		return ""
	}
	return fmt.Sprintf("$%.2f", cost)
}

// planWindow is the plan window with the label, when the open view's model
// belongs to the provider the reading is from.
func planWindow(s statusInput, label string) (quota.Window, bool) {
	l := s.Limits
	if modelProvider(s.Model) != l.Provider {
		return quota.Window{}, false
	}
	i := slices.IndexFunc(l.Windows, func(w quota.Window) bool { return w.Label == label })
	if i < 0 {
		return quota.Window{}, false
	}
	return l.Windows[i], true
}

// limitSegment draws the share used of the labelled plan window, warning from
// limitWarnPercent.
func limitSegment(label string) segment {
	return func(s statusInput, th theme) (string, bool) {
		w, ok := planWindow(s, label)
		c := th.text
		if math.Round(w.UsedPercent) >= limitWarnPercent {
			c = th.warning
		}
		return fg(c).Render(fmt.Sprintf("%.0f%%", w.UsedPercent)), ok
	}
}

// resetSegment draws when the labelled plan window resets.
func resetSegment(label string) segment {
	return func(s statusInput, th theme) (string, bool) {
		w, ok := planWindow(s, label)
		text := resetText(w.ResetsAt, s.Limits.At)
		return fg(th.text).Render(text), ok && text != ""
	}
}

// resetText is the local time a window resets, by how far off it was when
// read: the clock time under a day, with the weekday from a day, and the date
// from a week; "" when unknown. A clock time stays true while the footer idles.
func resetText(resets, read time.Time) string {
	if resets.IsZero() {
		return ""
	}
	resets = resets.Local()
	switch away := resets.Sub(read); {
	case away < 24*time.Hour:
		return resets.Format("15:04")
	case away < 7*24*time.Hour:
		return resets.Format("Mon 15:04")
	}
	return resets.Format("Jan 2")
}

// statusLayout holds the parsed entries on each side of the status line, the
// separator between them and the user's segments.
type statusLayout struct {
	left, right []config.Format
	separator   string
	segments    map[string]config.StatusSegment
}

func newStatusLayout(line config.StatusLine) statusLayout {
	return statusLayout{
		left: parseFormats(line.Left), right: parseFormats(line.Right),
		separator: line.Separator, segments: line.Segments,
	}
}

// parseFormats parses entries the config has already validated.
func parseFormats(entries []string) []config.Format {
	fs := make([]config.Format, len(entries))
	for i, e := range entries {
		fs[i], _ = config.ParseFormat(e)
	}
	return fs
}

func (l statusLayout) lookup(in statusInput, th theme) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if seg, builtin := segments[name]; builtin {
			return seg(in, th)
		}
		if def, user := l.segments[name]; user {
			return renderUserSegment(name, def, in, th)
		}
		return "", false
	}
}

func renderUserSegment(name string, def config.StatusSegment, in statusInput, th theme) (string, bool) {
	c := th.text
	if def.Color != "" {
		c = segmentColor(def.Color, th)
	}
	if def.Command == "" {
		return fg(c).Render(def.Text), true
	}
	out := in.commands[name]
	if out == "" {
		return "", false
	}
	return fg(c).Render(out), true
}

// segmentColor resolves a role name against th, so a theme switch recolours
// it, and otherwise takes the value as a literal colour.
func segmentColor(value string, th theme) color.Color {
	if slot, ok := th.roles()[value]; ok {
		return *slot
	}
	return lipgloss.Color(value)
}

// tildePath shows the home directory prefix of path as "~" when it ends at
// a path boundary.
func tildePath(path, home string) string {
	if home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	trimmed := strings.TrimRight(home, "/\\")
	if trimmed == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, trimmed); ok && rest != "" && (rest[0] == '/' || rest[0] == '\\') {
		return "~" + rest
	}
	return path
}

// cleanStatusOutput keeps the first line of a command's output, its SGR
// sequences and its printable text; every other escape sequence and control
// character is dropped. An SGR sequence is closed with a reset so it cannot
// colour what follows.
func cleanStatusOutput(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	line = strings.TrimRight(line, "\r")
	var pieces []string
	var state byte
	sgr := false
	for len(line) > 0 {
		seq, width, n, next := ansi.DecodeSequence(line, state, nil)
		state = next
		line = line[n:]
		switch {
		case strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") && isSGR(seq[2:len(seq)-1]):
			pieces = append(pieces, seq)
			sgr = true
		case width > 0 && !strings.HasPrefix(seq, "\x1b"):
			pieces = append(pieces, seq)
		}
	}
	// Trailing blanks and SGR-only tails are dropped; the reset is added back.
	for len(pieces) > 0 {
		last := pieces[len(pieces)-1]
		if strings.HasPrefix(last, "\x1b") {
			pieces = pieces[:len(pieces)-1]
			continue
		}
		last = strings.TrimRight(last, " ")
		if last != "" {
			pieces[len(pieces)-1] = last
			break
		}
		pieces = pieces[:len(pieces)-1]
	}
	text := strings.TrimLeft(strings.Join(pieces, ""), " ")
	if ansi.StringWidth(text) == 0 {
		return ""
	}
	if sgr {
		text += "\x1b[m"
	}
	return text
}

func isSGR(params string) bool {
	return !strings.ContainsFunc(params, func(r rune) bool { return (r < '0' || r > '9') && r != ';' && r != ':' })
}

// statusLine draws the open view's status and shared session state.
func statusLine(in statusInput, layout statusLayout, width int, th theme) string {
	lookup := layout.lookup(in, th)
	paint := func(s string) string { return fg(th.text).Render(s) }
	r := row{
		head: "  ", sep: fg(th.dim).Render(layout.separator), status: true,
		left:  renderEntries(layout.left, lookup, paint, "branch"),
		right: renderEntries(layout.right, lookup, paint, "branch"),
	}
	return r.fit(width)
}

// modelID is the part of a "provider/id" model reference after the first
// "/", or the whole reference without one.
func modelID(ref string) string {
	if _, id, ok := strings.Cut(ref, "/"); ok {
		return id
	}
	return ref
}

// modelProvider is the part of a "provider/id" model reference before the first
// "/", or "" without one.
func modelProvider(ref string) string {
	provider, _, _ := strings.Cut(ref, "/")
	if provider == ref {
		return ""
	}
	return provider
}
