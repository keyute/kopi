package tui

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/tool"
)

func TestSubagentSegmentsMatchConfig(t *testing.T) {
	assert.ElementsMatch(t, config.SubagentSegments, slices.Collect(maps.Keys(subagentSegments)))
}

func TestWorkflowSegmentsMatchConfig(t *testing.T) {
	assert.ElementsMatch(t, config.WorkflowSegments, slices.Collect(maps.Keys(workflowSegments)))
}

// explorer is a busy subagent with a context in use.
func explorer(id string) app.AgentStatus {
	return app.AgentStatus{
		ID: id, Agent: "explorer", Description: "Find the config loader",
		Model: "mock/gpt-5.6", ContextTokens: 22_100, State: "running",
	}
}

var mainAgent = app.AgentStatus{ID: app.Main, Model: "mock/model-1", ContextTokens: 850}

// subagentRowsModel lists main and agents under the subagent row line.
func subagentRowsModel(t *testing.T, width int, line config.Line, agents ...app.AgentStatus) (*model, *fakeController) {
	t.Helper()
	opts := testOptions()
	opts.Rows.Subagent = line
	m, c := newTestModelWith(t, width, 20, opts)
	c.agents = append([]app.AgentStatus{mainAgent}, agents...)
	for _, a := range agents {
		m.viewOf(a.ID).busy = a.State == tool.TaskRunning
	}
	send(m, event.TasksChanged{})
	return m, c
}

// lastRows is the screen's last n rows.
func lastRows(m *model, n int) []string {
	s := screen(m)
	return s[len(s)-n:]
}

func lineOf(left []string, right ...string) config.Line {
	return config.Line{Left: left, Right: right, Separator: " · "}
}

func TestAgentRowsAreAbsentWithoutASubagent(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, config.DefaultRows().Subagent)
	assert.Equal(t, 20-chromeRows-m.composer.height(), m.transcriptHeight())
	assert.Equal(t, statusText(m), screen(m)[len(screen(m))-1])
	assert.NotContains(t, strings.Join(screen(m), "\n"), "main ·")
}

func TestAgentRowsFollowTheStatusLine(t *testing.T) {
	m, _ := subagentRowsModel(t, 70, config.DefaultRows().Subagent, explorer("t1"))

	assert.Equal(t, 20-chromeRows-m.composer.height()-2, m.transcriptHeight())
	assert.Equal(t, []string{
		"  ● main",
		"  ○ explorer › Find the config loader",
	}, lastRows(m, 2))
	assert.Equal(t, statusText(m), screen(m)[len(screen(m))-3])
}

func TestDefaultAgentRowsShowEachSubagentsOwnShells(t *testing.T) {
	m, c := subagentRowsModel(t, 80, config.DefaultRows().Subagent, explorer("t1"), explorer("t2"), explorer("t3"))
	c.status.Shells = 7
	c.status.ShellsByOwner = map[string]int{app.Main: 4, "t1": 1, "t2": 2}
	send(m, event.TasksChanged{})

	rows := lastRows(m, 4)
	assert.Equal(t, "  ● main", rows[0])
	assert.True(t, strings.HasSuffix(rows[1], "1 shell"), rows[1])
	assert.True(t, strings.HasSuffix(rows[2], "2 shells"), rows[2])
	assert.NotContains(t, rows[3], "shell")
	assert.NotContains(t, statusText(m), "4 shells", "the default status line does not show the open view's count")
	assert.Contains(t, statusText(m), "7 shells · plan")
}

func TestCustomAgentRowsCanPlaceOrOmitShells(t *testing.T) {
	for _, tc := range []struct {
		name string
		line config.Line
		want string
	}{
		{"placed on the left", lineOf([]string{"$id( has $shells)"}), "  ○ t1 has 1 shell"},
		{"omitted", lineOf([]string{"$id"}), "  ○ t1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, c := subagentRowsModel(t, 60, tc.line, explorer("t1"), explorer("t2"))
			c.status.Shells = 1
			c.status.ShellsByOwner = map[string]int{"t1": 1}
			send(m, event.TasksChanged{})

			assert.Equal(t, []string{"  ● main", tc.want, "  ○ t2"}, lastRows(m, 3))
		})
	}
}

func TestAgentRowsMarkTheShownView(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent"}), explorer("t1"))

	display(m, "t1")
	assert.Equal(t, []string{"  ○ main", "  ● explorer › Find the config loader"}, lastRows(m, 2))
}

func TestAgentRowsDropAnEndedSubagentUnlessShown(t *testing.T) {
	m, c := subagentRowsModel(t, 60, lineOf([]string{"$agent"}), explorer("t1"))
	ended := explorer("t1")
	ended.State = "completed"
	c.agents[1] = ended
	send(m, sub("t1", event.TurnEnd{}))
	send(m, event.TasksChanged{})
	assert.Equal(t, statusText(m), screen(m)[len(screen(m))-1], "no rows")

	display(m, "t1")
	assert.Equal(t, []string{"  ○ main", "  ● explorer › Find the config loader"}, lastRows(m, 2))

	display(m, app.Main)
	assert.Equal(t, statusText(m), screen(m)[len(screen(m))-1])
}

