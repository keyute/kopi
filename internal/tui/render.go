package tui

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/spinner"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/clipperhouse/displaywidth"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
	"github.com/keyute/kopi/internal/transcript"
)

// line is one rendered row of the transcript.
type line struct {
	text string
	hit  hit
	// itemStart separates transcript items, including the members of a group.
	itemStart bool
	// spans are the cells that hold text, left to right; every other cell is
	// decoration, which is never selected or copied. A row with none is
	// decoration.
	spans []span
	// spacer is layout spacing, not an empty row from the source text.
	spacer bool
}

// span is cells [from, to) of a row; an empty one is an empty line of text.
type span struct {
	from, to int
	// join is what the wrap took between this text and the row above's.
	join join
	// cell is the table cell the text is in.
	cell cell
	// edge is the column of the rule that ends the cell's column; zero outside a table.
	edge int
}

type join int

const (
	// joinLine is a row that starts a line.
	joinLine join = iota
	// joinSpace is a row the wrap broke off at whitespace.
	joinSpace
	// joinNone is a row cut inside a word.
	joinNone
)

// cell is a table cell, counted from 1; the zero value is not in a table.
type cell struct{ row, col int }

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

// renderTime separates the elapsed clock from the frame shared between ticks.
type renderTime struct {
	now   time.Time
	frame string
}

