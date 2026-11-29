package tui

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
	"github.com/keyute/kopi/internal/transcript"
)

// line is one rendered row of the transcript.
type line struct {
	text string
	hit  hit
}

type hitKind int

const (
	hitNone hitKind = iota
	// hitHandle toggles the sealed group whose key is id.
	hitHandle
	// hitOutput toggles the output of the call whose ID is id.
	hitOutput
)

// hit names what a left click on a line acts on; the zero value is nothing.
type hit struct {
	kind hitKind
	id   string
}

// renderCache holds each block's lines by key; a block is re-rendered only
// when its value or its fold state changed. A new width or theme drops every
// entry. A block that depends on the clock is drawn anew each time and not
// stored.
type renderCache struct {
	width   int
	th      theme
	entries map[string]cached
	md      *markdown
	// planMD draws a plan at its row's body width; created on first use.
	planMD *markdown
	// bodies are the rows an opened settled call shows, by call ID, so a live
	// group drawn anew does not wrap them again.
	bodies map[string]bodyRows
}

type cached struct {
	block transcript.Block
	folds blockFolds
	lines []line
}

type bodyRows struct {
	call  transcript.Call
	width int
	rows  []line
}

func (c *renderCache) lines(b transcript.Block, f blockFolds, spans func(string) []app.Span, now time.Time, width int, th theme) []line {
	if c.entries == nil || width != c.width || th != c.th {
		c.entries, c.bodies, c.width, c.th = map[string]cached{}, map[string]bodyRows{}, width, th
		c.md, c.planMD = newMarkdown(width, th), nil
	}
	if clocked(b) {
		return c.render(b, f, spans, now)
	}
	if e, ok := c.entries[b.Key()]; ok && reflect.DeepEqual(e.block, b) && reflect.DeepEqual(e.folds, f) {
		return e.lines
	}
	ls := c.render(b, f, spans, now)
	if g, ok := b.(transcript.Group); ok {
		for _, call := range g.Calls {
			delete(c.bodies, call.ID)
		}
	}
	c.entries[b.Key()] = cached{block: b, folds: f, lines: ls}
	return ls
}

// clocked reports that what the block draws depends on the time.
func clocked(b transcript.Block) bool {
	switch b := b.(type) {
	case transcript.Row:
		return b.Call.Clocked()
	case transcript.Group:
		return slices.ContainsFunc(b.Calls, transcript.Call.Clocked)
	case transcript.Retry:
		return b.Counting
	}
	return false
}

// callBody is callBody keeping the rows of an opened settled call.
func (c *renderCache) callBody(call transcript.Call, expanded bool, now time.Time, width int, th theme) []line {
	if !expanded || call.State == transcript.Running {
		return callBody(call, expanded, now, width, th)
	}
	if e, ok := c.bodies[call.ID]; ok && e.width == width && reflect.DeepEqual(e.call, call) {
		return e.rows
	}
	rows := callBody(call, expanded, now, width, th)
	c.bodies[call.ID] = bodyRows{call: call, width: width, rows: rows}
	return rows
}

func (c *renderCache) render(b transcript.Block, f blockFolds, spans func(string) []app.Span, now time.Time) []line {
	width, th := c.width, c.th
	switch b := b.(type) {
	case transcript.User:
		return plain(shadedBox("❯ ", shade(th), b.Text, spans, width, th))
	case transcript.Assistant:
		return plain(c.md.lines(b.Key(), b.Text))
	case transcript.Row:
		o := renderRow(b.Call, f, now, width, th)
		if b.Call.Plan != "" && (b.Call.State == transcript.Running || f.expanded[0]) {
			if w := max(1, o.bodyWidth()); c.planMD == nil || c.planMD.width != w {
				c.planMD = newMarkdown(w, th)
			}
			o.body(plain(c.planMD.lines(b.Key(), b.Call.Plan)))
		}
		return o.rows
	case transcript.Group:
		if clocked(b) {
			return renderGroup(b, f, now, width, th, c.callBody)
		}
		return renderGroup(b, f, now, width, th, callBody)
	case transcript.Notice:
		return plain(hang("κ ", fg(th.muted), b.Text, fg(th.muted), width))
	case transcript.Retry:
		return renderRetry(b, now, width, th)
	case transcript.Error:
		return plain(hang("κ ", fg(th.error), b.Text, fg(th.error), width))
	case transcript.Turn:
		return renderTurn(b, f.verb, width, th)
	case transcript.Task:
		return renderTask(b, len(f.expanded) > 0 && f.expanded[0], width, th)
	case transcript.Command:
		return commandRows(b.UserCommand, commandOptions{
			Lines:    transcriptCommandLines,
			Expanded: len(f.expanded) > 0 && f.expanded[0],
			Hit:      hit{kind: hitOutput, id: b.Key()},
		}, width, th)
	}
	return nil
}