func TestAgentSegment(t *testing.T) {
	for _, tc := range []struct {
		name string
		e    entry
		want string
		ok   bool
	}{
		{"described", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "explorer", Description: "Find it"}}, "explorer › Find it", true},
		{"undescribed", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "explorer"}}, "explorer", true},
		{"multiline description", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "x", Description: "a\n  b"}}, "x › a b", true},
		{"control sequences", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "x\x1b[31m", Description: "a\x1b]52;c;aGk=\x07 \x1b[2Jb"}}, "x › a b", true},
		{"exactly 36", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "x", Description: strings.Repeat("a", 36)}}, "x › " + strings.Repeat("a", 36), true},
		{"cut at a word", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "x", Description: "Find every place the configuration loader is called"}}, "x › Find every place the configuration…", true},
		{"cut on a space", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "x", Description: strings.Repeat("a", 35) + " bbb"}}, "x › " + strings.Repeat("a", 35) + "…", true},
		{"cut without a word boundary", entry{AgentStatus: app.AgentStatus{ID: "t1", Agent: "x", Description: strings.Repeat("a", 40)}}, "x › " + strings.Repeat("a", 35) + "…", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := subagentSegments["agent"](tc.e, testThemes.dark)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.ok, ok)
		})
	}
}

func TestTokensSegment(t *testing.T) {
	for tokens, want := range map[int]string{850: "850 tokens", 999: "999 tokens", 1000: "1.0k tokens", 22_100: "22.1k tokens", 999_949: "999.9k tokens", 999_950: "1.0m tokens", 1_200_000: "1.2m tokens"} {
		got, ok := subagentSegments["tokens"](entry{AgentStatus: app.AgentStatus{ContextTokens: tokens}}, testThemes.dark)
		assert.True(t, ok)
		assert.Equal(t, want, got)
	}
	_, ok := subagentSegments["tokens"](entry{}, testThemes.dark)
	assert.False(t, ok, "unknown")
}

func TestModelSegmentMatchesTheStatusLine(t *testing.T) {
	got, ok := subagentSegments["model"](entry{AgentStatus: app.AgentStatus{Model: "mock/gpt-5.6"}}, testThemes.dark)
	assert.True(t, ok)
	assert.Equal(t, modelID("mock/gpt-5.6"), got)
	_, ok = subagentSegments["model"](entry{}, testThemes.dark)
	assert.False(t, ok)
}

func TestEffortContextToolsAndCostSegments(t *testing.T) {
	th := testThemes.dark
	full := entry{AgentStatus: app.AgentStatus{Effort: "high", ContextTokens: 18_000, ContextWindow: 100_000, ToolCalls: 12, Cost: 0.424}}
	for name, want := range map[string]string{"effort": "high", "context": "18.0%", "tools": "12 tools", "cost": "$0.42"} {
		got, ok := subagentSegments[name](full, th)
		assert.True(t, ok, name)
		assert.Equal(t, want, ansi.Strip(got), name)
		_, ok = subagentSegments[name](entry{}, th)
		assert.False(t, ok, "%s absent when empty", name)
	}
	got, _ := subagentSegments["tools"](entry{AgentStatus: app.AgentStatus{ToolCalls: 1}}, th)
	assert.Equal(t, "1 tool", got)
}

func TestCursorRowKeepsTheAccentAfterAWarningContext(t *testing.T) {
	warn := explorer("t1")
	warn.ContextWindow, warn.ContextTokens, warn.CompactAt = 100, 95, 100
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"$context", "$id"}), warn)
	press(m, down)
	press(m, down)
	require.Equal(t, "t1", m.rows.focus.id)

	row := m.agentRows(10)[1]
	accent, warning := fg(m.th.accent), fg(m.th.warning)
	assert.Equal(t, accent.Render(cursorMark+"○ ")+warning.Render("95.0%")+accent.Render(" · ")+accent.Render("t1"), row)
	assert.Equal(t, "❭ ○ 95.0% · t1", ansi.Strip(row))
}

func TestAgentRowDrawsFormatEntries(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"$state( $id)", "$tokens"}, "(at $model)"), explorer("t1"))
	assert.Equal(t, []string{"  ● main", "  ○ running t1 · 22.1k tokens" + strings.Repeat(" ", 19) + "at gpt-5.6"}, lastRows(m, 2))
}

func TestCursorRowPaintsLiteralText(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"at $id"}), explorer("t1"))
	press(m, down)
	press(m, down)
	require.Equal(t, "t1", m.rows.focus.id)

	accent := fg(m.th.accent)
	assert.Equal(t, accent.Render(cursorMark+"○ ")+accent.Render("at ")+accent.Render("t1"), m.agentRows(10)[1])
}

func TestCursorPaintsTheMainRow(t *testing.T) {
	m, _ := focused(t, explorer("t1"))
	require.Equal(t, app.Main, m.rows.focus.id)

	row := m.agentRows(10)[0]
	accent := fg(m.th.accent)
	assert.Equal(t, accent.Render(cursorMark+"● ")+accent.Render("main"), row)
	assert.Equal(t, "❭ ● main", ansi.Strip(row))
}

func TestStateAndIDSegments(t *testing.T) {
	state := subagentSegments["state"]
	got, ok := state(entry{AgentStatus: app.AgentStatus{ID: "t1", State: "failed"}}, testThemes.dark)
	assert.True(t, ok)
	assert.Equal(t, "failed", got)
	_, ok = state(entry{AgentStatus: app.AgentStatus{ID: "t1"}}, testThemes.dark)
	assert.False(t, ok)

	got, ok = subagentSegments["id"](entry{AgentStatus: app.AgentStatus{ID: "t1"}}, testThemes.dark)
	assert.True(t, ok)
	assert.Equal(t, "t1", got)
}

