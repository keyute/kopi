package transcript

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

func TestCallKeepsBashIdentityFromItsStart(t *testing.T) {
	var tr Transcript
	tr.Restore([]event.Event{
		event.ToolStart{CallID: "shell", Name: "Bash", Title: "Check build", Done: "Checked build"},
		event.ToolEnd{CallID: "shell", Name: "Read", Body: "result"},
		event.ToolStart{CallID: "other", Name: "Read", Title: "Run make"},
		event.ToolEnd{CallID: "other", Name: "Bash", Done: "Ran make"},
	})
	calls := tr.Blocks()[0].(Group).Calls
	assert.Equal(t, "Checked build", calls[0].Title)
	assert.True(t, calls[0].Bash)
	assert.Equal(t, "Ran make", calls[1].Title)
	assert.False(t, calls[1].Bash)
}

func TestApplyIgnoresEndOfSettledCall(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	tr.Apply(event.TurnEnd{})
	tr.Apply(end("a"))
	assert.Equal(t, []Block{row("a", Unfinished), Turn{key: "item:1"}}, tr.Blocks())
}

func TestTurnEndKeepsFailureReason(t *testing.T) {
	failed := event.Outcome{Status: event.Failed, Message: "failed to send prompt: boom"}
	var tr Transcript
	tr.Apply(event.TurnEnd{Outcome: failed})
	assert.Equal(t, []Block{Turn{key: "item:0", Outcome: failed}}, tr.Blocks())
}

func TestSteeredMessageDrawsAsRestored(t *testing.T) {
	var live Transcript
	for _, ev := range []event.Event{
		event.TurnStart{Prompt: "go"},
		start("a"), end("a"),
		event.QueueChanged{Pending: []event.Queued{{Text: "x"}}},
		event.QueueChanged{},
		event.UserMessage{Text: "x"},
		event.TextDelta{Text: "ok"},
	} {
		live.Apply(ev)
	}
	var restored Transcript
	restored.Restore([]event.Event{event.TurnStart{Prompt: "go"}, start("a"), end("a"), event.TurnStart{Prompt: "x"}, event.TextDelta{Text: "ok"}})

	want := []Block{
		User{key: "item:0", Text: "go"}, row("a", OK), User{key: "item:2", Text: "x"}, Assistant{key: "item:3", Text: "ok"},
	}
	assert.Equal(t, want, live.Blocks())
	assert.Equal(t, want, restored.Blocks())
}

func TestWakeTurnAddsNoUserBlock(t *testing.T) {
	var tr Transcript
	tr.Apply(event.TurnStart{})
	tr.Apply(event.TextDelta{Text: "it finished"})
	tr.Apply(event.TurnEnd{})
	assert.Equal(t, []Block{Assistant{key: "item:0", Text: "it finished"}, Turn{key: "item:1"}}, tr.Blocks())
}

func TestTaskEndedDrawsAsRestored(t *testing.T) {
	events := []event.Event{
		event.TurnStart{Prompt: "go"},
		start("a"), end("a"),
		event.TaskEnded{ID: "t1", Command: "go test ./...", Status: "failed", Elapsed: 3 * time.Second},
		start("b"), end("b"),
		event.TurnEnd{},
	}
	var live, restored Transcript
	for _, ev := range events {
		live.Apply(ev)
	}
	restored.Restore(events)

	want := []Block{
		User{key: "item:0", Text: "go"},
		row("a", OK),
		Task{key: "item:2", ID: "t1", Command: "go test ./...", Status: "failed", Elapsed: 3 * time.Second},
		row("b", OK),
		Turn{key: "item:4"},
	}
	assert.Equal(t, want, live.Blocks())
	assert.Equal(t, want, restored.Blocks())
}

func TestUserCommandDrawsAsRestored(t *testing.T) {
	cmd := event.UserCommand{Command: "make", State: event.CommandExited, Elapsed: time.Second, Exit: "exit 2", Failed: true, Output: "boom"}
	events := []event.Event{start("a"), end("a"), cmd, start("b"), end("b")}
	var live, restored Transcript
	for _, ev := range events {
		live.Apply(ev)
	}
	restored.Restore(events)

	want := []Block{row("a", OK), Command{key: "item:1", UserCommand: cmd}, row("b", OK)}
	assert.Equal(t, want, live.Blocks())
	assert.Equal(t, want, restored.Blocks())
}

