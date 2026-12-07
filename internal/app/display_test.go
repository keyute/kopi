package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

func TestDisplayUsesToolDisplay(t *testing.T) {
	shown := testTool("Show", policy.Read, nil)
	shown.Display = tool.Display{
		Title:   func(args json.RawMessage) string { return "Show " + string(args) },
		Summary: func(output string) string { return "shown " + output },
		Action:  tool.Action{Verb: "Showed", One: "thing", Many: "things"},
	}
	d := newDisplay([]tool.Tool{shown})

	start := d.apply(event.ToolStart{CallID: "c1", Name: "Show", Args: `{"x":1}`})
	end := d.apply(event.ToolEnd{CallID: "c1", Name: "Show", Output: "ok"})

	assert.Equal(t, event.ToolStart{CallID: "c1", Name: "Show", Args: `{"x":1}`, Title: `Show {"x":1}`, Action: shown.Display.Action}, start)
	assert.Equal(t, event.ToolEnd{CallID: "c1", Name: "Show", Output: "ok", Summary: "shown ok", Body: "ok"}, end)
}

func TestDisplayOutcomeOnSuccessOnly(t *testing.T) {
	action := tool.Action{Verb: "Searched", One: "the web"}
	hooked := testTool("Hooked", policy.Read, nil)
	hooked.Display.Outcome = func(args json.RawMessage, output string) (string, tool.Action) {
		return "Done " + string(args) + " " + output, action
	}
	hooked.Display.Subject = func(args json.RawMessage, output string) string { return string(args) + "|" + output }
	plain := testTool("Plain", policy.Read, nil)
	d := newDisplay([]tool.Tool{hooked, plain})

	ok := d.apply(event.ToolEnd{Name: "Hooked", Args: `{"x":1}`, Output: "out"}).(event.ToolEnd)
	assert.Equal(t, `Done {"x":1} out`, ok.Done)
	assert.Equal(t, action, ok.Action)
	assert.Equal(t, `{"x":1}|out`, ok.Subject)

	for name, end := range map[string]event.ToolEnd{
		"failed":      {Name: "Hooked", Args: "{}", Output: "boom", IsError: true},
		"interrupted": {Name: "Hooked", Args: "{}", Output: "Operation aborted", IsError: true, Kind: event.EndInterrupted},
		"no hook":     {Name: "Plain", Args: "{}", Output: "out"},
	} {
		got := d.apply(end).(event.ToolEnd)
		assert.Empty(t, got.Done, name)
		assert.Zero(t, got.Action, name)
		assert.Empty(t, got.Subject, name)
	}
}

func TestDisplayFallbacks(t *testing.T) {
	labelled := testTool("Plain", policy.Read, nil)
	labelled.Label = "Plain tool"
	unlabelled := testTool("Bare", policy.Read, nil)
	unlabelled.Label = ""
	d := newDisplay([]tool.Tool{labelled, unlabelled})

	for _, tc := range []struct {
		name, tool, output, title, summary string
	}{
		{"label as title", "Plain", "one\ntwo\n", "Plain tool", "2 lines"},
		{"name as title", "Bare", "one", "Bare", "1 line"},
		{"unknown tool", "Ghost", "", "Ghost", "no output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := d.apply(event.ToolStart{CallID: tc.name, Name: tc.tool}).(event.ToolStart)
			assert.Equal(t, tc.title, start.Title)
			assert.Equal(t, fallbackAction, start.Action)
			end := d.apply(event.ToolEnd{CallID: tc.name, Name: tc.tool, Output: tc.output}).(event.ToolEnd)
			assert.Equal(t, tc.summary, end.Summary)
		})
	}
}