func TestElapsedAndActivitySegmentsFollowTheirSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := subagentRowsModel(t, 60, lineOf([]string{"$state", "$elapsed", "$activity", "$id"}), explorer("t1"))
		assert.Equal(t, []string{"  ● main", "  ○ running · t1"}, lastRows(m, 2))

		send(m, sub("t1", event.TurnStart{Prompt: "dig"}), sub("t1", event.ToolStart{CallID: "a", Title: "Read a.go"}), sub("t1", event.ToolBegan{CallID: "a", At: time.Now()}))
		time.Sleep(hintDelay - time.Millisecond)
		m.arrange()
		assert.Equal(t, []string{"  ● main", "  ○ running · 1s · t1"}, lastRows(m, 2), "no activity before hintDelay")

		time.Sleep(72*time.Second - (hintDelay - time.Millisecond))
		m.arrange()
		assert.Equal(t, []string{"  ● main", "  ○ running · 1m 12s · Read a.go · t1"}, lastRows(m, 2))

		send(m, sub("t1", event.ToolEnd{CallID: "a"}), event.TurnStart{Prompt: "go"})
		time.Sleep(3 * time.Second)
		m.arrange()
		assert.Equal(t, []string{"  ● main", "  ○ running · 1m 15s · t1"}, lastRows(m, 2))
	})
}

func TestActivitySegment(t *testing.T) {
	for _, tc := range []struct {
		name  string
		title string
		want  string
		ok    bool
	}{
		{"empty", "", "", false},
		{"multiline", "Grep foo\nbar", "Grep foo bar", true},
		{"control characters", "Grep foo\x00bar", "Grep foobar", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := subagentSegments["activity"](entry{activity: tc.title}, testThemes.dark)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.ok, ok)
		})
	}
}

func TestMultilineActivityStaysOnOneAgentRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		line config.Line
	}{
		{"left", lineOf([]string{"$activity"})},
		{"right", lineOf(nil, "$activity")},
		{"group", lineOf([]string{"$agent", "( $activity)"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := subagentRowsModel(t, 60, tc.line, explorer("t1"))
			send(m, sub("t1", event.ToolStart{CallID: "a", Title: "Grep foo\nbar"}), sub("t1", event.ToolBegan{CallID: "a", At: time.Now().Add(-hintDelay)}))

			r := m.agentRow(m.entries()[1])
			assert.NotContains(t, r, "\n")
			assert.Contains(t, r, "Grep foo bar")
			assert.Equal(t, 2, m.geo.agents)
			assert.Len(t, screen(m), m.height)
			assert.Contains(t, lastRows(m, 2)[1], "Grep foo bar")
		})
	}
}

func TestActivityIsTheLatestCallThatIsDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := subagentRowsModel(t, 60, lineOf([]string{"$activity"}), explorer("t1"))
		now := time.Now()
		send(m, sub("t1", event.TurnStart{Prompt: "dig"}),
			sub("t1", event.ToolStart{CallID: "a", Title: "Bash long"}), sub("t1", event.ToolBegan{CallID: "a", At: now.Add(-time.Minute)}),
			sub("t1", event.ToolStart{CallID: "b", Title: "Read short"}), sub("t1", event.ToolBegan{CallID: "b", At: now}))
		m.arrange()
		assert.Equal(t, []string{"  ● main", "  ○ Bash long"}, lastRows(m, 2), "the long call shows past a newer short one")

		send(m, sub("t1", event.ToolEnd{CallID: "a"}))
		m.arrange()
		assert.Equal(t, []string{"  ● main", "  ○"}, lastRows(m, 2), "nothing shows until the remaining call is due")
		assert.True(t, m.entryTicks(), "without $elapsed the ticks still reach the moment it is due")

		time.Sleep(hintDelay)
		m.arrange()
		assert.Equal(t, []string{"  ● main", "  ○ Read short"}, lastRows(m, 2))
	})
}

func TestMainRowIgnoresTheSubagentRow(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent", "$tokens"}, "$model"), explorer("t1"))
	assert.Equal(t, "  ● main", m.agentRow(m.entries()[0]))

	send(m, event.TurnStart{Prompt: "go"})
	assert.Equal(t, "  ● main", m.agentRow(m.entries()[0]))
}

func TestCustomMainRowFitsWithItsOwnSeparator(t *testing.T) {
	opts := testOptions()
	opts.Rows.Main = config.Line{
		Left: []string{"$agent( $effort)", "$tokens", "$context"}, Right: []string{"$shells", "$model"}, Separator: " / ",
	}
	m, c := newTestModelWith(t, 60, 20, opts)
	c.agents = []app.AgentStatus{mainAgent, explorer("t1")}
	c.agents[0].Effort = "high"
	c.status.ShellsByOwner = map[string]int{app.Main: 2}
	m.viewOf("t1").busy = true
	send(m, event.TasksChanged{})

	assert.Equal(t, "  ● main high / 850 tokens"+strings.Repeat(" ", 14)+"2 shells / model-1", lastRows(m, 2)[0])
	m.Update(tea.WindowSizeMsg{Width: 24, Height: 20})
	assert.Equal(t, "  ● main high  model-1", lastRows(m, 2)[0])
}