func TestAgentTaskEndedCarriesTheAgent(t *testing.T) {
	events := []event.Event{
		event.TaskEnded{ID: "t2", Agent: "explore", Command: "look around", Status: "completed", Elapsed: 2 * time.Minute},
	}
	var live, restored Transcript
	live.Apply(events[0])
	restored.Restore(events)

	want := []Block{Task{key: "item:0", ID: "t2", Agent: "explore", Command: "look around", Status: "completed", Elapsed: 2 * time.Minute}}
	assert.Equal(t, want, live.Blocks())
	assert.Equal(t, want, restored.Blocks())
}

func TestQueueChangedAddsNoBlock(t *testing.T) {
	var tr Transcript
	tr.Apply(event.QueueChanged{Pending: []event.Queued{{Text: "x"}}})
	assert.Empty(t, tr.Blocks())
}

func TestRestore(t *testing.T) {
	for _, tc := range []struct {
		name          string
		history, live []event.Event
		want          []Block
	}{
		{
			name:    "last group is sealed",
			history: []event.Event{start("a"), end("a"), start("b"), end("b")},
			want:    []Block{group("a", true, "a", "b")},
		},
		{
			name:    "history ending on a running member leaves it unfinished in a sealed group",
			history: []event.Event{start("a"), end("a"), start("b")},
			want:    []Block{groupOf("a", true, call("a", OK), call("b", Unfinished))},
		},
		{
			name:    "live call does not join a historical group",
			history: []event.Event{start("a"), end("a"), start("b"), end("b")},
			live:    []event.Event{start("c"), end("c"), start("d"), end("d")},
			want:    []Block{group("a", true, "a", "b"), group("c", false, "c", "d")},
		},
		{
			name:    "the history boundary keeps adjacent single calls separate",
			history: []event.Event{start("a"), fail("a")},
			live:    []event.Event{start("b")},
			want:    []Block{row("a", Failed), row("b", Running)},
		},
		{
			name:    "history ending mid-call is unfinished",
			history: []event.Event{event.TurnStart{Prompt: "go"}, start("a")},
			want:    []Block{User{key: "item:0", Text: "go"}, row("a", Unfinished)},
		},
		{
			name:    "live text does not extend historical text",
			history: []event.Event{event.TextDelta{Text: "old"}},
			live:    []event.Event{event.TextDelta{Text: "new"}},
			want:    []Block{Assistant{key: "item:0", Text: "old"}, Assistant{key: "item:1", Text: "new"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr Transcript
			tr.Restore(tc.history)
			for _, ev := range tc.live {
				tr.Apply(ev)
			}
			assert.Equal(t, tc.want, tr.Blocks())
		})
	}
}

func anyCall(Call) bool { return true }

func TestRunningIsTheLatestAcceptedRunningCallsTitle(t *testing.T) {
	var tr Transcript
	_, ok := tr.Running(anyCall)
	assert.False(t, ok)

	tr.Apply(start("a"))
	tr.Apply(start("b"))
	title, ok := tr.Running(anyCall)
	assert.True(t, ok)
	assert.Equal(t, "Read b", title)

	tr.Apply(end("b"))
	title, _ = tr.Running(anyCall)
	assert.Equal(t, "Read a", title)

	tr.Apply(event.TurnEnd{})
	_, ok = tr.Running(anyCall)
	assert.False(t, ok, "an unfinished call is not running")
}

func TestRunningKeepsStartOrderWhenAnOlderCallEndsFirst(t *testing.T) {
	var tr Transcript
	tr.Apply(event.TurnStart{Prompt: "go"})
	tr.Apply(start("a"))
	tr.Apply(start("b"))
	tr.Apply(start("c"))
	tr.Apply(end("a"))

	title, ok := tr.Running(anyCall)
	assert.True(t, ok)
	assert.Equal(t, "Read c", title)

	tr.Apply(end("c"))
	title, ok = tr.Running(anyCall)
	assert.True(t, ok)
	assert.Equal(t, "Read b", title)
	assert.Equal(t, groupOf("a", false, call("a", OK), call("b", Running), call("c", OK)), tr.Blocks()[1])
}

func TestRunningSkipsACallUntilTheCallerAcceptsIt(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	tr.Apply(began("a"))
	tr.Apply(start("b"))
	later := t0.Add(time.Second)
	tr.Apply(event.ToolBegan{CallID: "b", At: later})
	cutoff := t0
	accept := func(c Call) bool { return !c.ActiveSince.After(cutoff) }
	title, ok := tr.Running(accept)
	assert.True(t, ok)
	assert.Equal(t, "Read a", title, "the newer call is refused")

	cutoff = later
	title, ok = tr.Running(accept)
	assert.True(t, ok)
	assert.Equal(t, "Read b", title, "the newer call is now eligible without an event")

	_, ok = tr.Running(func(Call) bool { return false })
	assert.False(t, ok)
}

func TestPlanRequestedLandsOnTheRunningSoloCallAndSurvivesItsEnd(t *testing.T) {
	planStart := func(id string) event.ToolStart {
		return event.ToolStart{CallID: id, Name: "ExitPlanMode", Title: "Plan approval", Solo: true}
	}
	plans := func(tr *Transcript) map[string]string {
		out := map[string]string{}
		for _, b := range tr.Blocks() {
			if r, ok := b.(Row); ok {
				out[r.Call.ID] = r.Call.Plan
			}
		}
		return out
	}
	var tr Transcript
	tr.Apply(planStart("p"))
	tr.Apply(start("a"))
	tr.Apply(event.PlanRequested{Token: 1, Plan: "# v1"})
	assert.Equal(t, map[string]string{"a": "", "p": "# v1"}, plans(&tr), "a plain call does not take the plan")

	tr.Apply(event.PlanRequested{Token: 1, Plan: "# v2"})
	assert.Equal(t, "# v2", plans(&tr)["p"], "a repeat replaces the text")

	tr.Apply(event.PlanEnded{Token: 1})
	tr.Apply(end("p"))
	tr.Apply(end("a"))
	assert.Equal(t, "# v2", plans(&tr)["p"], "the plan outlives the call's end")

	before := tr.Blocks()
	tr.Apply(event.PlanRequested{Token: 2, Plan: "# stray"})
	assert.Equal(t, before, tr.Blocks(), "a plan with no solo call running is dropped")

	tr.Apply(planStart("q"))
	tr.Apply(event.PlanRequested{Token: 2, Plan: "# next"})
	assert.Equal(t, map[string]string{"a": "", "p": "# v2", "q": "# next"}, plans(&tr))
}

func TestToolEndSwapsTitleOnSuccessOnly(t *testing.T) {
	started := event.ToolStart{CallID: "a", Title: "Write a.go", Done: "Wrote a.go", Change: "+2 -1", Preview: []tool.PreviewLine{{Kind: tool.Added, Text: "x"}}}
	var tr Transcript
	tr.Apply(started)
	title, ok := tr.Running(anyCall)
	assert.True(t, ok)
	assert.Equal(t, "Write a.go", title)

	tr.Apply(event.ToolEnd{CallID: "a", Summary: "2 occurrences"})
	assert.Equal(t, []Block{Row{Call: Call{
		ID: "a", Title: "Wrote a.go", Summary: "+2 -1 · 2 occurrences", State: OK, Preview: started.Preview,
	}}}, tr.Blocks())

	started.CallID = "b"
	tr.Apply(started)
	tr.Apply(event.ToolEnd{CallID: "b", Output: "boom\nbang", IsError: true, Summary: "failed", Body: "boom\nbang"})
	failed := tr.Blocks()[0].(Group).Calls[1]
	assert.Equal(t, Call{ID: "b", Title: "Write a.go", Summary: "failed", Body: "boom\nbang", State: Failed}, failed)
}

func TestUnfinishedCallDropsItsPreview(t *testing.T) {
	started := event.ToolStart{
		CallID: "a", Name: "Write", Title: "Write a.go",
		Preview: []tool.PreviewLine{{Kind: tool.Added, Text: "x"}},
	}
	var live, restored Transcript
	live.Apply(started)
	live.Apply(event.TurnEnd{Outcome: event.Outcome{Status: event.Interrupted}})
	restored.Restore([]event.Event{started})

	want := Row{Call: Call{ID: "a", Title: "Write a.go", State: Unfinished}}
	assert.Equal(t, want, live.Blocks()[0], "turn end")
	assert.Equal(t, want, restored.Blocks()[0], "history restore")
	_, ok := restored.Running(anyCall)
	assert.False(t, ok, "a restored unfinished call is not running")

	restored.Apply(end("a"))
	assert.Equal(t, want, restored.Blocks()[0], "a late end does not change the restored call")
}

func TestToolEndOutcomeOverridesTheStartOnSuccessOnly(t *testing.T) {
	searched := tool.Action{Verb: tool.Verb{Base: "Search", Past: "Searched"}, One: "the web"}
	started := event.ToolStart{CallID: "a", Title: "Fetch", Done: "Fetched", Action: readAction}
	for _, tc := range []struct {
		name  string
		end   event.ToolEnd
		title string
		act   tool.Action
		state State
	}{
		{"overrides", event.ToolEnd{CallID: "a", Done: "Searched x", Action: searched}, "Searched x", searched, OK},
		{"zero keeps the start's", event.ToolEnd{CallID: "a"}, "Fetched", readAction, OK},
		{"failed ignores", event.ToolEnd{CallID: "a", IsError: true, Done: "Searched x", Action: searched}, "Fetch", readAction, Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr Transcript
			tr.Apply(started)
			tr.Apply(tc.end)
			c := tr.Blocks()[0].(Row).Call
			assert.Equal(t, tc.title, c.Title)
			assert.Equal(t, tc.act, c.Action)
			assert.Equal(t, tc.state, c.State)
		})
	}
}

