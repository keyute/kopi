package classifier

import (
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/keyute/kopi/internal/event"
)

const (
	maxTask     = 8000
	maxArgs     = 2000
	keptCalls   = historySize + 1
	historySize = 20
)

// Conversation is what a review is told about the session.
type Conversation struct {
	// Task is what the human asked for. Assigned is what another agent told the
	// session to do; "" for the main session.
	Task, Assigned string
	History        []Call
}

// Call is a tool call as the review sees it.
type Call struct {
	Tool, Args string
	Failed     bool
}

type recorded struct {
	id string
	Call
}

type taskPart struct {
	seq  uint64
	text string
}
type taskClock struct {
	sync.Mutex
	next uint64
}

// Record keeps a session's prompts and recent tool calls for its reviews.
type Record struct {
	mu sync.Mutex
	// human is the main session's record for a child session.
	human    *Record
	task     string
	parts    []taskPart
	assigned string
	clock    *taskClock
	calls    []recorded
}

// Child returns the record of a session that another agent prompts on behalf
// of r's session.
func (r *Record) Child() *Record {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clock == nil {
		r.clock = &taskClock{}
	}
	return &Record{human: r, clock: r.clock}
}

// Observe takes in the events a review needs; the rest are ignored.
func (r *Record) Observe(ev event.Event) {
	if r == nil {
		return
	}
	switch e := ev.(type) {
	case event.ToolStart:
		r.addCall(recorded{id: e.CallID, Call: Call{Tool: e.Name, Args: cutHead(e.Args, maxArgs)}})
	case event.ToolEnd:
		r.markEnd(e.CallID, e.IsError)
	}
}

// Conversation returns the task and the last calls other than exclude, oldest
// first. exclude is the call under review: its start event precedes the gate.
func (r *Record) Conversation(exclude string) Conversation {
	if r == nil {
		return Conversation{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	conv := Conversation{Task: r.task, Assigned: r.assigned}
	if r.human != nil {
		r.human.mu.Lock()
		parts := append(append([]taskPart(nil), r.human.parts...), r.parts...)
		r.human.mu.Unlock()
		sort.Slice(parts, func(i, j int) bool { return parts[i].seq < parts[j].seq })
		var texts []string
		for _, p := range parts {
			texts = append(texts, p.text)
		}
		conv.Task = cutTail(strings.Join(texts, "\n\n"), maxTask)
	}
	skip := -1
	for i := len(r.calls) - 1; i >= 0; i-- {
		if r.calls[i].id == exclude {
			skip = i
			break
		}
	}
	for i, c := range r.calls {
		if i != skip {
			conv.History = append(conv.History, c.Call)
		}
	}
	if len(conv.History) > historySize {
		conv.History = conv.History[len(conv.History)-historySize:]
	}
	return conv
}

// Part is one prompt of a delivery, with its author.
type Part struct {
	Text      string
	FromAgent bool
}

// Prompt records one delivered prompt with its author.
func (r *Record) Prompt(text string, fromAgent bool) {
	r.Prompts([]Part{{text, fromAgent}})
}

// Prompts records the prompts delivered as one message, each with its author. A
// review sees all of them or none.
func (r *Record) Prompts(ps []Part) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clock == nil {
		r.clock = &taskClock{}
	}
	// One hold keeps another record's prompt from being ordered inside this delivery.
	r.clock.Lock()
	defer r.clock.Unlock()
	for _, p := range ps {
		if p.Text == "" {
			continue
		}
		if p.FromAgent {
			if r.assigned != "" {
				r.assigned += "\n\n"
			}
			r.assigned = cutTail(r.assigned+p.Text, maxTask)
			continue
		}
		r.clock.next++
		if r.task != "" {
			r.task += "\n\n"
		}
		r.task = cutTail(r.task+p.Text, maxTask)
		start := max(0, len(p.Text)-maxTask)
		r.parts = append(r.parts, taskPart{r.clock.next, strings.Clone(p.Text[start:])})
	}
	size := 0
	for i := len(r.parts) - 1; i >= 0; i-- {
		size += len(r.parts[i].text) + 2
		if size > maxTask {
			r.parts = r.parts[i:]
			break
		}
	}
}

func (r *Record) addCall(c recorded) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c)
	if len(r.calls) > keptCalls {
		r.calls = append(r.calls[:0], r.calls[len(r.calls)-keptCalls:]...)
	}
}

func (r *Record) markEnd(id string, failed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.calls) - 1; i >= 0; i-- {
		if r.calls[i].id == id {
			r.calls[i].Failed = failed
			return
		}
	}
}

// cutHead keeps the first n bytes of s, ending on a rune boundary.
func cutHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// cutTail keeps the last n bytes of s, starting on a rune boundary.
func cutTail(s string, n int) string {
	i := max(0, len(s)-n)
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return strings.Clone(s[i:])
}
