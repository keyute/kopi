package tui

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"charm.land/bubbles/v2/spinner"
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

func workflowOf(m *model) *workflowDialog { return promptOf[*workflowDialog](m) }

func TestProgressBar(t *testing.T) {
	th := mocha()
	cells := func(parts ...string) string { return strings.Join(parts, "") }
	for _, tc := range []struct {
		name string
		s    app.WorkflowStatus
		want string
	}{
		{"no agents", app.WorkflowStatus{}, fg(th.dim).Render(strings.Repeat("▱", 16))},
		{
			"mixed",
			app.WorkflowStatus{Done: 5, Failed: 1, Running: 1, Queued: 2},
			cells(fg(th.success).Render(strings.Repeat("▰", 8)), fg(th.error).Render("▰▰"), fg(th.accent).Render("▰▰"), fg(th.dim).Render(strings.Repeat("▱", 4))),
		},
		{
			"more calls than cells",
			app.WorkflowStatus{Done: 20, Running: 12},
			cells(fg(th.success).Render(strings.Repeat("▰", 10)), fg(th.accent).Render(strings.Repeat("▰", 6))),
		},
		{"all done", app.WorkflowStatus{Done: 3}, fg(th.success).Render(strings.Repeat("▰", 16))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, progressBar(tc.s, th))
		})
	}
}

func TestWorkflowCounts(t *testing.T) {
	assert.Equal(t, "0/0", workflowCounts(app.WorkflowStatus{}))
	assert.Equal(t, "5/9", workflowCounts(app.WorkflowStatus{Done: 5, Running: 1, Queued: 3}))
	assert.Equal(t, "5/9 · 1 failed", workflowCounts(app.WorkflowStatus{Done: 5, Failed: 1, Running: 1, Queued: 2}))
}

// agentOf is workflow call n, with a session id when it has started.
func agentOf(n int, id, agent, label, phase string, state tool.TaskStatus) app.WorkflowAgent {
	return app.WorkflowAgent{
		AgentStatus: app.AgentStatus{ID: id, Agent: agent, Description: label, State: state},
		N:           n, Phase: phase,
	}
}

// workflowFixture is a run w1 started 130s ago with a finished explorer, a
// running reviewer, a failed one and a queued one, as the Controller would
// describe it.
func workflowFixture(now time.Time) (app.WorkflowStatus, []app.WorkflowAgent) {
	done := agentOf(1, "s1", "explorer", "list route files", "Survey", tool.TaskCompleted)
	done.Started, done.Ended, done.ContextTokens, done.ToolCalls = now.Add(-100*time.Second), now.Add(-60*time.Second), 12_300, 2
	running := agentOf(2, "s2", "reviewer", "users.ts", "Review", tool.TaskRunning)
	running.Started, running.ContextTokens, running.ContextWindow, running.Model, running.ToolCalls = now.Add(-48*time.Second), 18_200, 100_000, "mock/rev-1", 1
	failed := agentOf(3, "s3", "reviewer", "pay.ts", "Review", tool.TaskFailed)
	failed.Started, failed.Ended, failed.ContextTokens, failed.Reason = now.Add(-100*time.Second), now.Add(-37*time.Second), 9_000, "boom"
	queued := agentOf(4, "", "reviewer", "auth.ts", "Review", app.WorkflowQueued)
	status := app.WorkflowStatus{
		ID: "w1", Description: "audit route handlers", State: tool.TaskRunning, Started: now.Add(-130 * time.Second),
		Done: 1, Failed: 1, Running: 1, Queued: 1, Phase: "Review",
	}
	return status, []app.WorkflowAgent{done, running, failed, queued}
}

// workflowModel has run w1 running, listed in the rows and known to the dialog.
func workflowModel(t *testing.T, width int) (*model, *fakeController) {
	t.Helper()
	m, c := newTestModel(t, width, 30)
	status, agents := workflowFixture(time.Now())
	c.workflows = []app.WorkflowStatus{status}
	c.runs = map[string]fakeRun{"w1": {status: status, agents: agents, history: map[int][]event.Event{
		1: {event.TurnStart{Prompt: "list them"}},
		3: {event.TurnStart{Prompt: "check pay.ts"}},
	}}}
	c.agents = []app.AgentStatus{mainAgent}
	send(m, event.TasksChanged{})
	return m, c
}

// openFromRow opens the dialog the way a human does: down into the rows, Enter.
func openFromRow(t *testing.T, m *model) *workflowDialog {
	t.Helper()
	press(m, down)
	press(m, enter)
	w := workflowOf(m)
	require.NotNil(t, w)
	return w
}

// workflowBox is the screen from the dialog's top rule to its bottom one.
func workflowBox(t *testing.T, m *model) []string {
	t.Helper()
	s := screen(m)
	rule := strings.Repeat("─", m.width)
	top := -1
	for i, r := range s {
		if r != rule {
			continue
		}
		if top < 0 {
			top = i
			continue
		}
		return s[top : i+1]
	}
	require.Fail(t, "no dialog on screen")
	return nil
}

// setRun replaces run w1 as the Controller reports it and announces the change.
func setRun(m *model, c *fakeController, change func(*fakeRun)) {
	run := c.runs["w1"]
	change(&run)
	c.runs["w1"] = run
	send(m, event.TasksChanged{})
}

// flush is left and right with the gap between them, the two columns every
// right side ends with trimmed from the screen.
func flush(left, right string, width int) string {
	return left + strings.Repeat(" ", width-lipgloss.Width(left)-lipgloss.Width(right)-2) + right
}