func TestToolEndKeepsTheCommandWhateverTheOutcome(t *testing.T) {
	for kind, end := range map[string]event.ToolEnd{
		"ok":          {CallID: "a", Summary: "1 line"},
		"failed":      {CallID: "a", IsError: true, Summary: "failed"},
		"denied":      {CallID: "a", IsError: true, Kind: event.EndDenied},
		"rejected":    {CallID: "a", IsError: true, Kind: event.EndRejected},
		"interrupted": {CallID: "a", Kind: event.EndInterrupted},
	} {
		events := []event.Event{event.ToolStart{CallID: "a", Title: "Bash x …", Command: "x\ny"}, end}
		var live, restored Transcript
		for _, ev := range events {
			live.Apply(ev)
		}
		restored.Restore(events)
		assert.Equal(t, "x\ny", live.Blocks()[0].(Row).Call.Command, kind)
		assert.Equal(t, live.Blocks(), restored.Blocks(), kind)
	}
}

func TestToolEndSummaryJoinsOnlyWhatIsSet(t *testing.T) {
	for _, tc := range []struct{ change, summary, want string }{
		{"+1", "", "+1"},
		{"", "3 lines", "3 lines"},
		{"", "", ""},
	} {
		var tr Transcript
		tr.Apply(event.ToolStart{CallID: "a", Change: tc.change})
		tr.Apply(event.ToolEnd{CallID: "a", Summary: tc.summary})
		assert.Equal(t, tc.want, tr.Blocks()[0].(Row).Call.Summary)
	}
}