func TestDisplayReadsAnMCPCallWithoutItsTool(t *testing.T) {
	d := newDisplay(nil)

	start := d.apply(event.ToolStart{CallID: "c1", Name: "mcp__gh__get_issue", Args: `{"n":1}`}).(event.ToolStart)
	end := d.apply(event.ToolEnd{CallID: "c1", Name: "mcp__gh__get_issue", Output: "one\ntwo\n"}).(event.ToolEnd)

	assert.Equal(t, "gh/get_issue n: 1", start.Title)
	assert.Equal(t, "Called gh/get_issue n: 1", start.Done)
	assert.Equal(t, tool.Action{Verb: "Called", One: "MCP tool", Many: "MCP tools"}, start.Action)
	assert.Equal(t, "2 lines", end.Summary)
}

func TestDisplayApprovesAnMCPCallWithoutItsTool(t *testing.T) {
	d := newDisplay(nil)

	got := d.approval(policy.Request{CallID: "c1", Tool: "mcp__gh__get_issue", Args: json.RawMessage(`{"n":1}`)})

	assert.Equal(t, "gh/get_issue", got.Title)
	assert.Equal(t, []tool.PreviewLine{{Kind: tool.Context, Label: "n:", Text: "1"}}, got.Preview)
}

func TestDisplayFailedCall(t *testing.T) {
	failing := testTool("Fail", policy.Exec, nil)
	failing.Display.Failure = func(output string) (string, string) { return "exit 1", "tail of " + output }
	d := newDisplay([]tool.Tool{failing})

	for _, tc := range []struct {
		name string
		end  event.ToolEnd
		want event.ToolEnd
	}{
		{
			"one line is the summary",
			event.ToolEnd{Name: "Ghost", Output: "boom\n", IsError: true},
			event.ToolEnd{Name: "Ghost", Output: "boom\n", IsError: true, Summary: "boom"},
		},
		{
			"several lines are the body",
			event.ToolEnd{Name: "Ghost", Output: "boom\nbang", IsError: true},
			event.ToolEnd{Name: "Ghost", Output: "boom\nbang", IsError: true, Summary: "failed", Body: "boom\nbang"},
		},
		{
			"the tool's Failure",
			event.ToolEnd{Name: "Fail", Output: "x", IsError: true},
			event.ToolEnd{Name: "Fail", Output: "x", IsError: true, Summary: "exit 1", Body: "tail of x"},
		},
		{
			"a refusal wins over Failure",
			event.ToolEnd{Name: "Fail", Output: `tool "Fail" needs execute mode; the session is in plan mode: denied by policy`, IsError: true},
			event.ToolEnd{Name: "Fail", Output: `tool "Fail" needs execute mode; the session is in plan mode: denied by policy`, IsError: true, Kind: event.EndDenied, Summary: "denied · plan mode"},
		},
		{
			"cancellation",
			event.ToolEnd{Name: "Fail", Output: "context canceled", IsError: true},
			event.ToolEnd{Name: "Fail", Output: "context canceled", IsError: true, Kind: event.EndInterrupted, Summary: "interrupted"},
		},
		{
			"a cancelled command keeps its output as the body",
			event.ToolEnd{Name: "Bash", Output: "out\ncontext canceled", IsError: true},
			event.ToolEnd{Name: "Bash", Output: "out\ncontext canceled", IsError: true, Kind: event.EndInterrupted, Summary: "interrupted", Body: "out"},
		},
		{
			"a kind set upstream is kept",
			event.ToolEnd{Name: "Fail", Output: "Operation aborted", IsError: true, Kind: event.EndInterrupted, Body: "stale"},
			event.ToolEnd{Name: "Fail", Output: "Operation aborted", IsError: true, Kind: event.EndInterrupted, Summary: "interrupted"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, d.apply(tc.end))
		})
	}
}

