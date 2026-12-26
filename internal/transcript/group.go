package transcript

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/keyute/kopi/internal/tool"
)

// Sentence counts the succeeded calls per action in first-appearance order, e.g.
// "Read 3 files, ran 2 commands". Calls of one action on one subject count once:
// seven edits of two files read "changed 2 files". Of more than four actions it
// names three, preferring those with unsandboxed calls, then changes, then the
// most calls, and ends ", and N other calls" for the calls of the rest.
func (g Group) Sentence() string {
	type thing struct {
		action  tool.Action
		subject string
	}
	var order []tool.Action
	calls := map[tool.Action]int{}
	counts := map[tool.Action]int{}
	unsandboxed := map[tool.Action]int{}
	seen := map[thing]bool{}
	for _, c := range g.Calls {
		if c.State != OK {
			continue
		}
		if calls[c.Action] == 0 {
			order = append(order, c.Action)
		}
		calls[c.Action]++
		if c.Unsandboxed {
			unsandboxed[c.Action]++
		}
		if t := (thing{c.Action, c.Subject}); c.Subject != "" {
			if seen[t] {
				continue
			}
			seen[t] = true
		}
		counts[c.Action]++
	}
	others := 0
	if len(order) > 4 {
		rank := func(a tool.Action) int {
			switch {
			case unsandboxed[a] > 0:
				return 2
			case a.Changes:
				return 1
			}
			return 0
		}
		ranked := slices.Clone(order)
		slices.SortStableFunc(ranked, func(a, b tool.Action) int {
			return cmp.Or(cmp.Compare(rank(b), rank(a)), cmp.Compare(calls[b], calls[a]))
		})
		hidden := ranked[3:]
		for _, a := range hidden {
			others += calls[a]
		}
		order = slices.DeleteFunc(order, func(a tool.Action) bool { return slices.Contains(hidden, a) })
	}
	clauses := make([]string, len(order))
	for i, a := range order {
		verb := a.Verb
		if i > 0 {
			verb = lowerFirst(verb)
		}
		switch {
		case a.Many == "" && counts[a] == 1:
			clauses[i] = verb + " " + a.One
		case a.Many == "":
			clauses[i] = verb + " " + a.One + " " + strconv.Itoa(counts[a]) + " times"
		case counts[a] == 1:
			clauses[i] = verb + " 1 " + a.One
		default:
			clauses[i] = verb + " " + strconv.Itoa(counts[a]) + " " + a.Many
		}
		if n := unsandboxed[a]; n > 0 {
			clauses[i] += " (" + strconv.Itoa(n) + " unsandboxed)"
		}
	}
	sentence := strings.Join(clauses, ", ")
	// At least two actions are hidden, so the rest are never one call.
	if others > 0 {
		sentence += ", and " + strconv.Itoa(others) + " other calls"
	}
	return sentence
}

func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(r)) + s[n:]
}