func TestToolEndKindsSetState(t *testing.T) {
	for kind, want := range map[event.EndKind]State{
		event.EndRan:         Failed,
		event.EndDenied:      Denied,
		event.EndRejected:    Rejected,
		event.EndInterrupted: Unfinished,
	} {
		var tr Transcript
		tr.Apply(event.ToolStart{CallID: "a", Done: "Done"})
		tr.Apply(event.ToolEnd{CallID: "a", IsError: true, Kind: kind, Summary: "s", Body: "b"})
		c := tr.Blocks()[0].(Row).Call
		assert.Equal(t, want, c.State)
		assert.Empty(t, c.Title)
		assert.Equal(t, "s", c.Summary)
		assert.Equal(t, "b", c.Body)
	}
}

func TestRestoreMatchesApply(t *testing.T) {
	events := []event.Event{
		event.TurnStart{Prompt: "go"},
		event.ToolStart{CallID: "a", Title: "Write a", Done: "Wrote a", Change: "+1"},
		event.ToolEnd{CallID: "a"},
		event.ToolStart{CallID: "b", Title: "Bash x", Done: "Ran x", Unsandboxed: true},
		event.ToolEnd{CallID: "b", IsError: true, Kind: event.EndDenied, Summary: "denied"},
		event.ToolStart{CallID: "c", Title: "Ask", Solo: true},
		event.ToolEnd{CallID: "c", Summary: "answered"},
	}
	var live, restored Transcript
	for _, ev := range events {
		live.Apply(ev)
	}
	restored.Restore(events)
	assert.Equal(t, live.Blocks(), restored.Blocks())
}

