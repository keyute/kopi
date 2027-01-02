// Package transcript reduces the event stream into the ordered blocks a
// frontend draws, so a restored session yields the same blocks as a live one.
package transcript

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

type Transcript struct {
	items []item
	// runningCalls holds item indices in start order.
	runningCalls []int
	// boundary is the number of items restored from history; stretches never
	// cross it and groups before it are sealed.
	boundary int
	// reply is the copy target: the last ReplyEnd text that was not blank, or what
	// CopyTarget last set.
	reply string
}

type kind int

const (
	userItem kind = iota
	assistantItem
	callItem
	noticeItem
	errorItem
	turnItem
	taskItem
	commandItem
	retryItem
)

type item struct {
	kind    kind
	text    string
	call    Call
	outcome event.Outcome
	elapsed time.Duration
	ended   time.Time
	task    event.TaskEnded
	command event.UserCommand
	retry   event.Retry
}

// visible reports whether the item draws a block; whitespace-only assistant
// text does not, and so does not break a stretch of calls.
func (it item) visible() bool {
	return it.kind != assistantItem || strings.TrimSpace(it.text) != ""
}

func (t *Transcript) Apply(ev event.Event) {
	switch ev := ev.(type) {
	case event.TurnStart:
		// A wake turn, started by a background task's end, has no prompt.
		if ev.Prompt != "" {
			t.items = append(t.items, item{kind: userItem, text: ev.Prompt})
		}
	case event.UserMessage:
		// History restores a steered message as a TurnStart; both draw the
		// same block.
		t.items = append(t.items, item{kind: userItem, text: ev.Text})
	case event.TextDelta:
		if n := len(t.items); n > t.boundary && t.items[n-1].kind == assistantItem {
			t.items[n-1].text += ev.Text
			return
		}
		t.items = append(t.items, item{kind: assistantItem, text: ev.Text})
	case event.ReplyEnd:
		if strings.TrimSpace(ev.Text) != "" {
			t.reply = ev.Text
		}
	case event.CopyTarget:
		t.reply = ev.Text
	case event.ToolStart:
		t.runningCalls = append(t.runningCalls, len(t.items))
		t.items = append(t.items, item{kind: callItem, call: Call{
			ID:             ev.CallID,
			Title:          ev.Title,
			Command:        ev.Command,
			Action:         ev.Action,
			State:          Running,
			Preview:        ev.Preview,
			Bash:           ev.Name == "Bash",
			Unsandboxed:    ev.Unsandboxed,
			Backgroundable: ev.Backgroundable,
			solo:           ev.Solo,
			done:           ev.Done,
			change:         ev.Change,
		}})
	case event.ToolBegan:
		if c := t.running(ev.CallID); c != nil && !c.solo {
			if c.Began.IsZero() {
				c.Began = ev.At
			}
			if c.ActiveSince.IsZero() {
				c.ActiveSince = ev.At
			}
			c.Waiting = policy.NotWaiting
		}
	case event.ToolOutput:
		if c := t.running(ev.CallID); c != nil {
			c.Live = ev.Text
		}
	case event.ToolProgress:
		if c := t.running(ev.CallID); c != nil {
			c.Progress = ev.Text
		}
	case event.ToolWaiting:
		c := t.running(ev.CallID)
		switch {
		case c == nil || c.solo:
		case ev.On == policy.NotWaiting:
			c.Waiting = policy.NotWaiting
		default:
			if c.ActiveSince.IsZero() {
				c.ActiveSince = ev.Since
			}
			c.Waiting = ev.On
		}
	case event.ToolEnd:
		pos := t.runningPosition(ev.CallID)
		if pos < 0 {
			return
		}
		c := &t.items[t.runningCalls[pos]].call
		t.runningCalls = slices.Delete(t.runningCalls, pos, pos+1)
		c.clearLive()
		done, change := c.done, c.change
		c.done, c.change = "", ""
		c.Body = ev.Body
		switch {
		case ev.Kind == event.EndInterrupted:
			c.State = Unfinished
		case ev.Kind == event.EndDenied:
			c.State = Denied
		case ev.Kind == event.EndRejected:
			c.State = Rejected
		case ev.IsError:
			c.State = Failed
			c.Subject = ev.Subject
		default:
			c.State = OK
			if ev.Done != "" {
				done = ev.Done
			}
			if done != "" {
				c.Title = done
			}
			if ev.Action != (tool.Action{}) {
				c.Action = ev.Action
			}
			c.Subject = ev.Subject
			c.Loaded = ev.Loaded
			c.Summary = strings.Join(slices.DeleteFunc([]string{change, ev.Summary, loadedSummary(ev.Loaded)}, func(s string) bool { return s == "" }), " · ")
			return
		}
		c.Summary = ev.Summary
		c.Preview = nil
	case event.Retry:
		t.items = append(t.items, item{kind: retryItem, retry: ev})
	case event.Notice:
		t.items = append(t.items, item{kind: noticeItem, text: ev.Text})
	case event.Error:
		t.items = append(t.items, item{kind: errorItem, text: ev.Err.Error()})
	case event.TurnEnd:
		t.settleUnfinished()
		t.items = append(t.items, item{kind: turnItem, outcome: ev.Outcome, elapsed: ev.Elapsed, ended: ev.Ended})
	case event.TaskEnded:
		t.items = append(t.items, item{kind: taskItem, task: ev})
	case event.UserCommand:
		t.items = append(t.items, item{kind: commandItem, command: ev})
	case event.PlanRequested:
		// The plan's tool is exclusive, so its call is the one solo call running.
		for i := len(t.items) - 1; i >= 0; i-- {
			if it := &t.items[i]; it.kind == callItem && it.call.solo && it.call.State == Running {
				it.call.Plan = ev.Plan
				return
			}
		}
	}
}