func TestCustomMainRowUsesMainStatsWhileViewingAChild(t *testing.T) {
	opts := testOptions()
	opts.Rows.Main = lineOf([]string{"$agent", "$model( $effort)", "$tokens", "$context", "$tools", "$cost", "$shells"})
	m, c := newTestModelWith(t, 100, 20, opts)
	c.agents = []app.AgentStatus{mainAgent, explorer("t1")}
	c.agents[0].Effort, c.agents[0].ContextWindow = "high", 5000
	c.agents[0].ToolCalls, c.agents[0].Cost = 12, 0.42
	c.agents[1].Effort, c.agents[1].ContextWindow = "low", 100_000
	c.agents[1].ToolCalls, c.agents[1].Cost = 8, 0.19
	c.status.Shells = 7
	c.status.ShellsByOwner = map[string]int{app.Main: 2, "t1": 5}
	send(m, event.TasksChanged{})
	assert.Zero(t, m.geo.agents, "a custom layout does not add a main row by itself")

	display(m, "t1")
	assert.Contains(t, statusText(m), "gpt-5.6 low · 22.1%")
	assert.Equal(t, "  ○ main · model-1 high · 850 tokens · 17.0% · 12 tools · $0.42 · 2 shells", lastRows(m, 2)[0])
	press(m, down)
	assert.Equal(t, "❭ ○ main · model-1 high · 850 tokens · 17.0% · 12 tools · $0.42 · 2 shells", lastRows(m, 2)[0])
	press(m, enter)
	assert.Equal(t, app.Main, m.shown)
	assert.Zero(t, m.geo.agents)
}

func TestMainRowClockAndActivityWhileViewingAnIdleChild(t *testing.T) {
	for _, tc := range []struct {
		segment, before, after string
	}{
		{"elapsed", "  ○ main · 1s", "  ○ main · 2s"},
		{"activity", "  ○ main", "  ○ main · Read main.go"},
	} {
		t.Run(tc.segment, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts := testOptions()
				opts.Rows.Main = lineOf([]string{"$agent", "($" + tc.segment + ")"})
				opts.Rows.Subagent = lineOf([]string{"$agent"})
				m, c := newTestModelWith(t, 60, 20, opts)
				c.agents = []app.AgentStatus{mainAgent, explorer("t1")}
				send(m, sub("t1", event.TurnStart{Prompt: "dig"}), event.TasksChanged{})
				assert.False(t, m.entryTicks(), "the main layout does not clock the child")
				send(m, sub("t1", event.TurnEnd{}))
				display(m, "t1")
				assert.False(t, m.tickWanted())

				send(m, event.TurnStart{Prompt: "go"}, event.ToolStart{CallID: "a", Title: "Read main.go"}, event.ToolBegan{CallID: "a", At: time.Now()})
				assert.True(t, m.spinning, "the main row starts ticks behind an idle view")
				time.Sleep(hintDelay - time.Millisecond)
				m.arrange()
				assert.Equal(t, tc.before, lastRows(m, 2)[0])
				time.Sleep(time.Millisecond)
				m.arrange()
				assert.Equal(t, tc.after, lastRows(m, 2)[0])

				send(m, event.ToolEnd{CallID: "a"}, event.TurnEnd{})
				assert.Equal(t, "  ○ main", lastRows(m, 2)[0])
				_, cmd := m.Update(m.spinner.Tick())
				assert.Nil(t, cmd)
			})
		})
	}
}

func TestAgentRowsShrinkToTheHeightThatIsLeft(t *testing.T) {
	var agents []app.AgentStatus
	for _, id := range []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"} {
		agents = append(agents, explorer(id))
	}
	// short is a screen with room for free agent row lines under the working row.
	short := func(free int) *model {
		opts := testOptions()
		opts.Rows.Subagent = lineOf([]string{"$id"})
		probe, _ := newTestModelWith(t, 40, 20, opts)
		height := chromeRows + probe.composer.height() + busyRows + free
		m, c := newTestModelWith(t, 40, height, opts)
		c.agents = append([]app.AgentStatus{mainAgent}, agents...)
		for _, a := range agents {
			m.viewOf(a.ID).busy = true
		}
		send(m, event.TasksChanged{}, event.TurnStart{Prompt: "go"})
		require.Len(t, screen(m), height)
		return m
	}

	m := short(4)
	assert.Equal(t, []string{"  ● main", "  ○ t1", "  ○ t2", "  ↓ 5 more"}, lastRows(m, 4))
	assert.Contains(t, screen(m)[len(screen(m))-5], "plan", "the status line")

	display(m, "t6")
	assert.Len(t, screen(m), m.height)
	assert.Equal(t, []string{"  ↑ 5 more", "  ○ t5", "  ● t6", "  ↓ 1 more"}, lastRows(m, 4))

	m = short(0)
	assert.Zero(t, m.geo.agents)
	assert.Contains(t, screen(m)[len(screen(m))-1], "plan", "the status line")

	m = short(1)
	assert.Zero(t, m.geo.agents, "one line holds no entry with its more row")

	m = short(2)
	assert.Equal(t, []string{"  ● main", "  ↓ 7 more"}, lastRows(m, 2))

	m = short(20)
	assert.Equal(t, maxAgentRows+1, m.geo.agents)
}