func TestWorkflowRowFitsEntriesFromTheCentreAndKeepsTheDescription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const clock = "2m 10s"
		const failures = "1 failed · " + clock
		const counts = "5/9 · " + failures
		const right = "▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱ · " + counts
		const left = "  ○ workflow › audit route handlers"
		const phase = " · Review"
		m, c := workflowModel(t, 120)
		c.workflows[0].Done, c.workflows[0].Queued = 5, 2
		send(m, event.TasksChanged{})
		for _, tc := range []struct {
			name  string
			width int
			want  string
		}{
			{"the whole row fits", 120, flush(left+phase, right, 120)},
			{"as wide as the whole row", 89, flush(left+phase, right, 89)},
			{"the bar goes", 88, flush(left+phase, counts, 88)},
			{"the progress count goes", 69, flush(left+phase, failures, 69)},
			{"the phase goes before failures", 63, flush(left, failures, 63)},
			{"the failure count goes", 53, flush(left, clock, 53)},
			{"the description shrinks", 43, flush("  ○ workflow › audit route handle…", clock, 43)},
			{"the description reaches the floor", 36, flush("  ○ workflow › audit route…", clock, 36)},
			{"the description shrinks past the floor", 26, flush("  ○ workflow › a…", clock, 26)},
			{"elapsed goes to leave room for identity", minWidth, "  ○ workflow › audi…"},
		} {
			m.Update(tea.WindowSizeMsg{Width: tc.width, Height: 30})
			assert.Equal(t, tc.want, lastRows(m, 1)[0], tc.name)
		}
	})
}

func TestWorkflowRowDescriptionEdgeCases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 120)
		c.workflows[0].Done, c.workflows[0].Queued = 5, 2
		set := func(desc string, line config.Line, width int) string {
			c.workflows[0].Description = desc
			m.rows.workflowLayout = newRowLayout(line)
			send(m, event.TasksChanged{})
			m.Update(tea.WindowSizeMsg{Width: width, Height: 30})
			return lastRows(m, 1)[0]
		}

		for width := 79; width <= 82; width++ {
			assert.Contains(t, set("監査ルートハンドラーを確認する", config.DefaultRows().Workflow, width), " · Review", "width %d", width)
		}
		assert.Equal(t, "  ○ workflow › 監査ルートハンドラーを確認する · Review 5/9 · 1 failed · 2m 10s", set("監査ルートハンドラーを確認する", config.DefaultRows().Workflow, 80))

		assert.Equal(t, "  ○ workflow › audit route handlers · w1", set("audit route handlers", lineOf([]string{"workflow › $description", "$id"}), 40))

		const long = "audit route handlers and the payment module"
		assert.Equal(t, "  ○ audit route handlers and the paymen…", set(long, lineOf([]string{"$description", "$description"}), 40))
		assert.Equal(t, "  ○ audit route hand…/audit route hand…", set(long, lineOf([]string{"$description/$description"}), 40))
		assert.Equal(t, "  ○ (audit route han… / audit route han…)", set(long, lineOf([]string{`(\($description / $description\))`}), 41))
		assert.Equal(t, "  ○ audit route h… audit route h…", set(long, lineOf([]string{"$description"}, "$description"), 35))
		assert.Equal(t, "  ○  audit route handlers and t…", set(long, lineOf(nil, "$description", "$description"), 34))
		assert.Equal(t, "  ○ 監査ルートハンドラーを確…", set("監査ルートハンドラーを確認する", lineOf([]string{"$description", "$description"}), 30))
		assert.Equal(t, "  ○  audit route …", set(long, lineOf(nil, "$description"), 20))
		assert.Equal(t, "  ○ 123456789012345678👩\u200d💻/123456789012345678👩\u200d💻",
			set("123456789012345678👩", lineOf([]string{"$description\u200d💻/$description\u200d💻", "$bar"}), 45))
		const cluster = "a\U0001F3FB"
		for width := minWidth; width <= minWidth+4; width++ {
			gotCluster := set(strings.Repeat(cluster, 30), lineOf([]string{"$description"}), width)
			assert.Contains(t, gotCluster, strings.Repeat(cluster, 5))
			assert.Empty(t, strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(gotCluster, "  ○ "), "…"), cluster, ""))
			assert.LessOrEqual(t, lipgloss.Width(gotCluster), width)
		}

		got := set(long, lineOf(nil, "$description", "$elapsed"), 30)
		assert.Equal(t, "  ○  audit route h… · 2m 10s", got)
	})
}

func TestWorkflowRowFollowsItsLayout(t *testing.T) {
	const bar = "▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱"
	for _, tc := range []struct {
		name string
		line config.Line
		edit func(*app.WorkflowStatus)
		want string
	}{
		{"left only", lineOf([]string{"workflow › $description", "$id"}), nil, "  ○ workflow › audit route handlers · w1"},
		{"both sides", lineOf([]string{"$phase"}, "$progress", "$elapsed"), nil, flush("  ○ Review", "1/4 · 2m 10s", 80)},
		{"failed and phase absent", lineOf([]string{"$description", "$phase"}, "$failed", "$progress"), func(w *app.WorkflowStatus) { w.Failed, w.Phase = 0, "" }, flush("  ○ audit route handlers", "1/3", 80)},
		{"bar and counts together", lineOf([]string{"$id"}, "$bar  $progress"), nil, flush("  ○ w1", bar+"  1/4", 80)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, c := workflowModel(t, 80)
				m.rows.workflowLayout = newRowLayout(tc.line)
				if tc.edit != nil {
					tc.edit(&c.workflows[0])
				}
				send(m, event.TasksChanged{})
				assert.Equal(t, tc.want, lastRows(m, 1)[0])
			})
		})
	}
}

