package tui

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// outputText holds plain text for layout and foreground changes at byte offsets.
// A nil foreground means the theme's muted colour.
type outputText struct {
	text   string
	colors []outputColor
}

type outputColor struct {
	at int
	fg ansi.Color
}

// shellOutput keeps only shell text and validated SGR foreground changes. In
// the transcript, a non-trailing CR redraws the line but does not reset colour.
func shellOutput(input string, redraw bool) outputText {
	if !strings.Contains(input, "\x1b") && !strings.Contains(input, "\x9b") {
		return plainShellOutput(input, redraw)
	}

	var out outputText
	var text []byte
	var color ansi.Color
	lineStart, pendingCR := 0, false
	for raw := input; len(raw) > 0; {
		switch c := raw[0]; {
		case c == ansi.ESC || c >= 0x80 && c <= 0x9f:
			seq, _, n, _ := ansi.DecodeSequence(raw, ansi.NormalState, nil)
			raw = raw[n:]
			start := 1
			if c == ansi.ESC {
				start = 2
				// DecodeSequence can take a final after ESC intermediates as
				// a new sequence introducer, unlike Strip.
				if len(seq) >= start && seq[1] >= ' ' && seq[1] <= '/' {
					return plainShellOutput(input, redraw)
				}
			}
			switch {
			case ansi.HasDcsPrefix(seq):
				// Strip can continue past a control in the DCS header.
				if len(raw) > 0 && strings.IndexFunc(seq[start:], func(r rune) bool { return r >= '@' && r <= '~' }) < 0 {
					return plainShellOutput(input, redraw)
				}
			case ansi.HasCsiPrefix(seq):
				params := seq[start:]
				// DecodeSequence can stop at a control that Strip handles
				// inside the CSI. Let Strip determine what text survives.
				if len(raw) > 0 && (params == "" || params[len(params)-1] < '@' || params[len(params)-1] > '~') {
					return plainShellOutput(input, redraw)
				}
				if params, ok := strings.CutSuffix(params, "m"); ok && isSGR(params) {
					color = outputForeground(params, color)
				}
			}
			continue
		case c == '\r':
			pendingCR = redraw
			raw = raw[1:]
			continue
		case c == '\n':
			text = append(text, '\n')
			lineStart, pendingCR = len(text), false
			raw = raw[1:]
			continue
		}

		if pendingCR {
			text = text[:lineStart]
			for len(out.colors) > 0 && out.colors[len(out.colors)-1].at >= lineStart {
				out.colors = out.colors[:len(out.colors)-1]
			}
			pendingCR = false
		}
		at := len(text)
		switch c := raw[0]; {
		case c == '\t':
			text = append(text, "    "...)
			raw = raw[1:]
		case c < ' ' || c == 0x7f:
			raw = raw[1:]
		case c < utf8.RuneSelf:
			n := 1
			for n < len(raw) && raw[n] >= ' ' && raw[n] < 0x7f {
				n++
			}
			text = append(text, raw[:n]...)
			raw = raw[n:]
		default:
			r, n := utf8.DecodeRuneInString(raw)
			if r > 0x9f {
				text = utf8.AppendRune(text, r)
			}
			raw = raw[n:]
		}
		var last ansi.Color
		if len(out.colors) > 0 {
			last = out.colors[len(out.colors)-1].fg
		}
		if len(text) > at && last != color {
			out.colors = append(out.colors, outputColor{at: at, fg: color})
		}
	}
	out.text = string(text)
	if redraw {
		for {
			i := strings.LastIndexByte(out.text, '\n')
			if strings.TrimSpace(out.text[i+1:]) != "" {
				break
			}
			out.text = out.text[:max(0, i)]
			if i < 0 {
				break
			}
		}
	}
	return out
}

func plainShellOutput(raw string, redraw bool) outputText {
	if redraw {
		raw = bodyText(raw)
	}
	return outputText{text: clean(raw)}
}

func outputForeground(params string, color ansi.Color) ansi.Color {
	fields := strings.Split(params, ";")
	for len(fields) > 0 {
		field := fields[0]
		fields = fields[1:]
		code, sub, colon := strings.Cut(field, ":")
		n, err := strconv.Atoi(code)
		switch {
		case colon:
			if err == nil && n == 38 {
				if c := colonForeground(sub); c != nil {
					color = c
				}
			}
		case field == "" || err == nil && (n == 0 || n == 39):
			color = nil
		case err == nil && n >= 30 && n <= 37:
			color = ansi.BasicColor(n - 30)
		case err == nil && n >= 90 && n <= 97:
			color = ansi.BasicColor(n - 90 + 8)
		case err == nil && (n == 38 || n == 48 || n == 58):
			if len(fields) == 0 {
				return color
			}
			kind, err := strconv.Atoi(fields[0])
			fields = fields[1:]
			if err != nil {
				return color
			}
			var components int
			switch kind {
			case 0, 1:
			case 2, 3:
				components = 3
			case 4, 6:
				components = 4
			case 5:
				components = 1
			default:
				return color
			}
			// Consume background and underline parameters too, so their
			// components are not mistaken for foreground changes.
			if len(fields) < components {
				return color
			}
			if n == 38 {
				if c := extendedForeground(kind, fields[:components]); c != nil {
					color = c
				}
			}
			fields = fields[components:]
		}
	}
	return color
}

