package tool

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
)

// argValue is a decoded JSON value that keeps the order and repeats of the
// names it was sent with.
type argValue struct {
	kind    byte // 's' string, 'n' number, bool or null as sent, 'o' object, 'a' array
	text    string
	members []argMember
	items   []argValue
}

type argMember struct {
	name  string
	value argValue
}

// parseArgs reads one value of raw, which json.Valid has accepted.
func parseArgs(dec *json.Decoder) argValue {
	tok, _ := dec.Token()
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			v := argValue{kind: 'o'}
			for dec.More() {
				name, _ := dec.Token()
				v.members = append(v.members, argMember{name: name.(string), value: parseArgs(dec)})
			}
			_, _ = dec.Token()
			return v
		}
		v := argValue{kind: 'a'}
		for dec.More() {
			v.items = append(v.items, parseArgs(dec))
		}
		_, _ = dec.Token()
		return v
	case string:
		return argValue{kind: 's', text: t}
	case json.Number:
		return argValue{kind: 'n', text: t.String()}
	case bool:
		if t {
			return argValue{kind: 'n', text: "true"}
		}
		return argValue{kind: 'n', text: "false"}
	}
	return argValue{kind: 'n', text: "null"}
}

func readArgValue(raw json.RawMessage) (argValue, bool) {
	if !json.Valid(raw) {
		return argValue{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return parseArgs(dec), true
}

func (v argValue) multiline() bool { return v.kind == 's' && strings.Contains(v.text, "\n") }

// scalarText is how a value that fits on its label's line reads there. A
// string is quoted when bare it would read as something else: empty, padded
// with whitespace, opening with a quote, holding a line break, or valid JSON.
func (v argValue) scalarText() string {
	switch v.kind {
	case 's':
		s := v.text
		if s == "" || s != strings.TrimSpace(s) || strings.HasPrefix(s, `"`) || strings.Contains(s, "\n") || json.Valid([]byte(s)) {
			return strconv.Quote(s)
		}
	case 'o':
		return "{}"
	case 'a':
		return "[]"
	}
	return shown(v.text)
}

// shown is a string value as drawn: quoted when it holds a rune that would
// not draw as itself, since the screen strips controls and obeys format runes.
func shown(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsGraphic(r) && r != '\n' && r != '\t' }) {
		return strconv.Quote(s)
	}
	return s
}

// argName is name as a label: quoted unless it is plain, so a name cannot
// draw as a nested member, a list item or a label and value.
func argName(name string) string {
	plain := name != "" && !strings.HasPrefix(name, "-") && !strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsGraphic(r) || r == ':' || r == '"'
	})
	if plain {
		return name
	}
	return strconv.Quote(name)
}

// ArgsPreview is a call's arguments as labelled lines for a person: one per
// value, nested ones one level deeper than their name, a multi-line string as
// its lines. Arguments that are not valid JSON are shown as they are.
func ArgsPreview(raw json.RawMessage) []PreviewLine {
	v, ok := readArgValue(raw)
	if !ok {
		return nilIfEmpty(previewLines(Context, string(raw)))
	}
	var out []PreviewLine
	switch {
	case v.kind == 'o':
		out = membersPreview(nil, v.members, 0)
	case v.kind == 'a' && len(v.items) > 0:
		for _, item := range v.items {
			out = itemPreview(out, item, 0)
		}
	case v.multiline():
		out = linesPreview(nil, v.text, 0)
	default:
		out = append(out, PreviewLine{Text: v.scalarText()})
	}
	return nilIfEmpty(out)
}

func nilIfEmpty(lines []PreviewLine) []PreviewLine {
	if len(lines) == 0 {
		return nil
	}
	return lines
}

func membersPreview(out []PreviewLine, members []argMember, d int) []PreviewLine {
	for _, m := range members {
		out = valuePreview(out, argName(m.name)+":", m.value, d)
	}
	return out
}

func valuePreview(out []PreviewLine, label string, v argValue, d int) []PreviewLine {
	switch {
	case v.multiline():
		out = append(out, PreviewLine{Depth: d, Label: label})
		return linesPreview(out, v.text, d+1)
	case v.kind == 'o' && len(v.members) > 0:
		out = append(out, PreviewLine{Depth: d, Label: label})
		return membersPreview(out, v.members, d+1)
	case v.kind == 'a' && len(v.items) > 0:
		out = append(out, PreviewLine{Depth: d, Label: label})
		for _, item := range v.items {
			out = itemPreview(out, item, d+1)
		}
		return out
	}
	return append(out, PreviewLine{Depth: d, Label: label, Text: v.scalarText()})
}

func itemPreview(out []PreviewLine, item argValue, d int) []PreviewLine {
	if item.kind == 'o' && len(item.members) > 0 {
		first := item.members[0]
		start := len(out)
		out = valuePreview(out, argName(first.name)+":", first.value, d+1)
		out[start].Depth = d
		out[start].Label = "- " + out[start].Label
		return membersPreview(out, item.members[1:], d+1)
	}
	return valuePreview(out, "-", item, d)
}

func linesPreview(out []PreviewLine, text string, d int) []PreviewLine {
	for _, l := range previewLines(Context, text) {
		l.Depth = d
		l.Text = shown(l.Text)
		out = append(out, l)
	}
	return out
}

// argsLine is a call's arguments on one line for a row's title: name: value
// pairs joined by ", ". It is "" for invalid JSON and for no arguments.
func argsLine(raw json.RawMessage) string {
	v, ok := readArgValue(raw)
	if !ok {
		return ""
	}
	if v.kind == 'o' {
		return membersLine(v.members)
	}
	return v.inline()
}

func membersLine(members []argMember) string {
	parts := make([]string, len(members))
	for i, m := range members {
		parts[i] = argName(m.name) + ": " + m.value.inline()
	}
	return strings.Join(parts, ", ")
}

func (v argValue) inline() string {
	switch v.kind {
	case 'o':
		if len(v.members) > 0 {
			return "{" + membersLine(v.members) + "}"
		}
	case 'a':
		parts := make([]string, len(v.items))
		for i, item := range v.items {
			parts[i] = item.inline()
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return v.scalarText()
}