// step is how far a line's text starts past the text of the line it is under;
// only outline places a line.
const step = 2

// outline draws a row top down. col is the column where the text of its last
// title or ↳ line starts, which is what a body under it is placed by.
type outline struct {
	width, col int
	rows       []line
}

func (o *outline) title(glyph string, gs lipgloss.Style, text string, ts lipgloss.Style, h hit) {
	o.rows = append(o.rows, withHit(h, hang(glyph, gs, text, ts, o.width))...)
	o.col = lipgloss.Width(glyph)
}

func (o *outline) under(text string, style lipgloss.Style, h hit) {
	o.rows = append(o.rows, withHit(h, under(text, style, o.width))...)
	o.col = step + lipgloss.Width("↳ ")
}

// bodyWidth is the width for drawing rows that body places.
func (o *outline) bodyWidth() int { return max(1, o.width-o.col-step) }

// body appends rows drawn flush left, step past the text above.
func (o *outline) body(rows []line) {
	pad := strings.Repeat(" ", max(0, o.width-o.bodyWidth()))
	for _, r := range rows {
		o.rows = append(o.rows, line{text: pad + r.text, hit: r.hit})
	}
}

// tone is how a row's outcome reads in colour: a neutral, or a signal.
type tone int

const (
	toneRunning tone = iota
	toneOK
	// toneRefused is a person or a rule saying no, or cutting the row short.
	toneRefused
	toneFailed
)

// styles are the colours of the row's bullet and of its line under the title.
func (t tone) styles(th theme) (bullet, under lipgloss.Style) {
	switch t {
	case toneRunning:
		return fg(th.muted), fg(th.dim)
	case toneOK:
		return fg(th.success), fg(th.dim)
	case toneRefused:
		return fg(th.warning), fg(th.warning)
	}
	return fg(th.error), fg(th.error)
}

func callTone(s transcript.State) tone {
	switch s {
	case transcript.OK:
		return toneOK
	case transcript.Denied, transcript.Rejected, transcript.Unfinished:
		return toneRefused
	case transcript.Failed:
		return toneFailed
	}
	return toneRunning
}

func taskTone(s tool.TaskStatus) tone {
	switch s {
	case tool.TaskCompleted:
		return toneOK
	case tool.TaskStopped:
		return toneRefused
	case tool.TaskRunning:
		return toneRunning
	}
	return toneFailed
}

// callStyles are the colours of a call's bullet and of its line, which is muted
// while the call runs.
func callStyles(c transcript.Call, th theme) (bullet, line lipgloss.Style) {
	bullet, line = callTone(c.State).styles(th)
	if c.State == transcript.Running {
		line = fg(th.muted)
	}
	return bullet, line
}

func renderRow(c transcript.Call, f blockFolds, now time.Time, width int, th theme) *outline {
	bullet, lineStyle := callStyles(c, th)
	text, h := callLine(c, now)
	o := &outline{width: width}
	o.title("• ", bullet, c.Title, fg(th.text), h)
	if text != "" {
		o.under(text, lineStyle, h)
	}
	o.body(callBody(c, f.expanded[0], now, o.bodyWidth(), th))
	return o
}