func TestGroupCountsTheSubjectsOfItsCalls(t *testing.T) {
	edited := tool.Action{Verb: tool.Verb{Base: "Edit", Past: "Edited"}, One: "file", Many: "files"}
	events := []event.Event{event.TurnStart{Prompt: "go"}}
	subjects := []string{"a.go", "a.go", "b.go", "a.go"}
	for i, subject := range subjects {
		events = append(events, event.ToolStart{CallID: strconv.Itoa(i), Name: "Edit", Title: "Edit " + subject, Done: "Edited " + subject, Action: edited})
	}
	for i := len(subjects) - 1; i >= 0; i-- {
		events = append(events, event.ToolEnd{CallID: strconv.Itoa(i), Name: "Edit", Subject: subjects[i], IsError: i == 0 || i == 3})
	}
	var live, restored Transcript
	for _, ev := range events {
		live.Apply(ev)
	}
	restored.Restore(events)

	for _, tr := range []Transcript{live, restored} {
		blocks := tr.Blocks()
		require.Len(t, blocks, 2)
		assert.Equal(t, []Part{
			{Text: "Failed to edit 1 file", State: Failed},
			{Text: "edited 2 files", State: OK},
		}, blocks[1].(Group).Parts())
	}
}

func TestRestoreMatchesApplyForOutcomeRows(t *testing.T) {
	events := []event.Event{
		event.TurnStart{Prompt: "go"},
		event.ToolStart{CallID: "a", Name: "TaskStop", Title: "TaskStop t1", Done: "Stopped task t1", Action: tool.Action{Verb: tool.Verb{Base: "Stop", Past: "Stopped"}, One: "task", Many: "tasks"}},
		event.ToolEnd{CallID: "a", Name: "TaskStop", Done: "TaskStop researcher › survey peers", Action: tool.Action{Verb: tool.Verb{Base: "Check on", Past: "Checked on"}, One: "agent", Many: "agents"}, Summary: "already completed"},
		event.TextDelta{Text: "x"},
		event.ToolStart{CallID: "b", Name: "Bash", Title: "Bash make", Done: "Ran make", Action: tool.Action{Verb: tool.Verb{Base: "Run", Past: "Ran"}, One: "command", Many: "commands"}},
		event.ToolEnd{CallID: "b", Name: "Bash", Done: "Moved make to background", Action: tool.Action{Verb: tool.Verb{Base: "Start", Past: "Started"}, One: "shell", Many: "shells"}},
		event.TextDelta{Text: "x"},
		event.ToolStart{CallID: "c", Name: "WebFetch", Title: "WebFetch example.com", Done: "Fetched example.com", Action: tool.Action{Verb: tool.Verb{Base: "Fetch", Past: "Fetched"}, One: "page", Many: "pages"}},
		event.ToolEnd{CallID: "c", Name: "WebFetch", Done: "WebFetch example.com", Summary: "redirected", Action: tool.Action{Verb: tool.Verb{Base: "Hit", Past: "Hit"}, One: "redirect", Many: "redirects"}},
		event.TextDelta{Text: "x"},
		event.ToolStart{CallID: "d", Name: "Edit", Title: "Edit plan (replace all)", Done: "Edited plan (replace all)", Change: "+1 -1", Action: tool.Action{Verb: tool.Verb{Base: "Edit", Past: "Edited"}, One: "the plan", Changes: true}},
		event.ToolEnd{CallID: "d", Name: "Edit", Done: "Edited plan", Subject: "plan"},
	}
	var live, restored Transcript
	for _, ev := range events {
		live.Apply(ev)
	}
	restored.Restore(events)

	assert.Equal(t, live.Blocks(), restored.Blocks())
	titles := []string{}
	for _, b := range live.Blocks() {
		if row, ok := b.(Row); ok {
			titles = append(titles, row.Call.Title)
		}
	}
	assert.Equal(t, []string{"TaskStop researcher › survey peers", "Moved make to background", "WebFetch example.com", "Edited plan"}, titles)
}

