package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFormat(t *testing.T) {
	lit := func(s string) Part { return Part{Kind: Literal, Text: s} }
	seg := func(s string) Part { return Part{Kind: Segment, Text: s} }
	group := func(ps ...Part) Part { return Part{Kind: Group, Parts: ps} }
	for _, tc := range []struct {
		name, in string
		want     Format
		segments []string
	}{
		{"segment", `$a`, Format{seg("a")}, []string{"a"}},
		{"name characters", `$a_1B`, Format{seg("a_1B")}, []string{"a_1B"}},
		{"text and segment", `ctx $context`, Format{lit("ctx "), seg("context")}, []string{"context"}},
		{"adjacent segments", `$a$b`, Format{seg("a"), seg("b")}, []string{"a", "b"}},
		{"name ends at punctuation", `$a-b`, Format{seg("a"), lit("-b")}, []string{"a"}},
		{"group", `$a( $b)`, Format{seg("a"), group(lit(" "), seg("b"))}, []string{"a", "b"}},
		{"nested groups", `(x($a)$b)`, Format{group(lit("x"), group(seg("a")), seg("b"))}, []string{"a", "b"}},
		{"escaped dollar", `\$a`, Format{lit("$a")}, nil},
		{"escaped parentheses", `\(\)$a`, Format{lit("()"), seg("a")}, []string{"a"}},
		{"escaped backslash", `\\$a`, Format{lit(`\`), seg("a")}, []string{"a"}},
		{"empty", ``, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseFormat(tc.in)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.segments, got.Segments())
		})
	}
}

func TestSegmentNames(t *testing.T) {
	assert.Equal(t, []string{"a", "b", "c", "a"}, SegmentNames([]string{"$a( $b)", "text"}, nil, []string{"$c$a"}))
	assert.Empty(t, SegmentNames())
}

func TestShellsInDefaultAndCustomLayouts(t *testing.T) {
	r, err := Resolve(Defaults())
	require.NoError(t, err)
	assert.Equal(t, []string{"$shells", "$tools", "$elapsed"}, r.Config.Rows.Subagent.Right)
	assert.Contains(t, r.Config.StatusLine.Right, "$shells")
	assert.NotContains(t, r.Config.StatusLine.Right, "$own_shells")

	global := globalLayer(t, `{
		"statusline": {"right": ["$own_shells", "$mode"]},
		"rows": {"subagent": {"left": ["$agent( $shells)"], "right": ["$elapsed"]}}
	}`)
	r, err = Resolve(Defaults(), global)
	require.NoError(t, err)
	assert.Equal(t, []string{"$own_shells", "$mode"}, r.Config.StatusLine.Right)
	assert.Equal(t, []string{"$agent( $shells)"}, r.Config.Rows.Subagent.Left)
	assert.Equal(t, []string{"$elapsed"}, r.Config.Rows.Subagent.Right)
	assert.Equal(t, DefaultRows().Workflow, r.Config.Rows.Workflow)
}

func TestMainRowDefaultAndOverride(t *testing.T) {
	r, err := Resolve(Defaults())
	require.NoError(t, err)
	assert.Equal(t, Line{Left: []string{"$agent"}, Right: []string{}, Separator: " · "}, r.Config.Rows.Main)
	assert.Equal(t, "default", r.Origins["rows.main.right"])

	global := globalLayer(t, `{"rows":{"main":{"right":["$model( $effort)","$shells","$tokens","$context","$tools","$cost","$activity","$elapsed"],"separator":""}}}`)
	r, err = Resolve(Defaults(), global)
	require.NoError(t, err)
	want := DefaultRows()
	want.Main.Right = []string{"$model( $effort)", "$shells", "$tokens", "$context", "$tools", "$cost", "$activity", "$elapsed"}
	want.Main.Separator = ""
	assert.Equal(t, want, r.Config.Rows)
	assert.Equal(t, "default", r.Origins["rows.main.left"])
	assert.Equal(t, global.Name, r.Origins["rows.main.right"])
	assert.Equal(t, global.Name, r.Origins["rows.main.separator"])
}

func TestMainRowRejectsInvalidSettings(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{`"left":["$state"]`, `rows.main.left: unknown segment "state"`},
		{`"left":["$description"]`, `rows.main.left: unknown segment "description"`},
		{`"right":["(task $id)"]`, `rows.main.right: unknown segment "id"`},
		{`"left":["($agent"]`, `rows.main.left: "($agent": unclosed "("`},
		{`"separator":"\n"`, `rows.main.separator: control character`},
	} {
		global := globalLayer(t, `{"rows":{"main":{`+tc.line+`}}}`)
		_, err := Resolve(Defaults(), global)
		require.ErrorIs(t, err, ErrInvalidValue)
		assert.ErrorContains(t, err, tc.want)
		assert.ErrorContains(t, err, global.Name)
	}
}

func TestWorkflowAgentRowDefaultAndOverride(t *testing.T) {
	r, err := Resolve(Defaults())
	require.NoError(t, err)
	left := []string{"$agent( › $description)", "$activity"}
	assert.Equal(t, left, r.Config.Rows.Subagent.Left)
	assert.Equal(t, Line{Left: left, Right: []string{"$tools", "$elapsed"}, Separator: " · "}, r.Config.Rows.WorkflowAgent)
	assert.Contains(t, r.Entries(), Entry{Key: "rows.workflowAgent.left", Value: `["$agent( › $description)","$activity"]`, Origin: "default"})

	global := globalLayer(t, `{"rows":{"workflowAgent":{"left":["$description","$state","$model( $effort)"],"separator":""}}}`)
	r, err = Resolve(Defaults(), global)
	require.NoError(t, err)
	want := DefaultRows()
	want.WorkflowAgent.Left = []string{"$description", "$state", "$model( $effort)"}
	want.WorkflowAgent.Separator = ""
	assert.Equal(t, want, r.Config.Rows)
	assert.Contains(t, r.Entries(), Entry{Key: "rows.workflowAgent.right", Value: `["$tools","$elapsed"]`, Origin: "default"})
	assert.Contains(t, r.Entries(), Entry{Key: "rows.workflowAgent.separator", Value: "", Origin: global.Name})

	global = globalLayer(t, `{"rows":{"workflowAgent":{"right":[]}}}`)
	r, err = Resolve(Defaults(), global)
	require.NoError(t, err)
	want = DefaultRows()
	want.WorkflowAgent.Right = []string{}
	assert.Equal(t, want, r.Config.Rows)
	assert.Contains(t, r.Entries(), Entry{Key: "rows.workflowAgent.right", Value: "[]", Origin: global.Name})
}

func TestWorkflowAgentRowRejectsOtherRowSegments(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{`"left":["$shells"]`, `rows.workflowAgent.left: unknown segment "shells"`},
		{`"right":["(task $id)"]`, `rows.workflowAgent.right: unknown segment "id"`},
		{`"right":["$bar"]`, `rows.workflowAgent.right: unknown segment "bar"`},
	} {
		global := globalLayer(t, `{"rows":{"workflowAgent":{`+tc.line+`}}}`)
		_, err := Resolve(Defaults(), global)
		require.ErrorIs(t, err, ErrInvalidValue)
		assert.ErrorContains(t, err, tc.want)
		assert.ErrorContains(t, err, global.Name)
	}
}

func TestDefaultStatusLineReadsNoPlanLimits(t *testing.T) {
	line := DefaultStatusLine()

	for _, name := range SegmentNames(line.Left, line.Right) {
		assert.NotContains(t, LimitSegments, name)
	}
}
