package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

var fallbackAction = tool.Action{Verb: "Ran", One: "tool", Many: "tools"}

// display fills the transcript fields of tool events from each tool's Display.
type display struct {
	tools map[string]tool.Tool
	// shown names a path as the transcript does; nil leaves it as it is.
	shown func(path string) string
}

func newDisplay(tools []tool.Tool) *display {
	d := &display{tools: make(map[string]tool.Tool, len(tools))}
	for _, t := range tools {
		d.tools[t.Name] = t
	}
	return d
}

// tool is the tool named name. A call of an MCP tool this run does not have,
// as in a session resumed before its server connects, reads as it did.
func (d *display) tool(name string) tool.Tool {
	t, ok := d.tools[name]
	if !ok && strings.HasPrefix(name, policy.MCPPrefix) {
		t.Display = tool.MCPDisplay(name)
		t.Label = tool.MCPLabel(name)
	}
	return t
}

// apply returns ev with its display fields filled; other events pass through.
func (d *display) apply(ev event.Event) event.Event {
	switch e := ev.(type) {
	case event.ToolStart:
		t := d.tool(e.Name)
		args := json.RawMessage(e.Args)
		e.Title = d.title(e.Name, args)
		if t.Display.Done != nil {
			e.Done = t.Display.Done(args)
		}
		e.Action = t.Display.Action
		if e.Action == (tool.Action{}) {
			e.Action = fallbackAction
		}
		if t.Display.Change != nil {
			e.Change, e.Preview = t.Display.Change(args)
		}
		if t.Display.Command != nil {
			e.Command = t.Display.Command(args)
		}
		e.Solo = t.Display.Solo
		e.Unsandboxed = t.Unsandboxed != nil && t.Unsandboxed(args)
		e.Backgroundable = t.Backgroundable != nil && t.Backgroundable(args)
		return e
	case event.ToolEnd:
		if e.Kind == event.EndInterrupted {
			e.Summary, e.Body = interrupted, ""
			if e.Name == "Bash" {
				e.Body, _ = strings.CutSuffix(e.Output, "\n"+context.Canceled.Error())
				if e.Body == e.Output {
					e.Body = ""
				}
			}
			return e
		}
		if e.IsError {
			e.Kind, e.Summary, e.Body = d.failure(e.Name, e.Output)
			return e
		}
		if d.shown != nil {
			e.Loaded = slices.Clone(e.Loaded)
			for i, path := range e.Loaded {
				e.Loaded[i] = d.shown(path)
			}
		}
		display := d.tool(e.Name).Display
		if display.Refused != nil && display.Refused(e.Output) {
			e.Kind = event.EndRejected
		}
		if display.Outcome != nil {
			e.Done, e.Action = display.Outcome(json.RawMessage(e.Args), e.Output)
		}
		if display.Subject != nil {
			e.Subject = display.Subject(json.RawMessage(e.Args), e.Output)
		}
		switch {
		case display.Summary != nil:
			e.Summary = display.Summary(e.Output)
		case display.Change == nil:
			e.Summary = lineCount(e.Output)
		}
		switch {
		case display.Change != nil:
		case display.Body != nil:
			e.Body = display.Body(e.Output)
		default:
			e.Body = e.Output
		}
		return e
	}
	return ev
}

// failure is how a call that returned an error reads: refused, rejected,
// interrupted or failed.
func (d *display) failure(name, text string) (event.EndKind, string, string) {
	if kind, summary, body := classify(name, text); kind != event.EndRan {
		return kind, summary, body
	}
	if failure := d.tool(name).Display.Failure; failure != nil {
		summary, body := failure(text)
		return event.EndRan, summary, body
	}
	if line := strings.TrimRight(text, "\n"); line != "" && !strings.Contains(line, "\n") {
		return event.EndRan, line, ""
	}
	return event.EndRan, "failed", text
}

func (d *display) title(name string, args json.RawMessage) string {
	t := d.tool(name)
	switch {
	case t.Display.Title != nil:
		return t.Display.Title(args)
	case t.Label != "":
		return t.Label
	}
	return name
}

func (d *display) approval(r policy.Request) event.ApprovalRequested {
	ev := event.ApprovalRequested{CallID: r.CallID, Rule: r.Rule, Review: r.Review, Edits: r.Edits}
	t := d.tool(r.Tool)
	if t.Display.Preview != nil {
		ev.Title = d.title(r.Tool, r.Args)
		ev.Preview = t.Display.Preview(r.Args)
		return ev
	}
	ev.Title = cmp.Or(t.Label, r.Tool)
	ev.Preview = tool.ArgsPreview(r.Args)
	return ev
}

func lineCount(output string) string {
	if output == "" {
		return "no output"
	}
	n := strings.Count(strings.TrimSuffix(output, "\n"), "\n") + 1
	if n == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", n)
}

// newDisplay is a display that names paths relative to the start directory
// when the Controller has a workspace.
func (c *Controller) newDisplay(tools []tool.Tool) *display {
	d := newDisplay(tools)
	if c.cfg.Files != nil {
		d.shown = c.cfg.Files.Shown
	}
	return d
}