func TestWorkflowTaskEndedCarriesItsOutcome(t *testing.T) {
	ev := event.TaskEnded{ID: "t4", Agent: "workflow", Command: "audit", Status: "failed", Elapsed: time.Minute, Agents: 9, Failed: 1, Reason: "boom", Result: "{}"}
	var live, restored Transcript
	live.Apply(ev)
	restored.Restore([]event.Event{ev})

	want := []Block{Task{key: "item:0", ID: "t4", Agent: "workflow", Command: "audit", Status: "failed", Elapsed: time.Minute, Agents: 9, Failed: 1, Reason: "boom", Result: "{}"}}
	assert.Equal(t, want, live.Blocks())
	assert.Equal(t, want, restored.Blocks())
}

func TestLastReply(t *testing.T) {
	apply := func(evs ...event.Event) *Transcript {
		var tr Transcript
		for _, ev := range evs {
			tr.Apply(ev)
		}
		return &tr
	}
	end := func(text string) event.ReplyEnd { return event.ReplyEnd{Text: text} }
	assert.Empty(t, apply().LastReply())
	assert.Empty(t, apply(event.TurnStart{Prompt: "go"}).LastReply())

	assert.Equal(t, "first", apply(
		event.TurnStart{Prompt: "a"}, event.TextDelta{Text: "first"}, end("first"), event.TurnEnd{},
		event.TurnStart{Prompt: "b"}, event.TextDelta{Text: "sec"},
	).LastReply(), "a reply still being written is skipped")

	assert.Equal(t, "before", apply(
		event.TurnStart{Prompt: "a"}, event.TextDelta{Text: "before"}, end("before"), start("a"),
	).LastReply(), "text ended before a tool call is a reply")

	assert.Equal(t, "first", apply(
		event.TextDelta{Text: "first"}, end("first"), event.TextDelta{Text: " \n"}, end(" \n"),
	).LastReply(), "blank text does not replace the earlier reply")

	assert.Equal(t, "\n second\n", apply(
		event.TurnStart{Prompt: "a"}, event.TextDelta{Text: "\n second\n"}, end("\n second\n"), event.TurnEnd{},
	).LastReply(), "raw text is not trimmed")

	assert.Equal(t, "Hello world", apply(
		event.TextDelta{Text: "Hel"}, end("Hel"), event.Notice{Text: "retrying"}, event.TextDelta{Text: "Hello world"}, end("Hello world"),
	).LastReply(), "a retried reply replaces the failed one")

	events := []event.Event{
		event.TurnStart{Prompt: "a"},
		event.TextDelta{Text: "first"},
		end("first"), start("a"),
		event.TextDelta{Text: "last"},
		end("last"),
		event.TurnEnd{},
	}
	var restored Transcript
	restored.Restore(events)
	assert.Equal(t, apply(events...).LastReply(), restored.LastReply())
	assert.Equal(t, "last", restored.LastReply())
}

func TestCopyTargetReplacesAndClears(t *testing.T) {
	var tr Transcript
	tr.Apply(event.ReplyEnd{Text: "later"})
	tr.Apply(event.CopyTarget{Text: "earlier"})
	assert.Equal(t, "earlier", tr.LastReply())
	tr.Apply(event.CopyTarget{})
	assert.Empty(t, tr.LastReply())
}

func TestLastReplyInterruptedByNotice(t *testing.T) {
	events := []event.Event{
		event.TextDelta{Text: "before\n```go\n"},
		event.Notice{Text: "notice"},
		event.TextDelta{Text: "code\n```\nafter"},
		event.ReplyEnd{Text: "before\n```go\ncode\n```\nafter"},
		event.TurnEnd{},
	}
	var live, restored Transcript
	for _, ev := range events {
		live.Apply(ev)
	}
	restored.Restore(events)
	want := "before\n```go\ncode\n```\nafter"
	assert.Equal(t, want, live.LastReply())
	assert.Equal(t, want, restored.LastReply())
	assert.Equal(t, []Block{
		Assistant{key: "item:0", Text: "before\n```go\n"},
		Notice{key: "item:1", Text: "notice"},
		Assistant{key: "item:2", Text: "code\n```\nafter"},
		Turn{key: "item:3"},
	}, live.Blocks())
}

func runningCallOf(t *testing.T, tr *Transcript) Call {
	t.Helper()
	return tr.Blocks()[0].(Row).Call
}

func TestToolBeganKeepsTheFirstTime(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	tr.Apply(event.ToolBegan{CallID: "a", At: t0})
	tr.Apply(event.ToolBegan{CallID: "a", At: t0.Add(time.Second)})
	assert.Equal(t, t0, runningCallOf(t, &tr).Began)
}

