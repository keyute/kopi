package transcript

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

var readAction = tool.Action{Verb: tool.Verb{Base: "Read", Past: "Read"}, One: "file", Many: "files"}

func start(id string) event.ToolStart {
	return event.ToolStart{CallID: id, Name: "Read", Title: "Read " + id, Action: readAction}
}

func end(id string) event.ToolEnd {
	return event.ToolEnd{CallID: id, Name: "Read", Body: "out " + id, Summary: "sum " + id}
}

func fail(id string) event.ToolEnd {
	return event.ToolEnd{CallID: id, Name: "Read", Output: "err " + id, Summary: "err " + id, IsError: true}
}

func call(id string, state State) Call {
	c := Call{ID: id, Title: "Read " + id, Action: readAction, State: state}
	switch state {
	case OK:
		c.Body, c.Summary = "out "+id, "sum "+id
	case Failed, Denied, Rejected:
		c.Summary = "err " + id
	}
	return c
}

// endKind is a call that did not succeed, in the way kind says.
func endKind(id string, kind event.EndKind) event.ToolEnd {
	return event.ToolEnd{CallID: id, Name: "Read", Output: "err " + id, IsError: true, Kind: kind, Summary: "err " + id}
}

func interrupted(id string) Call {
	c := call(id, Unfinished)
	c.Summary = "err " + id
	return c
}

func soloStart(id string) event.ToolStart {
	s := start(id)
	s.Solo = true
	return s
}

func soloRow(id string, state State) Row {
	r := row(id, state)
	r.Call.solo = true
	return r
}

func row(id string, state State) Row { return Row{Call: call(id, state)} }

func group(key string, sealed bool, ids ...string) Group {
	g := Group{key: "group:" + key, Sealed: sealed}
	for _, id := range ids {
		g.Calls = append(g.Calls, call(id, OK))
	}
	return g
}

// groupOf is a group of calls in the states given, in order.
func groupOf(key string, sealed bool, calls ...Call) Group {
	return Group{key: "group:" + key, Sealed: sealed, Calls: calls}
}

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func began(id string) event.ToolBegan { return event.ToolBegan{CallID: id, At: t0} }

func waiting(id string, on policy.Wait) event.ToolWaiting {
	return event.ToolWaiting{CallID: id, On: on, Since: t0}
}

// runningCall is a running call with its start's fields and f applied.
func runningCall(id string, f func(*Call)) Call {
	c := call(id, Running)
	f(&c)
	return c
}