// renderGroup draws a live group, or a sealed one closed behind ▸ or open
// behind ▾; live and open groups list their members, each as a row's line and
// body. body draws a member's rows.
func renderGroup(g transcript.Group, f blockFolds, now time.Time, width int, th theme, body func(transcript.Call, bool, time.Time, int, theme) []line) []line {
	o := &outline{width: width}
	text := fg(th.text)
	switch {
	case !g.Sealed:
		o.title("• ", fg(th.success), g.Sentence(), text, hit{})
	case f.open:
		o.title("▾ ", text, g.Sentence(), text, hit{kind: hitHandle, id: g.Key()})
	default:
		o.title("▸ ", fg(th.dim), g.Sentence(), fg(th.dim), hit{kind: hitHandle, id: g.Key()})
		return o.rows
	}
	for i, c := range g.Calls {
		label := c.Title
		line, h := callLine(c, now)
		if line != "" {
			label += " · " + line
		}
		_, style := callStyles(c, th)
		o.under(label, style, h)
		o.body(body(c, f.expanded[i], now, o.bodyWidth(), th))
	}
	return o.rows
}

// liveRows is how many rows of a call's output show before it is opened.
const liveRows = 5

// callLine is what shows under a row's title, or after a member's title, and
// the click it takes. A running call shows nothing until it has run or waited
// for hintDelay, so one that ends at once never flashes.
func callLine(c transcript.Call, now time.Time) (string, hit) {
	switch c.State {
	case transcript.Running:
		if c.Waiting != policy.NotWaiting {
			switch {
			case now.Sub(c.WaitingSince) < hintDelay:
				return "", hit{}
			case c.Waiting == policy.WaitReview:
				return "under review", hit{}
			}
			return "waiting for approval", hit{}
		}
		if !c.Began.IsZero() && now.Sub(c.Began) >= hintDelay {
			return "running " + formatDuration(now.Sub(c.Began)), hit{}
		}
		return "", hit{}
	case transcript.OK:
		return c.Summary, openHit(c)
	case transcript.Failed:
		return c.Summary, failedHit(c)
	case transcript.Unfinished:
		return "interrupted", failedHit(c)
	}
	return c.Summary, commandHit(c)
}

// callBody is the rows under a call's line, drawn flush left. A running call
// shows its newest output once its line shows; a call that did not succeed
// shows the end of its output, and when opened the whole of it after the
// command the title cut.
func callBody(c transcript.Call, expanded bool, now time.Time, width int, th theme) []line {
	switch c.State {
	case transcript.Running:
		if text, _ := callLine(c, now); text == "" {
			return nil
		}
		return tailRows(bodyText(c.Live), liveRows, width, th)
	case transcript.OK:
		if expanded {
			return opened(c, width, th)
		}
		return nil
	}
	var out []line
	if expanded {
		out = commandLines(c, width, th)
	}
	text := bodyText(c.Body)
	switch {
	case c.State == transcript.Denied:
		return out
	case expanded || c.State == transcript.Rejected:
		return append(out, bodyLines(text, fg(th.muted), width)...)
	}
	return tailRows(text, liveRows, width, th)
}

// tailRows is the last n rows of text, each line of it wrapped, under a count
// of the lines before them that show no row. Nothing is counted when every line
// shows at least a row of its own.
func tailRows(text string, n, width int, th theme) []line {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	var rows []string
	shown := 0
	for i := len(lines) - 1; i >= 0 && len(rows) < n; i-- {
		rows = append(wrap(lines[i], width), rows...)
		shown++
	}
	rows = rows[max(0, len(rows)-n):]
	var out []line
	if omitted := len(lines) - shown; omitted > 0 {
		out = bodyLines(fmt.Sprintf("… %d earlier lines", omitted), fg(th.dim), width)
	}
	for _, r := range rows {
		out = append(out, line{text: fg(th.muted).Render(r)})
	}
	return out
}

// renderRetry is the row of a provider retry; its seconds count down, rounded
// up, while it is the last block.
func renderRetry(b transcript.Retry, now time.Time, width int, th theme) []line {
	text := fmt.Sprintf("Retrying (attempt %d/%d)", b.Attempt, b.Max)
	if left := b.Until.Sub(now); b.Counting && left > 0 {
		text += fmt.Sprintf(" in %ds", (left+time.Second-1)/time.Second)
	}
	if b.Reason != "" {
		text += ": " + b.Reason
	}
	return plain(hang("κ ", fg(th.muted), text, fg(th.muted), width))
}

