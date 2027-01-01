// Package tool defines the tools a model can call, with the workspace, shell
// and background tasks they act through.
package tool

import (
	"context"
	"encoding/json"

	"github.com/keyute/kopi/internal/policy"
)

type Tool struct {
	Name, Label, Description string
	// Parameters is the JSON schema object for the arguments.
	Parameters map[string]any
	Capability policy.Capability
	// Target is nil for a tool that acts on no path.
	Target func(args json.RawMessage) (policy.Target, error)
	// Command returns the command a call runs; nil for a tool that runs none.
	Command func(args json.RawMessage) string
	// Sandboxed reports that the OS confines what the tool's calls can do.
	Sandboxed bool
	// Ask makes calls ask by default whatever the capability.
	Ask bool
	// PlanSandboxed reports that in plan mode the OS keeps the tool's calls
	// from writing the workspace.
	PlanSandboxed bool
	// PlanAdmitted reports that plan mode admits the tool's calls; one the OS
	// does not keep from writing the workspace then asks as in execute mode.
	PlanAdmitted bool
	// Unsandboxed reports that a call opts out of the OS sandbox; nil for a tool
	// with no such opt-out.
	Unsandboxed func(args json.RawMessage) bool
	// Backgroundable reports that a call's command runs in the foreground,
	// where the human can move it to the background; nil for a tool with none.
	Backgroundable func(args json.RawMessage) bool
	// Deferred keeps the tool out of the model's tool list until something
	// loads it: ToolSearch for an MCP tool, a human prompt for Workflow, the
	// controller for WebSearch when the model has hosted search.
	Deferred bool
	// Exclusive runs each call alone: no other call of the same response runs alongside it.
	Exclusive bool
	// Nested reports that a successful call delivers the instruction files of
	// the directories its target is in, which its Target names.
	Nested bool
	// Run must acquire a nonmutating operation, call admit with its bound
	// target before reading content or modifying files, and use that operation.
	// admit returns the mode the call is admitted under.
	Run func(ctx context.Context, args json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error)
	// Stream runs a tool with something to show before its result. It is nil
	// for a tool with nothing to show. The update callback is optional;
	// when Stream is set, Run delegates to it with a nil callback.
	Stream  func(ctx context.Context, args json.RawMessage, admit func(policy.Target) (policy.Mode, error), update func(Update)) (Result, error)
	Display Display

	agentBash func(ownedTaskStarter, func() string) Tool
}

// Update is either a nonempty Progress label or an Output snapshot, which can
// be empty. Neither is part of the tool's result.
type Update struct{ Output, Progress string }

// Result is what a call returns to the model: its text, then any images.
type Result struct {
	Text   string
	Images []Image
	// EndTurn ends the turn after this response's calls when every result of the
	// response has it set.
	EndTurn bool
}

type Image struct {
	MimeType string
	Data     []byte
}

// Specs returns what the policy needs to know of each tool, by name.
func Specs(tools []Tool) map[string]policy.ToolSpec {
	specs := make(map[string]policy.ToolSpec, len(tools))
	for _, t := range tools {
		specs[t.Name] = policy.ToolSpec{Capability: t.Capability, Target: t.Target, Command: t.Command, Sandboxed: t.Sandboxed, Ask: t.Ask, PlanSandboxed: t.PlanSandboxed, PlanAdmitted: t.PlanAdmitted, Unsandboxed: t.Unsandboxed}
	}
	return specs
}

// Verb is a tool's one verb: "Run", "Ran".
type Verb struct{ Base, Past string }

// Phrase is what a call does: a verb and what it acts on, "go test". Object is
// "" when the verb says it all.
type Phrase struct {
	Verb   Verb
	Object string
}

// Title names a call that has not succeeded: "Run go test".
func (p Phrase) Title() string { return phraseText(p.Verb.Base, p.Object) }

// Done names a call that succeeded: "Ran go test".
func (p Phrase) Done() string { return phraseText(p.Verb.Past, p.Object) }

func phraseText(verb, object string) string {
	if object == "" {
		return verb
	}
	return verb + " " + object
}

// Outcome is how a successful call reads when that depends on its arguments or
// its result; a zero Phrase or Action keeps the tool's own.
type Outcome struct {
	Phrase Phrase
	Action Action
	// Nothing reports that the call did nothing: its row keeps the base form
	// and a group says that it was tried.
	Nothing bool
}

// Display is how a call reads in a transcript.
type Display struct {
	// Phrase is what one call does; nil reads "Call <label>". It runs before
	// the arguments are validated, so it decodes leniently.
	Phrase func(args json.RawMessage) Phrase
	// Approval is the title of the approval prompt of a tool with a Preview,
	// which names the tool as permission rules do; nil is Phrase's base form.
	Approval func(args json.RawMessage) string
	// Summary is the line under a successfully finished call: "212 lines". It
	// holds only what the row does not say, "" when there is nothing.
	Summary func(output string) string
	// Body is what an opened row shows of a successful result; nil is the
	// output, "" means the row does not open. Its text starts at column 0: the
	// row indents it.
	Body func(output string) string
	// Refused reports that a successful result records the human declining; the
	// row then reads as a rejected call's, with Summary and Body as for a success.
	Refused func(output string) bool
	// Change is, for a file change, the line under the row ("+3 -1") and the
	// full removed and added lines an opened row shows; another call may give
	// context lines, such as the script a Workflow launches.
	Change func(args json.RawMessage) (summary string, lines []PreviewLine)
	// Failure is the line under a call that ran and failed and the body an
	// opened row shows.
	Failure func(output string) (summary, body string)
	// Command is the command a call runs when the row does not show all of it,
	// "" when it does.
	Command func(args json.RawMessage) string
	// Solo reports that the row records a human decision: it never joins a group.
	Solo bool
	// Preview is what an approval prompt shows of the change a call would make;
	// nil shows the tool's label and the arguments.
	Preview func(args json.RawMessage) []PreviewLine
	// Action is how a group counts calls: "Read 3 files". With no Many the
	// clause names no number of things: "Edited the plan", or, for calls with no
	// Subject, "Searched the web 3 times".
	Action Action
	// ActionFor overrides Action from the call's arguments before validation.
	// Nil or a zero result keeps Action.
	ActionFor func(args json.RawMessage) Action
	// Outcome is how a successful call reads when that depends on its
	// arguments or its result.
	Outcome func(args json.RawMessage, output string) Outcome
	// Subject identifies what a call acted on or tried to act on, such as a
	// file path or task ID. A group counts it once per action and outcome.
	// Output is empty on failure; nil or an empty subject counts the call itself.
	Subject func(args json.RawMessage, output string) string
}

type Action struct {
	Verb      Verb
	One, Many string
	// Changes marks a file or plan change, which takes priority over an
	// ordinary call in a group title.
	Changes bool
}

type PreviewKind int

const (
	Context PreviewKind = iota
	Removed
	Added
)

type PreviewLine struct {
	Kind PreviewKind
	Text string
	// Label, when set, is drawn before Text and names it: an argument's "title:", a list item's "-".
	Label string
	// Depth is how many values the line is nested in. A line with a Depth and no Label is a line
	// of the value named above it.
	Depth int
}