func TestBlocks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []event.Event
		want   []Block
	}{
		{
			name:   "prompt then text",
			events: []event.Event{event.TurnStart{Prompt: "hi"}, event.TextDelta{Text: "hel"}, event.TextDelta{Text: "lo"}},
			want:   []Block{User{key: "item:0", Text: "hi"}, Assistant{key: "item:1", Text: "hello"}},
		},
		{
			name:   "two ok calls then text seal the group",
			events: []event.Event{start("a"), end("a"), start("b"), end("b"), event.TextDelta{Text: "done"}},
			want:   []Block{group("a", true, "a", "b"), Assistant{key: "item:2", Text: "done"}},
		},
		{
			name:   "group is live while last",
			events: []event.Event{start("a"), end("a"), start("b"), end("b")},
			want:   []Block{group("a", false, "a", "b")},
		},
		{
			name:   "single ok call is a row",
			events: []event.Event{start("a"), end("a"), event.TextDelta{Text: "x"}},
			want:   []Block{row("a", OK), Assistant{key: "item:1", Text: "x"}},
		},
		{
			name:   "second call starting turns the row into a group",
			events: []event.Event{start("a"), end("a"), start("b")},
			want:   []Block{groupOf("a", false, call("a", OK), call("b", Running))},
		},
		{
			name:   "running call stays in its group below the settled ones",
			events: []event.Event{start("a"), end("a"), start("b"), end("b"), start("c")},
			want:   []Block{groupOf("a", false, call("a", OK), call("b", OK), call("c", Running))},
		},
		{
			name:   "running member in the middle keeps start order",
			events: []event.Event{start("a"), start("b"), end("a"), start("c"), end("c")},
			want:   []Block{groupOf("a", false, call("a", OK), call("b", Running), call("c", OK))},
		},
		{
			name:   "running member succeeds in place",
			events: []event.Event{start("a"), start("b"), end("a"), start("c"), end("c"), end("b")},
			want:   []Block{group("a", false, "a", "b", "c")},
		},
		{
			name:   "member fails in place and the group seals below text",
			events: []event.Event{start("a"), end("a"), start("b"), event.TextDelta{Text: "done"}, fail("b")},
			want:   []Block{groupOf("a", true, call("a", OK), call("b", Failed)), Assistant{key: "item:2", Text: "done"}},
		},
		{
			name:   "two running calls group before either settles",
			events: []event.Event{start("a"), start("b")},
			want:   []Block{groupOf("a", false, call("a", Running), call("b", Running))},
		},
		{
			name:   "failed and running calls group without a success",
			events: []event.Event{start("a"), fail("a"), start("b")},
			want:   []Block{groupOf("a", false, call("a", Failed), call("b", Running))},
		},
		{
			name:   "member waiting for approval stays in the group",
			events: []event.Event{start("a"), end("a"), start("b"), waiting("b", policy.WaitApproval)},
			want: []Block{groupOf("a", false, call("a", OK), runningCall("b", func(c *Call) {
				c.Waiting, c.ActiveSince = policy.WaitApproval, t0
			}))},
		},
		{
			name:   "member that began carries its start",
			events: []event.Event{start("a"), end("a"), start("b"), began("b"), event.ToolOutput{CallID: "b", Text: "line"}},
			want: []Block{groupOf("a", false, call("a", OK), runningCall("b", func(c *Call) {
				c.Began, c.ActiveSince, c.Live = t0, t0, "line"
			}))},
		},
		{
			name:   "group with a running member stays unsealed under a notice",
			events: []event.Event{start("a"), end("a"), start("b"), event.Notice{Text: "n"}},
			want:   []Block{groupOf("a", false, call("a", OK), call("b", Running)), Notice{key: "item:2", Text: "n"}},
		},
		{
			name:   "group seals once its running member ends under a notice",
			events: []event.Event{start("a"), end("a"), start("b"), event.Notice{Text: "n"}, end("b")},
			want:   []Block{group("a", true, "a", "b"), Notice{key: "item:2", Text: "n"}},
		},
		{
			name:   "solo call splits a stretch with a running member",
			events: []event.Event{start("a"), end("a"), start("b"), soloStart("c")},
			want:   []Block{groupOf("a", false, call("a", OK), call("b", Running)), soloRow("c", Running)},
		},
		{
			name:   "retry counts only while last",
			events: []event.Event{event.Retry{Attempt: 1, Max: 3, Until: t0, Reason: "overloaded"}},
			want:   []Block{Retry{key: "item:0", Attempt: 1, Max: 3, Until: t0, Reason: "overloaded", Counting: true}},
		},
		{
			name:   "retry stops counting once something follows",
			events: []event.Event{event.Retry{Attempt: 1, Max: 3, Until: t0, Reason: "overloaded"}, event.TextDelta{Text: "x"}},
			want: []Block{
				Retry{key: "item:0", Attempt: 1, Max: 3, Until: t0, Reason: "overloaded"},
				Assistant{key: "item:1", Text: "x"},
			},
		},
		{
			name:   "calls starting after earlier successes stay in the group",
			events: []event.Event{start("a"), end("a"), start("b"), end("b"), start("c"), end("c")},
			want:   []Block{group("a", false, "a", "b", "c")},
		},
		{
			name:   "failed calls alone can form a group",
			events: []event.Event{start("a"), fail("a"), start("b"), fail("b")},
			want:   []Block{groupOf("a", false, call("a", Failed), call("b", Failed))},
		},
		{
			name: "denied, rejected and interrupted calls do not split the group",
			events: []event.Event{
				start("a"), end("a"), start("b"), end("b"),
				start("c"), endKind("c", event.EndDenied),
				start("d"), endKind("d", event.EndRejected),
				start("e"), endKind("e", event.EndInterrupted),
				start("f"), end("f"),
			},
			want: []Block{groupOf("a", false, call("a", OK), call("b", OK), call("c", Denied), call("d", Rejected), interrupted("e"), call("f", OK))},
		},
		{
			name: "solo call is its own row in any state and splits the stretch",
			events: []event.Event{
				start("a"), end("a"),
				soloStart("b"), end("b"),
				start("c"), end("c"), start("d"), end("d"),
				soloStart("e"),
			},
			want: []Block{row("a", OK), soloRow("b", OK), group("c", true, "c", "d"), soloRow("e", Running)},
		},
		{
			name:   "a group above a running solo call is sealed",
			events: []event.Event{start("a"), end("a"), start("b"), end("b"), soloStart("c")},
			want:   []Block{group("a", true, "a", "b"), soloRow("c", Running)},
		},
		{
			name:   "parallel starts group in start order",
			events: []event.Event{start("a"), start("b"), end("b"), end("a")},
			want:   []Block{group("a", false, "a", "b")},
		},
		{
			name:   "parallel starts before either settles",
			events: []event.Event{start("a"), start("b"), end("b")},
			want:   []Block{groupOf("a", false, call("a", Running), call("b", OK))},
		},
		{
			name:   "whitespace text between calls is invisible",
			events: []event.Event{start("a"), end("a"), event.TextDelta{Text: "\n\n"}, start("b"), end("b")},
			want:   []Block{group("a", false, "a", "b")},
		},
		{
			name: "thinking and mode changes split nothing",
			events: []event.Event{
				start("a"), end("a"),
				event.ThinkingDelta{Text: "hmm"},
				event.ModeChanged{Mode: policy.Mode(0)},
				event.SessionChanged{SessionID: "s"},
				start("b"), end("b"),
			},
			want: []Block{group("a", false, "a", "b")},
		},
		{
			name:   "notice splits the stretch",
			events: []event.Event{start("a"), end("a"), start("b"), end("b"), event.Notice{Text: "retrying"}, start("c"), end("c"), start("d"), end("d")},
			want:   []Block{group("a", true, "a", "b"), Notice{key: "item:2", Text: "retrying"}, group("c", false, "c", "d")},
		},
		{
			name: "turn end leaves a running call unfinished",
			events: []event.Event{
				event.TurnStart{Prompt: "go"},
				start("a"),
				event.TurnEnd{Outcome: event.Outcome{Status: event.Interrupted}, Elapsed: time.Second},
			},
			want: []Block{
				User{key: "item:0", Text: "go"},
				row("a", Unfinished),
				Turn{key: "item:2", Outcome: event.Outcome{Status: event.Interrupted}, Elapsed: time.Second},
			},
		},
		{
			name:   "tool end without start is ignored",
			events: []event.Event{end("ghost"), event.TextDelta{Text: "x"}},
			want:   []Block{Assistant{key: "item:0", Text: "x"}},
		},
		{
			name: "task end splits the stretch",
			events: []event.Event{
				start("a"), end("a"), start("b"), end("b"),
				event.TaskEnded{ID: "t1", Command: "make", Status: "completed", Elapsed: 12 * time.Second},
				start("c"), end("c"), start("d"), end("d"),
			},
			want: []Block{
				group("a", true, "a", "b"),
				Task{key: "item:2", ID: "t1", Command: "make", Status: "completed", Elapsed: 12 * time.Second},
				group("c", false, "c", "d"),
			},
		},
		{
			name: "user command splits the stretch",
			events: []event.Event{
				start("a"), end("a"), start("b"), end("b"),
				event.UserCommand{Command: "ls", State: event.CommandExited, Exit: "exit 0", Output: "x"},
				start("c"), end("c"), start("d"), end("d"),
			},
			want: []Block{
				group("a", true, "a", "b"),
				Command{key: "item:2", UserCommand: event.UserCommand{Command: "ls", State: event.CommandExited, Exit: "exit 0", Output: "x"}},
				group("c", false, "c", "d"),
			},
		},
		{
			name:   "error block",
			events: []event.Event{event.Error{Err: assert.AnError}},
			want:   []Block{Error{key: "item:0", Text: assert.AnError.Error()}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr Transcript
			for _, ev := range tc.events {
				tr.Apply(ev)
			}
			assert.Equal(t, tc.want, tr.Blocks())
		})
	}
}

