package pigruntime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Pi-in-Go/PiG/agent"
	"github.com/Pi-in-Go/PiG/ai"
	"github.com/Pi-in-Go/PiG/coding/extension"
	"github.com/Pi-in-Go/PiG/coding/extension/host/subprocess"

	"github.com/keyute/kopi/internal/instruction"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

// Nested supplies the instruction files a session's tool call reaches, each
// once until Reset.
type Nested interface {
	// Take returns the files the call's resolved target reaches that the
	// session has not been sent.
	Take(path string) []instruction.File
	// Reset makes every file due again.
	Reset()
}

type agentTool struct {
	tool tool.Tool
	gate *policy.Gate
	// nested is nil for a session that is sent no nested files.
	nested Nested
}

func (a agentTool) Name() string  { return a.tool.Name }
func (a agentTool) Label() string { return a.tool.Label }

func (a agentTool) Schema() ai.ToolSchema {
	return ai.ToolSchema{Name: a.tool.Name, Description: a.tool.Description, Parameters: a.tool.Parameters}
}

// Execute admits the call against the grant recorded by the before-tool hook:
// PiG runs every hook of a parallel batch before executing any call, so the
// mode may have changed in between.
func (a agentTool) Execute(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate agent.ToolUpdateCallback) (agent.AgentToolResult, error) {
	return a.run(ctx, toolCallID, params, onUpdate), nil
}

func (a agentTool) run(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate agent.ToolUpdateCallback) agent.AgentToolResult {
	defer a.gate.Finish(toolCallID)
	// reached is the resolved path a tool that delivers nested files was admitted on.
	var reached string
	admit := func(target policy.Target) (policy.Mode, error) {
		var path *policy.Target
		if a.tool.Target != nil {
			path = &target
		}
		mode, err := a.gate.Admit(toolCallID, a.tool.Name, params, path)
		if err == nil && a.tool.Nested {
			reached = target.Real
		}
		if err == nil && onUpdate != nil {
			// PiG v0.9.6 emits a call's start event before its before-tool hook
			// runs, so it cannot time the call; an update that carries the time
			// marks admission instead. Updates are accepted only while Execute
			// runs, reach listeners before the end event and are not saved to the
			// session file (agent/tool_execution.go executePreparedToolCall;
			// coding/session_boundaries.go handleAgentEvent; recheck on a bump).
			onUpdate(agent.AgentToolResult{Details: time.Now()})
		}
		return mode, err
	}
	var res tool.Result
	var err error
	if a.tool.Stream != nil {
		res, err = a.tool.Stream(ctx, params, admit, func(u tool.Update) {
			if onUpdate == nil {
				return
			}
			if u.Progress != "" {
				onUpdate(agent.AgentToolResult{Details: toolProgress(u.Progress)})
			} else {
				onUpdate(agent.AgentToolResult{Content: []ai.ToolResultMessageContent{ai.TextContent{Text: u.Output}}})
			}
		})
	} else {
		res, err = a.tool.Run(ctx, params, admit)
	}
	if err != nil {
		result := errorResult(err)
		if a.tool.Name == "Bash" && errors.Is(err, context.Canceled) {
			result.Details = map[string]any{"kopiInterrupted": true}
		}
		return result
	}
	// PiG sends an image it fails to process unchanged, which the provider
	// rejects, so one that does not decode here is left out. The original is
	// kept so PiG's own resize to the model's limits notes the change.
	text := res.Text
	var images []ai.ToolResultMessageContent
	for _, img := range res.Images {
		data := base64.StdEncoding.EncodeToString(img.Data)
		r, err := subprocess.ResizeImage(subprocess.ResizeImageArgs{Data: data, MimeType: img.MimeType})
		if err != nil || r.Image == nil {
			slog.Warn("failed to resize tool result image; omitting it", "tool", a.tool.Name, "mime", img.MimeType, "error", err)
			text += "\n" + tool.OmittedImageNote
			continue
		}
		images = append(images, ai.ImageContent{Data: data, MimeType: img.MimeType})
	}
	result := agent.AgentToolResult{Terminate: res.EndTurn}
	if a.nested != nil && reached != "" {
		var loaded []string
		appended := 0
		for _, f := range a.nested.Take(reached) {
			// A block that is not UTF-8 would change in the session file's JSON, and
			// the count with it.
			block := strings.ToValidUTF8("\n\n"+instruction.Format(f), "\uFFFD")
			text += block
			appended += len(block)
			loaded = append(loaded, f.Path)
		}
		if appended > 0 {
			result.Details = map[string]any{loadedKey: loaded, loadedLengthKey: appended}
		}
	}
	result.Content = append([]ai.ToolResultMessageContent{ai.TextContent{Text: text}}, images...)
	return result
}

