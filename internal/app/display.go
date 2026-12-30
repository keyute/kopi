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

var (
	fallbackVerb   = tool.Verb{Base: "Call", Past: "Called"}
	fallbackAction = tool.Action{Verb: fallbackVerb, One: "tool", Many: "tools"}
)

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
		phrase := d.phrase(e.Name, args)
		e.Title, e.Done = phrase.Title(), phrase.Done()
		e.Action = d.action(e.Name, args)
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
		display := d.tool(e.Name).Display
		if e.IsError {
			e.Kind, e.Summary, e.Body = d.failure(e.Name, e.Output)
			if e.Kind == event.EndRan && display.Subject != nil {
				e.Subject = display.Subject(json.RawMessage(e.Args), "")
			}
			return e
		}
		if d.shown != nil {
			e.Loaded = slices.Clone(e.Loaded)
			for i, path := range e.Loaded {
				e.Loaded[i] = d.shown(path)
			}
		}
		if display.Refused != nil && display.Refused(e.Output) {
			e.Kind = event.EndRejected
		}
		if display.Outcome != nil {
			e.Done, e.Action = d.outcome(e.Name, json.RawMessage(e.Args), e.Output)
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

// phrase is what a call does; a tool that does not say is called by its label.
func (d *display) phrase(name string, args json.RawMessage) tool.Phrase {
	t := d.tool(name)
	if t.Display.Phrase != nil {
		return t.Display.Phrase(args)
	}
	return tool.Phrase{Verb: fallbackVerb, Object: cmp.Or(t.Label, name)}
}

func (d *display) action(name string, args json.RawMessage) tool.Action {
	display := d.tool(name).Display
	var action tool.Action
	if display.ActionFor != nil {
		action = display.ActionFor(args)
	}
	return cmp.Or(action, display.Action, fallbackAction)
}

// outcome is the done title and group action the tool's Outcome gives a
// successful call, each zero where the start's holds.
func (d *display) outcome(name string, args json.RawMessage, output string) (string, tool.Action) {
	o := d.tool(name).Display.Outcome(args, output)
	phrase := o.Phrase
	if o.Nothing {
		phrase = cmp.Or(phrase, d.phrase(name, args))
		action := cmp.Or(o.Action, d.action(name, args))
		base := strings.ToLower(phrase.Verb.Base)
		action.Verb = tool.Verb{Base: "Try to " + base, Past: "Tried to " + base}
		return phrase.Title(), action
	}
	if phrase == (tool.Phrase{}) {
		return "", o.Action
	}
	return phrase.Done(), o.Action
}

func (d *display) approval(r policy.Request) event.ApprovalRequested {
	ev := event.ApprovalRequested{CallID: r.CallID, Rule: r.Rule, Review: r.Review, Edits: r.Edits}
	t := d.tool(r.Tool)
	if t.Display.Preview != nil {
		if t.Display.Approval != nil {
			ev.Title = t.Display.Approval(r.Args)
		} else {
			ev.Title = d.phrase(r.Tool, r.Args).Title()
		}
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