func (c *renderCache) lines(b transcript.Block, f blockFolds, spans func(string) []app.Span, bg string, timing renderTime, width int, th theme) []line {
	if c.entries == nil || width != c.width || th != c.th {
		c.entries, c.bodies, c.width, c.th = map[string]cached{}, map[string]bodyRows{}, width, th
		c.md, c.planMD = newMarkdown(width, th), nil
	}
	if clocked(b) {
		return c.render(b, f, spans, bg, timing)
	}
	if e, ok := c.entries[b.Key()]; ok && reflect.DeepEqual(e.block, b) && reflect.DeepEqual(e.folds, f) {
		return e.lines
	}
	ls := c.render(b, f, spans, bg, timing)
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

func (c *renderCache) render(b transcript.Block, f blockFolds, spans func(string) []app.Span, bg string, timing renderTime) []line {
	width, th := c.width, c.th
	switch b := b.(type) {
	case transcript.User:
		return shadedLines("❯ ", shade(th), b.Text, spans, width, th)
	case transcript.Assistant:
		return c.md.rows(b.Key(), b.Text)
	case transcript.Row:
		o := renderRow(b.Call, f, bg, timing, width, th)
		if b.Call.Plan != "" && (b.Call.State == transcript.Running || f.expanded[0]) {
			if w := o.bodyWidth(); c.planMD == nil || c.planMD.width != w {
				c.planMD = newMarkdown(w, th)
			}
			o.body(c.planMD.rows(b.Key(), b.Call.Plan))
		}
		return o.rows
	case transcript.Group:
		if clocked(b) {
			return renderGroup(b, f, bg, timing, width, th, c.callBody)
		}
		return renderGroup(b, f, bg, timing, width, th, callBody)
	case transcript.Notice:
		return hangLines("κ ", fg(th.muted), b.Text, fg(th.muted), width)
	case transcript.Retry:
		return renderRetry(b, timing.now, width, th)
	case transcript.Error:
		return hangLines("κ ", fg(th.error), b.Text, fg(th.error), width)
	case transcript.Turn:
		return renderTurn(b, f.verb, width, th)
	case transcript.Task:
		return renderTask(b, len(f.expanded) > 0 && f.expanded[0], width, th)
	case transcript.Command:
		return commandRows(b.UserCommand, commandOptions{
			Lines:    transcriptCommandLines,
			Frame:    timing.frame,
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
	o.rows = append(o.rows, hitRows(h, hangLines(glyph, gs, text, ts, o.width))...)
	o.col = lipgloss.Width(glyph)
}

type styledText struct {
	text  string
	style lipgloss.Style
}

// styled wraps the joined plain text before applying colours, so wraps and
// spans do not depend on where a style changes.
func (o *outline) styled(glyph string, gs lipgloss.Style, h hit, parts ...styledText) {
	var text strings.Builder
	ends := make([]int, 0, len(parts))
	for _, part := range parts {
		text.WriteString(clean(part.text))
		ends = append(ends, text.Len())
	}
	pw := lipgloss.Width(glyph)
	plain := text.String()
	rows := wrapLines(plain, o.width-pw)
	cursor, part := 0, 0
	for i, row := range rows {
		_, from, to := joinAt(plain, cursor, row.text, i == 0)
		cursor = to
		if from < 0 {
			continue
		}
		var styled strings.Builder
		for at := from; at < to; {
			for ends[part] <= at {
				part++
			}
			end := min(ends[part], to)
			styled.WriteString(parts[part].style.Render(plain[at:end]))
			at = end
		}
		rows[i].text = styled.String()
	}
	o.rows = append(o.rows, hitRows(h, hangRows(glyph, gs, rows))...)
	o.col = pw
}

// under draws a line below the text above, led by marker, which is one column
// wide: ↳, or a spinner frame while the operation shows as running.
func (o *outline) under(marker, text string, style lipgloss.Style, h hit) {
	o.rows = append(o.rows, hitRows(h, underLines(marker, text, style, o.width))...)
	o.col = step + lipgloss.Width("↳ ")
}

// bodyWidth is the width for drawing rows that body places.
func (o *outline) bodyWidth() int { return o.width - o.col - step }

// body appends rows drawn flush left, step past the text above.
func (o *outline) body(rows []line) {
	o.rows = append(o.rows, shift(rows, o.col+step)...)
}

// tone is how a row's outcome reads in colour: a neutral, or a signal.
type tone int

const (
	// toneQueued is not running: waiting its turn, or moved to the background.
	toneQueued tone = iota
	// tonePending is a call that has not begun.
	tonePending
	// toneRunning is executing; its marker spins.
	toneRunning
	// toneWaiting is held for a person or a review.
	toneWaiting
	toneOK
	// toneRefused is a person or a rule saying no, or cutting the row short.
	toneRefused
	toneFailed
)

// styles are the colours of the row's bullet and of its line under the title.
func (t tone) styles(th theme) (bullet, under lipgloss.Style) {
	switch t {
	case toneQueued:
		return fg(th.dim), fg(th.dim)
	case tonePending, toneRunning, toneWaiting:
		return fg(th.muted), fg(th.muted)
	case toneOK:
		return fg(th.success), fg(th.dim)
	case toneRefused:
		return fg(th.warning), fg(th.warning)
	}
	return fg(th.error), fg(th.error)
}

// marker is the tone's one-column marker: idle, or the spinner's frame while running.
func (t tone) marker(idle, frame string) string {
	if t == toneRunning {
		return frame
	}
	return idle
}

func callTone(c transcript.Call) tone {
	switch c.State {
	case transcript.OK:
		return toneOK
	case transcript.Denied, transcript.Rejected, transcript.Unfinished:
		return toneRefused
	case transcript.Failed:
		return toneFailed
	}
	switch {
	case c.Waiting != policy.NotWaiting:
		return toneWaiting
	case !c.Began.IsZero():
		return toneRunning
	}
	return tonePending
}

func taskTone(s tool.TaskStatus) tone {
	switch s {
	case tool.TaskCompleted:
		return toneOK
	case tool.TaskStopped:
		return toneRefused
	case tool.TaskRunning:
		return toneRunning
	case app.WorkflowQueued:
		return toneQueued
	}
	return toneFailed
}

func commandTone(c event.UserCommand) tone {
	switch c.State {
	case event.CommandRunning:
		return toneRunning
	case event.CommandExited:
		if c.Failed {
			return toneFailed
		}
		return toneOK
	case event.CommandStopped:
		return toneRefused
	}
	return toneQueued
}

func renderRow(c transcript.Call, f blockFolds, bg string, timing renderTime, width int, th theme) *outline {
	t := callTone(c)
	bullet, lineStyle := t.styles(th)
	text, h := callLine(c, bg, timing.now)
	o := &outline{width: width}
	o.title(t.marker("•", timing.frame)+" ", bullet, c.Title, fg(th.text), h)
	if text != "" {
		o.under("↳", text, lineStyle, h)
	}
	o.body(callBody(c, f.expanded[0], timing.now, o.bodyWidth(), th))
	return o
}

// renderGroup draws a summary and, unless it is folded, the member rows.
func renderGroup(g transcript.Group, f blockFolds, bg string, timing renderTime, width int, th theme, body func(transcript.Call, bool, time.Time, int, theme) []line) []line {
	o := &outline{width: width}
	text, dim := fg(th.text), fg(th.dim)
	glyph, marker, neutral, h := "• ", fg(th.muted), text, hit{}
	if g.Sealed {
		h = hit{kind: hitHandle, id: g.Key()}
		if f.open {
			glyph, marker = "▾ ", text
		} else {
			glyph, marker, neutral = "▸ ", dim, dim
		}
	}
	parts := g.Parts()
	label := make([]styledText, 0, 2*len(parts))
	for i, part := range parts {
		if i > 0 {
			label = append(label, styledText{", ", neutral})
		}
		style := neutral
		if part.State != transcript.OK {
			_, style = callTone(transcript.Call{State: part.State}).styles(th)
		}
		label = append(label, styledText{part.Text, style})
		if part.FailedSuffix != "" {
			label = append(label, styledText{part.FailedSuffix, fg(th.error)})
		}
	}
	o.styled(glyph, marker, h, label...)
	if g.Sealed && !f.open {
		return o.rows
	}
	for i, c := range g.Calls {
		hint, h := callLine(c, bg, timing.now)
		t := callTone(c)
		_, style := t.styles(th)
		prefix := strings.Repeat(" ", step) + t.marker("↳", timing.frame) + " "
		first := len(o.rows)
		if hint == "" {
			o.title(prefix, style, c.Title, text, h)
		} else {
			o.styled(prefix, style, h, styledText{c.Title, text}, styledText{" · ", dim}, styledText{hint, style})
		}
		o.rows[first].itemStart = true
		o.body(body(c, f.expanded[i], timing.now, o.bodyWidth(), th))
	}
	return o.rows
}

// liveRows is how many rows of a call's output show before it is opened.
const liveRows = 5

// spinnerFrame is the frame at the shared animation instant.
func spinnerFrame(at time.Time) string {
	sp := spinner.MiniDot
	return sp.Frames[int(at.UnixNano()/int64(sp.FPS))%len(sp.Frames)]
}

// callLine is what shows under a row's title, or after a member's title, and
// the click it takes. A running call shows nothing until hintDelay after it
// first waited or began, then one of: what it waits on, elapsed time with any
// stage, or queued between its wait and its start. bg is the key that moves a
// command to the background, "" when none acts.
func callLine(c transcript.Call, bg string, now time.Time) (string, hit) {
	switch c.State {
	case transcript.Running:
		switch {
		case !due(c.ActiveSince, now):
			return "", hit{}
		case c.Waiting == policy.WaitReview:
			return "waiting for classifier", hit{}
		case c.Waiting != policy.NotWaiting:
			return "waiting for approval", hit{}
		case !c.Began.IsZero():
			text := formatDuration(now.Sub(c.Began))
			if c.Progress != "" {
				text = c.Progress + " · " + text
			}
			if c.Backgroundable && bg != "" {
				text += " · " + bg + " to background"
			}
			return text, hit{}
		}
		return "queued", hit{}
	case transcript.Unfinished:
		return "interrupted", openHit(c)
	}
	return c.Summary, openHit(c)
}

// callBody is flush left. A running call shows its latest output once its
// hint shows; a settled call shows its details only when opened.
func callBody(c transcript.Call, expanded bool, now time.Time, width int, th theme) []line {
	if c.State == transcript.Running {
		if text, _ := callLine(c, "", now); text == "" {
			return nil
		}
		if c.Bash {
			return shellOutput(c.Live, true).tailRows(liveRows, width, th)
		}
		return tailRows(bodyText(c.Live), liveRows, width, th)
	}
	if !expanded {
		return nil
	}
	out := commandLines(c, width, th)
	if len(c.Preview) > 0 {
		return append(out, previewLines(c.Preview, width, th)...)
	}
	// Rejection feedback is not shell output, even on a Bash call.
	return append(out, outputBody(c.Body, c.Bash && c.State != transcript.Rejected, width, th)...)
}

func tailRows(text string, n, width int, th theme) []line {
	return outputText{text: clean(text)}.tailRows(n, width, th)
}

func outputBody(text string, shell bool, width int, th theme) []line {
	if shell {
		return shellOutput(text, true).body(width, th)
	}
	return bodyLines(bodyText(text), fg(th.muted), width)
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
	return hangLines("κ ", fg(th.muted), text, fg(th.muted), width)
}

// openHit names the fold of a call with details to show.
func openHit(c transcript.Call) hit {
	if c.Command != "" || c.Plan != "" || len(c.Preview) > 0 || bodyText(c.Body) != "" {
		return hit{kind: hitOutput, id: c.ID}
	}
	return hit{}
}

// underLines is the line below a row: its marker sits step in, and wrapped text
// hangs under the text.
func underLines(marker, text string, style lipgloss.Style, width int) []line {
	return hangLines(strings.Repeat(" ", step)+marker+" ", style, text, style, width)
}

// commandLines is the whole command after a "$", nil when the title shows it
// all. It is not passed through bodyText, which would drop what the command
// itself holds.
func commandLines(c transcript.Call, width int, th theme) []line {
	if c.Command == "" {
		return nil
	}
	return hangLines("$ ", fg(th.dim), c.Command, fg(th.text), width)
}

// bodyLines draws text flush left.
func bodyLines(text string, style lipgloss.Style, width int) []line {
	if text == "" {
		return nil
	}
	return hangLines("", style, text, style, width)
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
	sep := " after "
	switch t.Outcome.Status {
	case event.Completed:
		text, c, sep = v.ed, fg(th.dim), " for "
	case event.Interrupted:
		text, c = "Interrupted", fg(th.warning)
	case event.Failed:
		text, c = "Failed", fg(th.error)
	}
	took := elapsedText(sep, t.Elapsed)
	if took == "" && t.Outcome.Status == event.Completed {
		return nil
	}
	if took != "" && !t.Ended.IsZero() {
		took += " · " + t.Ended.Local().Format("15:04")
	}
	o := &outline{width: width}
	o.title("κ ", c, text+took, c, hit{})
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
	tail := elapsedText(" · ", t.Elapsed)
	command, _, _ := strings.Cut(t.Command, "\n")
	command = cut(oneLine(command), width-2-lipgloss.Width(head+tail))
	var output outputText
	var reply string
	if t.Agent == "" {
		output = shellOutput(t.Result, true)
	} else {
		reply = bodyText(t.Result)
	}
	h := hit{}
	if output.text != "" || reply != "" {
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
		o.under("↳", strings.Join(parts, " · "), lineStyle, h)
	}
	if expanded {
		if t.Agent == "" {
			o.body(output.body(o.bodyWidth(), th))
		} else {
			o.body(bodyLines(reply, fg(th.muted), o.bodyWidth()))
		}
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
	Frame    string
	// Now is the time a running command's elapsed time and hints are drawn at.
	Now time.Time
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
	out.rows = append(shadedLines("! ", ps, c.Command, nil, width, th), line{})
	// The title starts below the top padding of the shaded box.
	out.rows[1].itemStart = true

	output := shellOutput(c.Output, true)
	h := hit{}
	if output.text != "" {
		h = o.Hit
	}
	text, style, exit := commandHint(c, o, th)
	first := len(out.rows)
	out.under(commandTone(c).marker("↳", o.Frame), text, style, h)
	if exit != nil {
		// The exit text leads the hint, so it sits on the first row unless the width cuts it.
		out.rows[first].text = lipgloss.StyleRanges(out.rows[first].text, lipgloss.NewRange(out.col, out.col+lipgloss.Width(c.Exit), *exit))
	}

	if o.Expanded {
		out.body(output.body(out.bodyWidth(), th))
	} else {
		out.body(output.tailRows(o.Lines, out.bodyWidth(), th))
	}
	return out.rows
}

// commandHint is the hint row's text and style; exit is the style of the exit
// word when it is coloured apart from the rest.
func commandHint(c event.UserCommand, o commandOptions, th theme) (text string, style lipgloss.Style, exit *lipgloss.Style) {
	unread := ""
	if o.Unread {
		unread = " · unread"
	}
	word, style := commandTone(c).styles(th)
	switch c.State {
	case event.CommandQueued:
		return "queued", style, nil
	case event.CommandRunning:
		if !due(c.Started, o.Now) {
			return "running", style, nil
		}
		text := "running " + formatDuration(o.Now.Sub(c.Started))
		if o.BackgroundKey != "" {
			text += " · " + o.BackgroundKey + " to background"
		}
		if o.StopKey != "" {
			text += " · " + o.StopKey + " to stop"
		}
		return text, style, nil
	case event.CommandExited:
		text := c.Exit + elapsedText(" · ", c.Elapsed) + unread
		if c.Failed {
			return text, style, nil
		}
		return text, style, &word
	case event.CommandStopped:
		return "stopped" + elapsedText(" after ", c.Elapsed) + unread, style, nil
	}
	return "moved to background" + elapsedText(" after ", c.Elapsed), style, nil
}

// elapsedText is sep and d, or "" under a second.
func elapsedText(sep string, d time.Duration) string {
	if d < time.Second {
		return ""
	}
	return sep + formatDuration(d)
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

// hangLines wraps text after prefix, aligning continuation lines under the
// text. The prefix and the indent are decoration.
func hangLines(prefix string, ps lipgloss.Style, text string, ts lipgloss.Style, width int) []line {
	rows := wrapLines(text, width-lipgloss.Width(prefix))
	for i := range rows {
		rows[i].text = ts.Render(rows[i].text)
	}
	return hangRows(prefix, ps, rows)
}

func hangRows(prefix string, ps lipgloss.Style, rows []line) []line {
	pw := lipgloss.Width(prefix)
	indent := strings.Repeat(" ", pw)
	for i, row := range rows {
		p := indent
		if i == 0 {
			p = ps.Render(prefix)
		}
		row.text = p + row.text
		rows[i] = shiftLine(row, pw)
	}
	return rows
}

// shadedLines is a shaded box: a blank shaded row, prefix and the wrapped text
// with continuation lines two in, a blank shaded row, all full width. ps styles
// the prefix and carries the shade, which the text takes with the theme's text
// colour. spans, when not nil, gives the runs of the cleaned text to highlight.
// The prefix, the padding and the blank rows are decoration.
func shadedLines(prefix string, ps lipgloss.Style, text string, spans func(string) []app.Span, width int, th theme) []line {
	st := ps.Foreground(th.text)
	blank := line{text: st.Render(strings.Repeat(" ", width))}
	out := []line{blank}
	text = clean(text)
	var runs []app.Span
	if spans != nil {
		runs = spans(text)
	}
	first := true
	for n, l := range strings.Split(text, "\n") {
		// Wrap only drops whitespace at a break, so the rows are in-order substrings of l.
		cursor := 0
		for i, s := range strings.Split(lipgloss.Wrap(l, max(1, width-2), ""), "\n") {
			p := st.Render("  ")
			if first {
				p = ps.Render(prefix)
				first = false
			}
			pad := strings.Repeat(" ", max(0, width-2-lipgloss.Width(s)))
			row := line{text: p + st.Render(s+pad)}
			j, at, next := joinAt(l, cursor, s, i == 0)
			if at >= 0 {
				cursor = next
				row.text = styleRuns(row.text, runs, n, utf8.RuneCountInString(l[:at]), s, th)
			}
			row.spans = []span{{from: 2, to: 2 + lipgloss.Width(s), join: j}}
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
func wrap(text string, width int) []string { return texts(wrapLines(text, width)) }

// wrapLines is wrap with the cells of each row recorded.
func wrapLines(text string, width int) []line {
	var out []line
	for l := range strings.SplitSeq(clean(text), "\n") {
		out = append(out, spanned(l, wrapLine(l, width))...)
	}
	return out
}

// wrapLine wraps one clean physical line.
func wrapLine(text string, width int) []string {
	w := max(1, width)
	rows := strings.Split(ansi.Hardwrap(lipgloss.Wrap(text, w, ""), w, true), "\n")
	// Hardwrap leaves an empty row beside a cell wider than the width.
	if strings.TrimSpace(text) != "" {
		rows = slices.DeleteFunc(rows, func(r string) bool { return r == "" })
	}
	return rows
}

func cut(s string, width int) string { return ansi.Truncate(s, max(1, width), "…") }

// oneLine is s with control characters removed and line breaks as spaces.
func oneLine(s string) string {
	return strings.Join(wrap(s, beyond), " ")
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

// spanned makes rows of the rows a wrap made from text, which clean returned:
// each is one span over all of it, joined as the text between it and the row
// above says.
func spanned(text string, rows []string) []line {
	out := make([]line, len(rows))
	cursor := 0
	for i, r := range rows {
		j, _, next := joinAt(text, cursor, ansi.Strip(r), i == 0)
		cursor = next
		out[i] = line{text: r, spans: []span{{to: lipgloss.Width(r), join: j}}}
	}
	return out
}

// joinAt finds row in text from cursor on and says how it joins the row before
// it, where it starts and where it ends; start is -1 when row is not there.
func joinAt(text string, cursor int, row string, first bool) (j join, start, next int) {
	if row == "" {
		return joinLine, cursor, cursor
	}
	at := strings.Index(text[cursor:], row)
	if at < 0 {
		return joinLine, -1, cursor
	}
	gap := text[cursor : cursor+at]
	switch {
	case first || strings.Contains(gap, "\n"):
		j = joinLine
	case gap == "":
		j = joinNone
	case strings.TrimSpace(gap) == "":
		j = joinSpace
	}
	return j, cursor + at, cursor + at + len(row)
}

// texts are the drawn text of rows.
func texts(rows []line) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.text
	}
	return out
}

// row holds the visible entries in their configured order. A status row is
// padded to the screen width even when nothing draws on the right.
type row struct {
	head, label, sep string
	left, right      []rowEntry
	status           bool
	inset            int // trailing space reserved even with no right entries
}

// fittedRow keeps the fitted sides apart so the alignment gap and insets are
// not copied with the entries.
type fittedRow struct {
	left, right string
	gap, pad    int
}

func (r fittedRow) text() string {
	return r.left + strings.Repeat(" ", r.gap) + r.right + strings.Repeat(" ", r.pad)
}

func (r fittedRow) line(start int) line {
	l := line{text: r.text()}
	end := lipgloss.Width(r.left)
	if start < end {
		l.spans = append(l.spans, span{from: start, to: end})
	}
	if n := lipgloss.Width(r.right); n > 0 {
		if start < end && r.gap > 0 {
			l.spans = append(l.spans, span{from: end, to: end + 1})
		}
		at := end + r.gap
		l.spans = append(l.spans, span{from: at, to: at + n})
	}
	return l
}

type rowEntry struct {
	text  string
	parts []rowPart
	mode  bool
}

type rowPart struct {
	text, name          string
	width               int // zero for literals and other fixed text
	identity            bool
	optionalDescription bool
}

// renderEntries resolves groups before fitting, retaining the parts of each
// visible entry so only its shrinkable segments can be shortened.
func renderEntries(fs []config.Format, lookup func(string) (string, bool), paint func(string) string, shrinkable ...string) []rowEntry {
	var entries []rowEntry
	for _, f := range fs {
		parts, _, mode := renderParts(nil, f, lookup, paint, shrinkable)
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.text)
		}
		if b.Len() > 0 {
			entries = append(entries, rowEntry{text: b.String(), parts: parts, mode: mode})
		}
	}
	return entries
}

func renderParts(parts []rowPart, f config.Format, lookup func(string) (string, bool), paint func(string) string, shrinkable []string) ([]rowPart, bool, bool) {
	var shown, mode bool
	for _, p := range f {
		switch p.Kind {
		case config.Literal:
			parts = append(parts, rowPart{text: paint(p.Text)})
		case config.Segment:
			mode = mode || p.Text == "mode"
			if text, ok := lookup(p.Text); ok {
				part := rowPart{text: text, name: p.Text}
				if slices.Contains(shrinkable, p.Text) {
					part.width = lipgloss.Width(part.text)
					part.identity = p.Text == "agent" || p.Text == "description"
				}
				parts = append(parts, part)
				shown = true
			}
		case config.Group:
			group, visible, hasMode := renderParts(parts, p.Parts, lookup, paint, shrinkable)
			mode = mode || hasMode
			if visible {
				inner := group[len(parts):]
				if !slices.ContainsFunc(inner, func(p rowPart) bool { return p.name != "" && p.name != "description" }) {
					for i := range inner {
						inner[i].optionalDescription = true
					}
				}
				parts, shown = group, true
			}
		}
	}
	return parts, shown, mode
}

func (r row) draw(width int) (fittedRow, bool) {
	join := func(head string, side []rowEntry) string {
		var b strings.Builder
		b.WriteString(head)
		for i, e := range side {
			if i > 0 {
				b.WriteString(r.sep)
			}
			b.WriteString(e.text)
		}
		return b.String()
	}
	head := r.head
	if r.status && len(r.left) == 0 {
		head = ""
		if len(r.right) == 0 {
			return fittedRow{pad: width}, true
		}
	}
	if r.label != "" {
		head += r.label
		if len(r.left) > 0 {
			head += " "
		}
	}
	left := join(head, r.left)
	if !r.status && len(r.right) == 0 {
		return fittedRow{left: left}, lipgloss.Width(left) <= width-r.inset
	}
	const pad = 2
	right := join("", r.right)
	gap := width - lipgloss.Width(left) - lipgloss.Width(right) - pad
	if gap >= 1 || (gap == 0 && left == "") {
		return fittedRow{left: left, right: right, gap: gap, pad: pad}, true
	}
	// A protected mode on its own may use the inset.
	if len(r.left) == 1 && r.left[0].mode && len(r.right) == 0 {
		text := r.left[0].text
		if pad := width - lipgloss.Width(text); pad >= 0 {
			return fittedRow{right: text, gap: min(2, pad), pad: max(0, pad-2)}, true
		}
	}
	if len(r.right) == 1 && r.right[0].mode && len(r.left) == 0 {
		text := r.right[0].text
		if pad := width - lipgloss.Width(text); pad >= 0 {
			return fittedRow{right: text, gap: max(0, pad-2), pad: min(2, pad)}, true
		}
	}
	return fittedRow{}, false
}

func (r row) fit(width int) string { return r.fitRow(width).text() }

// fitRow drops whole entries, from the centre out, unless shortening the text
// of the yielding entry makes everything fit.
func (r row) fitRow(width int) fittedRow {
	if text, ok := r.draw(width); ok {
		return text
	}
	r.left, r.right = slices.Clone(r.left), slices.Clone(r.right)
	r.protectMode(width)
	// The protected entry consumes columns but does not give either side
	// more priority when choosing which entry to drop.
	depth := func(side []rowEntry) int {
		if slices.ContainsFunc(side, func(e rowEntry) bool { return e.mode }) {
			return len(side) - 1
		}
		return len(side)
	}
	leftDepth, rightDepth := depth(r.left), depth(r.right)
	for leftDepth+rightDepth > 0 {
		side, i := &r.left, len(r.left)-1
		if rightDepth > leftDepth {
			side, i = &r.right, 0
			if r.right[i].mode {
				i++
			}
			rightDepth--
		} else {
			if r.left[i].mode {
				i--
			}
			leftDepth--
		}
		e := &(*side)[i]
		if text, ok := r.shrink(width, false, e); ok {
			return text
		}
		if len(r.left) <= 1 && len(r.right) <= 1 {
			if text, ok := r.fitOutside(width, e); ok {
				return text
			}
			if e.dropOptionalDescription() {
				if text, ok := r.draw(width); ok {
					return text
				}
				if text, ok := r.fitOutside(width, e); ok {
					return text
				}
			}
		}
		*side = slices.Delete(*side, i, i+1)
		if text, ok := r.draw(width); ok {
			return text
		}
	}
	// Only a mode entry that can fit by shortening its text remains.
	text, _ := r.fitOutside(width, nil)
	return text
}

// protectMode keeps the first configured mode entry on the right, else the
// first on the left, provided it can fit by itself.
func (r row) protectMode(width int) {
	found := false
	for _, side := range [][]rowEntry{r.right, r.left} {
		for i := range side {
			e := &side[i]
			if !e.mode {
				continue
			}
			if found {
				e.mode = false
				continue
			}
			if lipgloss.Width(e.text) > width {
				alone := row{right: []rowEntry{*e}}
				_, e.mode = alone.shrink(width, true, &alone.right[0])
			}
			found = e.mode
		}
	}
}

func (r row) fitOutside(width int, tried *rowEntry) (fittedRow, bool) {
	if len(r.left) == 0 {
		if len(r.right) == 0 {
			return r.draw(width)
		}
		return r.shrink(width, true, &r.right[0])
	}
	left := &r.left[0]
	if len(r.right) == 0 {
		return r.shrink(width, true, left)
	}
	right := &r.right[0]
	other := right
	if tried == right {
		other = left
	}
	if text, ok := r.shrink(width, false, other); ok {
		return text, true
	}
	if text, ok := r.shrink(width, false, left, right); ok {
		return text, true
	}
	if text, ok := r.shrink(width, true, left, right); ok {
		return text, true
	}
	// If the pair cannot fit, let metadata go before the left identity.
	if !left.hasIdentity() || right.mode || right.hasIdentity() {
		return fittedRow{}, false
	}
	r.right = nil
	if text, ok := r.draw(width); ok {
		return text, true
	}
	return r.shrink(width, true, left)
}

// dropOptionalDescription keeps the name if the combined identity cannot fit.
func (e *rowEntry) dropOptionalDescription() bool {
	if !slices.ContainsFunc(e.parts, func(p rowPart) bool { return p.name == "agent" && p.identity }) ||
		!slices.ContainsFunc(e.parts, func(p rowPart) bool { return p.optionalDescription }) {
		return false
	}
	e.parts = slices.DeleteFunc(slices.Clone(e.parts), func(p rowPart) bool { return p.optionalDescription })
	var b strings.Builder
	for _, p := range e.parts {
		b.WriteString(p.text)
	}
	e.text = b.String()
	return true
}

func (e rowEntry) hasIdentity() bool {
	return slices.ContainsFunc(e.parts, func(p rowPart) bool { return p.identity })
}

const usefulPrefixFloor = 2 // a useful prefix and an ellipsis

func (e rowEntry) partFloor(p rowPart, outside bool) int {
	if outside && (p.identity || e.mode) {
		return usefulPrefixFloor
	}
	return descriptionFloor
}

func (r row) shrink(width int, outside bool, entries ...*rowEntry) (fittedRow, bool) {
	floor := descriptionFloor
	if outside {
		floor = usefulPrefixFloor
	}
	largest := 0
	bounds := []int{floor}
	var originals []string
	for _, e := range entries {
		shrinkable := false
		for _, p := range e.parts {
			if p.width > e.partFloor(p, outside) {
				shrinkable = true
				largest = max(largest, p.width)
				if p.width <= width+2 {
					bounds = append(bounds, p.width)
				}
			}
		}
		// At the normal floor, a fixed entry adds nothing to a single-entry retry.
		if !outside && !shrinkable {
			return fittedRow{}, false
		}
		originals = append(originals, e.text)
	}
	if largest == 0 {
		return fittedRow{}, false
	}
	bounds = append(bounds, min(largest, width+3))
	slices.Sort(bounds)
	bounds = slices.Compact(bounds)
	// While the same parts are clipped, they all end in an ellipsis and
	// the row grows with the cap. A part that goes whole can join an adjacent
	// grapheme instead, so search each such interval separately.
	for i := len(bounds) - 1; i > 0; i-- {
		lo, hi := bounds[i-1], bounds[i]-1
		var best fittedRow
		var found bool
		for lo <= hi {
			mid := lo + (hi-lo)/2
			useful := true
			for _, e := range entries {
				text, ok := e.shortened(mid, outside)
				e.text, useful = text, useful && ok
			}
			if text, ok := r.draw(width); ok {
				if useful {
					best, found = text, true
				}
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if found {
			return best, true
		}
	}
	for i, e := range entries {
		e.text = originals[i]
	}
	return fittedRow{}, false
}

func (e rowEntry) shortened(limit int, outside bool) (string, bool) {
	var b strings.Builder
	useful := true
	for _, p := range e.parts {
		n := max(limit, e.partFloor(p, outside))
		text := p.text
		if p.width > n {
			// ansi.Truncate can split a grapheme that starts with ASCII.
			opt := displaywidth.Options{ControlSequences: strings.Contains(text, "\x1b")}
			text = opt.TruncateString(text, n, "…")
			useful = useful && strings.TrimSpace(strings.TrimSuffix(ansi.Strip(text), "…")) != ""
		}
		b.WriteString(text)
	}
	return b.String(), useful
}

// inset is s with its text from col on, to the end of the row; a col past the
// end gives an empty one there.
func inset(s string, col int) line {
	w := lipgloss.Width(s)
	if w == 0 {
		s = ""
	}
	return line{text: s, spans: []span{{from: min(col, w), to: w}}}
}

const minFlushGap = 2

// stateRow leaves lead out of selection and shortens what to leave room for
// the muted metadata at the right edge.
func stateRow(lead, what, meta string, width int, th theme) line {
	start := ansi.StringWidth(lead)
	if start >= width {
		return line{text: ansi.Truncate(lead, width, "")}
	}
	right := fg(th.muted).Render(meta)
	rightWidth := ansi.StringWidth(right)
	room := width - start
	if meta != "" {
		room -= rightWidth + minFlushGap
	}
	left := inset(lead+fg(th.text).Render(cut(what, room)), start)
	end := ansi.StringWidth(left.text)
	if end == start {
		left.spans = nil
	}
	if meta == "" {
		return left
	}
	space := width - end - minFlushGap
	if rightWidth > space {
		right = ansi.Truncate(right, space, "")
		// Keep the gap fixed if the next wide glyph did not fit.
		width -= space - ansi.StringWidth(right)
	}
	row, _ := flushRight(left, right, width)
	return row
}

// flushRight places right at the end of left's row without cutting either.
// One cell of the gap separates selectable text on both sides when copied.
func flushRight(left line, right string, width int) (line, bool) {
	end, start := ansi.StringWidth(left.text), width-ansi.StringWidth(right)
	if start-end < minFlushGap {
		return line{}, false
	}
	left.text += strings.Repeat(" ", start-end) + right
	if start < width {
		tail := []span{{from: end, to: end + 1}, {from: start, to: width}}
		if !slices.ContainsFunc(left.spans, func(s span) bool { return s.from < s.to }) {
			tail = tail[1:]
		}
		left.spans = slices.Concat(left.spans, tail)
	}
	return left, true
}

// shift places rows n cells to the right without changing the cached rows
// or their spans.
func shift(rows []line, n int) []line {
	pad := strings.Repeat(" ", n)
	out := make([]line, len(rows))
	for i, r := range rows {
		r.text = pad + r.text
		out[i] = shiftLine(r, n)
	}
	return out
}

func shiftLine(r line, n int) line {
	if r.spans == nil {
		return r
	}
	r.spans = slices.Clone(r.spans)
	for i := range r.spans {
		r.spans[i].from += n
		r.spans[i].to += n
		if r.spans[i].edge != 0 {
			r.spans[i].edge += n
		}
	}
	return r
}

// plain is rows whose text is all of what they draw.
func plain(ss []string) []line { return withHit(hit{}, ss) }

func withHit(h hit, ss []string) []line {
	out := make([]line, len(ss))
	for i, s := range ss {
		out[i] = line{text: s, hit: h, spans: []span{{to: lipgloss.Width(s)}}}
	}
	return out
}

// hitRows sets what a click on rows acts on.
func hitRows(h hit, rows []line) []line {
	for i := range rows {
		rows[i].hit = h
	}
	return rows
}