func TestWorkflowRowKeepsTheBarsColoursOnTheCursor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 100)
		m.rows.workflowLayout = newRowLayout(lineOf([]string{"$description"}, "$bar"))
		press(m, down)
		press(m, down)
		require.Equal(t, "w1", m.rows.focus.id)

		w := m.workflows[0]
		row := m.workflowRow(w)
		assert.Contains(t, row, progressBar(w, m.th), "the bar keeps its own colours")
		assert.Contains(t, row, fg(m.th.accent).Render("audit route handlers"), "the text takes the accent")
	})
}

func TestWorkflowDialogGroupsAgentsByPhase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 52)
		// A call with no phase lists first, before any heading.
		setRun(m, c, func(r *fakeRun) {
			r.agents = append(r.agents, agentOf(5, "s5", "", "", "", tool.TaskCompleted))
			r.status.Done++
		})
		openFromRow(t, m)
		rule := strings.Repeat("─", 52)

		assert.Equal(t, []string{
			rule,
			"  Workflow › audit route handlers",
			"  ▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱  2/5 · 1 failed · 2m 10s",
			"",
			"❭ • agent #5",
			"  Survey · 1/1",
			flush("    • explorer › list route files", "2 tools · 40s", 52),
			"  Review · 0/3",
			flush("    "+spinnerFrame(time.Now())+" reviewer › users.ts", "1 tool · 48s", 52),
			flush("    • failed reviewer › pay.ts", "1m 3s", 52),
			"    • queued reviewer › auth.ts",
			"",
			"  enter to view · esc to close",
			rule,
		}, workflowBox(t, m))
	})
}

func TestWorkflowDialogUsesItsOwnSidesAndSeparator(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 88)
		footer := lastRows(m, 1)[0]
		m.rows.workflowAgentLayout = newRowLayout(config.Line{
			Left:  []string{"$description", "$agent", "$model( $effort)"},
			Right: []string{"$tokens", "$context", "$cost", "($state)"}, Separator: " / ",
		})
		setRun(m, c, func(r *fakeRun) {
			r.agents[1].Effort, r.agents[1].Cost = "high", 0.42
			r.agents[3].Description = ""
			r.agents = append(r.agents, agentOf(5, "", "explorer", "staged", "Review", tool.TaskStopped))
		})
		assert.Equal(t, footer, lastRows(m, 1)[0])
		w := openFromRow(t, m)
		row := func(n int) string { return strings.TrimRight(ansi.Strip(w.cache[n].row.text), " ") }
		assert.Equal(t, flush("    "+m.spinnerFrame()+" users.ts / reviewer / rev-1 high", "18.2k tokens / 18.2% / $0.42 / running", 88), row(2))
		assert.Equal(t, flush("    • reviewer #4", "queued", 88), row(4), "description stays absent without a label")
		for n, state := range map[int]string{1: "completed", 2: "running", 3: "failed", 4: "queued", 5: "stopped"} {
			assert.True(t, strings.HasSuffix(row(n), state), row(n))
			assert.Equal(t, 1, strings.Count(row(n), state), row(n))
		}
	})
}

func TestWorkflowDialogShowsActivityWhenDueAndUsesSnapshotToolCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 80)
		w := openFromRow(t, m)
		running := func() string { return strings.TrimRight(ansi.Strip(w.cache[2].row.text), " ") }
		now := time.Now()
		send(m, sub("s2", event.ToolStart{CallID: "a", Title: "Read users.ts"}), sub("s2", event.ToolBegan{CallID: "a", At: now}))
		reads := c.workflowReads
		time.Sleep(hintDelay - time.Millisecond)
		m.Update(tea.FocusMsg{})
		assert.NotContains(t, running(), "Read users.ts")
		time.Sleep(time.Millisecond)
		m.Update(tea.FocusMsg{})
		assert.Equal(t, flush("    "+m.spinnerFrame()+" reviewer › users.ts · Read users.ts", "1 tool · 50s", 80), running())
		assert.Equal(t, reads, c.workflowReads, "passing the delay needs no new snapshot")

		run := c.runs["w1"]
		run.agents[1].ToolCalls++
		c.runs["w1"] = run
		send(m, sub("s2", event.ToolEnd{CallID: "a"}))
		assert.Equal(t, flush("    "+m.spinnerFrame()+" reviewer › users.ts", "2 tools · 50s", 80), running())

		setRun(m, c, func(r *fakeRun) {
			r.agents[1].State, r.agents[1].Ended = tool.TaskCompleted, time.Now()
		})
		ended := running()
		assert.Equal(t, flush("    • reviewer › users.ts", "2 tools · 50s", 80), ended)
		time.Sleep(time.Minute)
		m.arrange()
		assert.Equal(t, ended, running())
	})
}