// loadedKey and loadedLengthKey name the Details of a result that carries
// nested instruction files after the tool's own text: their paths and the
// bytes they add, which toolEnd cuts off again.
const (
	loadedKey       = "kopiLoaded"
	loadedLengthKey = "kopiLoadedLength"
)

// registration is t as the runtime's extension holds it, for a tool that is
// not always callable or that joins a session after it opens. A call runs
// through the gate of the session whose Send supplied its ctx, so one
// registration serves every root session. Its exposure is deferred so that
// only Kopi makes it callable: on every refresh of a session's tools PiG makes
// each tool the allowlist names callable again unless its exposure is deferred
// (PiG v0.9.6 coding/session_tool_registry.go refreshTools; recheck on a bump).
func registration(t tool.Tool) (extension.RegisteredTool, error) {
	parameters, err := json.Marshal(t.Parameters)
	if err != nil {
		return extension.RegisteredTool{}, fmt.Errorf("failed to encode the parameters of tool %s: %w", t.Name, err)
	}
	return extension.RegisteredTool{Definition: extension.ToolDefinition{
		Name:          t.Name,
		Label:         t.Label,
		Description:   t.Description,
		Parameters:    parameters,
		Exposure:      extension.ToolExposureDeferred,
		ExecutionMode: string(agentTool{tool: t}.ExecutionMode()),
		Execute: func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate extension.AgentToolUpdateCallback) (extension.AgentToolResult, error) {
			s, ok := ctx.Value(turnSessionKey{}).(*Session)
			if !ok {
				return errorResult(fmt.Errorf("failed to call %s: %w", t.Name, ErrNoTurn)), nil
			}
			return agentTool{tool: t, gate: s.gate}.run(ctx, toolCallID, params, onUpdate), nil
		},
	}}, nil
}

// register puts tools in the runtime's extension, replacing those of the same
// name.
func register(joining *extension.Extension, tools []tool.Tool) error {
	registered := make([]extension.RegisteredTool, 0, len(tools))
	for _, t := range tools {
		reg, err := registration(t)
		if err != nil {
			return err
		}
		registered = append(registered, reg)
	}
	joining.SetRegisteredTools(registered)
	return nil
}

func (a agentTool) ExecutionMode() agent.ToolExecutionMode {
	if a.tool.Capability == policy.Read && !a.tool.Exclusive {
		return agent.ToolModeParallel
	}
	return agent.ToolModeSequential
}

func beforeToolCall(gate *policy.Gate) agent.BeforeToolCallHook {
	return func(ctx context.Context, toolCallID, toolName string, args json.RawMessage) agent.ToolCallHookResult {
		if err := gate.Before(ctx, toolCallID, toolName, args); err != nil {
			// PiG replaces a Block's Reason with "Operation aborted" when ctx is
			// done, but keeps an Err's text unless it is the ctx error (PiG
			// v0.9.6 agent/tool_execution.go prepareToolCall; recheck on a bump).
			return agent.ToolCallHookResult{Err: err}
		}
		return agent.ToolCallHookResult{}
	}
}

func errorResult(err error) agent.AgentToolResult {
	return agent.AgentToolResult{Content: []ai.ToolResultMessageContent{ai.TextContent{Text: err.Error()}}, IsError: true}
}