func TestAgentRowsTakeSpaceOnlyFromTheTranscript(t *testing.T) {
	var agents []app.AgentStatus
	for _, id := range []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"} {
		agents = append(agents, explorer(id))
	}
	build := func(height int, agents []app.AgentStatus, events ...event.Event) *model {
		opts := testOptions()
		opts.Rows.Subagent = lineOf([]string{"$id"})
		m, c := newTestModelWith(t, 40, height, opts)
		c.agents = append([]app.AgentStatus{mainAgent}, agents...)
		for _, a := range agents {
			m.viewOf(a.ID).busy = true
		}
		send(m, append([]event.Event{event.TasksChanged{}}, events...)...)
		require.Len(t, screen(m), height)
		return m
	}
	approval := event.ApprovalRequested{Token: 1, CallID: "c1", Title: "Write a.go"}
	queued := event.QueueChanged{Pending: []event.Queued{{Text: "first"}, {Text: "second"}}}
	for _, height := range []int{12, 16, 20} {
		for name, events := range map[string][]event.Event{"dialog": {approval}, "queued rows": {event.TurnStart{Prompt: "go"}, queued}} {
			t.Run(fmt.Sprintf("%s at %d", name, height), func(t *testing.T) {
				without := build(height, nil, events...)
				with := build(height, agents, events...)

				assert.Equal(t, without.prompt, with.prompt)
				assert.Equal(t, without.pending, with.pending)
				assert.Equal(t, without.geo.transcript, with.geo.transcript+with.geo.agents, "the rows used only what the transcript had")
				assert.LessOrEqual(t, with.geo.agents, without.geo.transcript)
			})
		}
	}
}

func TestAgentRowsWindowFollowsTheShownRow(t *testing.T) {
	var agents []app.AgentStatus
	for _, id := range []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"} {
		agents = append(agents, explorer(id))
	}
	m, _ := subagentRowsModel(t, 40, lineOf([]string{"$id"}), agents...)

	assert.Equal(t, []string{"  ● main", "  ○ t1", "  ○ t2", "  ○ t3", "  ○ t4", "  ↓ 3 more"}, lastRows(m, 6))

	display(m, "t7")
	assert.Equal(t, []string{"  ↑ 3 more", "  ○ t3", "  ○ t4", "  ○ t5", "  ○ t6", "  ● t7"}, lastRows(m, 6))
}

func TestAgentRowsWindowFollowsTheCursor(t *testing.T) {
	var agents []app.AgentStatus
	for _, id := range []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"} {
		agents = append(agents, explorer(id))
	}
	m, _ := subagentRowsModel(t, 40, lineOf([]string{"$id"}), agents...)
	press(m, down)
	for range 4 {
		press(m, down)
	}

	assert.Equal(t, "t4", m.rows.focus.id)
	assert.Equal(t, []string{"  ● main", "  ○ t1", "  ○ t2", "  ○ t3", "❭ ○ t4", "  ↓ 3 more"}, lastRows(m, 6))
}

func TestAgentRowsWindowScrollsOnlyAtItsEdges(t *testing.T) {
	var agents []app.AgentStatus
	for _, id := range []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"} {
		agents = append(agents, explorer(id))
	}
	m, _ := subagentRowsModel(t, 40, lineOf([]string{"$id"}), agents...)
	press(m, down)
	for range 4 {
		press(m, down)
	}
	require.Equal(t, "t4", m.rows.focus.id)
	require.Zero(t, m.rows.agentFrom)

	press(m, down)
	assert.Equal(t, 1, m.rows.agentFrom, "past the bottom scrolls by one")
	press(m, down)
	assert.Equal(t, 2, m.rows.agentFrom)
	press(m, up)
	press(m, up)
	assert.Equal(t, 2, m.rows.agentFrom, "within the window stays")
	assert.Equal(t, []string{"  ↑ 2 more", "  ○ t2", "  ○ t3", "❭ ○ t4", "  ○ t5", "  ○ t6", "  ↓ 1 more"}, lastRows(m, 7))
}

func TestAgentRowFitsTheWidth(t *testing.T) {
	for _, tc := range []struct {
		name  string
		width int
		line  config.Line
		want  []string
	}{
		{"drops left segments from the right end", 40, lineOf([]string{"$agent", "$model", "$tokens"}), []string{"  ● main", "  ○ explorer › Find the config loader"}},
		{"keeps what fits", 60, lineOf([]string{"$agent", "$model", "$tokens"}), []string{"  ● main", "  ○ explorer › Find the config loader · gpt-5.6"}},
		{"fits the default identity", 40, config.DefaultRows().Subagent, []string{"  ● main", "  ○ explorer › Find the config loader"}},
		{"shortens the default identity", minWidth, config.DefaultRows().Subagent, []string{"  ● main", "  ○ explorer › Find…"}},
		{"aligns the right segments", 60, lineOf([]string{"$agent"}, "$model"), []string{"  ● main", "  ○ explorer › Find the config loader" + strings.Repeat(" ", 14) + "gpt-5.6"}},
		{"shortens the agent to keep the outer pair", 28, lineOf([]string{"$agent", "$tokens"}, "$model"), []string{"  ● main", "  ○ explorer › Fi… gpt-5.6"}},
		{"drops a right entry whole and keeps identity", 20, lineOf([]string{"$agent"}, "$model", "$tokens"), []string{"  ● main", "  ○ explorer › Find…"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := subagentRowsModel(t, tc.width, tc.line, explorer("t1"))
			got := lastRows(m, 2)
			assert.Equal(t, tc.want, got)
			for _, r := range got {
				assert.LessOrEqual(t, lipgloss.Width(r), tc.width)
			}
		})
	}
}

func TestAgentRowShortensActivityBeforeDroppingItsEntry(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent", "(read: $activity)"}), explorer("t1"))
	send(m, sub("t1", event.ToolStart{CallID: "a", Title: "Read all loader files"}), sub("t1", event.ToolBegan{CallID: "a", At: time.Now().Add(-hintDelay)}))
	assert.Equal(t, "  ○ explorer › Find the config loader · read: Read all load…", ansi.Strip(m.agentRows(10)[1]))

	m.Update(tea.WindowSizeMsg{Width: 52, Height: 20})
	assert.Equal(t, "  ○ explorer › Find the config loader", ansi.Strip(m.agentRows(10)[1]))
}