func TestWorkflowDialogCopiesTheFullAgentRow(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		width       int
		state       tool.TaskStatus
		elapsed     time.Duration
		tools       int
		show, copy  string
	}{
		{"wide label", "Review", 40, tool.TaskCompleted, 40 * time.Second, 2, flush("❭   • 審査 › 資料", "2 tools · 40s", 40), "審査 › 資料 2 tools · 40s"},
		{"narrow failed", "Review", minWidth, tool.TaskFailed, 63 * time.Second, 1, "❭   • failed 審査", "failed 審査"},
		{"narrow stopped", "Review", minWidth, tool.TaskStopped, 63 * time.Second, 1, "❭   • stopped 審査", "stopped 審査"},
		{"no metadata", "", minWidth, tool.TaskCompleted, 0, 0, "❭ • 審査 › 資料", "審査 › 資料"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, c := workflowModel(t, tc.width)
			setRun(m, c, func(r *fakeRun) {
				a := agentOf(1, "s1", "審査", "資料", tc.phase, tc.state)
				if tc.elapsed > 0 {
					a.Ended = time.Now()
					a.Started = a.Ended.Add(-tc.elapsed)
				}
				a.ToolCalls = tc.tools
				r.agents = []app.WorkflowAgent{a}
			})
			openFromRow(t, m)

			y := rowOf(t, m, tc.show)
			assertCopied(t, m, dragRow(m, 0, tc.width, y), tc.copy)
		})
	}
}

func TestWorkflowDialogHeaderCombinesWhenTheDescriptionFloorFits(t *testing.T) {
	th := mocha()
	w := workflowDialog{d: &dialog{}, th: th, width: 81, run: app.WorkflowStatus{
		Description: "audit route handlers", State: tool.TaskStopped, Done: 1, Failed: 1, Running: 1, Queued: 1,
	}}
	elapsed := 59*time.Minute + 59*time.Second
	w.header(elapsed)
	require.Len(t, w.d.head, 1)
	text := fg(th.text)
	progress := progressBar(w.run, th) + "  " + text.Render("1/4 · 1 failed") + text.Render(" · ") + fg(th.warning).Render("stopped") + text.Render(" · ") + text.Render("59m 59s")
	row := w.d.lines(w.width, 20, 5, th)[1]
	assert.Equal(t, "  "+text.Bold(true).Render("Workflow › audit route…")+"  "+progress, row.text)
	assert.Equal(t, 79, lipgloss.Width(row.text))
	s := selection{anchor: point{0, 0}, head: point{0, w.width}}
	assert.Equal(t, "Workflow › audit route… ▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱  1/4 · 1 failed · stopped · 59m 59s", s.text([]line{row}))

	w.width--
	w.header(elapsed)
	require.Len(t, w.d.head, 2)
	assert.Equal(t, []string{"  " + text.Bold(true).Render("Workflow › audit route handlers"), "  " + progress}, texts(w.d.head))
}

func TestWorkflowDialogStackedHeaderKeepsCountsAndOutcome(t *testing.T) {
	const counts = "  1/4 · 1 failed"
	for _, tc := range []struct {
		width int
		state tool.TaskStatus
		want  string
	}{
		{20, tool.TaskStopped, counts},
		{24, tool.TaskFailed, counts},
		{24, tool.TaskRunning, counts},
		{32, tool.TaskRunning, counts + " · 2m 10s"},
		{32, tool.TaskFailed, counts + " · failed"},
		{32, tool.TaskStopped, counts + " · stopped"},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.width, tc.state), func(t *testing.T) {
			run, _ := workflowFixture(time.Unix(0, 0))
			run.State = tc.state
			if tc.state != tool.TaskRunning {
				run.Ended = run.Started.Add(130 * time.Second)
			}
			w := workflowDialog{d: &dialog{}, th: mocha(), width: tc.width, run: run}
			w.header(130 * time.Second)
			require.Len(t, w.d.head, 2)
			assert.Equal(t, tc.want, ansi.Strip(w.d.head[1].text))
		})
	}
}

func TestWorkflowDialogStackedHeaderBarStaysPutAtClockRollover(t *testing.T) {
	const bar = "▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱  "
	run, _ := workflowFixture(time.Unix(0, 0))
	for _, tc := range []struct {
		width  int
		prefix string
	}{{45, ""}, {46, bar}} {
		w := workflowDialog{d: &dialog{}, th: mocha(), width: tc.width, run: run}
		w.header(59 * time.Second)
		require.Len(t, w.d.head, 2)
		assert.Equal(t, "  "+tc.prefix+"1/4 · 1 failed · 59s", ansi.Strip(w.d.head[1].text))
		w.header(time.Minute)
		require.Len(t, w.d.head, 2)
		assert.Equal(t, "  "+tc.prefix+"1/4 · 1 failed · 1m 0s", ansi.Strip(w.d.head[1].text))
	}
}

func TestWorkflowDialogPhaseHeadingKeepsMultiDigitCounts(t *testing.T) {
	w := workflowDialog{th: mocha(), width: minWidth}
	row := w.heading(strings.Repeat("監査", 10), 12, 123)
	assert.Equal(t, "  監査監… · 12/123", ansi.Strip(row))
	assert.LessOrEqual(t, lipgloss.Width(row), 18)
}

func TestWorkflowDialogHeaderResizesAndKeepsTheAgentVisible(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 100)
		openFromRow(t, m)
		press(m, down)
		press(m, down)
		box := workflowBox(t, m)
		const title, progress = "  Workflow › audit route handlers", "▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱  1/4 · 1 failed · 2m 10s"
		assert.Equal(t, title+strings.Repeat(" ", 98-lipgloss.Width(title+progress))+progress, box[1])
		assert.Empty(t, box[2], "only one header row")

		m.Update(tea.WindowSizeMsg{Width: 52, Height: 30})
		assert.Equal(t, []string{title, "  " + progress, ""}, workflowBox(t, m)[1:4])
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
		assert.Equal(t, box, workflowBox(t, m))

		for _, width := range []int{100, 52} {
			m.Update(tea.WindowSizeMsg{Width: width, Height: 4})
			box := workflowBox(t, m)
			require.Len(t, box, 4)
			assert.Contains(t, box[2], "❭   • failed reviewer › pay.ts", "the selected agent stays between the rules")
		}
	})
}