func TestDisplayFillsStartFields(t *testing.T) {
	change := testTool("Change", policy.Write, nil)
	change.Unsandboxed = func(args json.RawMessage) bool { return string(args) == "{}" }
	change.Display = tool.Display{
		Done:    func(json.RawMessage) string { return "Changed" },
		Command: func(json.RawMessage) string { return "the command" },
		Change: func(json.RawMessage) (string, []tool.PreviewLine) {
			return "+1 -1", []tool.PreviewLine{{Kind: tool.Added, Text: "line"}}
		},
		Solo: true,
	}
	d := newDisplay([]tool.Tool{change, testTool("Plain", policy.Read, nil)})

	start := d.apply(event.ToolStart{CallID: "c1", Name: "Change", Args: "{}"}).(event.ToolStart)
	assert.Equal(t, "Changed", start.Done)
	assert.Equal(t, "+1 -1", start.Change)
	assert.Equal(t, []tool.PreviewLine{{Kind: tool.Added, Text: "line"}}, start.Preview)
	assert.Equal(t, "the command", start.Command)
	assert.True(t, start.Solo)
	assert.True(t, start.Unsandboxed)

	plain := d.apply(event.ToolStart{CallID: "c2", Name: "Plain", Args: "{}"}).(event.ToolStart)
	assert.Empty(t, plain.Done)
	assert.Empty(t, plain.Change)
	assert.Nil(t, plain.Preview)
	assert.Empty(t, plain.Command)
	assert.False(t, plain.Solo)
	assert.False(t, plain.Unsandboxed)
}

func TestDisplayBashStartCarriesBackgroundable(t *testing.T) {
	sh := tool.NewShell(t.TempDir(), nil)
	withTasks := newDisplay([]tool.Tool{tool.NewBash(sh, sh, tool.NewTasks(), false, false)})
	withoutTasks := newDisplay([]tool.Tool{tool.NewBash(sh, sh, nil, false, false)})
	start := func(d *display, args string) bool {
		return d.apply(event.ToolStart{CallID: "c", Name: "Bash", Args: args}).(event.ToolStart).Backgroundable
	}

	assert.True(t, start(withTasks, `{"command":"sleep 1"}`))
	assert.False(t, start(withTasks, `{"command":"sleep 1","run_in_background":true}`))
	assert.False(t, start(withoutTasks, `{"command":"sleep 1"}`))
}

func TestDisplayBody(t *testing.T) {
	trimmed := testTool("Trim", policy.Read, nil)
	trimmed.Display.Body = strings.ToUpper
	shut := testTool("Shut", policy.Read, nil)
	shut.Display.Body = func(string) string { return "" }
	change := testTool("Change", policy.Write, nil)
	change.Display.Change = func(json.RawMessage) (string, []tool.PreviewLine) { return "+1", nil }
	d := newDisplay([]tool.Tool{trimmed, shut, change, testTool("Plain", policy.Read, nil)})

	for name, want := range map[string]event.ToolEnd{
		"Trim":   {Summary: "1 line", Body: "OUT"},
		"Shut":   {Summary: "1 line"},
		"Change": {},
		"Plain":  {Summary: "1 line", Body: "out"},
	} {
		want.Name, want.Output = name, "out"
		assert.Equal(t, want, d.apply(event.ToolEnd{Name: name, Output: "out"}), name)
	}
}

func TestDisplayRefusedResultEndsRejected(t *testing.T) {
	plan := tool.NewExitPlanMode(nil, nil)
	ask := tool.NewAskUserQuestion(nil)
	d := newDisplay([]tool.Tool{plan, ask, testTool("Plain", policy.Read, nil)})

	revised := "The user asked for changes to the plan. The session is in plan mode. Their feedback:\nshorter"
	got := d.apply(event.ToolEnd{Name: "ExitPlanMode", Output: revised}).(event.ToolEnd)
	assert.Equal(t, event.EndRejected, got.Kind)
	assert.False(t, got.IsError)
	assert.Equal(t, "revision requested", got.Summary)
	assert.Equal(t, "shorter", got.Body)

	dismissed := "The user dismissed the questions without answering."
	got = d.apply(event.ToolEnd{Name: "AskUserQuestion", Output: dismissed}).(event.ToolEnd)
	assert.Equal(t, event.EndRejected, got.Kind)
	assert.Equal(t, "dismissed", got.Summary)

	approved := "The user approved the plan. The session is in execute mode. Carry out the plan now."
	got = d.apply(event.ToolEnd{Name: "ExitPlanMode", Output: approved}).(event.ToolEnd)
	assert.Equal(t, event.EndRan, got.Kind)
	assert.Equal(t, "approved", got.Summary)
}

