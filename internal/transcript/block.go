package transcript

import (
	"slices"
	"strconv"
	"time"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

type State int

const (
	Running State = iota
	OK
	Failed
	// Unfinished is a call whose turn ended before it settled; it never will.
	Unfinished
	// Denied is a call the policy refused, Rejected one the human rejected.
	Denied
	Rejected
)

// Call is one tool call. Title says what the call does in its verb's base form,
// and in the past form once it succeeded; a call that did nothing keeps the base
// form. Preview is a successful file change's lines; Command is the
// command when Title does not show all of it; Subject is what a successful
// call acted on, when a group counts that thing rather than the call.
type Call struct {
	ID, Title, Summary, Body string
	Command, Subject         string
	Action                   tool.Action
	State                    State
	Preview                  []tool.PreviewLine
	Bash                     bool
	// Unsandboxed is a call that opted out of the OS sandbox.
	Unsandboxed bool
	// Loaded are the instruction files the call delivered to the model, as the
	// row names them.
	Loaded []string
	// Backgroundable is a call whose command the human can move to the
	// background while it runs.
	Backgroundable bool
	// Plan is the plan an ExitPlanMode call presented.
	Plan string
	// Began, Live, Waiting and ActiveSince are set only while the call runs:
	// when it was admitted, its newest output, what it waits on, and when it
	// first waited or began. A wait ending or the call beginning keeps
	// ActiveSince.
	Began       time.Time
	Live        string
	Waiting     policy.Wait
	ActiveSince time.Time
	// solo is a call that records a human decision and never joins a group;
	// done and change come from the start event and are spent at its end.
	solo         bool
	done, change string
}

// Clocked reports that the call runs and has been active: what it draws
// depends on the clock.
func (c Call) Clocked() bool {
	return c.State == Running && !c.ActiveSince.IsZero()
}

func (c *Call) clearLive() {
	c.Began, c.Live, c.Waiting, c.ActiveSince = time.Time{}, "", policy.NotWaiting, time.Time{}
}

// Block is one drawable unit. Key is unique within the transcript and stable
// as it grows, so a frontend can cache per block.
type Block interface{ Key() string }

type User struct {
	key  string
	Text string
}

type Assistant struct {
	key  string
	Text string
}

type Row struct{ Call Call }

// Group folds two or more consecutive calls of which one succeeded, running
// ones included, in start order. Sealed is false while it is the last block
// or a call of it runs.
type Group struct {
	key    string
	Calls  []Call
	Sealed bool
}

// Retry is a provider retry that waits until Until; Counting is true only
// while it is the last block.
type Retry struct {
	key          string
	Attempt, Max int
	Until        time.Time
	Reason       string
	Counting     bool
}

type Notice struct {
	key  string
	Text string
}

type Error struct {
	key  string
	Text string
}

type Turn struct {
	key     string
	Outcome event.Outcome
	Elapsed time.Duration
	Ended   time.Time
}

// Task is a background task's end; Status is completed, failed or stopped.
type Task struct {
	key                 string
	ID, Command, Status string
	// Agent is the subagent's name, "" for a shell command.
	Agent   string
	Elapsed time.Duration
	// Reason is why a failed task failed and Result is what its row opens to.
	// Agents and Failed are a workflow's: its agent calls and those that did
	// not complete.
	Agents, Failed int
	Reason, Result string
}

// Command is a command the human ran with `!`, at the point the model read it.
type Command struct {
	key string
	event.UserCommand
}

func (b User) Key() string      { return b.key }
func (b Assistant) Key() string { return b.key }
func (b Row) Key() string       { return "call:" + b.Call.ID }
func (b Group) Key() string     { return b.key }
func (b Retry) Key() string     { return b.key }
func (b Notice) Key() string    { return b.key }
func (b Error) Key() string     { return b.key }
func (b Turn) Key() string      { return b.key }
func (b Task) Key() string      { return b.key }
func (b Command) Key() string   { return b.key }

func (t *Transcript) Blocks() []Block {
	var (
		blocks  []Block
		stretch []Call
	)
	flush := func(historical bool) {
		blocks = appendStretch(blocks, stretch, historical)
		stretch = nil
	}
	for i, it := range t.items {
		if i == t.boundary {
			flush(true)
		}
		if !it.visible() {
			continue
		}
		if it.kind == callItem {
			stretch = append(stretch, it.call)
			continue
		}
		flush(i < t.boundary)
		key := "item:" + strconv.Itoa(i)
		switch it.kind {
		case userItem:
			blocks = append(blocks, User{key: key, Text: it.text})
		case assistantItem:
			blocks = append(blocks, Assistant{key: key, Text: it.text})
		case noticeItem:
			blocks = append(blocks, Notice{key: key, Text: it.text})
		case errorItem:
			blocks = append(blocks, Error{key: key, Text: it.text})
		case turnItem:
			blocks = append(blocks, Turn{key: key, Outcome: it.outcome, Elapsed: it.elapsed, Ended: it.ended})
		case taskItem:
			blocks = append(blocks, Task{key: key, ID: it.task.ID, Command: it.task.Command, Agent: it.task.Agent, Status: it.task.Status, Elapsed: it.task.Elapsed, Agents: it.task.Agents, Failed: it.task.Failed, Reason: it.task.Reason, Result: it.task.Result})
		case commandItem:
			blocks = append(blocks, Command{key: key, UserCommand: it.command})
		case retryItem:
			blocks = append(blocks, Retry{key: key, Attempt: it.retry.Attempt, Max: it.retry.Max, Until: it.retry.Until, Reason: it.retry.Reason})
		}
	}
	flush(len(t.items) <= t.boundary)

	for i, b := range blocks {
		switch b := b.(type) {
		case Group:
			b.Sealed = (b.Sealed || i < len(blocks)-1) && !slices.ContainsFunc(b.Calls, func(c Call) bool { return c.State == Running })
			blocks[i] = b
		case Retry:
			b.Counting = i == len(blocks)-1
			blocks[i] = b
		}
	}
	return blocks
}

// appendStretch splits the stretch at each call that is neither ok nor running
// and each solo call, which are rows of their own.
func appendStretch(blocks []Block, stretch []Call, historical bool) []Block {
	var segment []Call
	flush := func() {
		blocks = appendSegment(blocks, segment, historical)
		segment = nil
	}
	for _, c := range stretch {
		if c.solo || c.State != OK && c.State != Running {
			flush()
			blocks = append(blocks, Row{Call: c})
			continue
		}
		segment = append(segment, c)
	}
	flush()
	return blocks
}

// appendSegment folds a segment of two or more calls into a group once one of
// them succeeded; until then its calls are rows.
func appendSegment(blocks []Block, segment []Call, historical bool) []Block {
	if len(segment) >= 2 && slices.ContainsFunc(segment, func(c Call) bool { return c.State == OK }) {
		return append(blocks, Group{key: "group:" + segment[0].ID, Calls: segment, Sealed: historical})
	}
	for _, c := range segment {
		blocks = append(blocks, Row{Call: c})
	}
	return blocks
}
