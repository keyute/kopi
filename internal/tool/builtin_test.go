package tool

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/sandbox"
)

func names(tools []Tool) []string {
	var out []string
	for _, t := range tools {
		out = append(out, t.Name)
	}
	return out
}

func TestRootToolsOrder(t *testing.T) {
	ws, err := NewWorkspace(t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })

	dir := t.TempDir()
	shell, planShell := NewShell(dir, &sandbox.Sandbox{}), NewShell(dir, &sandbox.Sandbox{})

	got := RootTools(RootOptions{Workspace: ws, Plans: NewPlans(dir), Outputs: NewOutputs(dir), Shell: shell, PlanShell: planShell, Tasks: NewTasks(), UserAgent: "Kopi/test"})

	assert.Equal(t, []string{"Read", "Glob", "Grep", "LS", "Write", "Edit", "Bash", "TaskStop", "TaskList", "WebFetch"}, names(got))
}

func TestEveryBuiltInToolSaysWhatItsCallsDo(t *testing.T) {
	ws, err := NewWorkspace(t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	dir := t.TempDir()
	shell := NewShell(dir, &sandbox.Sandbox{})
	root := RootTools(RootOptions{Workspace: ws, Plans: NewPlans(dir), Outputs: NewOutputs(dir), Shell: shell, PlanShell: shell, Tasks: NewTasks()})
	tools := slices.Concat(root, []Tool{
		NewToolSearch(nil, nil, nil, nil), NewSkill(nil, ""), NewWebSearch(nil), NewAskUserQuestion(nil), NewExitPlanMode(nil, nil),
		NewAgent(nil, nil, false), NewSendMessage(nil), NewTaskWait(nil), NewWorkflow(nil, nil, 1, 1, false, false, false), NewStructuredOutput(nil, nil),
	})
	require.ElementsMatch(t, slices.Collect(maps.Keys(RuleSpecs(root))), names(tools), "a built-in tool is missing from this test")

	full := `{"command":"make","file_path":"a.go","path":"sub","pattern":"x","query":"q","url":"https://go.dev/","name":"deploy",` +
		`"task_id":"t1","to":"t1","subagent_type":"explore","description":"look","questions":[{"header":"DB"}]}`
	for _, tl := range tools {
		require.NotNil(t, tl.Display.Phrase, tl.Name)
		for _, args := range []string{full, `{}`, ""} {
			phrase := tl.Display.Phrase(json.RawMessage(args))
			assert.NotEmpty(t, phrase.Verb.Base, "%s %s", tl.Name, args)
			assert.NotEmpty(t, phrase.Verb.Past, "%s %s", tl.Name, args)
		}
		if !tl.Display.Solo {
			assert.NotZero(t, tl.Display.Action, tl.Name)
		}
	}
}

func TestSubagentToolNames(t *testing.T) {
	tools := []Tool{{Name: "Read"}, {Name: "TaskStop"}, {Name: "TaskList"}, {Name: "Bash"}}

	assert.Equal(t, []string{"Read", "TaskStop", "TaskList", "Bash", "WebSearch", "Skill", "TaskWait"}, SubagentToolNames(tools))
}

func TestRuleSpecsKnowToolsTheSessionLacks(t *testing.T) {
	specs := RuleSpecs([]Tool{{Name: "Read"}})

	for _, name := range []string{"Read", "ToolSearch", "Skill", "WebSearch", "AskUserQuestion", "ExitPlanMode", "Agent", "SendMessage", "TaskList", "TaskWait", "Workflow", "StructuredOutput"} {
		assert.Contains(t, specs, name)
	}
}

func TestSubagentFileToolsNeverReachThePlanFile(t *testing.T) {
	kopiHome := t.TempDir()
	ws, err := NewWorkspace(t.TempDir(), []string{kopiHome})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	plans := NewPlans(filepath.Join(kopiHome, "plans"))
	require.NoError(t, plans.Select("session"))
	rootWS := ws.WithPlans(plans)
	root := []Tool{NewRead(rootWS), NewWrite(rootWS), NewEdit(rootWS)}

	args, err := json.Marshal(map[string]any{"file_path": plans.Path()})
	require.NoError(t, err)
	for _, tl := range root {
		target, err := tl.Target(args)
		require.NoError(t, err, "root %s", tl.Name)
		assert.True(t, target.PlanFile, "root %s", tl.Name)
	}
	for _, tl := range AgentTools(root, ws, nil, nil, nil, true) {
		target, err := tl.Target(args)
		require.NoError(t, err, "subagent %s", tl.Name)
		assert.False(t, target.PlanFile, "subagent %s", tl.Name)
	}
}

func TestAgentToolsHonourAllowUnsandboxed(t *testing.T) {
	dir := t.TempDir()
	ws, err := NewWorkspace(dir, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	shell, planShell := NewShell(dir, &sandbox.Sandbox{}), NewShell(dir, &sandbox.Sandbox{})
	root := []Tool{NewBash(shell, planShell, nil, true, true)}

	for _, allow := range []bool{false, true} {
		got := AgentTools(root, ws, nil, shell, planShell, allow)
		require.Len(t, got, 1)
		properties, ok := got[0].Parameters["properties"].(map[string]any)
		require.True(t, ok)
		if allow {
			assert.Contains(t, properties, "unsandboxed")
			assert.NotNil(t, got[0].Unsandboxed)
		} else {
			assert.NotContains(t, properties, "unsandboxed")
			assert.Nil(t, got[0].Unsandboxed)
		}
	}
}