func TestDisplaySummarizesWithoutStart(t *testing.T) {
	shown := testTool("Show", policy.Read, nil)
	shown.Display.Summary = func(output string) string { return "shown " + output }
	d := newDisplay([]tool.Tool{shown})

	end := d.apply(event.ToolEnd{CallID: "c1", Name: "Show", Output: "ok"})

	assert.Equal(t, event.ToolEnd{CallID: "c1", Name: "Show", Output: "ok", Summary: "shown ok", Body: "ok"}, end)
}

func TestDisplayPassesOtherEventsThrough(t *testing.T) {
	d := newDisplay(nil)
	for _, ev := range []event.Event{
		event.TurnStart{WorkID: "turn-1", Prompt: "hi"},
		event.TextDelta{Text: "x"},
		event.TurnEnd{WorkID: "turn-1"},
	} {
		assert.Equal(t, ev, d.apply(ev))
	}
}

func TestDisplayApprovalCarriesTitleAndPreview(t *testing.T) {
	changed := testTool("Change", policy.Write, nil)
	changed.Display = tool.Display{
		Title: func(args json.RawMessage) string { return "Change " + string(args) },
		Preview: func(args json.RawMessage) []tool.PreviewLine {
			return []tool.PreviewLine{{Kind: tool.Removed, Text: "old"}, {Kind: tool.Added, Text: string(args)}}
		},
	}
	labelled := testTool("Labelled", policy.Exec, nil)
	labelled.Label = "Pretty"
	silent := testTool("Silent", policy.Exec, nil)
	silent.Label = "Quiet"
	silent.Display.Preview = func(json.RawMessage) []tool.PreviewLine { return nil }
	d := newDisplay([]tool.Tool{changed, testTool("Plain", policy.Exec, nil), labelled, silent})

	got := d.approval(policy.Request{CallID: "c1", Tool: "Change", Args: json.RawMessage(`{"x":1}`), Rule: "Change(x) (test)", Edits: true})
	plain := d.approval(policy.Request{CallID: "c2", Tool: "Plain"})

	assert.Equal(t, event.ApprovalRequested{
		CallID: "c1", Title: `Change {"x":1}`,
		Preview: []tool.PreviewLine{{Kind: tool.Removed, Text: "old"}, {Kind: tool.Added, Text: `{"x":1}`}},
		Rule:    "Change(x) (test)", Edits: true,
	}, got)
	assert.Equal(t, event.ApprovalRequested{CallID: "c2", Title: "Plain"}, plain)

	withArgs := d.approval(policy.Request{CallID: "c3", Tool: "Labelled", Args: json.RawMessage(`{"x":1}`)})
	assert.Equal(t, event.ApprovalRequested{CallID: "c3", Title: "Pretty", Preview: []tool.PreviewLine{{Kind: tool.Context, Label: "x:", Text: "1"}}}, withArgs)
	own := d.approval(policy.Request{CallID: "c4", Tool: "Silent", Args: json.RawMessage(`{"x":1}`)})
	assert.Equal(t, event.ApprovalRequested{CallID: "c4", Title: "Quiet"}, own)
}

func TestDisplayApprovalCopiesReview(t *testing.T) {
	d := newDisplay([]tool.Tool{testTool("Plain", policy.Exec, nil)})
	review := &policy.Review{Verdict: policy.VerdictDeny, Reason: "unsafe"}

	got := d.approval(policy.Request{CallID: "c1", Tool: "Plain", Review: review})

	assert.Same(t, review, got.Review)
}