// openHit makes a successful call's line toggle what it opens to; a call that
// opens to nothing has nothing to toggle.
func openHit(c transcript.Call) hit {
	if len(c.Preview) == 0 && bodyText(c.Body) == "" {
		return commandHit(c)
	}
	return hit{kind: hitOutput, id: c.ID}
}

// commandHit makes a refused or interrupted call's line toggle its command, or
// its plan; a call with neither has nothing to toggle.
func commandHit(c transcript.Call) hit {
	if c.Command == "" && c.Plan == "" {
		return hit{}
	}
	return hit{kind: hitOutput, id: c.ID}
}

// failedHit makes the line of a call that did not succeed toggle its whole
// output, or what commandHit does when it printed none.
func failedHit(c transcript.Call) hit {
	if bodyText(c.Body) != "" {
		return hit{kind: hitOutput, id: c.ID}
	}
	return commandHit(c)
}

// under is the line below a row: its arrow sits step in, and wrapped text
// hangs under the text.
func under(text string, style lipgloss.Style, width int) []string {
	return hang(strings.Repeat(" ", step)+"↳ ", style, text, style, width)
}

// opened is what a successful call opens to, drawn flush left: its command when
// the title cut it, then a file change's lines, else its body in full.
func opened(c transcript.Call, width int, th theme) []line {
	out := commandLines(c, width, th)
	if len(c.Preview) == 0 {
		return append(out, bodyLines(bodyText(c.Body), fg(th.muted), width)...)
	}
	return append(out, plain(previewRows(c.Preview, width, th))...)
}

// commandLines is the whole command after a "$", nil when the title shows it
// all. It is not passed through bodyText, which would drop what the command
// itself holds.
func commandLines(c transcript.Call, width int, th theme) []line {
	if c.Command == "" {
		return nil
	}
	return plain(hang("$ ", fg(th.dim), c.Command, fg(th.text), width))
}

// bodyLines draws text flush left.
func bodyLines(text string, style lipgloss.Style, width int) []line {
	if text == "" {
		return nil
	}
	return plain(hang("", style, text, style, width))
}