// LastReply is the copy target: the raw text of the last reply that ended with
// text other than whitespace, as CopyTarget last corrected it, or "" when there
// is none.
func (t *Transcript) LastReply() string { return t.reply }

// Restore must be called on an empty Transcript.
func (t *Transcript) Restore(history []event.Event) {
	for _, ev := range history {
		t.Apply(ev)
	}
	t.settleUnfinished()
	t.boundary = len(t.items)
}

func (t *Transcript) runningPosition(id string) int {
	for pos, i := range slices.Backward(t.runningCalls) {
		if t.items[i].call.ID == id {
			return pos
		}
	}
	return -1
}

func (t *Transcript) running(id string) *Call {
	if pos := t.runningPosition(id); pos >= 0 {
		return &t.items[t.runningCalls[pos]].call
	}
	return nil
}

// Running is the title of the latest running call that accept admits.
func (t *Transcript) Running(accept func(Call) bool) (title string, ok bool) {
	for _, i := range slices.Backward(t.runningCalls) {
		if c := t.items[i].call; accept(c) {
			return c.Title, true
		}
	}
	return "", false
}

// Live reports whether the transcript draws something that depends on the
// clock: a retry that is the last thing shown, or a clocked call of the turn
// in progress.
func (t *Transcript) Live() bool {
	last := true
	for i := len(t.items) - 1; i >= t.boundary; i-- {
		it := t.items[i]
		if it.kind == turnItem {
			return false
		}
		if last && it.visible() {
			if it.kind == retryItem {
				return true
			}
			last = false
		}
		if it.kind == callItem && it.call.Clocked() {
			return true
		}
	}
	return false
}

func (t *Transcript) settleUnfinished() {
	for _, i := range t.runningCalls {
		c := &t.items[i].call
		c.State = Unfinished
		c.Preview = nil
		c.clearLive()
	}
	t.runningCalls = nil
}

// loadedSummary is the part of a row's line that names the instruction files the
// call delivered: the file, or how many.
func loadedSummary(loaded []string) string {
	switch len(loaded) {
	case 0:
		return ""
	case 1:
		return "loaded " + loaded[0]
	}
	return "loaded " + strconv.Itoa(len(loaded)) + " instruction files"
}
