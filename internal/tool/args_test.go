package tool

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestArgsPreview(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want []PreviewLine
	}{
		{"example", `{"owner":"acme","body":"line one\nline two","labels":["bug","ui"],"assignee":{"login":"sam"},"draft":false,"reviewers":[{"login":"ann","role":"lead"}]}`, []PreviewLine{
			{Label: "owner:", Text: "acme"},
			{Label: "body:"},
			{Depth: 1, Text: "line one"},
			{Depth: 1, Text: "line two"},
			{Label: "labels:"},
			{Depth: 1, Label: "-", Text: "bug"},
			{Depth: 1, Label: "-", Text: "ui"},
			{Label: "assignee:"},
			{Depth: 1, Label: "login:", Text: "sam"},
			{Label: "draft:", Text: "false"},
			{Label: "reviewers:"},
			{Depth: 1, Label: "- login:", Text: "ann"},
			{Depth: 2, Label: "role:", Text: "lead"},
		}},
		{"scalars as sent", `{"a":1.50,"b":true,"c":null,"d":"","e":{},"f":[]}`, []PreviewLine{
			{Label: "a:", Text: "1.50"},
			{Label: "b:", Text: "true"},
			{Label: "c:", Text: "null"},
			{Label: "d:", Text: `""`},
			{Label: "e:", Text: "{}"},
			{Label: "f:", Text: "[]"},
		}},
		{"duplicate and empty name", `{"a":1,"a":2,"":3}`, []PreviewLine{
			{Label: "a:", Text: "1"}, {Label: "a:", Text: "2"}, {Label: `"":`, Text: "3"},
		}},
		{"names that would read as structure", `{"options":{"force":true},"  dry_run":true,"- login":1,"a: b":2,"":3,"\"\"":4,"file_path":5,"dry-run":6}`, []PreviewLine{
			{Label: "options:"},
			{Depth: 1, Label: "force:", Text: "true"},
			{Label: `"  dry_run":`, Text: "true"},
			{Label: `"- login":`, Text: "1"},
			{Label: `"a: b":`, Text: "2"},
			{Label: `"":`, Text: "3"},
			{Label: `"\"\"":`, Text: "4"},
			{Label: "file_path:", Text: "5"},
			{Label: "dry-run:", Text: "6"},
		}},
		{"nested arrays", `{"m":[[1,2],[],{}]}`, []PreviewLine{
			{Label: "m:"},
			{Depth: 1, Label: "-"},
			{Depth: 2, Label: "-", Text: "1"},
			{Depth: 2, Label: "-", Text: "2"},
			{Depth: 1, Label: "-", Text: "[]"},
			{Depth: 1, Label: "-", Text: "{}"},
		}},
		{"multi-line list item", `{"l":["a\nb","c"]}`, []PreviewLine{
			{Label: "l:"},
			{Depth: 1, Label: "-"},
			{Depth: 2, Text: "a"},
			{Depth: 2, Text: "b"},
			{Depth: 1, Label: "-", Text: "c"},
		}},
		{"item object with nested first member", `{"l":[{"a":{"b":1},"c":2}]}`, []PreviewLine{
			{Label: "l:"},
			{Depth: 1, Label: "- a:"},
			{Depth: 3, Label: "b:", Text: "1"},
			{Depth: 2, Label: "c:", Text: "2"},
		}},
		{"item object with multi-line first member", `{"l":[{"a":"x\ny","c":2}]}`, []PreviewLine{
			{Label: "l:"},
			{Depth: 1, Label: "- a:"},
			{Depth: 3, Text: "x"},
			{Depth: 3, Text: "y"},
			{Depth: 2, Label: "c:", Text: "2"},
		}},
		{"values that would not draw as sent", `{"p":"/a\u001b[8m.b","r":"a\u202eb","t":"a\tb","m":"one\ntwo\rthree"}`, []PreviewLine{
			{Label: "p:", Text: `"/a\x1b[8m.b"`},
			{Label: "r:", Text: `"a\u202eb"`},
			{Label: "t:", Text: "a\tb"},
			{Label: "m:"},
			{Depth: 1, Text: "one"},
			{Depth: 1, Text: `"two\rthree"`},
		}},
		{"strings that would read as another value", `{"a":"false","b":"42","c":"{}","d":" x ","e":"\"x\"","f":"main","g":"say \"hi\"","h":false}`, []PreviewLine{
			{Label: "a:", Text: `"false"`},
			{Label: "b:", Text: `"42"`},
			{Label: "c:", Text: `"{}"`},
			{Label: "d:", Text: `" x "`},
			{Label: "e:", Text: `"\"x\""`},
			{Label: "f:", Text: "main"},
			{Label: "g:", Text: `say "hi"`},
			{Label: "h:", Text: "false"},
		}},
		{"final newline ends the line", `{"s":"a\n"}`, []PreviewLine{{Label: "s:"}, {Depth: 1, Text: "a"}}},
		{"top level string", `"x"`, []PreviewLine{{Text: "x"}}},
		{"top level empty string", `""`, []PreviewLine{{Text: `""`}}},
		{"top level number", `7`, []PreviewLine{{Text: "7"}}},
		{"top level multi-line", `"a\nb"`, []PreviewLine{{Text: "a"}, {Text: "b"}}},
		{"top level array", `["a",{"k":1}]`, []PreviewLine{{Label: "-", Text: "a"}, {Label: "- k:", Text: "1"}}},
		{"top level empty array", `[]`, []PreviewLine{{Text: "[]"}}},
		{"empty object", `{}`, nil},
		{"nil", ``, nil},
		{"invalid", "not json\nsecond", []PreviewLine{{Text: "not json"}, {Text: "second"}}},
		{"text after the value", `{"a":1} x`, []PreviewLine{{Text: `{"a":1} x`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ArgsPreview(json.RawMessage(tc.raw))
			for i := range tc.want {
				tc.want[i].Kind = Context
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestArgsLine(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"pairs", `{"n":1,"s":"a","t":true,"z":null}`, "n: 1, s: a, t: true, z: null"},
		{"empty string", `{"s":""}`, `s: ""`},
		{"nested", `{"l":["a",[1,2],{"k":"v","e":{}}],"o":{"x":[]}}`, "l: [a, [1, 2], {k: v, e: {}}], o: {x: []}"},
		{"multi-line", `{"s":"a\nb"}`, `s: "a\nb"`},
		{"strings that would read as another value", `{"a":"false","b":"42","c":"main"}`, `a: "false", b: "42", c: main`},
		{"control characters", `{"s":"a\u001b]0;x\u0007b"}`, `s: "a\x1b]0;x\ab"`},
		{"top level value", `"x"`, "x"},
		{"top level array", `[1,2]`, "[1, 2]"},
		{"empty object", `{}`, ""},
		{"invalid", `{"a":`, ""},
		{"nil", ``, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, argsLine(json.RawMessage(tc.raw)))
		})
	}
}