func TestToolBeganAndWaitingAreIgnoredForASoloCall(t *testing.T) {
	var tr Transcript
	tr.Apply(soloStart("a"))
	tr.Apply(began("a"))
	tr.Apply(waiting("a", policy.WaitApproval))
	assert.Equal(t, soloRow("a", Running), tr.Blocks()[0])
	assert.False(t, tr.Live())
}

func TestToolWaitingKeepsTheFirstSinceAcrossKinds(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	tr.Apply(event.ToolWaiting{CallID: "a", On: policy.WaitReview, Since: t0})
	tr.Apply(event.ToolWaiting{CallID: "a", On: policy.WaitApproval, Since: t0.Add(time.Second)})
	c := runningCallOf(t, &tr)
	assert.Equal(t, policy.WaitApproval, c.Waiting)
	assert.Equal(t, t0, c.ActiveSince)
}

func TestActiveSinceIsTheFirstWaitOrStartAndOnlyAnEndClearsIt(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	assert.True(t, runningCallOf(t, &tr).ActiveSince.IsZero())
	tr.Apply(event.ToolWaiting{CallID: "a", On: policy.WaitReview, Since: t0})
	tr.Apply(event.ToolWaiting{CallID: "a", On: policy.NotWaiting})
	tr.Apply(event.ToolWaiting{CallID: "a", On: policy.WaitApproval, Since: t0.Add(time.Second)})
	tr.Apply(event.ToolBegan{CallID: "a", At: t0.Add(2 * time.Second)})
	c := runningCallOf(t, &tr)
	assert.Equal(t, t0, c.ActiveSince)
	assert.Equal(t, t0.Add(2*time.Second), c.Began)
	tr.Apply(end("a"))
	assert.True(t, runningCallOf(t, &tr).ActiveSince.IsZero())
}

func TestToolBeganAloneSetsActiveSince(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	tr.Apply(began("a"))
	assert.Equal(t, t0, runningCallOf(t, &tr).ActiveSince)
}

func TestNotWaitingAndToolBeganEndAWait(t *testing.T) {
	for name, ev := range map[string]event.Event{
		"not waiting": event.ToolWaiting{CallID: "a", On: policy.NotWaiting},
		"began":       began("a"),
	} {
		t.Run(name, func(t *testing.T) {
			var tr Transcript
			tr.Apply(start("a"))
			tr.Apply(waiting("a", policy.WaitReview))
			tr.Apply(ev)
			c := runningCallOf(t, &tr)
			assert.Equal(t, policy.NotWaiting, c.Waiting)
			assert.Equal(t, t0, c.ActiveSince, "the wait's start is kept")
		})
	}
}

func TestToolOutputReplacesLive(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	tr.Apply(event.ToolOutput{CallID: "a", Text: "one"})
	tr.Apply(event.ToolOutput{CallID: "a", Text: "two"})
	assert.Equal(t, "two", runningCallOf(t, &tr).Live)
}

func TestToolProgressReplacesOnlyItsCallsStage(t *testing.T) {
	var tr Transcript
	tr.Apply(start("a"))
	tr.Apply(began("a"))
	tr.Apply(start("b"))
	tr.Apply(event.ToolOutput{CallID: "a", Text: "x"})
	tr.Apply(event.ToolProgress{CallID: "a", Text: "downloading"})
	tr.Apply(event.ToolProgress{CallID: "b", Text: "searching"})
	tr.Apply(event.ToolProgress{CallID: "a", Text: "extracting page text"})

	calls := tr.Blocks()[0].(Group).Calls
	require.Len(t, calls, 2)
	a, b := calls[0], calls[1]
	assert.Equal(t, "extracting page text", a.Progress)
	assert.Equal(t, "x", a.Live)
	assert.Equal(t, t0, a.ActiveSince)
	assert.Equal(t, "searching", b.Progress)
	assert.Empty(t, b.Live)
	assert.Zero(t, b.ActiveSince)

	tr.Apply(event.ToolOutput{CallID: "a", Text: ""})
	a = tr.Blocks()[0].(Group).Calls[0]
	assert.Empty(t, a.Live)
	assert.Equal(t, "extracting page text", a.Progress)
}

