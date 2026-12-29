package transcript

import (
	"cmp"
	"slices"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/keyute/kopi/internal/tool"
)

// Part is one clause of the group title, without its separator.
type Part struct {
	Text  string
	State State
}

// Parts summarizes a group's calls in first-appearance order. Successful calls
// count once per action and subject, or once per call without a subject. Of more
// than four successful actions it names three, preferring unsandboxed calls,
// then changes, then the most calls. Other states always get their own counts.
func (g Group) Parts() []Part {
	type key struct {
		action tool.Action
		state  State
	}
	type tally struct {
		calls, subjects, unsandboxed int
	}
	type thing struct {
		action  tool.Action
		subject string
	}
	var order, actions []key
	counts := map[key]tally{}
	seen := map[thing]bool{}
	for _, c := range g.Calls {
		k := key{state: c.State}
		if c.State == OK {
			k.action = c.Action
		}
		n := counts[k]
		if n.calls == 0 {
			order = append(order, k)
			if c.State == OK {
				actions = append(actions, k)
			}
		}
		n.calls++
		if c.State == OK {
			if c.Unsandboxed {
				n.unsandboxed++
			}
			if t := (thing{c.Action, c.Subject}); !seen[t] {
				n.subjects++
				if c.Subject != "" {
					seen[t] = true
				}
			}
		}
		counts[k] = n
	}
	others := 0
	if len(actions) > 4 {
		rank := func(k key) int {
			switch {
			case counts[k].unsandboxed > 0:
				return 2
			case k.action.Changes:
				return 1
			}
			return 0
		}
		slices.SortStableFunc(actions, func(a, b key) int {
			return cmp.Or(cmp.Compare(rank(b), rank(a)), cmp.Compare(counts[b].calls, counts[a].calls))
		})
		for _, k := range actions[3:] {
			others += counts[k].calls
			delete(counts, k)
		}
	}
	labels := [...]string{Running: "running", Failed: "failed", Unfinished: "interrupted", Denied: "denied", Rejected: "rejected"}
	parts := make([]Part, 0, len(counts))
	for _, k := range order {
		n, kept := counts[k]
		if !kept {
			continue
		}
		if k.state != OK {
			parts = append(parts, Part{Text: strconv.Itoa(n.calls) + " " + labels[k.state], State: k.state})
			continue
		}
		a := k.action
		verb := a.Verb
		if len(parts) > 0 {
			verb = lowerFirst(verb)
		}
		var text string
		switch {
		case a.Many == "" && n.subjects == 1:
			text = verb + " " + a.One
		case a.Many == "":
			text = verb + " " + a.One + " " + strconv.Itoa(n.subjects) + " times"
		case n.subjects == 1:
			text = verb + " 1 " + a.One
		default:
			text = verb + " " + strconv.Itoa(n.subjects) + " " + a.Many
		}
		if n.unsandboxed > 0 {
			text += " (" + strconv.Itoa(n.unsandboxed) + " unsandboxed)"
		}
		parts = append(parts, Part{Text: text, State: OK})
	}
	// At least two actions are hidden, so the rest are never one call.
	if others > 0 {
		parts = append(parts, Part{Text: "and " + strconv.Itoa(others) + " other calls", State: OK})
	}
	return parts
}

func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(r)) + s[n:]
}
