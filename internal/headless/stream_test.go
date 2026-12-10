package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/MichaelKinsy/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

// decodeLines parses out as JSON lines, each one object.
func decodeLines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	for dec.More() {
		var line map[string]any
		require.NoError(t, dec.Decode(&line), out.String())
		lines = append(lines, line)
	}
	return lines
}

func types(lines []map[string]any) []any {
	var out []any
	for _, l := range lines {
		out = append(out, l["type"])
	}
	return out
}

func readCall(id string) pigruntimetest.Call {
	return pigruntimetest.Call{Name: "Read", ID: id, Args: map[string]any{"file_path": "notes.txt"}}
}

// notesWorkspace is a sandbox whose workspace holds notes.txt, with the file
// tools over it.
func notesWorkspace(t *testing.T) (pigruntimetest.Sandbox, tool.Tool, tool.Tool) {
	t.Helper()
	sb := pigruntimetest.NewSandbox(t)
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "notes.txt"), []byte("alpha\n"), 0o600))
	ws, err := tool.NewWorkspace(sb.Workspace, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	return sb, tool.NewRead(ws), tool.NewEdit(ws)
}

func TestJSONRunWritesInitToolsAndResult(t *testing.T) {
	sb, read, edit := notesWorkspace(t)
	steps := []ai.FauxResponseStep{
		pigruntimetest.ToolCalls(
			readCall("call-1"),
			pigruntimetest.Call{Name: "Edit", ID: "call-2", Args: map[string]any{"file_path": "notes.txt", "old_string": "alpha", "new_string": "beta"}},
		),
		pigruntimetest.Text("All done."),
	}

	h := startFrontend(t, sb, app.Config{Tools: []tool.Tool{read, edit}}, policy.Plan, "go", steps, nil, true)

	require.NoError(t, h.wait(t))
	lines := decodeLines(t, h.out)
	require.Equal(t, []any{"init", "tool", "tool", "result"}, types(lines), h.out.String())
	st := h.c.Status()
	assert.Equal(t, map[string]any{"type": "init", "kopi_version": "v-test", "session_id": st.SessionID, "model": st.Model, "mode": "plan"}, lines[0])
	assert.NotEmpty(t, st.SessionID)
	assert.Equal(t, map[string]any{"type": "tool", "name": "Read", "title": "Read notes.txt", "status": "ok"}, lines[1])
	denied := lines[2]
	assert.Equal(t, "Edit", denied["name"])
	assert.Equal(t, "denied", denied["status"])
	assert.Contains(t, denied["summary"], "plan mode", "the summary says why")
	assert.NotContains(t, denied, "agent")
	result := lines[3]
	assert.Equal(t, "completed", result["status"])
	assert.Equal(t, "All done.", result["result"])
	assert.NotContains(t, result, "error")
	assert.Contains(t, result, "duration_ms")
	assert.Contains(t, result, "cost_usd")
	usage, ok := result["usage"].(map[string]any)
	require.True(t, ok, result)
	assert.ElementsMatch(t, []string{"input", "output", "cache_read", "cache_write"}, slices.Collect(maps.Keys(usage)))
	assert.Positive(t, usage["output"])
}

func TestJSONRunEndsWithResultWhenTheTurnFails(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)

	h := startFrontend(t, sb, app.Config{}, policy.Plan, "go", []ai.FauxResponseStep{pigruntimetest.ProviderError("invalid request: bad thing")}, nil, true)

	err := h.wait(t)
	require.ErrorIs(t, err, ErrFailed)
	lines := decodeLines(t, h.out)
	require.NotEmpty(t, lines)
	assert.Equal(t, "init", lines[0]["type"])
	result := lines[len(lines)-1]
	assert.Equal(t, "result", result["type"])
	assert.Equal(t, "failed", result["status"])
	assert.Equal(t, "", result["result"])
	assert.Contains(t, result["error"], "invalid request: bad thing")
}