func TestToolEndAndTurnEndClearWhatOnlyARunningCallHas(t *testing.T) {
	for name, finish := range map[string]event.Event{"end": end("a"), "turn end": event.TurnEnd{}} {
		t.Run(name, func(t *testing.T) {
			var tr Transcript
			tr.Apply(start("a"))
			tr.Apply(began("a"))
			tr.Apply(event.ToolOutput{CallID: "a", Text: "x"})
			tr.Apply(event.ToolProgress{CallID: "a", Text: "searching"})
			tr.Apply(waiting("a", policy.WaitApproval))
			tr.Apply(finish)
			assert.Empty(t, runningCallOf(t, &tr).Progress)
			tr.Apply(event.ToolProgress{CallID: "a", Text: "writing answer"})
			c := runningCallOf(t, &tr)
			assert.Zero(t, c.Began)
			assert.Zero(t, c.Live)
			assert.Zero(t, c.Progress)
			assert.Zero(t, c.Waiting)
			assert.Zero(t, c.ActiveSince)
		})
	}
}

func TestClocked(t *testing.T) {
	for _, tc := range []struct {
		name string
		call Call
		want bool
	}{
		{"running before it began", Call{State: Running}, false},
		{"running and began", Call{State: Running, Began: t0, ActiveSince: t0}, true},
		{"running and waiting", Call{State: Running, Waiting: policy.WaitReview, ActiveSince: t0}, true},
		{"running between its wait and its start", Call{State: Running, ActiveSince: t0}, true},
		{"settled", Call{State: OK}, false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, tc.call.Clocked()) })
	}
}

func TestLive(t *testing.T) {
	var tr Transcript
	assert.False(t, tr.Live())
	tr.Apply(event.TurnStart{Prompt: "go"})
	tr.Apply(start("a"))
	assert.False(t, tr.Live(), "running before it began")
	tr.Apply(began("a"))
	assert.True(t, tr.Live())
	tr.Apply(end("a"))
	assert.False(t, tr.Live())
	tr.Apply(start("b"))
	tr.Apply(waiting("b", policy.WaitApproval))
	assert.True(t, tr.Live())
	tr.Apply(event.TurnEnd{})
	assert.False(t, tr.Live(), "settled by the turn's end")
}

func TestLiveIgnoresAClockedCallOfARestoredTurn(t *testing.T) {
	var tr Transcript
	tr.Restore([]event.Event{start("a")})
	assert.False(t, tr.Live())
}

func TestRetryIsLiveOnlyWhileLast(t *testing.T) {
	var tr Transcript
	tr.Apply(event.Retry{Attempt: 1, Max: 3, Until: t0})
	assert.True(t, tr.Live())
	tr.Apply(event.TextDelta{Text: " "})
	assert.True(t, tr.Live(), "whitespace text draws nothing")
	tr.Apply(event.TextDelta{Text: "x"})
	assert.False(t, tr.Live())
}

func TestToolEndSummaryEndsWithTheLoadedInstructionFiles(t *testing.T) {
	for _, tc := range []struct {
		name          string
		change        string
		summary       string
		loaded        []string
		isError       bool
		want          string
		wantLoadedSet bool
	}{
		{"one file", "", "120 lines", []string{"internal/tui/AGENTS.md"}, false, "120 lines · loaded internal/tui/AGENTS.md", true},
		{"two files", "", "80 lines", []string{"AGENTS.md", "internal/AGENTS.md"}, false, "80 lines · loaded 2 instruction files", true},
		{"after a change", "+3 -1", "", []string{"internal/tui/AGENTS.md"}, false, "+3 -1 · loaded internal/tui/AGENTS.md", true},
		{"alone", "", "", []string{"AGENTS.md"}, false, "loaded AGENTS.md", true},
		{"none", "", "120 lines", nil, false, "120 lines", false},
		{"a failed call", "", "failed", []string{"AGENTS.md"}, true, "failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr Transcript
			tr.Apply(event.ToolStart{CallID: "a", Change: tc.change})
			tr.Apply(event.ToolEnd{CallID: "a", Summary: tc.summary, Loaded: tc.loaded, IsError: tc.isError})

			call := tr.Blocks()[0].(Row).Call
			assert.Equal(t, tc.want, call.Summary)
			assert.Equal(t, tc.wantLoadedSet, call.Loaded != nil)
		})
	}
}
