package headless

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/keyute/kopi/internal/event"
)

// The lines of a stream-json run. Each is one JSON object on its own line.

type initLine struct {
	Type        string `json:"type"`
	KopiVersion string `json:"kopi_version"`
	SessionID   string `json:"session_id"`
	Model       string `json:"model"`
	Mode        string `json:"mode"`
}

// toolLine is written when a call ends. Status is ok, failed, denied or
// interrupted; Summary is set unless it is ok, and Agent for a call of a
// subagent or workflow agent. It carries what the call's transcript row shows,
// never the full result: Title can include a command, a path or an MCP call's
// arguments, and Summary can be the tool's own error text.
type toolLine struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

// retryLine and errorLine set Agent as toolLine does.
type retryLine struct {
	Type    string `json:"type"`
	Attempt int    `json:"attempt"`
	Max     int    `json:"max"`
	Reason  string `json:"reason"`
	Agent   string `json:"agent,omitempty"`
}

type errorLine struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Agent   string `json:"agent,omitempty"`
}

type usageLine struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}

// resultLine is the last line of a run. Status is completed, failed or
// interrupted; Error is set unless it is completed.
type resultLine struct {
	Type       string    `json:"type"`
	Status     string    `json:"status"`
	Result     string    `json:"result"`
	Error      string    `json:"error,omitempty"`
	DurationMS int64     `json:"duration_ms"`
	Usage      usageLine `json:"usage"`
	CostUSD    float64   `json:"cost_usd"`
}

// callKey names a call across sessions: call ids are only unique within one.
type callKey struct{ agent, id string }

// stream turns Controller events into lines. push never blocks, as a
// Controller subscriber must not; one goroutine writes the queued lines in
// order, so a slow reader of stdout never stalls the session.
type stream struct {
	enc *json.Encoder

	mu      sync.Mutex
	pending []any
	closed  bool
	// signal holds at most one wake-up for any number of pushes.
	signal chan struct{}
	// done closes when the writer has written everything queued; err is its
	// first write error, read only after done.
	done chan struct{}
	err  error

	// titles holds each running call's title until its end; only event, which
	// the Controller calls one at a time, touches it.
	titles map[callKey]string
}

func newStream(out io.Writer) *stream {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	s := &stream{enc: enc, signal: make(chan struct{}, 1), done: make(chan struct{}), titles: map[callKey]string{}}
	go s.write()
	return s
}

func (s *stream) push(line any) {
	s.mu.Lock()
	s.pending = append(s.pending, line)
	s.mu.Unlock()
	select {
	case s.signal <- struct{}{}:
	default:
	}
}

func (s *stream) write() {
	defer close(s.done)
	for {
		<-s.signal
		s.mu.Lock()
		lines, closed := s.pending, s.closed
		s.pending = nil
		s.mu.Unlock()
		for _, line := range lines {
			if err := s.enc.Encode(line); err != nil && s.err == nil {
				s.err = fmt.Errorf("failed to write the stream: %w", err)
			}
		}
		if closed {
			return
		}
	}
}

// stop waits until everything pushed so far is written. Nothing may push
// after it, so the caller unsubscribes first.
func (s *stream) stop() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	select {
	case s.signal <- struct{}{}:
	default:
	}
	<-s.done
	return s.err
}

// event is the Controller subscriber. A subagent's or workflow agent's event
// arrives wrapped in a Session whose ID names it.
func (s *stream) event(ev event.Event) {
	var agent string
	if wrapped, ok := ev.(event.Session); ok {
		agent, ev = wrapped.ID, wrapped.Event
	}
	switch ev := ev.(type) {
	case event.ToolStart:
		s.titles[callKey{agent, ev.CallID}] = ev.Title
	case event.ToolEnd:
		key := callKey{agent, ev.CallID}
		line := toolLine{Type: "tool", Name: ev.Name, Title: s.titles[key], Status: toolStatus(ev), Agent: agent}
		delete(s.titles, key)
		if line.Status != "ok" {
			line.Summary = ev.Summary
		}
		s.push(line)
	case event.Retry:
		s.push(retryLine{Type: "retry", Attempt: ev.Attempt, Max: ev.Max, Reason: ev.Reason, Agent: agent})
	case event.Error:
		s.push(errorLine{Type: "error", Message: ev.Err.Error(), Agent: agent})
	}
}

func toolStatus(ev event.ToolEnd) string {
	switch ev.Kind {
	case event.EndDenied, event.EndRejected:
		return "denied"
	case event.EndInterrupted:
		return "interrupted"
	}
	if ev.IsError {
		return "failed"
	}
	return "ok"
}
