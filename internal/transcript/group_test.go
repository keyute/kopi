package transcript

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/keyute/kopi/internal/tool"
)

func TestGroupParts(t *testing.T) {
	ran := tool.Action{Verb: "Ran", One: "tool", Many: "tools"}
	web := tool.Action{Verb: "Searched", One: "the web"}
	plan := tool.Action{Verb: "Edited", One: "the plan"}
	listed := tool.Action{Verb: "Listed", One: "directory", Many: "directories"}
	fetched := tool.Action{Verb: "Fetched", One: "page", Many: "pages"}
	for _, tc := range []struct {
		name    string
		actions []tool.Action
		want    []string
	}{
		{"single action", []tool.Action{readAction, readAction, readAction}, []string{"Read 3 files"}},
		{"mixed actions", []tool.Action{readAction, ran, readAction, ran, readAction}, []string{"Read 3 files", "ran 2 tools"}},
		{"singular", []tool.Action{ran, readAction, ran}, []string{"Ran 2 tools", "read 1 file"}},
		{"uncounted once", []tool.Action{web}, []string{"Searched the web"}},
		{"uncounted repeated", []tool.Action{web, web, web}, []string{"Searched the web 3 times"}},
		{"uncounted later", []tool.Action{readAction, readAction, plan}, []string{"Read 2 files", "edited the plan"}},
		{"uncounted mixed", []tool.Action{plan, readAction, web, web, plan}, []string{"Edited the plan 2 times", "read 1 file", "searched the web 2 times"}},
		{"four actions", []tool.Action{readAction, ran, web, listed}, []string{"Read 1 file", "ran 1 tool", "searched the web", "listed 1 directory"}},
		{"five actions", []tool.Action{readAction, ran, web, web, listed, fetched, fetched}, []string{"Read 1 file", "searched the web 2 times", "fetched 2 pages", "and 2 other calls"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var g Group
			for _, a := range tc.actions {
				g.Calls = append(g.Calls, Call{Action: a, State: OK})
			}
			var want []Part
			for _, text := range tc.want {
				want = append(want, Part{Text: text, State: OK})
			}
			assert.Equal(t, want, g.Parts())
		})
	}
}

func TestGroupPartsCountASubjectOnce(t *testing.T) {
	edited := tool.Action{Verb: "Edited", One: "file", Many: "files"}
	ran := tool.Action{Verb: "Ran", One: "command", Many: "commands"}
	plan := tool.Action{Verb: "Edited", One: "the plan"}
	g := Group{Calls: []Call{
		{Action: edited, Subject: "a.go", State: OK},
		{Action: edited, Subject: "b.go", State: OK},
		{Action: edited, Subject: "a.go", State: OK},
		{Action: readAction, Subject: "a.go", State: OK},
		{Action: readAction, Subject: "a.go", State: OK},
		{Action: ran, State: OK},
		{Action: ran, State: OK},
		{Action: plan, Subject: "plan", State: OK},
		{Action: plan, Subject: "plan", State: OK},
	}}
	assert.Equal(t, []Part{
		{Text: "Edited 2 files", State: OK},
		{Text: "read 1 file", State: OK},
		{Text: "ran 2 commands", State: OK},
		{Text: "edited the plan", State: OK},
	}, g.Parts())
}

func TestGroupPartsCountUnsandboxed(t *testing.T) {
	ran := tool.Action{Verb: "Ran", One: "command", Many: "commands"}
	g := Group{Calls: []Call{{Action: readAction, State: OK}, {Action: ran, State: OK}, {Action: ran, Unsandboxed: true, State: OK}, {Action: ran, State: OK}}}
	assert.Equal(t, []Part{
		{Text: "Read 1 file", State: OK},
		{Text: "ran 3 commands (1 unsandboxed)", State: OK},
	}, g.Parts())
}

func TestGroupPartsKeepChangesUnsandboxedCallsAndOtherStates(t *testing.T) {
	changed := tool.Action{Verb: "Changed", One: "file", Many: "files", Changes: true}
	ran := tool.Action{Verb: "Ran", One: "command", Many: "commands"}
	web := tool.Action{Verb: "Searched", One: "the web"}
	listed := tool.Action{Verb: "Listed", One: "directory", Many: "directories"}
	g := Group{Calls: []Call{
		{Action: listed, Subject: "dir", State: OK},
		{Action: web, State: OK},
		{Action: readAction, Subject: "a.go", State: OK},
		{Action: readAction, State: Running},
		{Action: listed, Subject: "dir", State: OK},
		{Action: readAction, Subject: "a.go", State: OK},
		{Action: readAction, Subject: "a.go", State: OK},
		{Action: changed, Subject: "b.go", State: OK},
		{Action: web, State: Failed},
		{Action: ran, Unsandboxed: true, State: OK},
	}}
	assert.Equal(t, []Part{
		{Text: "Read 1 file", State: OK},
		{Text: "1 running", State: Running},
		{Text: "changed 1 file", State: OK},
		{Text: "1 failed", State: Failed},
		{Text: "ran 1 command (1 unsandboxed)", State: OK},
		{Text: "and 3 other calls", State: OK},
	}, g.Parts())
}

func TestGroupPartsLeaveOutLoadedInstructionFiles(t *testing.T) {
	g := Group{Calls: []Call{
		{Action: readAction, Loaded: []string{"AGENTS.md"}, State: OK},
		{Action: readAction, State: OK},
	}}
	assert.Equal(t, []Part{{Text: "Read 2 files", State: OK}}, g.Parts())
}

func TestGroupPartsWithoutSuccessfulCalls(t *testing.T) {
	g := Group{Calls: []Call{{State: Running}, {State: Running}}}
	assert.Equal(t, []Part{{Text: "2 running", State: Running}}, g.Parts())
}

func TestGroupPartsCountEveryCallByStateInFirstOccurrenceOrder(t *testing.T) {
	ran := tool.Action{Verb: "Ran", One: "command", Many: "commands"}
	g := Group{Calls: []Call{
		{Action: readAction, State: Denied},
		{Action: readAction, Subject: "a.go", State: Failed},
		{Action: readAction, Subject: "a.go", State: OK},
		{Action: ran, State: Running},
		{Action: readAction, Subject: "a.go", State: Failed},
		{Action: ran, State: Failed},
		{Action: ran, State: Rejected},
		{Action: readAction, State: Unfinished},
		{Action: readAction, State: Running},
	}}
	assert.Equal(t, []Part{
		{Text: "1 denied", State: Denied},
		{Text: "3 failed", State: Failed},
		{Text: "read 1 file", State: OK},
		{Text: "2 running", State: Running},
		{Text: "1 rejected", State: Rejected},
		{Text: "1 interrupted", State: Unfinished},
	}, g.Parts())
}
