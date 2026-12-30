package transcript

import (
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
// command when Title does not show all of it; Subject is what a call acted on
// or tried to act on, when a group counts that thing rather than the call.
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
	// These are set only while a call runs. A wait ending or the call
	// beginning keeps ActiveSince, when it first waited or began.
	Began       time.Time
	Live        string
	Progress    string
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
	c.Began, c.Live, c.Progress, c.Waiting, c.ActiveSince = time.Time{}, "", "", policy.NotWaiting, time.Time{}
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

// Group folds two or more adjacent non-solo calls in start order. Sealed is
// false while a call runs or the group is the last block of the live transcript.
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
		calls   []Call
		running bool
	)
	flush := func(closed bool) {
		switch len(calls) {
		case 0:
			return
		case 1:
			blocks = append(blocks, Row{Call: calls[0]})
		default:
			blocks = append(blocks, Group{key: "group:" + calls[0].ID, Calls: calls, Sealed: closed && !running})
		}
		calls, running = nil, false
	}
	for i, it := range t.items {
		if i == t.boundary {
			flush(true)
		}
		if !it.visible() {
			continue
		}
		if it.kind == callItem {
			if it.call.solo {
				flush(true)
				blocks = append(blocks, Row{Call: it.call})
			} else {
				calls = append(calls, it.call)
				running = running || it.call.State == Running
			}
			continue
		}
		flush(true)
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
	flush(len(t.items) == t.boundary)
	if i := len(blocks) - 1; i >= 0 {
		if b, ok := blocks[i].(Retry); ok {
			b.Counting = true
			blocks[i] = b
		}
	}
	return blocks
}