func TestAgentRowKeepsActivityAtItsFloorWhenIdentityShrinksFurther(t *testing.T) {
	m, _ := subagentRowsModel(t, 25, lineOf([]string{"$agent ($activity)"}), explorer("t1"))
	send(m, sub("t1", event.ToolStart{CallID: "a", Title: "Read all loader files"}), sub("t1", event.ToolBegan{CallID: "a", At: time.Now().Add(-hintDelay)}))
	assert.Equal(t, "  ○ explore… Read all lo…", ansi.Strip(m.agentRows(10)[1]))
}

func TestDefaultFootersShrinkAndGrowLikeAFreshScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const wide, height = 96, 20
		const activity = "Read config and workflow source files"
		now := time.Now()
		build := func(width int) *model {
			m, c := subagentRowsModel(t, width, config.DefaultRows().Subagent, explorer("t1"))
			c.agents[0].Effort = "low"
			c.status.Branch = strings.Repeat("界", 12)
			c.status.Shells, c.status.ShellsByOwner = 2, map[string]int{"t1": 2}
			run, _ := workflowFixture(now)
			c.workflows = []app.WorkflowStatus{run}
			send(m, sub("t1", event.TurnStart{Prompt: "dig"}), sub("t1", event.ToolStart{CallID: "a", Title: activity}),
				sub("t1", event.ToolBegan{CallID: "a", At: now.Add(-hintDelay)}), event.TasksChanged{})
			return m
		}
		m := build(wide)
		check := func(width int) {
			m.Update(tea.WindowSizeMsg{Width: width, Height: height})
			got := lastRows(m, 4)
			assert.Equal(t, lastRows(build(width), 4), got, "width %d", width)
			for _, row := range got {
				assert.LessOrEqual(t, lipgloss.Width(row), width)
			}
			assert.Contains(t, got[0], "plan", "width %d", width)
			assert.Contains(t, got[2], "explor", "width %d", width)
			assert.Contains(t, got[3], "workflow › a", "width %d", width)
		}
		for width := wide; width >= minWidth; width-- {
			check(width)
		}
		for width := minWidth; width <= wide; width++ {
			check(width)
		}
		rows := lastRows(m, 4)
		assert.Contains(t, rows[0], "model-1 low")
		assert.Contains(t, rows[2], activity)
		assert.True(t, strings.HasSuffix(rows[2], "2 shells · 0s"), rows[2])
	})
}

// focused has the rows focused with the cursor on main.
func focused(t *testing.T, agents ...app.AgentStatus) (*model, *fakeController) {
	t.Helper()
	m, c := subagentRowsModel(t, 60, lineOf([]string{"$agent"}), agents...)
	press(m, down)
	require.True(t, m.rows.focus.on)
	return m, c
}

var keyX = tea.KeyPressMsg{Code: 'x', Text: "x"}

func TestDownAtTheBottomEntersTheRowsAtMain(t *testing.T) {
	m, _ := focused(t, explorer("t1"))
	assert.Equal(t, app.Main, m.rows.focus.id)
	assert.Equal(t, []string{"❭ ● main", "  ○ explorer › Find the config loader"}, lastRows(m, 2))
}

func TestDownDoesNotEnterWhileItCanStillMove(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent"}), explorer("t1"))
	typeText(m, "a\nb")
	press(m, up)
	press(m, down)
	assert.False(t, m.rows.focus.on, "it moved down a line")
	press(m, down)
	assert.True(t, m.rows.focus.on)
}

func TestDownDoesNotEnterWhileANewerHistoryEntryExists(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent"}), explorer("t1"))
	m.composer.setHistory([]string{"old"})
	press(m, up)
	require.Equal(t, "old", m.composer.value())
	press(m, down)
	assert.False(t, m.rows.focus.on, "it went to the newer entry")
	assert.Empty(t, m.composer.value())
	press(m, down)
	assert.True(t, m.rows.focus.on)
}

func TestDownDoesNotEnterWithoutRows(t *testing.T) {
	m, _ := subagentRowsModel(t, 60, config.DefaultRows().Subagent)
	press(m, down)
	assert.False(t, m.rows.focus.on)
}

func TestAgentRowsCannotTakeFocusWhenTheTerminalIsShort(t *testing.T) {
	for _, shrinkFocused := range []bool{false, true} {
		t.Run(fmt.Sprintf("shrink focused %t", shrinkFocused), func(t *testing.T) {
			var m *model
			var c *fakeController
			if shrinkFocused {
				m, c = focused(t, explorer("t1"))
				press(m, down)
				require.Equal(t, "t1", m.rows.focus.id)
				m.Update(tea.WindowSizeMsg{Width: 60, Height: chromeRows + m.composer.height()})
			} else {
				opts := testOptions()
				m, c = newTestModelWith(t, 60, chromeRows+1, opts)
				c.agents = []app.AgentStatus{mainAgent, explorer("t1")}
				m.viewOf("t1").busy = true
				send(m, event.TasksChanged{})
			}
			require.Zero(t, m.geo.agents)
			assert.False(t, m.rows.focus.on)

			press(m, down)
			press(m, down)
			press(m, keyX)
			assert.False(t, m.rows.focus.on)
			assert.Equal(t, "x", m.composer.value(), "hidden rows do not take typing")
			assert.Empty(t, c.calls, "hidden rows cannot stop an agent")
			assert.Empty(t, c.stops)
			assert.Equal(t, app.Main, m.shown)

			m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
			require.Positive(t, m.geo.agents)
			assert.False(t, m.rows.focus.on, "resizing does not restore hidden focus")
			press(m, down)
			assert.Equal(t, app.Main, m.rows.focus.id)
			press(m, down)
			assert.Equal(t, "t1", m.rows.focus.id)
			press(m, enter)
			assert.Equal(t, "t1", m.shown)
			assert.True(t, m.rows.focus.on)
		})
	}
}