func TestWorkflowDialogHeaderKeepsItsHeightAsTimeAndFailureChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 81)
		setRun(m, c, func(r *fakeRun) {
			r.status.Started = time.Now().Add(-59 * time.Second)
			r.status.Failed, r.status.Queued = 0, 2
		})
		openFromRow(t, m)
		check := func(desc, suffix string) {
			box := workflowBox(t, m)
			assert.True(t, strings.HasPrefix(box[1], "  Workflow › "+desc+"  "), "%q", box[1])
			assert.True(t, strings.HasSuffix(box[1], suffix), "%q", box[1])
			assert.Equal(t, 79, lipgloss.Width(box[1]))
			assert.Empty(t, box[2], "the header still takes one row")
		}
		check("audit route handlers", "1/4 · 59s")
		time.Sleep(time.Second)
		m.Update(tea.FocusMsg{})
		check("audit route handlers", "1/4 · 1m 0s")
		setRun(m, c, func(r *fakeRun) {
			r.status.Failed, r.status.Queued = 1, 1
			r.status.State, r.status.Ended = tool.TaskFailed, time.Now()
		})
		check("audit route ha…", "1/4 · 1 failed · failed · 1m 0s")
	})
}

func TestWorkflowDialogWithNoAgentsOnlyNamesClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 52)
		setRun(m, c, func(r *fakeRun) {
			r.agents = nil
			r.status.Done, r.status.Failed, r.status.Running, r.status.Queued = 0, 0, 0, 0
		})
		openFromRow(t, m)

		box := workflowBox(t, m)
		assert.Equal(t, "  esc to close", box[len(box)-2])
		assert.Contains(t, box[2], "2m 10s")

		time.Sleep(time.Second)
		m.Update(tea.FocusMsg{})
		assert.Contains(t, workflowBox(t, m)[2], "2m 11s", "the header advances without any running agents")
	})
}

func TestWorkflowDialogBulletsFollowTheState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 52)
		w := openFromRow(t, m)
		th := m.th
		for i, want := range []string{
			fg(th.success).Render("•"), fg(th.muted).Render(spinnerFrame(time.Now())), fg(th.error).Render("•"), fg(th.dim).Render("•"),
		} {
			assert.Contains(t, w.d.options[i].drawn[len(w.d.options[i].drawn)-1].text, "    "+want+" ", "option %d", i)
		}
	})
}

func TestWorkflowDialogHeaderNamesAnEndedRunAndStopsCounting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 54)
		openFromRow(t, m)
		end := time.Now().Add(-10 * time.Second)

		setRun(m, c, func(r *fakeRun) {
			r.status.State, r.status.Ended = tool.TaskFailed, end
		})

		box := workflowBox(t, m)
		assert.Equal(t, "  ▰▰▰▰▰▰▰▰▰▰▰▰▱▱▱▱  1/4 · 1 failed · failed · 2m 0s", box[2])
		time.Sleep(time.Minute)
		m.arrange()
		assert.Equal(t, box[2], workflowBox(t, m)[2], "the end fixes the time")
	})
}

func TestWorkflowDialogHeaderColoursHowTheRunEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 52)
		w := openFromRow(t, m)
		th := m.th
		for state, colour := range map[tool.TaskStatus]lipgloss.Style{tool.TaskStopped: fg(th.warning), tool.TaskFailed: fg(th.error)} {
			setRun(m, c, func(r *fakeRun) { r.status.State, r.status.Ended = state, time.Now() })
			workflowBox(t, m)
			assert.Contains(t, w.head[1].text, colour.Render(string(state)))
		}
	})
}

func TestWorkflowDialogRunningTimesAdvanceEachSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 52)
		openFromRow(t, m)
		assert.Contains(t, workflowBox(t, m)[7], "1 tool · 48s")

		time.Sleep(3 * time.Second)
		m.arrange()

		box := workflowBox(t, m)
		assert.Contains(t, box[7], "1 tool · 51s")
		assert.Contains(t, box[2], "2m 13s")
		assert.Contains(t, box[5], "2 tools · 40s", "an ended agent's time is fixed")
	})
}

func TestWorkflowDialogElapsedSecondsFollowEachStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 52)
		setRun(m, c, func(r *fakeRun) {
			r.status.Started = r.status.Started.Add(250 * time.Millisecond)
			r.agents[1].Started = r.agents[1].Started.Add(500 * time.Millisecond)
		})
		w := openFromRow(t, m)
		frame := spinnerFrame(time.Now())
		settled := &w.cache[1].row.spans[0]
		running := &w.cache[2].row.spans[0]
		check := func(header, agent string) {
			box := workflowBox(t, m)
			assert.Contains(t, box[2], " · "+header)
			assert.Contains(t, box[7], frame+" reviewer › users.ts")
			assert.Contains(t, box[7], "1 tool · "+agent)
			assert.Same(t, settled, &w.cache[1].row.spans[0])
		}
		check("2m 9s", "47s")

		time.Sleep(249 * time.Millisecond)
		m.Update(tea.FocusMsg{})
		check("2m 9s", "47s")
		time.Sleep(time.Millisecond)
		m.Update(tea.FocusMsg{})
		check("2m 10s", "47s")
		assert.Same(t, running, &w.cache[2].row.spans[0], "only the header's elapsed second changed")

		time.Sleep(250 * time.Millisecond)
		m.Update(tea.FocusMsg{})
		check("2m 10s", "48s")
	})
}