func TestBlockKeysStable(t *testing.T) {
	events := []event.Event{
		event.TurnStart{Prompt: "go"},
		event.TextDelta{Text: "look"},
		start("a"), end("a"), start("b"), end("b"),
		start("c"), fail("c"),
		event.Notice{Text: "n"},
		start("d"), end("d"),
		event.TextDelta{Text: "ok"},
		event.TurnEnd{},
		event.TurnStart{Prompt: "again"},
		start("e"),
	}
	var tr Transcript
	// Item-derived blocks never regroup, so every key they ever had must survive.
	itemKeys := map[string]bool{}
	for _, ev := range events {
		tr.Apply(ev)
		keys := map[string]bool{}
		for _, b := range tr.Blocks() {
			assert.False(t, keys[b.Key()], "duplicate key %s", b.Key())
			keys[b.Key()] = true
			switch b.(type) {
			case Row, Group:
			default:
				itemKeys[b.Key()] = true
			}
		}
	}
	final := map[string]bool{}
	for _, b := range tr.Blocks() {
		final[b.Key()] = true
	}
	for key := range itemKeys {
		assert.True(t, final[key], "lost key %s", key)
	}
	for _, key := range []string{"item:0", "item:1", "group:a", "item:5", "call:d", "item:7", "item:8", "item:9", "call:e"} {
		assert.True(t, final[key], "missing key %s", key)
	}
}