func TestJSONRunEndsWithResultWhenInterrupted(t *testing.T) {
	for _, tt := range []struct {
		name    string
		stop    func(*harness)
		wantErr error
	}{
		{"sigint", func(h *harness) { h.interrupts <- os.Interrupt }, ErrInterrupted},
		{"cancelled", func(h *harness) { h.cancel() }, context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sb := pigruntimetest.NewSandbox(t)
			started := make(chan struct{})
			h := startFrontend(t, sb, app.Config{Tools: []tool.Tool{blockTool(started)}}, policy.Plan, "block", blockSteps(), nil, true)

			waitClosed(t, started)
			tt.stop(h)

			require.ErrorIs(t, h.wait(t), tt.wantErr)
			lines := decodeLines(t, h.out)
			result := lines[len(lines)-1]
			assert.Equal(t, "result", result["type"])
			assert.Equal(t, "interrupted", result["status"])
			assert.NotEmpty(t, result["error"])
		})
	}
}

func TestJSONRunEndsWithResultWhenInterruptedWhileWaitingForChildren(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	gate := make(chan struct{})
	steps := []ai.FauxResponseStep{pigruntimetest.ToolCalls(launchCall("c1", "look")), pigruntimetest.Text("launched")}

	h := startFrontend(t, sb, agentConfig(), policy.Plan, "delegate", steps, []ai.FauxResponseStep{gatedText(gate, "late")}, true)
	t.Cleanup(func() { close(gate) }) // runs before the controller's Close, which waits for the child
	untilIdleWaiting(t, h.c)
	h.interrupts <- os.Interrupt

	require.ErrorIs(t, h.wait(t), ErrInterrupted)
	lines := decodeLines(t, h.out)
	result := lines[len(lines)-1]
	assert.Equal(t, "result", result["type"])
	assert.Equal(t, "interrupted", result["status"])
}

func TestStreamRetryAndErrorLinesNameTheirAgent(t *testing.T) {
	var out bytes.Buffer
	s := newStream(&out)

	s.event(event.Retry{Attempt: 1, Max: 3, Reason: "overloaded"})
	s.event(event.Session{ID: "t1", Event: event.Retry{Attempt: 2, Max: 3, Reason: "slow"}})
	s.event(event.Error{Err: errors.New("boom")})
	s.event(event.Session{ID: "t1", Event: event.Error{Err: errors.New("child boom")}})
	require.NoError(t, s.stop())

	assert.Equal(t, []map[string]any{
		{"type": "retry", "attempt": 1.0, "max": 3.0, "reason": "overloaded"},
		{"type": "retry", "attempt": 2.0, "max": 3.0, "reason": "slow", "agent": "t1"},
		{"type": "error", "message": "boom"},
		{"type": "error", "message": "child boom", "agent": "t1"},
	}, decodeLines(t, &out))
}

func TestJSONToolLineOfASubagentNamesItsAgent(t *testing.T) {
	sb, read, _ := notesWorkspace(t)
	gate := make(chan struct{})
	cfg := agentConfig()
	cfg.AgentTools = []tool.Tool{read}
	steps := []ai.FauxResponseStep{
		pigruntimetest.ToolCalls(launchCall("call-1", "look")),
		pigruntimetest.Text("launched"),
		pigruntimetest.Text("the child found it"),
	}
	// Both sessions name their call "call-1": the lines must not mix them up.
	childSteps := []ai.FauxResponseStep{pigruntimetest.ToolCalls(readCall("call-1")), gatedText(gate, "child result")}

	h := startFrontend(t, sb, cfg, policy.Plan, "delegate", steps, childSteps, true)
	untilIdleWaiting(t, h.c)
	close(gate)

	require.NoError(t, h.wait(t))
	var main, child []map[string]any
	for _, l := range decodeLines(t, h.out) {
		if l["type"] != "tool" {
			continue
		}
		if _, ok := l["agent"]; ok {
			child = append(child, l)
		} else {
			main = append(main, l)
		}
	}
	require.Len(t, main, 1, h.out.String())
	assert.Equal(t, "Agent", main[0]["name"])
	assert.Equal(t, "ok", main[0]["status"])
	require.Len(t, child, 1, h.out.String())
	assert.Equal(t, "Read", child[0]["name"])
	assert.Equal(t, "Read notes.txt", child[0]["title"])
	assert.NotEmpty(t, child[0]["agent"])
	last := decodeLines(t, h.out)
	assert.Equal(t, "the child found it", last[len(last)-1]["result"])
}