func TestDisplayTaskResultEnvelopes(t *testing.T) {
	d := newDisplay([]tool.Tool{tool.NewTaskStop(nil)})
	for _, body := range []string{"Command: make", "Agent: explore › look", "Workflow: audit", "ordinary output"} {
		t.Run(body, func(t *testing.T) {
			start := d.apply(event.ToolStart{Name: "TaskStop", Args: `{"task_id":"t1"}`}).(event.ToolStart)
			assert.Equal(t, "Stopped task t1", start.Done)
			assert.Equal(t, tool.Action{Verb: "Stopped", One: "task", Many: "tasks"}, start.Action)
			end := d.apply(event.ToolEnd{Name: "TaskStop", Args: `{"task_id":"t1"}`, Output: "Task t1 stopped.\n" + body}).(event.ToolEnd)
			assert.Empty(t, end.Summary)
			assert.Empty(t, end.Done, "a line that only looks like a name is not one")
			assert.Zero(t, end.Action)
		})
	}
	for _, tc := range []struct {
		name, output, done, summary, body string
	}{
		{"TaskStop", "Task t1 stopped. [named task]\nCommand: make", "Stopped shell make", "", ""},
		{"TaskStop", "Task t1 already completed. [named task]\nCommand: make", "TaskStop shell make", "already completed", ""},
	} {
		end := d.apply(event.ToolEnd{Name: tc.name, Args: `{"task_id":"t1"}`, Output: tc.output}).(event.ToolEnd)
		assert.Equal(t, tc.done, end.Done)
		assert.Equal(t, tc.summary, end.Summary)
		assert.Equal(t, tc.body, end.Body)
		assert.Equal(t, "shell", end.Action.One)
	}
}

func TestDisplayBashCancellationAndRejectionLookalikes(t *testing.T) {
	d := newDisplay(nil)
	printed := "tool \"Bash\": " + policy.ErrRejected.Error() + ", with this feedback:\nkeep this\n"
	output := printed + "\ncontext canceled"
	end := d.apply(event.ToolEnd{Name: "Bash", Output: output, IsError: true, Kind: event.EndInterrupted}).(event.ToolEnd)
	assert.Equal(t, event.EndInterrupted, end.Kind)
	assert.Equal(t, "interrupted", end.Summary)
	assert.Equal(t, printed, end.Body)
	rejected := d.apply(event.ToolEnd{Name: "Bash", Output: output, IsError: true}).(event.ToolEnd)
	assert.Equal(t, event.EndRejected, rejected.Kind)
	assert.Equal(t, "keep this\n\ncontext canceled", rejected.Body)
}

func TestDisplayNamesLoadedInstructionsAndKeepsTheResultsDisplay(t *testing.T) {
	ws, err := tool.NewWorkspace(t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	d := newDisplay([]tool.Tool{tool.NewRead(ws)})
	d.shown = func(path string) string { return strings.TrimPrefix(path, "/w/") }

	files := d.apply(event.ToolEnd{Name: "Read", Args: `{"file_path":"a.go"}`, Output: "     1\tpackage a\n     2\tvar x int\n", Loaded: []string{"/w/a/AGENTS.md"}}).(event.ToolEnd)
	empty := d.apply(event.ToolEnd{Name: "Read", Args: `{"file_path":"a.go"}`, Output: "(empty file)", Loaded: []string{"/w/a/AGENTS.md", "/w/AGENTS.md"}}).(event.ToolEnd)

	assert.Equal(t, "2 lines", files.Summary)
	assert.Equal(t, []string{"a/AGENTS.md"}, files.Loaded)
	assert.Equal(t, "empty file", empty.Summary)
	assert.Empty(t, empty.Body)
	assert.Equal(t, []string{"a/AGENTS.md", "AGENTS.md"}, empty.Loaded)
}