func TestWorkflowDialogRedrawsARunningAgentOnANewFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 52)
		openFromRow(t, m)
		first := workflowBox(t, m)
		require.Contains(t, first[7], spinnerFrame(time.Now()))
		reads := c.workflowReads

		time.Sleep(spinner.MiniDot.FPS)
		m.Update(tea.FocusMsg{})
		assert.Equal(t, first, workflowBox(t, m), "an unrelated update keeps the animation frame")

		tick(m)
		next := workflowBox(t, m)
		assert.Contains(t, next[7], spinnerFrame(time.Now()))
		assert.NotEqual(t, first[7], next[7], "the frame advances inside the second")
		assert.Equal(t, first[:7], next[:7])
		assert.Equal(t, first[8:], next[8:], "the other rows stand")
		assert.Equal(t, reads, c.workflowReads)
	})
}

func TestWorkflowDialogEnterWatchesARunningAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 60)
		send(m, sub("s2", event.TurnStart{Prompt: "review users.ts"}))
		w := openFromRow(t, m)
		press(m, down)

		press(m, enter)

		assert.True(t, w.watching)
		assert.Equal(t, "s2", m.shown)
		assert.Contains(t, body(m), "❯ review users.ts")
		assert.Equal(t, []string{"  watching reviewer › users.ts", "", "  esc to go back"}, workflowBoxFoot(t, m))
	})
}

func TestWorkflowDialogWatchTitleDoesNotDependOnConfiguredEntries(t *testing.T) {
	m, c := workflowModel(t, 60)
	m.rows.workflowAgentLayout = newRowLayout(lineOf([]string{"$description"}))
	setRun(m, c, func(r *fakeRun) { r.agents[1].Description = "" })
	w := openFromRow(t, m)
	press(m, down)
	assert.Empty(t, w.cache[2].row.spans, "the absent description draws no text after the marker")
	press(m, enter)
	assert.Equal(t, "  watching reviewer #2", workflowBoxFoot(t, m)[0])
}

func TestWorkflowDialogWatchNoteKeepsOneRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 30)
		send(m, sub("s2", event.TurnStart{Prompt: "review"}))
		setRun(m, c, func(r *fakeRun) { r.agents[1].Description = strings.Repeat("long ", 20) })
		openFromRow(t, m)
		press(m, down)

		press(m, enter)

		foot := workflowBoxFoot(t, m)
		require.Len(t, foot, 3)
		assert.Contains(t, foot[0], "watching")
		assert.Contains(t, foot[0], "…")
	})
}

// workflowBoxFoot is the note, the blank row and the key hint of the watch bar.
func workflowBoxFoot(t *testing.T, m *model) []string {
	t.Helper()
	box := workflowBox(t, m)
	return box[1 : len(box)-1]
}

func TestWorkflowDialogEnterRestoresAnEndedAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 60)
		w := openFromRow(t, m)
		press(m, down)
		press(m, down)

		press(m, enter)

		assert.True(t, w.watching)
		assert.Equal(t, "s3", m.shown)
		assert.Contains(t, body(m), "❯ check pay.ts")
		assert.True(t, m.views["s3"].closed)
	})
}

func TestWorkflowDialogEnterOnAnAgentWithoutASessionFlashesWhy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		setRun(m, c, func(r *fakeRun) {
			r.agents = append(r.agents, agentOf(5, "", "reviewer", "x.ts", "Review", tool.TaskFailed))
			r.agents[4].Reason = "no slot"
		})
		w := openFromRow(t, m)
		press(m, down)
		press(m, down)
		press(m, down)

		press(m, enter)
		assert.Contains(t, strings.Join(strings.Fields(strings.Join(workflowBox(t, m), "\n")), " "), "not started yet", "the notice wraps in the hint row")
		press(m, down)
		press(m, enter)
		assert.Contains(t, strings.Join(workflowBox(t, m), "\n"), "no slot")
		assert.False(t, w.watching)
		assert.Equal(t, app.Main, m.shown)
	})
}

func TestWorkflowDialogEnterOnACallStoppedWhileQueuedSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		setRun(m, c, func(r *fakeRun) {
			r.agents = append(r.agents, agentOf(5, "", "reviewer", "x.ts", "Review", tool.TaskStopped))
		})
		openFromRow(t, m)
		for range 4 {
			press(m, down)
		}

		press(m, enter)

		assert.Contains(t, strings.Join(workflowBox(t, m), "\n"), "stopped before it started")
	})
}

func TestWorkflowDialogStaysInTheListWhenTheHistoryCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		setRun(m, c, func(r *fakeRun) { r.historyErr = fmt.Errorf("failed to read: %w", tool.ErrUnknownTask) })
		w := openFromRow(t, m)

		press(m, enter)

		assert.False(t, w.watching)
		assert.Equal(t, app.Main, m.shown)
		assert.Contains(t, body(m)[len(body(m))-1], "failed to read")
	})
}