func colonForeground(params string) ansi.Color {
	mode, rest, _ := strings.Cut(params, ":")
	kind, err := strconv.Atoi(mode)
	if err != nil {
		return nil
	}
	values := strings.Split(rest, ":")
	if kind == 2 && len(values) == 4 && (values[0] == "" || values[0] == "0") {
		values = values[1:]
	}
	return extendedForeground(kind, values)
}

func extendedForeground(kind int, values []string) ansi.Color {
	switch {
	case kind == 5 && len(values) == 1:
		if index, err := strconv.ParseUint(values[0], 10, 8); err == nil {
			return ansi.IndexedColor(index)
		}
	case kind == 2 && len(values) == 3:
		var rgb [3]uint8
		for i, s := range values {
			v, err := strconv.ParseUint(s, 10, 8)
			if err != nil {
				return nil
			}
			rgb[i] = uint8(v)
		}
		return ansi.RGBColor{R: rgb[0], G: rgb[1], B: rgb[2]}
	}
	return nil
}

// rows wraps the plain text first so colours never change how it lays out or
// copies. Only the physical lines contributing to a tail are wrapped.
func (o outputText) rows(width int, th theme) []line {
	var rows []line
	at := 0
	for text := range strings.SplitSeq(o.text, "\n") {
		rows = append(rows, o.wrapLine(at, at+len(text), width, -1, th)...)
		at += len(text) + 1
	}
	return rows
}

func (o outputText) body(width int, th theme) []line {
	if o.text == "" {
		return nil
	}
	return o.rows(width, th)
}

// tailRows is the last n rows of output, under a count of the earlier physical
// lines that show no row. The first kept row may start partway into a line.
func (o outputText) tailRows(n, width int, th theme) []line {
	if o.text == "" {
		return nil
	}
	var rows []line
	end := len(o.text)
	for end >= 0 && len(rows) < n {
		start := strings.LastIndexByte(o.text[:end], '\n') + 1
		rows = append(o.wrapLine(start, end, width, n-len(rows), th), rows...)
		end = start - 1
	}
	if len(rows) > 0 {
		rows[0].spans[0].join = joinLine
	}
	if end >= 0 {
		omitted := strings.Count(o.text[:end], "\n") + 1
		rows = append(bodyLines(fmt.Sprintf("… %d earlier lines", omitted), fg(th.dim), width), rows...)
	}
	return rows
}

// Notices from tool/shell.go and app/tasks.go stay muted even if the command
// left a foreground active. Match before wrapping and only mute this line.
var shellNotice = regexp.MustCompile(`^(?:\[sandbox refused network access to: .+\]` +
	`|\[… [0-9]+ bytes cut(?:; (?:full output|first [0-9]+ bytes of output): .+; use Read with offset=[0-9]+ to continue)? …\]` +
	`|\[Output saved to .+; use Read to read it\.\])$`)

func (o outputText) wrapLine(start, end, width, limit int, th theme) []line {
	text := o.text[start:end]
	if len(o.colors) > 0 && strings.HasPrefix(text, "[") && shellNotice.MatchString(text) {
		o.colors = nil
	}
	wrapped := wrapLine(text, width)
	first := 0
	if limit >= 0 {
		first = max(0, len(wrapped)-limit)
	}
	rows := make([]line, 0, len(wrapped)-first)
	cursor := 0
	for i, row := range wrapped {
		j, at, next := joinAt(text, cursor, row, i == 0)
		cursor = next
		if i >= first {
			rows = append(rows, line{text: o.style(row, start+at, th), spans: []span{{to: ansi.StringWidth(row), join: j}}})
		}
	}
	return rows
}

// style starts and ends each row independently. A change inside a grapheme
// takes effect at the next one so wrapping and selection still agree on cells.
func (o outputText) style(text string, at int, th theme) string {
	if text == "" {
		return ""
	}
	end := at + len(text)
	i := sort.Search(len(o.colors), func(i int) bool { return o.colors[i].at > at })
	var color ansi.Color
	if i > 0 {
		color = o.colors[i-1].fg
	}
	if i == len(o.colors) || o.colors[i].at >= end {
		return outputRun(text, color, th)
	}
	var out strings.Builder
	for i < len(o.colors) && o.colors[i].at < end {
		n := 0
		for at+n < o.colors[i].at {
			grapheme, _ := ansi.FirstGraphemeCluster(text[n:], ansi.GraphemeWidth)
			n += len(grapheme)
		}
		out.WriteString(outputRun(text[:n], color, th))
		text, at = text[n:], at+n
		for i < len(o.colors) && o.colors[i].at <= at {
			color = o.colors[i].fg
			i++
		}
	}
	if text != "" {
		out.WriteString(outputRun(text, color, th))
	}
	return out.String()
}

func outputRun(text string, color ansi.Color, th theme) string {
	if color == nil {
		return fg(th.muted).Render(text)
	}
	return ansi.Style{}.ForegroundColor(color).Styled(text)
}
