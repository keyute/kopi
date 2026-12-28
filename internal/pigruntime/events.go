package pigruntime

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Pi-in-Go/PiG/agent"
	"github.com/Pi-in-Go/PiG/ai"

	"github.com/keyute/kopi/internal/event"
)

// abortedCall is the text PiG's agent loop gives a tool call it abandoned before
// running it because the turn's context was already cancelled (tool_execution.go
// errorToolResult("Operation aborted")); PiG exports no constant for it.
const abortedCall = "Operation aborted"

// toolEnd builds a ToolEnd from a PiG result, live or stored. A call PiG
// aborted before it ran is marked interrupted, as a cancelled call is.
func toolEnd(callID, name string, content []ai.ToolResultMessageContent, isError bool, details any) event.ToolEnd {
	var marker struct {
		Interrupted bool     `json:"kopiInterrupted"`
		Loaded      []string `json:"kopiLoaded"`
		Length      int      `json:"kopiLoadedLength"`
	}
	if raw, err := json.Marshal(details); err == nil {
		_ = json.Unmarshal(raw, &marker)
	}
	end := event.ToolEnd{CallID: callID, Name: name, IsError: isError}
	// The instruction files end the first text block, which is the tool's own;
	// PiG may add blocks after it, such as a hint after an image.
	if first, ok := firstText(content); ok && !isError && len(marker.Loaded) > 0 && marker.Length > 0 && marker.Length <= len(first.Text) {
		content = slices.Clone(content)
		first.Text = first.Text[:len(first.Text)-marker.Length]
		content[0] = first
		end.Loaded = marker.Loaded
	}
	end.Output = ai.ContentText(content)
	if isError && (end.Output == abortedCall || name == "Bash" && marker.Interrupted) {
		end.Kind = event.EndInterrupted
	}
	return end
}

// firstText is content's first block when it is text.
func firstText(content []ai.ToolResultMessageContent) (ai.TextContent, bool) {
	if len(content) == 0 {
		return ai.TextContent{}, false
	}
	text, ok := content[0].(ai.TextContent)
	return text, ok
}

type toolProgress string

func translate(ev agent.AgentEvent) (event.Event, bool) {
	switch ev := ev.(type) {
	case agent.MessageUpdateEvent:
		switch d := ev.AssistantMessageEvent.(type) {
		case ai.TextDeltaEvent:
			return event.TextDelta{Text: d.Delta}, true
		case ai.ThinkingDeltaEvent:
			return event.ThinkingDelta{Text: d.Delta}, true
		}
	case agent.MessageEndEvent:
		if a := ev.Message.Assistant; a != nil && !provisionalReply(a) && a.StopReason != ai.StopReasonAborted {
			return event.ReplyEnd{Text: assistantText(a)}, true
		}
	case agent.ToolExecutionStartEvent:
		return event.ToolStart{CallID: ev.ToolCallID, Name: ev.ToolName, Args: compactJSON(ev.Args)}, true
	case agent.ToolExecutionUpdateEvent:
		switch details := ev.PartialResult.Details.(type) {
		case time.Time:
			return event.ToolBegan{CallID: ev.ToolCallID, At: details}, true
		case toolProgress:
			return event.ToolProgress{CallID: ev.ToolCallID, Text: string(details)}, true
		}
		return event.ToolOutput{CallID: ev.ToolCallID, Text: ai.ContentText(ev.PartialResult.Content)}, true
	case agent.ToolExecutionEndEvent:
		return toolEnd(ev.ToolCallID, ev.ToolName, ev.Result.Content, ev.IsError, ev.Result.Details), true
	case agent.AutoRetryStartEvent:
		delay := time.Duration(ev.DelayMs) * time.Millisecond
		return event.Retry{Attempt: ev.Attempt, Max: ev.MaxAttempts, Until: time.Now().Add(delay), Reason: pigTexts.Replace(ev.ErrorMessage)}, true
	case agent.CompactionStartEvent:
		return event.Notice{Text: fmt.Sprintf("Compacting context (%s)", ev.Reason)}, true
	case agent.CompactionEndEvent:
		switch {
		case ev.Aborted:
			return event.Notice{Text: "Compaction aborted"}, true
		case ev.ErrorMessage != "":
			// PiG v0.9.6 already prefixes a manual compaction's message; recheck on a bump.
			message := strings.TrimPrefix(ev.ErrorMessage, "Compaction failed: ")
			return event.Notice{Text: "Compaction failed: " + pigTexts.Replace(message)}, true
		}
		return event.Notice{Text: "Compaction done"}, true
	}
	return nil, false
}

// textJoiner puts a blank line before a text block that directly follows
// emitted text, as history does with afterText, so the reducer's
// concatenation draws separate paragraphs live and restored. Thinking does not
// separate text; a tool call, notice, user message or new run does. Tool events
// can arrive from concurrent goroutines.
//
// It also gives a ToolEnd its call's arguments: PiG's tool end event carries
// none, so they are kept from the start event.
type textJoiner struct {
	mu sync.Mutex
	// args holds the arguments of started calls until their end.
	args map[string]string
	// afterText: the last event emitted was text. newBlock: a text block has
	// started and none of its text has been emitted yet.
	afterText, newBlock bool
}

func (j *textJoiner) translate(ev agent.AgentEvent) (event.Event, bool) {
	e, ok := translate(ev)
	j.mu.Lock()
	defer j.mu.Unlock()
	switch ev := ev.(type) {
	case agent.AgentStartEvent:
		j.afterText = false
	case agent.MessageStartEvent:
		if ev.Message.User != nil || isNotice(ev.Message) {
			j.afterText = false
		}
	case agent.MessageUpdateEvent:
		switch ev.AssistantMessageEvent.(type) {
		case ai.TextStartEvent:
			j.newBlock = true
		case ai.ToolCallStartEvent:
			j.afterText = false
		}
	}
	switch d := e.(type) {
	case event.ToolStart:
		if j.args == nil {
			j.args = map[string]string{}
		}
		j.args[d.CallID] = d.Args
		j.afterText = false
	case event.ToolEnd:
		d.Args = j.args[d.CallID]
		delete(j.args, d.CallID)
		e = d
		j.afterText = false
	case event.TextDelta:
		// History skips empty text, so an empty delta neither takes nor
		// leaves the separator.
		if d.Text == "" {
			break
		}
		if j.newBlock && j.afterText {
			e = event.TextDelta{Text: "\n\n" + d.Text}
		}
		j.newBlock, j.afterText = false, true
	case event.ThinkingDelta, event.ReplyEnd, event.ToolBegan, event.ToolOutput, event.ToolProgress, nil:
	default:
		j.afterText = false
	}
	return e, ok
}

func provisionalReply(m *agent.AssistantMessage) bool {
	return m.StopReason == ai.StopReasonError || m.StopReason == ai.StopReasonLength
}

func assistantText(m *agent.AssistantMessage) string {
	var parts []string
	for _, block := range m.Content {
		if text, ok := block.(ai.TextContent); ok && text.Text != "" {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func compactJSON(raw json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(raw)
	}
	return b.String()
}