func TestWorkflowDialogDismissWhileWatchingReturnsToTheListOnTheSameAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 60)
		send(m, sub("s2", event.TurnStart{Prompt: "review"}))
		w := openFromRow(t, m)
		press(m, down)
		press(m, enter)
		require.Equal(t, "s2", m.shown)

		press(m, escape)

		assert.False(t, w.watching)
		assert.Equal(t, app.Main, m.shown)
		assert.Equal(t, 2, m.rows.workflowSel[w.id])
		assert.Contains(t, strings.Join(workflowBox(t, m), "\n"), "❭   "+spinnerFrame(time.Now())+" reviewer › users.ts")
		assert.Contains(t, m.views, "s2", "a running agent's view stays")

		press(m, down)
		press(m, enter)
		require.Equal(t, "s3", m.shown)
		press(m, escape)
		assert.NotContains(t, m.views, "s3", "a closed view goes when it is left")
		press(m, escape)
		assert.Nil(t, workflowOf(m))
	})
}

func TestWorkflowDialogDefersRefreshWhileWatching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		w := openFromRow(t, m)
		press(m, down)
		press(m, enter)
		require.True(t, w.watching)
		reads := c.workflowReads

		setRun(m, c, func(r *fakeRun) { r.agents[1].Description = "updated" })
		send(m, sub("s2", ok("a", "x")), sub("s2", event.TurnEnd{}))
		workflowBox(t, m)
		assert.Equal(t, reads, c.workflowReads)

		press(m, escape)
		assert.Contains(t, strings.Join(workflowBox(t, m), "\n"), "reviewer › updated")
		assert.Equal(t, reads+1, c.workflowReads)
	})
}

func TestWorkflowDialogWatchingReturnsToTheViewShownBefore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		c.agents = append(c.agents, app.AgentStatus{ID: "t1", Agent: "explore"})
		send(m, event.TasksChanged{}, sub("t1", event.TurnStart{Prompt: "dig"}), sub("s2", event.TurnStart{Prompt: "review"}))
		display(m, "t1")
		press(m, down)
		press(m, down)
		press(m, down)
		press(m, enter)
		require.NotNil(t, workflowOf(m))
		press(m, down)

		press(m, enter)
		assert.Equal(t, "s2", m.shown)
		press(m, escape)

		assert.Equal(t, "t1", m.shown)
	})
}

func TestWorkflowDialogWatchingSwallowsKeysAndKeepsTheFolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		send(m, sub("s2", event.TurnStart{Prompt: "review"}), sub("s2", start("a")), sub("s2", ok("a", "3 lines")),
			sub("s2", start("b")), sub("s2", ok("b", "4 lines")), sub("s2", event.TextDelta{Text: "Done."}))
		openFromRow(t, m)
		press(m, down)
		press(m, enter)
		before := strings.Join(body(m), "\n")

		for _, k := range []tea.KeyPressMsg{digit('1'), keyX, enter, ctrlEnter, up, down, ctrlD, ctrlB, shiftTab, {Code: 'a', Text: "a"}} {
			press(m, k)
		}
		m.Update(tea.PasteMsg{Content: "pasted"})

		assert.Empty(t, m.composer.value())
		assert.Empty(t, c.calls, "nothing reaches the agent")
		assert.Empty(t, c.submitted)
		assert.Empty(t, c.sentNow)
		assert.Zero(t, c.interrupts)
		assert.Zero(t, c.takes)
		assert.Zero(t, c.toggles)
		assert.Empty(t, c.agentStops)
		assert.Equal(t, "s2", m.shown)
		assert.Equal(t, before, strings.Join(body(m), "\n"))

		press(m, ctrlO)
		assert.NotEqual(t, before, strings.Join(body(m), "\n"), "expand-all opens the folds")
	})
}

func TestWorkflowDialogStopKeyStopsOnlyAQueuedOrRunningAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		openFromRow(t, m)
		hint := func() string { box := workflowBox(t, m); return box[len(box)-2] }

		press(m, keyX)
		assert.Empty(t, c.agentStops, "a completed agent is not stopped")
		assert.NotContains(t, hint(), "stop agent")

		press(m, down)
		assert.Contains(t, hint(), "x to stop agent")
		press(m, keyX)
		press(m, down)
		press(m, keyX)
		assert.Equal(t, []string{"w1#2"}, c.agentStops, "a failed agent is not stopped")
		press(m, down)
		press(m, keyX)
		assert.Equal(t, []string{"w1#2", "w1#4"}, c.agentStops)
		assert.Zero(t, c.interrupts)
		assert.Empty(t, c.stops)
	})
}

func TestWorkflowDialogReopensOnTheAgentLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 60)
		openFromRow(t, m)
		press(m, down)
		press(m, down)
		press(m, escape)
		require.Nil(t, workflowOf(m))

		w := openFromRow(t, m)

		assert.Equal(t, 3, m.rows.workflowSel[w.id])
		assert.Equal(t, 2, w.d.sel)
	})
}

func TestWorkflowDialogTasksChangedReadsAgainAndKeepsTheSelectedAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		w := openFromRow(t, m)
		press(m, down)
		press(m, down)
		reads := c.workflowReads
		m.arrange()
		assert.Equal(t, reads, c.workflowReads, "a frame reads nothing")

		// A new call with no phase lists first, so every index moves.
		setRun(m, c, func(r *fakeRun) {
			r.agents = append(r.agents, agentOf(5, "s5", "reviewer", "new", "", tool.TaskRunning))
			r.agents[2].State = tool.TaskCompleted
		})
		assert.Equal(t, reads+1, c.workflowReads, "one read for the change")
		m.arrange()
		assert.Equal(t, reads+1, c.workflowReads, "and none for the frames after it")
		assert.Equal(t, 3, m.rows.workflowSel[w.id])
		assert.Equal(t, 3, w.d.sel)
		assert.Contains(t, strings.Join(workflowBox(t, m), "\n"), "❭   • reviewer › pay.ts")
	})
}