// liveRun is a random run over a few calls: live holds every event as the
// session sends it, plain only the starts, ends and notices a saved session keeps.
func liveRun(r *rand.Rand) (live, plain []event.Event) {
	ids := []string{"a", "b", "c", "d"}
	state := map[string]int{} // 0 unstarted, 1 running, 2 ended
	both := func(ev event.Event) { live, plain = append(live, ev), append(plain, ev) }
	ends := []func(string) event.ToolEnd{end, fail, func(id string) event.ToolEnd { return endKind(id, event.EndDenied) }}
	for range 40 {
		id := ids[r.IntN(len(ids))]
		switch state[id] {
		case 0:
			state[id] = 1
			both(start(id))
		case 2:
			both(event.Notice{Text: "n"})
		default:
			switch r.IntN(5) {
			case 0:
				live = append(live, began(id))
			case 1:
				live = append(live, event.ToolOutput{CallID: id, Text: "out"})
			case 2:
				live = append(live, waiting(id, policy.Wait(1+r.IntN(2))))
			case 3:
				live = append(live, waiting(id, policy.NotWaiting))
			default:
				state[id] = 2
				both(ends[r.IntN(len(ends))](id))
			}
		}
	}
	for _, id := range ids {
		if state[id] == 1 {
			both(end(id))
		}
	}
	return live, plain
}

func TestBlocksSettledLiveEqualRestored(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		live, plain := liveRun(r)
		var a, b Transcript
		for _, ev := range live {
			a.Apply(ev)
		}
		for _, ev := range plain {
			b.Apply(ev)
		}
		assert.Equal(t, b.Blocks(), a.Blocks())
		assert.False(t, a.Live())
	}
}

func TestGroupMembersStayInStartOrder(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 200 {
		live, _ := liveRun(r)
		var tr Transcript
		order := map[string]int{}
		for _, ev := range live {
			if s, ok := ev.(event.ToolStart); ok {
				order[s.CallID] = len(order)
			}
			tr.Apply(ev)
			for _, b := range tr.Blocks() {
				if g, ok := b.(Group); ok {
					assert.True(t, slices.IsSortedFunc(g.Calls, func(x, y Call) int { return order[x.ID] - order[y.ID] }))
				}
			}
		}
	}
}
