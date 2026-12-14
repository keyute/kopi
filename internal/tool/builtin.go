package tool

import (
	"context"
	"slices"

	"github.com/keyute/kopi/internal/policy"
)

// RootOptions are what the root session's built-in tools are made from.
type RootOptions struct {
	Workspace *Workspace
	Plans     *Plans
	Outputs   *Outputs
	// Hidden is consulted by the search tools when they run.
	Hidden           Hidden
	Shell, PlanShell *Shell
	Tasks            *Tasks
	AllowUnsandboxed bool
	// Wake is whether the end of a background command starts a turn.
	Wake bool
	// UserAgent is what WebFetch sends.
	UserAgent string
	// Answer serves WebFetch's prompt.
	Answer func(ctx context.Context, system, prompt string) (string, error)
}

// RootTools is the root session's built-in tools. Read and Grep reach saved
// output; only the root's Read, Write and Edit reach the plan file.
func RootTools(o RootOptions) []Tool {
	readWS := o.Workspace.WithOutputs(o.Outputs)
	rootWS := o.Workspace.WithPlans(o.Plans)
	return []Tool{
		NewRead(rootWS.WithOutputs(o.Outputs)), NewGlob(o.Workspace, o.Hidden), NewGrep(readWS, o.Hidden), NewLS(o.Workspace, o.Hidden),
		NewWrite(rootWS), NewEdit(rootWS), NewBash(o.Shell, o.PlanShell, o.Tasks, o.AllowUnsandboxed, o.Wake),
		NewTaskStop(o.Tasks),
		NewWebFetch(o.UserAgent, o.Answer),
	}
}

// AgentTools is tools with the file and shell tools rebound for a subagent.
// ws is the plain workspace: only the root's own file tools reach the plan file.
// Read and Grep also reach the session's saved output.
func AgentTools(tools []Tool, ws *Workspace, outputs *Outputs, shell, planShell *Shell, allowUnsandboxed bool) []Tool {
	readWS := ws.WithOutputs(outputs)
	var out []Tool
	for _, t := range tools {
		switch t.Name {
		case "Bash":
			out = append(out, NewBash(shell, planShell, nil, allowUnsandboxed, false))
		case "Read":
			out = append(out, NewRead(readWS))
		case "Write":
			out = append(out, NewWrite(ws))
		case "Edit":
			out = append(out, NewEdit(ws))
		default:
			out = append(out, t)
		}
	}
	return out
}

// SubagentToolNames are the tool names a subagent definition may list: every
// built-in the root can have, whether or not this run offers it, except the
// tool of the shared task registry.
func SubagentToolNames(tools []Tool) []string {
	var names []string
	for _, t := range slices.Concat(tools, []Tool{NewWebSearch(nil), NewSkill(nil, "")}) {
		if t.Name != "TaskStop" {
			names = append(names, t.Name)
		}
	}
	return names
}

// RuleSpecs is Specs of tools and of the tools rules know even when the
// session lacks them: ToolSearch, Skill, WebSearch, AskUserQuestion,
// ExitPlanMode, Agent, SendMessage, TaskWait, Workflow and StructuredOutput.
func RuleSpecs(tools []Tool) map[string]policy.ToolSpec {
	return Specs(slices.Concat(tools, []Tool{NewToolSearch(nil, nil, nil, nil), NewSkill(nil, ""), NewWebSearch(nil), NewAskUserQuestion(nil), NewExitPlanMode(nil, nil), NewAgent(nil, nil, false), NewSendMessage(nil), NewTaskWait(nil), NewWorkflow(nil, nil, 1, 1, false, false, false), NewStructuredOutput(nil, nil)}))
}
