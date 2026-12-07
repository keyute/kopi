package tool

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/keyute/kopi/internal/policy"
)

// MCPNameLimit is the longest tool name model providers accept.
const MCPNameLimit = 64

// MCPName is the model-facing name of a server's tool: mcp__<server>__<tool>,
// with every character outside [A-Za-z0-9_-] in either part replaced by "_".
func MCPName(server, tool string) string {
	return policy.MCPPrefix + policy.MCPNamePart(server) + "__" + policy.MCPNamePart(tool)
}

// MCPLabel is <server>/<tool> of the name MCPName gives; the server part never
// contains "__" (policy.ValidateMCPServerName).
func MCPLabel(name string) string {
	rest := strings.TrimPrefix(name, policy.MCPPrefix)
	if server, tool, ok := strings.Cut(rest, "__"); ok {
		return server + "/" + tool
	}
	return rest
}

// MCPDisplay is how a call of the MCP tool named name reads. It needs only the
// name, so a stored call reads the same while its server is not connected.
func MCPDisplay(name string) Display {
	label := MCPLabel(name)
	// It runs before the arguments are validated, so it decodes leniently.
	title := func(raw json.RawMessage) string {
		if line := argsLine(raw); line != "" {
			return titleLine(label + " " + line)
		}
		return titleLine(label)
	}
	return Display{
		Title: title,
		Done:  func(raw json.RawMessage) string { return "Called " + title(raw) },
		Body: func(output string) string {
			if output == noOutputNotice {
				return ""
			}
			return output
		},
		Summary: func(output string) string {
			if output == noOutputNotice {
				return "no output"
			}
			return lineCount(countLines(output))
		},
		Action: Action{Verb: "Called", One: "MCP tool", Many: "MCP tools"},
	}
}

type mcpError struct {
	text string
	err  error
}

func (e *mcpError) Error() string { return e.text }
func (e *mcpError) Unwrap() error { return e.err }

type MCPTool struct {
	// Tool is the server's own name for the tool.
	Server, Tool, Description string
	// Parameters is the JSON schema object for the arguments.
	Parameters map[string]any
	ReadOnly   bool
	// Outputs saves a result too long to return whole; nil saves nothing.
	Outputs *Outputs
}

// NewMCP returns t as a tool whose calls go to call. The caller checks the
// name against MCPNameLimit and other tools' names. Errors and supplemental
// text share the same output bound.
func NewMCP(t MCPTool, call func(ctx context.Context, args json.RawMessage) (string, error)) Tool {
	name := MCPName(t.Server, t.Tool)
	description := t.Description
	if description == "" {
		description = "Tool " + t.Tool + " of MCP server " + t.Server + "."
	}
	capability := policy.Exec
	if t.ReadOnly {
		capability = policy.Read
	}
	return Tool{
		Name:        name,
		Label:       MCPLabel(name),
		Description: description,
		Parameters:  t.Parameters,
		Capability:  capability,
		Ask:         true,
		Deferred:    true,
		Run: func(ctx context.Context, args json.RawMessage, admit func(policy.Target) (policy.Mode, error)) (Result, error) {
			if _, err := admit(policy.Target{}); err != nil {
				return Result{}, err
			}
			// Taken before the call, so a call that outlives its session still
			// saves into that session's folder.
			out := t.Outputs.buffer()
			defer out.close()
			text, err := call(ctx, args)
			if err != nil {
				_, _ = out.Write([]byte(err.Error()))
				if text != "" {
					_, _ = out.Write([]byte(": "))
					_, _ = out.Write([]byte(text))
				}
				return Result{}, &mcpError{text: out.String(), err: err}
			}
			_, _ = out.Write([]byte(text))
			return Result{Text: out.String()}, nil
		},
		Display: MCPDisplay(name),
	}
}