func TestWorkflowDialogToolEndAndTurnEndRefreshIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, ev := range []event.Event{sub("s2", ok("a", "x")), sub("s2", event.TurnEnd{})} {
			m, c := workflowModel(t, 60)
			openFromRow(t, m)
			reads := c.workflowReads

			send(m, ev)
			m.arrange()

			assert.Equal(t, reads+1, c.workflowReads, "%T", ev)
		}
	})
}

func TestSessionChangeClosesTheWorkflowDialogAndWatching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, c := workflowModel(t, 60)
		openFromRow(t, m)
		press(m, down)
		press(m, enter)
		require.Equal(t, "s2", m.shown)
		c.workflows = nil

		send(m, event.SessionChanged{SessionID: "s2"})

		assert.Nil(t, workflowOf(m))
		assert.Equal(t, app.Main, m.shown)
		assert.Empty(t, m.rows.workflowSel)
		assert.Empty(t, m.workflows)
	})
}

func TestLeavingAWatchedAgentWhoseSessionClosedDeletesItsView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 60)
		send(m, sub("s2", event.TurnStart{Prompt: "review"}))
		openFromRow(t, m)
		press(m, down)
		press(m, enter)
		require.Equal(t, "s2", m.shown)

		send(m, event.SessionClosed{ID: "s2"})
		require.True(t, m.views["s2"].closed)

		press(m, escape)

		assert.Equal(t, app.Main, m.shown)
		assert.NotContains(t, m.views, "s2")
	})
}

func TestAPlanLeavesWatchingButKeepsTheListOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 60)
		w := openFromRow(t, m)
		press(m, down)
		press(m, down)
		press(m, enter)
		require.Equal(t, "s3", m.shown)

		send(m, planRequest(1, "# Plan"))

		assert.Equal(t, app.Main, m.shown)
		assert.NotContains(t, m.views, "s3")
		assert.False(t, w.watching)
		assert.Equal(t, promptPlan, frontKind(m))

		send(m, event.PlanEnded{Token: 1})

		assert.Equal(t, promptWorkflow, frontKind(m))
		assert.Equal(t, 3, m.rows.workflowSel[w.id])
	})
}

func TestApprovalCoversTheWorkflowDialogAndItReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := workflowModel(t, 60)
		openFromRow(t, m)

		send(m, editApproval())

		assert.NotNil(t, workflowOf(m))
		assert.Equal(t, promptApproval, frontKind(m))
		assert.NotContains(t, screen(m), "  Workflow › audit route handlers")

		send(m, event.ApprovalEnded{Token: 1})

		assert.Equal(t, promptWorkflow, frontKind(m))
		assert.Contains(t, screen(m), "  Workflow › audit route handlers")
	})
}

func TestWorkflowDialogSecondFrameAllocationsDoNotGrowWithTheAgents(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool randomly drops items under -race, so allocation counts vary")
	}
	for _, tc := range []struct {
		name    string
		running int
	}{
		{"completed", 0},
		{"live", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				allocs := func(n int) float64 {
					m, c := newTestModel(t, 60, 30)
					now := time.Now()
					agents := make([]app.WorkflowAgent, n)
					for i := range agents {
						phase := fmt.Sprintf("Phase %d", i*4/n+1)
						agents[i] = agentOf(i+1, fmt.Sprintf("s%d", i), "reviewer", fmt.Sprintf("file %d", i), phase, tool.TaskCompleted)
						agents[i].Started, agents[i].Ended = now.Add(-time.Minute), now
					}
					status := app.WorkflowStatus{ID: "w1", Description: "audit", State: tool.TaskCompleted, Started: now.Add(-time.Minute), Ended: now, Done: n - tc.running, Running: tc.running}
					if tc.running > 0 {
						status.State, status.Ended = tool.TaskRunning, time.Time{}
						for i := range tc.running {
							agents[i].State, agents[i].Ended = tool.TaskRunning, time.Time{}
						}
					}
					c.runs = map[string]fakeRun{"w1": {status: status, agents: agents}}
					require.True(t, m.openWorkflow("w1"))
					w, th := workflowOf(m), mocha()
					draw := func() []string {
						m.animation = m.animation.Add(spinner.MiniDot.FPS)
						return w.dialog(40, th).rows(40, 20, 5, th)
					}
					first := strings.Join(draw(), "\n")
					frame := m.spinnerFrame()
					next := strings.Join(draw(), "\n")
					if tc.running > 0 {
						require.NotEqual(t, frame, m.spinnerFrame())
						assert.Equal(t, tc.running, strings.Count(first, frame))
						assert.Equal(t, tc.running, strings.Count(next, m.spinnerFrame()))
						assert.NotContains(t, next, frame)
					}
					return testing.AllocsPerRun(10, func() { draw() })
				}
				large, small := allocs(1000), allocs(50)
				t.Logf("allocations per draw: 50 agents = %.0f, 1000 agents = %.0f", small, large)
				assert.LessOrEqual(t, large, small+2)
			})
		})
	}
}