// bodyText prepares a command's output for drawing: escape sequences go first,
// since one after a carriage return is not the redrawn text, then a carriage
// return redraws its line, so a line keeps only what follows its last one.
// Blank lines at the end are dropped.
func bodyText(body string) string {
	lines := strings.Split(strings.ReplaceAll(ansi.Strip(body), "\r\n", "\n"), "\n")
	for i, l := range lines {
		l = strings.TrimRight(l, "\r")
		lines[i] = l[strings.LastIndex(l, "\r")+1:]
	}
	for len(lines) > 0 && strings.TrimSpace(clean(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

func renderTurn(t transcript.Turn, v verb, width int, th theme) []line {
	var text string
	var c lipgloss.Style
	switch t.Outcome.Status {
	case event.Completed:
		if t.Elapsed == 0 {
			return nil
		}
		text, c = v.ed+" for "+formatDuration(t.Elapsed), fg(th.dim)
	case event.Interrupted:
		text, c = "Interrupted", fg(th.warning)
	case event.Failed:
		text, c = "Failed", fg(th.error)
	}
	if t.Outcome.Status != event.Completed && t.Elapsed > 0 {
		text += " after " + formatDuration(t.Elapsed)
	}
	o := &outline{width: width}
	o.title("κ ", c, text, c, hit{})
	if t.Outcome.Message != "" {
		o.body(bodyLines(t.Outcome.Message, fg(th.error), o.bodyWidth()))
	}
	return o.rows
}

// renderTask is one row naming a background task's end, its command's (an
// agent's: description's) first line cut to fit. A workflow adds its agent
// count and a failed run's reason; a task with a result opens to it.
func renderTask(t transcript.Task, expanded bool, width int, th theme) []line {
	bullet, lineStyle := taskTone(tool.TaskStatus(t.Status)).styles(th)
	word := "finished"
	if t.Status != string(tool.TaskCompleted) {
		word = t.Status
	}
	head := "shell " + word + " · "
	if t.Agent != "" {
		head = oneLine(t.Agent) + " " + word + " · "
	}
	tail := " · " + formatDuration(t.Elapsed)
	command, _, _ := strings.Cut(t.Command, "\n")
	command = cut(oneLine(command), width-2-lipgloss.Width(head+tail))
	result := bodyText(t.Result)
	h := hit{}
	if result != "" {
		h = hit{kind: hitOutput, id: t.Key()}
	}
	o := &outline{width: width}
	o.title("• ", bullet, head+command+tail, fg(th.text), h)
	var parts []string
	if t.Agents > 0 {
		parts = append(parts, countText(t.Agents, "agent")+failedSuffix(t.Failed))
	}
	if t.Reason != "" {
		parts = append(parts, t.Reason)
	}
	if len(parts) > 0 {
		o.under(strings.Join(parts, " · "), lineStyle, h)
	}
	if expanded {
		o.body(bodyLines(result, fg(th.muted), o.bodyWidth()))
	}
	return o.rows
}

// transcriptCommandLines is how many output lines a command in the transcript
// shows before it is opened.
const transcriptCommandLines = 10

// commandOptions says how commandRows draws a user command, which the
// transcript and the steering section above the composer both show.
type commandOptions struct {
	// Lines is how many output lines to show while not Expanded.
	Lines    int
	Expanded bool
	Unread   bool
	// Elapsed is the time a running command has run so far.
	Elapsed time.Duration
	// BackgroundKey and StopKey name the keys of the running hints; empty omits one.
	BackgroundKey, StopKey string
	// Hit is what a click on the hint row does; it applies only when there is output.
	Hit hit
}

// commandRows is a user command: its shaded box, a blank row, the hint row
// for its state and its output rows.
func commandRows(c event.UserCommand, o commandOptions, width int, th theme) []line {
	ps := commandShade(th).Foreground(th.error)
	out := &outline{width: width}
	out.rows = append(plain(shadedBox("! ", ps, c.Command, nil, width, th)), line{})

	output := bodyText(c.Output)
	h := hit{}
	if output != "" {
		h = o.Hit
	}
	text, style, exit := commandHint(c, o, th)
	first := len(out.rows)
	out.under(text, style, h)
	if exit != nil {
		// The exit text leads the hint, so it sits on the first row unless the width cuts it.
		out.rows[first].text = lipgloss.StyleRanges(out.rows[first].text, lipgloss.NewRange(out.col, out.col+lipgloss.Width(c.Exit), *exit))
	}

	if output == "" {
		return out.rows
	}
	if o.Expanded {
		out.body(bodyLines(output, fg(th.muted), out.bodyWidth()))
	} else {
		out.body(tailRows(output, o.Lines, out.bodyWidth(), th))
	}
	return out.rows
}

// commandHint is the hint row's text and style; exit is the style of the exit
// word when it is coloured apart from the rest.
func commandHint(c event.UserCommand, o commandOptions, th theme) (text string, style lipgloss.Style, exit *lipgloss.Style) {
	// since is " · 12s" or "" under a second.
	since := func(sep string, d time.Duration) string {
		if d < time.Second {
			return ""
		}
		return sep + formatDuration(d)
	}
	unread := ""
	if o.Unread {
		unread = " · unread"
	}
	_, running := toneRunning.styles(th)
	switch c.State {
	case event.CommandQueued:
		return "queued", running, nil
	case event.CommandRunning:
		text := "running" + since(" ", o.Elapsed)
		if o.BackgroundKey != "" {
			text += " · " + o.BackgroundKey + " to background"
		}
		if o.StopKey != "" {
			text += " · " + o.StopKey + " to stop"
		}
		return text, running, nil
	case event.CommandExited:
		text := c.Exit + since(" · ", c.Elapsed) + unread
		if c.Failed {
			_, failed := toneFailed.styles(th)
			return text, failed, nil
		}
		word, okLine := toneOK.styles(th)
		return text, okLine, &word
	case event.CommandStopped:
		_, stopped := toneRefused.styles(th)
		return "stopped" + since(" after ", c.Elapsed) + unread, stopped, nil
	}
	return "moved to background" + since(" after ", c.Elapsed), running, nil
}

// formatDuration renders d as "41s", "1m 12s" or "1h 2m".
func formatDuration(d time.Duration) string {
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// hang wraps text after prefix, aligning continuation lines under the text.
func hang(prefix string, ps lipgloss.Style, text string, ts lipgloss.Style, width int) []string {
	pw := lipgloss.Width(prefix)
	indent := strings.Repeat(" ", pw)
	segs := wrap(text, width-pw)
	out := make([]string, len(segs))
	for i, s := range segs {
		p := indent
		if i == 0 {
			p = ps.Render(prefix)
		}
		out[i] = p + ts.Render(s)
	}
	return out
}

// shadedBox is a shaded box: a blank shaded row, prefix and the wrapped text
// with continuation lines two in, a blank shaded row, all full width. ps styles
// the prefix and carries the shade, which the text takes with the theme's text
// colour. spans,
// when not nil, gives the runs of the cleaned text to highlight.
func shadedBox(prefix string, ps lipgloss.Style, text string, spans func(string) []app.Span, width int, th theme) []string {
	st := ps.Foreground(th.text)
	blank := st.Render(strings.Repeat(" ", width))
	out := []string{blank}
	text = clean(text)
	var runs []app.Span
	if spans != nil {
		runs = spans(text)
	}
	first := true
	for n, l := range strings.Split(text, "\n") {
		// Wrap only drops whitespace at a break, so the rows are in-order substrings of l.
		cursor := 0
		for _, s := range strings.Split(lipgloss.Wrap(l, max(1, width-2), ""), "\n") {
			p := st.Render("  ")
			if first {
				p = ps.Render(prefix)
				first = false
			}
			pad := strings.Repeat(" ", max(0, width-2-lipgloss.Width(s)))
			row := p + st.Render(s+pad)
			if at := strings.Index(l[cursor:], s); at >= 0 {
				start := utf8.RuneCountInString(l[:cursor+at])
				cursor += at + len(s)
				row = styleRuns(row, runs, n, start, s, th)
			}
			out = append(out, row)
		}
	}
	return append(out, blank)
}

func shade(th theme) lipgloss.Style {
	return lipgloss.NewStyle().Background(th.userMessageBg).Foreground(th.text)
}

// commandShade is shade for a command the user ran.
func commandShade(th theme) lipgloss.Style {
	return lipgloss.NewStyle().Background(th.userCommandBg).Foreground(th.text)
}

// wrap breaks text into lines no wider than width, except one cell wider than
// width itself. Tabs become spaces because they have no fixed width.
func wrap(text string, width int) []string {
	w := max(1, width)
	var out []string
	for _, l := range strings.Split(clean(text), "\n") {
		rows := strings.Split(ansi.Hardwrap(lipgloss.Wrap(l, w, ""), w, true), "\n")
		// Hardwrap leaves an empty row beside a cell wider than the width.
		if strings.TrimSpace(l) != "" {
			rows = slices.DeleteFunc(rows, func(r string) bool { return r == "" })
		}
		out = append(out, rows...)
	}
	return out
}

// clean strips escape sequences and control characters from text and turns
// tabs into spaces.
func clean(text string) string {
	// Strip removes escape sequences but retains executable controls.
	text = strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t') || (r >= 0x7f && r <= 0x9f) {
			return -1
		}
		return r
	}, ansi.Strip(text))
	return strings.ReplaceAll(text, "\t", "    ")
}

func plain(ss []string) []line { return withHit(hit{}, ss) }

func withHit(h hit, ss []string) []line {
	out := make([]line, len(ss))
	for i, s := range ss {
		out[i] = line{text: s, hit: h}
	}
	return out
}