func TestFocusedKeysMoveAndClamp(t *testing.T) {
	m, _ := focused(t, explorer("t1"))

	press(m, down)
	assert.Equal(t, "t1", m.rows.focus.id)
	press(m, down)
	assert.Equal(t, "t1", m.rows.focus.id, "stops at the last entry")
	press(m, up)
	assert.Equal(t, app.Main, m.rows.focus.id)
	assert.True(t, m.rows.focus.on)
	press(m, up)
	assert.False(t, m.rows.focus.on, "up on the first entry leaves")
}

func TestFocusedSubmitShowsTheEntry(t *testing.T) {
	m, c := focused(t, explorer("t1"))
	press(m, down)

	press(m, enter)

	assert.Equal(t, "t1", m.shown)
	assert.True(t, m.rows.focus.on)
	assert.Equal(t, "t1", m.rows.focus.id)
	assert.Empty(t, c.submitted)
	assert.Equal(t, []string{"  ○ main", "❭ ● explorer › Find the config loader"}, lastRows(m, 2))
}

func TestFocusEndsWhenEnterOnMainDropsTheRows(t *testing.T) {
	m, c := focused(t, explorer("t1"))
	display(m, "t1")
	ended := explorer("t1")
	ended.State = "completed"
	c.agents[1] = ended
	send(m, sub("t1", event.TurnEnd{}))
	send(m, event.TasksChanged{})
	require.True(t, m.rows.focus.on)
	require.Equal(t, app.Main, m.rows.focus.id)

	press(m, enter)

	assert.Equal(t, app.Main, m.shown)
	assert.False(t, m.rows.focus.on)
}

func TestFocusedStopInterruptsABusyRowThatIsNotShown(t *testing.T) {
	m, c := focused(t, explorer("t1"))
	press(m, down)

	press(m, keyX)

	assert.Equal(t, []string{"interrupt"}, c.calls)
	assert.Equal(t, []string{"t1"}, c.sessions)
	assert.True(t, m.rows.focus.on)
	assert.Equal(t, "t1", m.rows.focus.id)
}

func TestFocusedStopOnMainAndOnTheShownRowTypes(t *testing.T) {
	m, c := focused(t, explorer("t1"))
	press(m, keyX)
	assert.Equal(t, "x", m.composer.value())
	assert.False(t, m.rows.focus.on)
	assert.Empty(t, c.calls)

	m, c = focused(t, explorer("t1"))
	display(m, "t1")
	press(m, down)
	require.Equal(t, "t1", m.rows.focus.id)
	press(m, keyX)
	assert.Equal(t, "x", m.composer.value())
	assert.False(t, m.rows.focus.on)
	assert.Empty(t, c.calls)
}

func TestFocusedEscapeLeavesWithoutInterrupting(t *testing.T) {
	m, c := focused(t, explorer("t1"))
	press(m, escape)
	assert.False(t, m.rows.focus.on)
	assert.Empty(t, c.calls)
}

func TestFocusedOtherKeyLeavesAndTypes(t *testing.T) {
	m, _ := focused(t, explorer("t1"))
	press(m, tea.KeyPressMsg{Code: 'h', Text: "h"})
	assert.False(t, m.rows.focus.on)
	assert.Equal(t, "h", m.composer.value())
}

func TestFocusClearsWhenADialogOpens(t *testing.T) {
	m, _ := focused(t, explorer("t1"))
	send(m, event.ApprovalRequested{Token: 1, CallID: "c1", Title: "Write a.go"})
	assert.False(t, m.rows.focus.on)
}

func TestFocusClearsOnSessionChanged(t *testing.T) {
	m, _ := focused(t, explorer("t1"))
	send(m, event.SessionChanged{SessionID: "s2"})
	assert.False(t, m.rows.focus.on)
}

func TestFocusClearsWhenTheRowsVanish(t *testing.T) {
	m, c := focused(t, explorer("t1"))
	c.agents = c.agents[:1]
	send(m, event.TasksChanged{})
	assert.False(t, m.rows.focus.on)
}

func TestFocusMovesToTheNearestEntryWhenItsOwnVanishes(t *testing.T) {
	m, _ := focused(t, explorer("t1"), explorer("t2"), explorer("t3"))
	press(m, down)
	press(m, down)
	require.Equal(t, "t2", m.rows.focus.id)

	send(m, sub("t2", event.TurnEnd{}))
	send(m, event.TasksChanged{})

	assert.True(t, m.rows.focus.on)
	assert.Equal(t, "t3", m.rows.focus.id)
	assert.Equal(t, 2, m.rows.focus.at)
}

func TestElapsedKeepsTheTickRunningInAnIdleView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent", "$elapsed"}), explorer("t1"))
		send(m, sub("t1", event.TurnStart{Prompt: "dig"}))

		_, cmd := m.Update(m.spinner.Tick())
		assert.NotNil(t, cmd, "a busy entry shows a clock")

		send(m, sub("t1", event.TurnEnd{}))
		_, cmd = m.Update(m.spinner.Tick())
		assert.Nil(t, cmd)
	})
}

