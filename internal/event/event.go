// Package event defines what the Controller reports to a frontend as a session
// runs.
package event

import (
	"time"

	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

type Event interface{ isEvent() }

// TurnStart precedes every other event of the turn. Prompt is the text sent
// to the model. A Work may run several turns in sequence sharing WorkID.
type TurnStart struct{ WorkID, Prompt string }

// Input is one human message: Text refers to each image as [image #N];
// Images are the files' paths in N order.
type Input struct {
	Text   string
	Images []string
}

// QueueChanged carries the input queued for the running turn, in order.
type QueueChanged struct{ Pending []Queued }

// Queued is one entry of the queue: a prompt has Text and a nil Command, a
// user command has Command set.
type Queued struct {
	Text    string
	Command *UserCommand
}

// CommandState is where a user command is in its life.
type CommandState string

const (
	CommandQueued  CommandState = "queued"
	CommandRunning CommandState = "running"
	CommandExited  CommandState = "exited"
	CommandStopped CommandState = "stopped"
	CommandMoved   CommandState = "moved"
)

// UserCommand is a command the human ran with `!`. As an event it is at the
// point the model reads it; inside Queued it is one not yet read. Exit is the
// exit status as shown, such as "exit 0", and Failed reports a non-zero one.
// TaskID is set only for CommandMoved, the background task it became.
type UserCommand struct {
	Command string
	State   CommandState
	Started time.Time
	Elapsed time.Duration
	Exit    string
	Failed  bool
	Output  string
	TaskID  string
}

// Unsent is queued input handed back to the human when no turn ends. Dropped
// counts the queued commands the stop discarded.
type Unsent struct {
	Inputs  []Input
	Dropped int
}

// UserMessage is a queued message at the point the model reads it.
type UserMessage struct{ Text string }

type TextDelta struct{ Text string }

type ThinkingDelta struct{ Text string }

// ReplyEnd carries one non-provisional live assistant message's text at its end.
// History also emits it for retained error and length messages; live recovery
// instead reports their settled copy target with CopyTarget.
type ReplyEnd struct{ Text string }

// CopyTarget replaces the retained reply, including with an empty value.
type CopyTarget struct{ Text string }

// ToolStart carries the call's JSON arguments, compacted. Title names the call
// and Done names it once it succeeded, "" when Title serves. Change is the
// line a file change shows under the row and Preview its removed and added
// lines. Solo marks a row that records a human decision, Unsandboxed a
// call that opts out of the OS sandbox, and Backgroundable a call whose
// command the human can move to the background. Command is the command when Title does
// not show all of it.
type ToolStart struct {
	CallID, Name, Args string
	Title, Done        string
	Command            string
	Action             tool.Action
	Change             string
	Preview            []tool.PreviewLine
	Solo, Unsandboxed  bool
	Backgroundable     bool
}

// EndKind tells how a call ended; the zero value is that it ran.
type EndKind int

const (
	// EndRan is a call that ran: it succeeded, or failed when IsError is set.
	EndRan EndKind = iota
	// EndDenied is a call the policy refused.
	EndDenied
	// EndRejected is a call the human rejected.
	EndRejected
	// EndInterrupted is a call cancelled before it finished.
	EndInterrupted
)

// ToolEnd's Output is the raw result text. Summary is the line under the call,
// set for a call that did not succeed too. Body is what an opened row shows:
// the result of a successful call, the detail of one that did not. Args is the
// call's arguments as on its ToolStart, "" when the start was not seen. Done and
// Action are a successful call's done title and group action when they differ
// from the ToolStart's; zero keeps the start's.
type ToolEnd struct {
	CallID, Name, Output string
	Args                 string
	IsError              bool
	Kind                 EndKind
	Summary, Body        string
	Done                 string
	Action               tool.Action
	// Subject is what a call acted on or tried to act on, "" when a group
	// counts the call itself.
	Subject string
	// Loaded are the instruction files the call delivered to the model after its
	// result, which Output leaves out: their paths as the runtime has them, and
	// as the transcript shows them once displayed.
	Loaded []string
}

// ToolBegan reports that the call was admitted, after any approval, and began
// to run at At.
type ToolBegan struct {
	CallID string
	At     time.Time
}

// ToolOutput is a running call's newest output so far: a snapshot that replaces
// the last one, not a delta.
type ToolOutput struct{ CallID, Text string }

// ToolProgress is a running call's current stage, not part of its output.
type ToolProgress struct{ CallID, Text string }

// ToolWaiting reports that the call waits on the reviewer or the human, since
// Since; On is policy.NotWaiting when the wait is over.
type ToolWaiting struct {
	CallID string
	On     policy.Wait
	Since  time.Time
}

// ApprovalRequested asks the human to approve one call; answer with
// Controller.Answer. It is not ordered relative to the call's ToolStart, so it
// carries everything a prompt shows.
type ApprovalRequested struct {
	// Token identifies this approval for the controller's lifetime, across sessions.
	Token         uint64
	CallID, Title string
	Preview       []tool.PreviewLine
	// Rule is the ask rule and its source; "" when no rule asked.
	Rule string
	// Review is the classifier's verdict when it sent the call to the human;
	// nil when it did not review.
	Review *policy.Review
	// Edits reports that "allow all edits this session" may be offered.
	Edits bool
	// Agent names the subagent whose call this is, and TaskID is that call's
	// background task; both are "" for the root session.
	Agent, TaskID string
}

// ApprovalEnded follows every ApprovalRequested, whether it was answered or
// cancelled.
type ApprovalEnded struct{ Token uint64 }

// QuestionRequested asks the human the questions of one AskUserQuestion call;
// answer with Controller.AnswerQuestion.
type QuestionRequested struct {
	Token     uint64
	Questions []tool.Question
}

// QuestionEnded follows every QuestionRequested: answered, dismissed or cancelled.
type QuestionEnded struct{ Token uint64 }

// PlanRequested asks the human to approve the plan of one ExitPlanMode call;
// answer with Controller.AnswerPlan. It repeats with the same Token and the new
// Plan when the plan file was read again, after the human edited it.
type PlanRequested struct {
	Token      uint64
	Path, Plan string
}

// PlanEnded follows every PlanRequested: answered, dismissed or cancelled.
type PlanEnded struct{ Token uint64 }

// LoginRequested asks the human one question of a running login; answer with
// Controller.AnswerLogin. There may be no session yet.
type LoginRequested struct {
	// Token identifies this question for the controller's lifetime.
	Token             uint64
	Provider, Message string
	Placeholder       string
	// Secret asks for input that must not be echoed or kept.
	Secret bool
	// Options, when set, are the only valid answers; the answer is an option ID.
	Options []LoginOption
}

type LoginOption struct{ ID, Label, Description string }

// LoginEnded follows every LoginRequested, whether it was answered or
// cancelled.
type LoginEnded struct{ Token uint64 }

// DirRequested asks the human whether to add Dir, a folder no trust decision
// covers; answer with Controller.AnswerDir. There may be no session yet.
type DirRequested struct {
	// Token identifies this request for the controller's lifetime.
	Token uint64
	// Dir is the canonical path.
	Dir string
	// Instructions are the instruction files trusting Dir would send to the
	// model; Servers and Skills are what a saved trust answer would also cover
	// when Kopi starts there.
	Instructions, Servers, Skills []string
	// Saved is false for the user's home and a filesystem root: the answer holds
	// for this run only.
	Saved bool
}

// DirEnded follows every DirRequested: answered or, when the controller closes,
// cancelled.
type DirEnded struct{ Token uint64 }

// SideQuestionAsked reports a side question the human asked about the main
// session; ID is the controller's id for it.
type SideQuestionAsked struct {
	ID       int
	Question string
}

// SideQuestionEnded follows every SideQuestionAsked, answered, failed or
// cancelled. Err is nil when Answer is the reply.
type SideQuestionEnded struct {
	ID     int
	Answer string
	Err    error
}

// Retry reports a provider retry, number Attempt of Max, that waits until
// Until; Reason is why the request failed.
type Retry struct {
	Attempt, Max int
	Until        time.Time
	Reason       string
}

// Notice reports compaction progress, the MCP server tools the
// first session skipped, and a login's progress and result.
type Notice struct{ Text string }

// Activity is what the Controller is doing outside a turn, such as waiting
// for the MCP servers; an empty Text means it has finished.
type Activity struct{ Text string }

type TurnEnd struct {
	WorkID  string
	Outcome Outcome
	// Elapsed is the turn's wall time.
	Elapsed time.Duration
	// Ended is when the turn finished, before delivery. It is zero in saved history.
	Ended time.Time
	// Unsent is the queued input handed back when the turn ends without
	// continuing.
	Unsent []Input
}

// TaskEnded is a background task's end, at the point the model reads about it.
// Agent names the subagent that ran; it is "" for a shell command, whose
// Command is the command. For an agent, Command is the call's description.
// Reason is why a failed task failed and Result is what its row opens to: an
// agent's final reply, a shell's last output lines, a workflow's returned
// value. For a workflow, Agents counts the agent() calls and Failed those that
// ended without completing (stopped ones included); both are zero for any
// other task.
type TaskEnded struct {
	ID, Command, Status string
	Agent               string
	Elapsed             time.Duration
	Agents, Failed      int
	Reason, Result      string
}

// TasksChanged reports that the set or state of background tasks changed;
// frontends re-read their status.
type TasksChanged struct{}

// LimitsChanged reports a new reading of the plan limits; frontends re-read
// their status.
type LimitsChanged struct{}

// EffortChanged reports that the main session's effort changed; frontends
// re-read their status.
type EffortChanged struct{}

// ToolsChanged reports that a session's callable tools changed; frontends
// re-read their status.
type ToolsChanged struct{}

type ModeChanged struct{ Mode policy.Mode }

// ModelChanged reports that the model new work uses is now Model.
type ModelChanged struct{ Model string }

type SessionChanged struct {
	SessionID    string
	Resumed      bool
	MessageCount int
	// Name is the session's name; empty when it has none.
	Name string
	// History replays a resumed session's stored conversation, in order;
	// nil for a new session.
	History []Event
}

// SessionNamed reports the name the main session was just given.
type SessionNamed struct{ Name string }

// StatusCommandResult is ephemeral footer output, not session history.
type StatusCommandResult struct {
	Name, Output string
	Err          error
}

// Changes is ephemeral footer data, not session history: the lines changed
// against HEAD.
type Changes struct{ Added, Removed int }

type Error struct{ Err error }

// Session carries an event of a session other than the main one; ID is that
// session's id.
type Session struct {
	ID    string
	Event Event
}

// SessionClosed is the last event of the non-main session ID, which closed
// while the main session stays open. It is not wrapped in Session.
type SessionClosed struct{ ID string }

func (TurnStart) isEvent()           {}
func (QueueChanged) isEvent()        {}
func (UserMessage) isEvent()         {}
func (UserCommand) isEvent()         {}
func (Unsent) isEvent()              {}
func (TextDelta) isEvent()           {}
func (ThinkingDelta) isEvent()       {}
func (ReplyEnd) isEvent()            {}
func (CopyTarget) isEvent()          {}
func (ToolStart) isEvent()           {}
func (ToolEnd) isEvent()             {}
func (ToolBegan) isEvent()           {}
func (ToolOutput) isEvent()          {}
func (ToolProgress) isEvent()        {}
func (ToolWaiting) isEvent()         {}
func (ApprovalRequested) isEvent()   {}
func (ApprovalEnded) isEvent()       {}
func (QuestionRequested) isEvent()   {}
func (QuestionEnded) isEvent()       {}
func (PlanRequested) isEvent()       {}
func (PlanEnded) isEvent()           {}
func (LoginRequested) isEvent()      {}
func (LoginEnded) isEvent()          {}
func (DirRequested) isEvent()        {}
func (DirEnded) isEvent()            {}
func (SideQuestionAsked) isEvent()   {}
func (SideQuestionEnded) isEvent()   {}
func (Retry) isEvent()               {}
func (Notice) isEvent()              {}
func (Activity) isEvent()            {}
func (TurnEnd) isEvent()             {}
func (TaskEnded) isEvent()           {}
func (TasksChanged) isEvent()        {}
func (LimitsChanged) isEvent()       {}
func (EffortChanged) isEvent()       {}
func (ToolsChanged) isEvent()        {}
func (ModeChanged) isEvent()         {}
func (ModelChanged) isEvent()        {}
func (SessionChanged) isEvent()      {}
func (SessionNamed) isEvent()        {}
func (StatusCommandResult) isEvent() {}
func (Changes) isEvent()             {}
func (Error) isEvent()               {}
func (Session) isEvent()             {}
func (SessionClosed) isEvent()       {}

type Status int

const (
	Completed Status = iota
	Interrupted
	Failed
)

func (s Status) String() string {
	switch s {
	case Completed:
		return "completed"
	case Interrupted:
		return "interrupted"
	case Failed:
		return "failed"
	}
	return "unknown"
}

type Outcome struct {
	Status Status
	// Message is the provider or tool error text of a Failed turn.
	Message string
}
