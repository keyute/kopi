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
	// FailedSuffix is the failure count in a mixed remainder.
	FailedSuffix string
}

// Parts summarizes calls in first-appearance order, counting each subject once
// per action and outcome, or once per call without a subject. When more than
// four action clauses compete, three are kept: failures first, then unsandboxed
// calls, then changes. Other states always get their own counts.
func (g Group) Parts() []Part {
	type key struct {
		action tool.Action
		state  State
	}
	type tally struct {
		calls, subjects, unsandboxed int
	}
	type thing struct {
		key
		subject string
	}
	var order, actions []key
	counts := map[key]tally{}
	seen := map[thing]bool{}
	for _, c := range g.Calls {
		k := key{state: c.State}
		acted := c.State == OK || c.State == Failed
		if acted {
			k.action = c.Action
		}
		n := counts[k]
		if n.calls == 0 {
			order = append(order, k)
			if acted {
				actions = append(actions, k)
			}
		}
		n.calls++
		if acted {
			if c.Unsandboxed {
				n.unsandboxed++
			}
			if c.Subject == "" {
				n.subjects++
			} else if t := (thing{k, c.Subject}); !seen[t] {
				n.subjects++
				seen[t] = true
			}
		}
		counts[k] = n
	}
	var others, failedOthers int
	if len(actions) > 4 {
		rank := func(k key) int {
			switch {
			case k.state == Failed:
				return 3
			case counts[k].unsandboxed > 0:
				return 2
			case k.action.Changes:
				return 1
			}
			return 0
		}
		slices.SortStableFunc(actions, func(a, b key) int {
			return cmp.Compare(rank(b), rank(a))
		})
		for _, k := range actions[3:] {
			others += counts[k].calls
			if k.state == Failed {
				failedOthers += counts[k].calls
			}
			delete(counts, k)
		}
	}
	labels := [...]string{Running: "running", Unfinished: "interrupted", Denied: "denied", Rejected: "rejected"}
	parts := make([]Part, 0, len(counts))
	for _, k := range order {
		n, kept := counts[k]
		if !kept {
			continue
		}
		if k.state != OK && k.state != Failed {
			parts = append(parts, Part{Text: strconv.Itoa(n.calls) + " " + labels[k.state], State: k.state})
			continue
		}
		a := k.action
		verb := a.Verb.Past
		if k.state == Failed {
			verb = "Failed to " + lowerFirst(a.Verb.Base)
		}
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
		parts = append(parts, Part{Text: text, State: k.state})
	}
	// At least two action clauses are hidden, so the rest are never one call.
	if others > 0 {
		rest := Part{Text: "and " + strconv.Itoa(others) + " other calls", State: OK}
		switch {
		case failedOthers == others:
			rest.Text += " failed"
			rest.State = Failed
		case failedOthers > 0:
			rest.FailedSuffix = " (" + strconv.Itoa(failedOthers) + " failed)"
		}
		parts = append(parts, rest)
	}
	return parts
}

func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(r)) + s[n:]
}