func TestMainsTurnDoesNotKeepTheTickRunningBehindAnIdleView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent", "$elapsed"}), explorer("t1"))
		send(m, sub("t1", event.TurnEnd{}))
		display(m, "t1")
		send(m, event.TurnStart{Prompt: "go"})

		_, cmd := m.Update(m.spinner.Tick())
		assert.Nil(t, cmd, "main's row shows no clock")
	})
}

func TestWithoutElapsedAnIdleViewDoesNotTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent"}), explorer("t1"))
		send(m, sub("t1", event.TurnStart{Prompt: "dig"}))

		_, cmd := m.Update(m.spinner.Tick())
		assert.Nil(t, cmd)
	})
}

func TestElapsedStartsTheTickWhenAClockAppears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := subagentRowsModel(t, 60, lineOf([]string{"$agent", "($elapsed)"}), explorer("t1"))

		cmd := m.applyBatch(eventsMsg{sub("t1", event.TurnStart{Prompt: "dig"})})

		assert.NotNil(t, cmd)
		assert.True(t, m.tickWanted())
	})
}

// workflowRows lists run w1 in the rows below main and one explorer.
func workflowRows(t *testing.T) (*model, *fakeController) {
	t.Helper()
	m, c := subagentRowsModel(t, 100, lineOf([]string{"$agent"}), explorer("t1"))
	status, agents := workflowFixture(time.Now())
	c.workflows = []app.WorkflowStatus{status}
	c.runs = map[string]fakeRun{"w1": {status: status, agents: agents}}
	send(m, event.TasksChanged{})
	return m, c
}

func TestAWorkflowRowDrawsAloneWithoutAMainRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 100)

		assert.Equal(t, 1, m.geo.agents)
		assert.Equal(t, "  ○ workflow › audit route handlers · Review            ▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱ · 1/4 · 1 failed · 2m 10s", lastRows(m, 1)[0])
		assert.NotContains(t, strings.Join(screen(m), "\n"), "main")
	})
}

func TestWorkflowRowsFollowTheAgentEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowRows(t)

		rows := lastRows(m, 3)
		assert.Equal(t, "  ● main", rows[0])
		assert.Equal(t, "  ○ explorer › Find the config loader", rows[1])
		assert.True(t, strings.HasPrefix(rows[2], "  ○ workflow › audit route handlers · Review  "), rows[2])
	})
}

func TestFocusMovesAcrossAgentsAndWorkflows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowRows(t)
		press(m, down)
		require.Equal(t, app.Main, m.rows.focus.id)

		press(m, down)
		press(m, down)
		assert.Equal(t, "w1", m.rows.focus.id)
		assert.True(t, strings.HasPrefix(lastRows(m, 1)[0], "❭ ○ workflow › "))

		press(m, down)
		assert.Equal(t, "w1", m.rows.focus.id, "the last row stays")
		press(m, up)
		assert.Equal(t, "t1", m.rows.focus.id)
	})
}

func TestEnterOnAWorkflowRowOpensItsDialog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowRows(t)
		press(m, down)
		press(m, down)
		press(m, down)

		press(m, enter)

		require.NotNil(t, workflowOf(m))
		assert.Equal(t, "w1", workflowOf(m).id)
		assert.False(t, m.rows.focus.on)
		assert.Equal(t, app.Main, m.shown)
	})
}

func TestStopKeyOnAWorkflowRowStopsTheTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowRows(t)
		press(m, down)
		press(m, down)
		press(m, down)

		press(m, keyX)

		assert.Equal(t, []string{"w1"}, c.stops)
		assert.Zero(t, c.interrupts)
		assert.True(t, m.rows.focus.on, "the cursor stays")
	})
}

func TestStopKeyOnAWorkflowRowShowsAFailedStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowRows(t)
		c.stopErr = errors.New("task is gone")
		press(m, down)
		press(m, down)
		press(m, down)

		press(m, keyX)

		assert.Equal(t, []string{"w1"}, c.stops)
		assert.Contains(t, strings.Join(screen(m), "\n"), "task is gone")
	})
}

func TestAWorkflowRowLeavesWhenTheWorkflowIsNoLongerRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowRows(t)
		press(m, down)
		press(m, down)
		press(m, down)
		require.Equal(t, "w1", m.rows.focus.id)

		c.workflows = nil
		send(m, event.TasksChanged{})

		assert.Equal(t, 2, m.geo.agents)
		assert.NotContains(t, strings.Join(screen(m), "\n"), "workflow ›")
		assert.Equal(t, "t1", m.rows.focus.id, "the cursor moves to the nearest row")
	})
}

func TestARunningWorkflowKeepsTheClockTicking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 100)
		assert.True(t, m.tickWanted())

		c.workflows = nil
		send(m, event.TasksChanged{})

		assert.False(t, m.tickWanted())
	})
}

func TestWorkflowRowsWindowWithTheAgentEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowRows(t)
		for _, id := range []string{"w2", "w3", "w4", "w5"} {
			status, _ := workflowFixture(time.Now())
			status.ID = id
			c.workflows = append(c.workflows, status)
		}
		send(m, event.TasksChanged{})

		rows := lastRows(m, 6)
		assert.Equal(t, "  ↓ 2 more", rows[5])
		press(m, down)
		for range 6 {
			press(m, down)
		}
		assert.Equal(t, "w5", m.rows.focus.id)
		assert.Equal(t, "  ↑ 2 more", lastRows(m, 6)[0])
		assert.True(t, strings.HasPrefix(lastRows(m, 1)[0], "❭ ○ workflow › "))
	})
}
