package tui

import (
	"fmt"
	"slices"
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
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/skill"
	"github.com/keyute/kopi/internal/tool"
	"github.com/keyute/kopi/internal/transcript"
)

func testRenderTime(now time.Time) renderTime {
	return renderTime{now: now, frame: spinnerFrame(now)}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		41 * time.Second:                          "41s",
		1500 * time.Millisecond:                   "1s",
		72 * time.Second:                          "1m 12s",
		time.Hour + 2*time.Minute + 5*time.Second: "1h 2m",
	} {
		assert.Equal(t, want, formatDuration(d))
	}
}

func TestRenderStripsUntrustedTerminalControls(t *testing.T) {
	for name, attack := range map[string]string{
		"DCS":        "\x1bPsecret\x1b\\",
		"tmux OSC52": "\x1bPtmux;\x1b\x1b]52;c;c2VjcmV0\a\x1b\\",
		"APC":        "\x1b_secret\x1b\\",
		"SOS":        "\x1bXsecret\x1b\\",
		"PM":         "\x1b^secret\x1b\\",
		"CSI":        "\x1b[2J",
		"OSC":        "\x1b]52;c;c2VjcmV0\a",
		"controls":   "\x00\x01\a\b\v\f\r\x0e\x0f\x7f\u0080\u0085\u009b\u009f",
	} {
		t.Run(name, func(t *testing.T) {
			const width = 24
			clean := "ordinary café 世界\n\tmore words wrap here"
			for _, state := range []transcript.State{transcript.OK, transcript.Failed} {
				safe := transcript.Call{ID: "call", State: state, Title: clean, Summary: clean, Body: clean}
				unsafe := safe
				unsafe.Title, unsafe.Summary, unsafe.Body = attack+clean, attack+clean, attack+clean
				fold := blockFolds{expanded: []bool{true}, open: true}
				want := renderRow(safe, fold, "", renderTime{}, width, mocha()).rows
				got := renderRow(unsafe, fold, "", renderTime{}, width, mocha()).rows
				assert.Equal(t, want, got)
				for _, l := range got {
					assert.LessOrEqual(t, ansi.StringWidth(l.text), width)
				}
				assert.NotEqual(t, ansi.Strip(got[0].text), got[0].text, "Kopi styling survives")
			}
			for _, sealed := range []bool{false, true} {
				for _, open := range []bool{false, true} {
					g := transcript.Group{Sealed: sealed, Calls: []transcript.Call{{ID: "call", State: transcript.OK, Title: clean, Summary: clean, Action: tool.Action{Verb: tool.Verb{Base: "Read", Past: "Read"}, One: "file"}}}}
					fold := blockFolds{open: open, expanded: []bool{false}}
					want := renderGroup(g, fold, "", renderTime{}, width, mocha(), callBody)
					g.Calls[0].Title = attack + clean
					g.Calls[0].Summary = attack + clean
					g.Calls[0].Action.Verb.Past = attack + "Read"
					assert.Equal(t, want, renderGroup(g, fold, "", renderTime{}, width, mocha(), callBody))
				}
			}
			assert.Equal(t, texts(shadedLines("❯ ", shade(mocha()), clean, nil, width, mocha())), texts(shadedLines("❯ ", shade(mocha()), attack+clean, nil, width, mocha())))
			assert.Equal(t, newMarkdown(width, theme{}).rows("", clean), newMarkdown(width, theme{}).rows("", attack+clean), "markdown drops terminal controls")
		})
	}
}

func TestWrapPreservesPlainText(t *testing.T) {
	assert.Equal(t, []string{"café 世界", "    tab", "ordinary", "words wrap"}, wrap("café 世界\n\ttab\nordinary words wrap", 10))
	assert.Equal(t, "a\nb", strings.Join(wrap("a\nb", 10), "\n"))
}

func TestWrapAndTailRowsProperties(t *testing.T) {
	corpus := []string{
		"", "one line", "col\tumn\tab", "\tindented\n\t\ttwice", strings.Repeat("x", 500), strings.Repeat("word ", 80),
		"日本語のテキスト 世界 日本語のテキスト", strings.Repeat("世", 40), "a\n\nb\n\n\nc", "a   \n   \nb",
		"progress 10%\rprogress 20%\rdone", "\x1b[31mred\x1b[0m text\x1b]52;c;AAAA\a end", "a\nb\nc\n", "a\nb\nc\n\n",
		strings.Repeat("\t", 8) + "deep line that is far wider than the terminal",
		"first\n" + strings.Repeat("long ", 30) + "\nlast",
	}
	th := mocha()
	for _, text := range corpus {
		cleaned := clean(text)
		lines := strings.Split(cleaned, "\n")
		for width := 1; width <= 120; width++ {
			rows := make([][]string, len(lines))
			var flat []string
			for i, l := range lines {
				rows[i] = wrap(l, width)
				flat = append(flat, rows[i]...)
				for _, r := range rows[i] {
					require.LessOrEqual(t, ansi.StringWidth(r), rowLimit(width, r), "wrap %q at %d: %q", text, width, r)
					if strings.TrimSpace(l) != "" {
						require.NotEmpty(t, r, "wrap %q at %d leaves an empty row beside text", text, width)
					}
				}
			}
			require.Equal(t, flat, wrap(text, width))
			squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
			require.Equal(t, squash(cleaned), squash(strings.Join(flat, "")), "wrap %q at %d drops text", text, width)

			for n := range 11 {
				got := tailRows(text, n, width, th)
				if text == "" {
					require.Empty(t, got)
					continue
				}
				var drawn []string
				for _, l := range got {
					drawn = append(drawn, ansi.Strip(l.text))
					require.LessOrEqual(t, ansi.StringWidth(ansi.Strip(l.text)), rowLimit(width, l.text), "tailRows %q at %d", text, width)
				}
				// The count line, when there is one, is what leads the rows.
				omitted, lead := 0, 0
				for k := 1; k <= len(lines); k++ {
					count := wrap(fmt.Sprintf("… %d earlier lines", k), width)
					if slices.Equal(drawn[:min(len(drawn), len(count))], count) {
						omitted, lead = k, len(count)
					}
				}
				rest := drawn[lead:]
				require.LessOrEqual(t, len(rest), n, "tailRows %q at %d keeps %d rows", text, width, n)
				require.Equal(t, min(n, len(flat)), len(rest), "tailRows %q at %d keeps the last rows", text, width)
				require.Equal(t, flat[len(flat)-len(rest):], rest, "tailRows %q at %d, n %d", text, width, n)

				shown := 0
				for left := len(rest); left > 0; shown++ {
					left -= len(rows[len(rows)-1-shown])
				}
				require.Equal(t, len(lines), omitted+shown, "tailRows %q at %d, n %d counts every line once", text, width, n)
				if len(rest) > 0 {
					require.True(t, strings.HasSuffix(strings.TrimRight(lines[len(lines)-1], " "), strings.TrimRight(rest[len(rest)-1], " ")), "tailRows %q at %d ends the text", text, width)
				}
			}
		}
	}
}

func TestToneStylesBulletAndLine(t *testing.T) {
	th := mocha()
	for name, tc := range map[string]struct {
		tone         tone
		bullet, line lipgloss.Style
	}{
		"queued":  {toneQueued, fg(th.dim), fg(th.dim)},
		"pending": {tonePending, fg(th.muted), fg(th.muted)},
		"running": {toneRunning, fg(th.muted), fg(th.muted)},
		"waiting": {toneWaiting, fg(th.muted), fg(th.muted)},
		"ok":      {toneOK, fg(th.success), fg(th.dim)},
		"refused": {toneRefused, fg(th.warning), fg(th.warning)},
		"failed":  {toneFailed, fg(th.error), fg(th.error)},
	} {
		bullet, line := tc.tone.styles(th)
		assert.Equal(t, tc.bullet.Render("•"), bullet.Render("•"), name)
		assert.Equal(t, tc.line.Render("↳"), line.Render("↳"), name)
	}

	for status, want := range map[tool.TaskStatus]tone{
		tool.TaskRunning: toneRunning, tool.TaskCompleted: toneOK, tool.TaskStopped: toneRefused, tool.TaskFailed: toneFailed,
		app.WorkflowQueued: toneQueued,
	} {
		assert.Equal(t, want, taskTone(status), status)
	}
}

func TestToneMarkerSpinsOnlyWhileRunning(t *testing.T) {
	for _, tc := range []tone{toneQueued, tonePending, toneWaiting, toneOK, toneRefused, toneFailed} {
		assert.Equal(t, "•", tc.marker("•", spinnerFrame(t0)), tc)
	}
	assert.Equal(t, spinnerFrame(t0), toneRunning.marker("•", spinnerFrame(t0)))
}

func TestCallTone(t *testing.T) {
	for name, tc := range map[string]struct {
		call transcript.Call
		want tone
	}{
		"ok":          {transcript.Call{State: transcript.OK}, toneOK},
		"denied":      {transcript.Call{State: transcript.Denied}, toneRefused},
		"rejected":    {transcript.Call{State: transcript.Rejected}, toneRefused},
		"unfinished":  {transcript.Call{State: transcript.Unfinished}, toneRefused},
		"failed":      {transcript.Call{State: transcript.Failed}, toneFailed},
		"not begun":   {transcript.Call{State: transcript.Running}, tonePending},
		"began":       {transcript.Call{State: transcript.Running, Began: t0}, toneRunning},
		"approval":    {transcript.Call{State: transcript.Running, Waiting: policy.WaitApproval}, toneWaiting},
		"review":      {transcript.Call{State: transcript.Running, Began: t0, Waiting: policy.WaitReview}, toneWaiting},
		"settled ran": {transcript.Call{State: transcript.OK, Began: t0}, toneOK},
	} {
		assert.Equal(t, tc.want, callTone(tc.call), name)
	}
}

func TestCommandTone(t *testing.T) {
	for name, tc := range map[string]struct {
		c    event.UserCommand
		want tone
	}{
		"queued":  {event.UserCommand{State: event.CommandQueued}, toneQueued},
		"running": {event.UserCommand{State: event.CommandRunning}, toneRunning},
		"exited":  {event.UserCommand{State: event.CommandExited}, toneOK},
		"failed":  {event.UserCommand{State: event.CommandExited, Failed: true}, toneFailed},
		"stopped": {event.UserCommand{State: event.CommandStopped}, toneRefused},
		"moved":   {event.UserCommand{State: event.CommandMoved}, toneQueued},
	} {
		assert.Equal(t, tc.want, commandTone(tc.c), name)
	}
}

func TestRowStatesColourTheirBulletAndLine(t *testing.T) {
	th := mocha()
	for name, tc := range map[string]struct {
		call         transcript.Call
		bullet, line lipgloss.Style
		summary      string
	}{
		"ok":         {transcript.Call{State: transcript.OK, Summary: "s"}, fg(th.success), fg(th.dim), "s"},
		"failed":     {transcript.Call{State: transcript.Failed, Summary: "s"}, fg(th.error), fg(th.error), "s"},
		"denied":     {transcript.Call{State: transcript.Denied, Summary: "s"}, fg(th.warning), fg(th.warning), "s"},
		"rejected":   {transcript.Call{State: transcript.Rejected, Summary: "s"}, fg(th.warning), fg(th.warning), "s"},
		"unfinished": {transcript.Call{State: transcript.Unfinished}, fg(th.warning), fg(th.warning), "interrupted"},
	} {
		tc.call.Title = "t"
		got := renderRow(tc.call, blockFolds{expanded: []bool{false}}, "", renderTime{}, 40, th).rows
		require.Len(t, got, 2, name)
		assert.Equal(t, tc.bullet.Render("• ")+fg(th.text).Render("t"), got[0].text, name)
		assert.Equal(t, tc.line.Render("  ↳ ")+tc.line.Render(tc.summary), got[1].text, name)
	}
}

func TestMemberBodyIsTheLoneBodyBelowItsSummaryLine(t *testing.T) {
	th := mocha()
	long := strings.Repeat("word ", 10)
	for name, c := range map[string]transcript.Call{
		"output":       {ID: "a", State: transcript.OK, Title: "Bash ls", Summary: "2 lines", Command: "ls\nmore", Body: "a.go\nb.go"},
		"preview":      {ID: "a", State: transcript.OK, Title: "Edit a.go", Summary: "+1 -1", Preview: []tool.PreviewLine{{Kind: tool.Removed, Text: "old"}, {Kind: tool.Added, Text: "new"}}},
		"prompt":       {ID: "a", State: transcript.OK, Title: "explore", Summary: "launched", Preview: []tool.PreviewLine{{Kind: tool.Context, Text: "look"}}},
		"long output":  {ID: "a", State: transcript.OK, Title: "Bash ls", Summary: "1 line", Body: long},
		"long preview": {ID: "a", State: transcript.OK, Title: "Edit a.go", Summary: "+1", Preview: []tool.PreviewLine{{Kind: tool.Added, Text: long}}},
	} {
		lone := renderRow(c, blockFolds{expanded: []bool{true}}, "", renderTime{}, 40, th).rows
		full := renderGroup(transcript.Group{Sealed: true, Calls: []transcript.Call{c, c}}, blockFolds{open: true, expanded: []bool{true, false}}, "", renderTime{}, 40, th, callBody)
		require.Greater(t, len(lone), 2, name)
		assert.Equal(t, lone[2:], full[2:len(lone)], name)
		for _, l := range lone[2:] {
			assert.LessOrEqual(t, ansi.StringWidth(l.text), 40, name)
			assert.True(t, strings.HasPrefix(ansi.Strip(l.text), strings.Repeat(" ", 6)), "%q starts six in", l.text)
		}
	}
}

func TestOutlineBodyIsStepPastTheTextAbove(t *testing.T) {
	th := mocha()
	for _, tc := range []struct {
		name string
		draw func(o *outline)
		col  int
	}{
		{"title", func(o *outline) { o.title("• ", fg(th.text), "t", fg(th.text), hit{}) }, 4},
		{"under", func(o *outline) {
			o.title("• ", fg(th.text), "t", fg(th.text), hit{})
			o.under("↳", "u", fg(th.dim), hit{})
		}, 6},
	} {
		o := &outline{width: 40}
		tc.draw(o)
		assert.Equal(t, 40-tc.col, o.bodyWidth(), tc.name)
		o.body([]line{{text: "b"}})
		assert.Equal(t, strings.Repeat(" ", tc.col)+"b", ansi.Strip(o.rows[len(o.rows)-1].text), tc.name)
	}
}

func TestTaskRow(t *testing.T) {
	th := mocha()
	for _, tc := range []struct {
		status, want string
		bullet       lipgloss.Style
	}{
		{"completed", "• shell finished · make build · 12s", fg(th.success)},
		{"failed", "• shell failed · make build · 12s", fg(th.error)},
		{"stopped", "• shell stopped · make build · 12s", fg(th.warning)},
	} {
		t.Run(tc.status, func(t *testing.T) {
			m, _ := newTestModel(t, 60, 20)
			send(m, event.TaskEnded{ID: "t1", Command: "make build\nmake test", Status: tc.status, Elapsed: 12 * time.Second})
			assert.Equal(t, []string{"", tc.want}, body(m))
			got := m.view().lines[len(m.view().lines)-1].text
			assert.Equal(t, tc.bullet.Render("• ")+fg(th.text).Render(strings.TrimPrefix(tc.want, "• ")), got)
		})
	}
}

func TestTaskEndUnderASecondShowsNoTime(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.TaskEnded{ID: "t1", Command: "make build", Status: "completed", Elapsed: 900 * time.Millisecond})
	assert.Equal(t, []string{"", "• shell finished · make build"}, body(m))
}

func TestFailedShellRowShowsItsReason(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.TaskEnded{ID: "t1", Command: "make build", Status: "failed", Elapsed: 12 * time.Second, Reason: "exit code 2"})
	assert.Equal(t, []string{"", "• shell failed · make build · 12s", "  ↳ exit code 2"}, body(m))
}

func TestShellRowOpensToItsOutput(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.TaskEnded{ID: "t1", Command: "make build", Status: "completed", Elapsed: 12 * time.Second, Result: "step 1\rstep 2\nbuilt"})
	clickText(t, m, "• shell finished · make build · 12s")
	assert.Equal(t, []string{"", "• shell finished · make build · 12s", "    step 2", "    built"}, body(m))
}

func TestTaskRowWithAReasonOpensToItsResultSixIn(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.TaskEnded{ID: "t1", Command: "make build", Status: "failed", Elapsed: 12 * time.Second, Reason: "exit 2", Result: "boom"})
	clickText(t, m, "• shell failed · make build · 12s")
	assert.Equal(t, []string{"", "• shell failed · make build · 12s", "  ↳ exit 2", "      boom"}, body(m))
}

func TestAgentTaskRowOpensToItsReply(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.TaskEnded{ID: "t3", Agent: "explore", Command: "look around", Status: "completed", Elapsed: 134 * time.Second, Result: "found it"})
	clickText(t, m, "• explore finished · look around · 2m 14s")
	assert.Equal(t, []string{"", "• explore finished · look around · 2m 14s", "    found it"}, body(m))
}

func TestAgentTaskRow(t *testing.T) {
	th := mocha()
	for _, tc := range []struct {
		status, want string
		bullet       lipgloss.Style
	}{
		{"completed", "• explore finished · look around · 2m 14s", fg(th.success)},
		{"failed", "• explore failed · look around · 2m 14s", fg(th.error)},
		{"stopped", "• explore stopped · look around · 2m 14s", fg(th.warning)},
	} {
		t.Run(tc.status, func(t *testing.T) {
			m, _ := newTestModel(t, 60, 20)
			send(m, event.TaskEnded{ID: "t3", Agent: "explore", Command: "look around\nmore", Status: tc.status, Elapsed: 134 * time.Second})
			assert.Equal(t, []string{"", tc.want}, body(m))
			got := m.view().lines[len(m.view().lines)-1].text
			assert.Equal(t, tc.bullet.Render("• ")+fg(th.text).Render(strings.TrimPrefix(tc.want, "• ")), got)
		})
	}
}

func TestWorkflowTaskRow(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.TaskEnded{ID: "t3", Agent: "workflow", Command: "audit concurrency", Status: "completed", Elapsed: 134 * time.Second})
	assert.Equal(t, []string{"", "• workflow finished · audit concurrency · 2m 14s"}, body(m))
}

func workflowEnd(status string, agents, failed int, reason, result string) event.TaskEnded {
	return event.TaskEnded{ID: "t3", Agent: "workflow", Command: "audit route handlers", Status: status, Elapsed: 363 * time.Second, Agents: agents, Failed: failed, Reason: reason, Result: result}
}

func TestWorkflowEndRowShowsItsAgents(t *testing.T) {
	th := mocha()
	for name, tc := range map[string]struct {
		ev   event.TaskEnded
		want []string
	}{
		"finished": {workflowEnd("completed", 9, 0, "", ""), []string{"• workflow finished · audit route handlers · 6m 3s", "  ↳ 9 agents"}},
		"one":      {workflowEnd("completed", 1, 0, "", ""), []string{"• workflow finished · audit route handlers · 6m 3s", "  ↳ 1 agent"}},
		"failures": {workflowEnd("completed", 9, 1, "", ""), []string{"• workflow finished · audit route handlers · 6m 3s", "  ↳ 9 agents · 1 failed"}},
		"failed": {
			workflowEnd("failed", 2, 2, "first line of why\nsecond line of why is long enough to wrap around the width", ""),
			[]string{
				"• workflow failed · audit route handlers · 6m 3s", "  ↳ 2 agents · 2 failed · first line of why",
				"    second line of why is long enough to wrap around the", "    width",
			},
		},
		"stopped":   {workflowEnd("stopped", 3, 3, "", ""), []string{"• workflow stopped · audit route handlers · 6m 3s", "  ↳ 3 agents · 3 failed"}},
		"no agents": {workflowEnd("completed", 0, 0, "", ""), []string{"• workflow finished · audit route handlers · 6m 3s"}},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := newTestModel(t, 60, 20)
			send(m, tc.ev)
			assert.Equal(t, append([]string{""}, tc.want...), body(m))
		})
	}

	ls := renderTask(transcript.Task{Status: "failed", Agents: 1, Reason: "why"}, false, 40, th)
	require.Len(t, ls, 2)
	assert.Equal(t, fg(th.error).Render("  ↳ ")+fg(th.error).Render("1 agent · why"), ls[1].text)
}

func TestTaskEndRowLineColours(t *testing.T) {
	th := mocha()
	for name, tc := range map[string]struct {
		task  transcript.Task
		style lipgloss.Style
		line  string
	}{
		"stopped workflow":     {transcript.Task{Agent: "workflow", Status: "stopped", Agents: 3, Failed: 3}, fg(th.warning), "3 agents · 3 failed"},
		"workflow w/ failures": {transcript.Task{Agent: "workflow", Status: "completed", Agents: 9, Failed: 1}, fg(th.dim), "9 agents · 1 failed"},
	} {
		ls := renderTask(tc.task, false, 60, th)
		require.Len(t, ls, 2, name)
		assert.Equal(t, tc.style.Render("  ↳ ")+tc.style.Render(tc.line), ls[1].text, name)
	}

	ls := renderTask(transcript.Task{Agent: "explorer", Status: "failed", Reason: "boom"}, false, 60, th)
	require.Len(t, ls, 2)
	assert.Equal(t, "  ↳ boom", ansi.Strip(ls[1].text))
}

func TestTaskWithAResultOpensToItVerbatim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 30)
		send(m, workflowEnd("completed", 2, 0, "", "line one\n  indented line two that is long enough to wrap"))
		head := []string{"", "• workflow finished · audit route handlers · 6m 3s", "  ↳ 2 agents"}
		require.Equal(t, head, body(m))

		clickText(t, m, "• workflow finished · audit route handlers · 6m 3s")
		assert.Equal(t, append(head, "      line one", "        indented line two that is long enough to wrap"), body(m))

		clickText(t, m, "• workflow finished · audit route handlers · 6m 3s")
		assert.Equal(t, head, body(m))
	})
}

func TestTaskWithoutAResultIsInert(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, workflowEnd("completed", 2, 0, "", ""))
	assert.Equal(t, hit{}, m.view().lines[len(m.view().lines)-2].hit)
}

func TestWorkflowLaunchRowOpensToTheScript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := []tool.PreviewLine{{Kind: tool.Context, Text: "const a = 1"}, {Kind: tool.Context, Text: "await agent(a)"}}
		m, _ := newTestModel(t, 40, 30)
		send(m, event.ToolStart{CallID: "w", Name: "Workflow", Title: "Workflow › audit", Done: "Launched workflow › audit", Preview: script},
			event.ToolEnd{CallID: "w", Name: "Workflow", Summary: "launched"})
		collapsed := []string{"", "• Launched workflow › audit", "  ↳ launched"}
		require.Equal(t, collapsed, body(m))

		clickText(t, m, "• Launched workflow › audit")
		assert.Equal(t, append(collapsed, "      const a = 1", "      await agent(a)"), body(m))
	})
}

func TestAgentTaskRowCutsALongDescription(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	send(m, event.TaskEnded{ID: "t3", Agent: "explore", Command: strings.Repeat("x", 100), Status: "completed", Elapsed: time.Minute})
	assert.Equal(t, []string{"", "• explore finished · " + strings.Repeat("x", 10) + "… · 1m 0s"}, body(m))
}

func agentStart(id, description string) event.ToolStart {
	return event.ToolStart{CallID: id, Name: "Agent", Title: "explore › " + description, Action: tool.Action{Verb: tool.Verb{Base: "Launch", Past: "Launched"}, One: "agent", Many: "agents"}}
}

func agentEnd(id string) event.ToolEnd {
	return event.ToolEnd{CallID: id, Name: "Agent", Summary: "launched", Output: "Agent t1 started.", Body: "Agent t1 started."}
}

func TestAgentToolRowAndGroup(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, agentStart("a", "look"), agentEnd("a"))
	assert.Equal(t, []string{"", "• explore › look", "  ↳ launched"}, body(m))

	m, _ = newTestModel(t, 60, 20)
	send(m, agentStart("a", "look"), agentEnd("a"), agentStart("b", "dig"), agentEnd("b"))
	assert.Equal(t, []string{"", "• Launched 2 agents", "  ↳ explore › look · launched", "  ↳ explore › dig · launched"}, body(m))
}

func TestTaskRowCutsALongCommand(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	send(m, event.TaskEnded{ID: "t1", Command: strings.Repeat("x", 100), Status: "completed", Elapsed: time.Minute})
	assert.Equal(t, []string{"", "• shell finished · " + strings.Repeat("x", 12) + "… · 1m 0s"}, body(m))
}

func TestPlanRowDrawsItsPlanWhileRunningAndOnlyWhenOpenedAfter(t *testing.T) {
	var tr transcript.Transcript
	tr.Apply(event.ToolStart{CallID: "p", Name: "ExitPlanMode", Title: "Plan approval", Solo: true})
	tr.Apply(event.PlanRequested{Token: 1, Plan: "# Heading\n\nfirst step " + strings.Repeat("word ", 30)})
	var c renderCache
	text := func(f blockFolds) []string {
		var out []string
		for _, l := range c.lines(tr.Blocks()[0], f, nil, "", renderTime{}, 40, mocha()) {
			out = append(out, strings.TrimRight(ansi.Strip(l.text), " "))
		}
		return out
	}

	got := text(blockFolds{expanded: []bool{false}})
	assert.Equal(t, "• Plan approval", got[0])
	joined := strings.Join(got[1:], "\n")
	assert.NotContains(t, joined, "# Heading", "the Markdown is rendered")
	for _, l := range got[1:] {
		if l != "" {
			assert.True(t, strings.HasPrefix(l, "    "), "%q is four in", l)
		}
	}
	assert.Contains(t, joined, "Heading")
	assert.Contains(t, joined, "first step")

	tr.Apply(event.PlanRequested{Token: 1, Plan: "# Heading\n\nsecond step " + strings.Repeat("word ", 30)})
	joined = strings.Join(text(blockFolds{expanded: []bool{false}}), "\n")
	assert.Contains(t, joined, "second step")
	assert.NotContains(t, joined, "first step")

	tr.Apply(event.ToolEnd{CallID: "p", Name: "ExitPlanMode", Kind: event.EndRejected, Summary: "revision requested", Body: "split step 2"})
	closed := blockFolds{expanded: []bool{false}}
	assert.Equal(t, []string{"• Plan approval", "  ↳ revision requested"}, text(closed), "feedback is hidden while the row is closed")
	th := mocha()
	raw := c.lines(tr.Blocks()[0], closed, nil, "", renderTime{}, 40, th)
	assert.Equal(t, fg(th.warning).Render("• ")+fg(th.text).Render("Plan approval"), raw[0].text)
	assert.Equal(t, fg(th.warning).Render("  ↳ ")+fg(th.warning).Render("revision requested"), raw[1].text)

	opened := text(blockFolds{expanded: []bool{true}})
	require.Greater(t, len(opened), 4)
	assert.Equal(t, []string{"• Plan approval", "  ↳ revision requested", "      split step 2"}, opened[:3])
	assert.Contains(t, strings.Join(opened[3:], "\n"), "second step", "the plan follows the feedback")
	assert.Equal(t, []string{"• Plan approval", "  ↳ revision requested"}, text(closed), "closing takes the plan and feedback away")
	for _, l := range opened[3:] {
		if l != "" {
			assert.True(t, strings.HasPrefix(l, "      "), "%q is six in", l)
			assert.LessOrEqual(t, ansi.StringWidth(l), 40, "%q fits the width", l)
		}
	}

	var bare transcript.Transcript
	bare.Apply(event.ToolStart{CallID: "q", Name: "ExitPlanMode", Title: "Plan approval", Solo: true})
	bare.Apply(event.PlanRequested{Token: 2, Plan: "# Heading\n\n- step"})
	bare.Apply(event.ToolEnd{CallID: "q", Name: "ExitPlanMode", Summary: "approved"})
	assert.Equal(t, hit{kind: hitOutput, id: "q"}, c.lines(bare.Blocks()[0], closed, nil, "", renderTime{}, 40, mocha())[0].hit, "the plan alone makes the row open")
}

func TestDismissedPlanRowReadsDismissedAndOpensToItsPlan(t *testing.T) {
	th := mocha()
	var tr transcript.Transcript
	tr.Apply(event.ToolStart{CallID: "p", Name: "ExitPlanMode", Title: "Plan approval", Solo: true})
	tr.Apply(event.PlanRequested{Token: 1, Plan: "# Heading\n\n- first step"})
	tr.Apply(event.ToolEnd{CallID: "p", Name: "ExitPlanMode", Kind: event.EndRejected, Summary: "dismissed"})
	var c renderCache
	text := func(f blockFolds) []string {
		var out []string
		for _, l := range c.lines(tr.Blocks()[0], f, nil, "", renderTime{}, 40, th) {
			out = append(out, strings.TrimRight(ansi.Strip(l.text), " "))
		}
		return out
	}

	closed := blockFolds{expanded: []bool{false}}
	assert.Equal(t, []string{"• Plan approval", "  ↳ dismissed"}, text(closed))
	assert.Equal(t, hit{kind: hitOutput, id: "p"}, c.lines(tr.Blocks()[0], closed, nil, "", renderTime{}, 40, th)[0].hit)

	opened := text(blockFolds{expanded: []bool{true}})
	require.Greater(t, len(opened), 2)
	assert.Equal(t, []string{"• Plan approval", "  ↳ dismissed"}, opened[:2])
	for _, l := range opened[2:] {
		if l != "" {
			assert.True(t, strings.HasPrefix(l, "      ") && !strings.HasPrefix(l, "       "), "%q starts at column six", l)
		}
	}
}

func TestAgentPromptIsFlushAtTheBodyColumn(t *testing.T) {
	th := mocha()
	c := transcript.Call{ID: "a", State: transcript.OK, Title: "explore", Preview: []tool.PreviewLine{{Kind: tool.Context, Text: "look"}}}
	lone := renderRow(c, blockFolds{expanded: []bool{true}}, "", renderTime{}, 40, th).rows
	member := renderGroup(transcript.Group{Sealed: true, Calls: []transcript.Call{c}}, blockFolds{open: true, expanded: []bool{true}}, "", renderTime{}, 40, th, callBody)
	assert.Equal(t, "    look", ansi.Strip(lone[len(lone)-1].text), "no ↳ line above it")
	assert.Equal(t, "      look", ansi.Strip(member[len(member)-1].text))
}

func TestPlanRowRewrapsWhenTheWidthChanges(t *testing.T) {
	var tr transcript.Transcript
	tr.Apply(event.ToolStart{CallID: "p", Name: "ExitPlanMode", Title: "Plan approval", Solo: true})
	tr.Apply(event.PlanRequested{Token: 1, Plan: strings.Repeat("word ", 60)})
	var c renderCache
	planLines := func(width int) []string {
		var out []string
		for _, l := range c.lines(tr.Blocks()[0], blockFolds{expanded: []bool{false}}, nil, "", renderTime{}, width, mocha())[1:] {
			out = append(out, strings.TrimPrefix(l.text, "    "))
		}
		return out
	}

	narrow, wide := planLines(40), planLines(80)
	assert.Less(t, len(wide), len(narrow))
	for _, l := range wide {
		assert.LessOrEqual(t, ansi.StringWidth(l), 76, "%q fits the width less the indent", l)
	}
}

func TestOKRowShowsItsDoneForm(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.ToolStart{CallID: "a", Name: "Bash", Title: "Bash ls", Done: "Ran ls", Action: tool.Action{Verb: tool.Verb{Base: "Run", Past: "Ran"}, One: "command", Many: "commands"}},
		event.ToolEnd{CallID: "a", Name: "Bash", Summary: "2 lines", Output: "a\nb", Body: "a\nb"})
	assert.Equal(t, []string{"", "• Ran ls", "  ↳ 2 lines"}, body(m))
}

func TestGroupSummaryCountsUnsandboxedCalls(t *testing.T) {
	bash := tool.Action{Verb: tool.Verb{Base: "Run", Past: "Ran"}, One: "command", Many: "commands"}
	events := []event.Event{
		event.ToolStart{CallID: "a", Name: "Bash", Title: "Bash a", Done: "Ran a", Action: bash},
		event.ToolEnd{CallID: "a", Name: "Bash", Summary: "no output"},
		event.ToolStart{CallID: "b", Name: "Bash", Title: "Bash (unsandboxed) b", Done: "Ran b · unsandboxed", Action: bash, Unsandboxed: true},
		event.ToolEnd{CallID: "b", Name: "Bash", Summary: "no output"},
	}
	m, _ := newTestModel(t, 60, 20)
	send(m, events...)
	assert.Equal(t, []string{"", "• Ran 2 commands (1 unsandboxed)", "  ↳ Ran a · no output", "  ↳ Ran b · unsandboxed · no output"}, body(m))

	send(m, event.TextDelta{Text: "Done."})
	assert.Equal(t, []string{"", "▸ Ran 2 commands (1 unsandboxed)", "", "Done."}, body(m))
}

func TestOnlyRowsShowLoadedInstructionFiles(t *testing.T) {
	read := tool.Action{Verb: tool.Verb{Base: "Read", Past: "Read"}, One: "file", Many: "files"}
	start := func(id, title string) event.Event {
		return event.ToolStart{CallID: id, Name: "Read", Title: "Read " + title, Done: "Read " + title, Action: read}
	}
	m, _ := newTestModel(t, 100, 20)
	send(m, start("a", "internal/tui/view.go"), event.ToolEnd{CallID: "a", Name: "Read", Summary: "120 lines", Loaded: []string{"internal/tui/AGENTS.md"}})
	assert.Equal(t, []string{"", "• Read internal/tui/view.go", "  ↳ 120 lines · loaded internal/tui/AGENTS.md"}, body(m))

	send(m, start("b", "internal/tui/widgets/list.go"), event.ToolEnd{CallID: "b", Name: "Read", Summary: "80 lines", Loaded: []string{"a/AGENTS.md", "b/AGENTS.md"}})
	assert.Equal(t, []string{
		"", "• Read 2 files",
		"  ↳ Read internal/tui/view.go · 120 lines · loaded internal/tui/AGENTS.md",
		"  ↳ Read internal/tui/widgets/list.go · 80 lines · loaded 2 instruction files",
	}, body(m))

	send(m, event.TextDelta{Text: "Done."})
	assert.Equal(t, []string{"", "▸ Read 2 files", "", "Done."}, body(m))
}

func TestGroupSummaryFollowsItsRowsVerbs(t *testing.T) {
	read := tool.Action{Verb: tool.Verb{Base: "Read", Past: "Read"}, One: "file", Many: "files"}
	web := tool.Action{Verb: tool.Verb{Base: "Search", Past: "Searched"}, One: "the web"}
	shell := tool.Action{Verb: tool.Verb{Base: "Start", Past: "Started"}, One: "shell", Many: "shells"}
	agents := tool.Action{Verb: tool.Verb{Base: "Check on", Past: "Checked on"}, One: "agent", Many: "agents"}
	task := tool.Action{Verb: tool.Verb{Base: "Stop", Past: "Stopped"}, One: "task", Many: "tasks"}
	// The start carries the tool's static action; only the end's outcome names the shells and agents.
	callAs := func(id, name, title string, static, outcome tool.Action) []event.Event {
		return []event.Event{
			event.ToolStart{CallID: id, Name: name, Title: title, Done: title, Action: static},
			event.ToolEnd{CallID: id, Name: name, Done: title, Action: outcome},
		}
	}
	call := func(id, name, title string, action tool.Action) []event.Event {
		return callAs(id, name, title, action, action)
	}
	var events []event.Event
	for _, c := range [][]event.Event{
		{start("a"), ok("a", "")},
		{start("b"), ok("b", "")},
		call("c", "Read", "Read the plan", read),
		call("d", "WebSearch", "Searched the web for x", web),
		call("e", "WebSearch", "Searched the web for y", web),
		call("f", "WebSearch", "Searched the web for z", web),
		callAs("g", "Bash", "Started make in background", tool.Action{}, shell),
		callAs("h", "TaskStop", "TaskStop researcher › survey peers", task, agents),
		callAs("i", "TaskStop", "TaskStop explorer › map the repo", task, agents),
	} {
		events = append(events, c...)
	}
	sentence := "Read 3 files, searched the web 3 times, started 1 shell, checked on 2 agents"
	members := []string{"  ↳ a.go", "  ↳ b.go", "  ↳ Read the plan", "  ↳ Searched the web for x", "  ↳ Searched the web for y", "  ↳ Searched the web for z", "  ↳ Started make in background", "  ↳ TaskStop researcher › survey peers", "  ↳ TaskStop explorer › map the repo"}
	m, _ := newTestModel(t, 120, 30)
	send(m, events...)
	assert.Equal(t, append([]string{"", "• " + sentence}, members...), body(m))

	send(m, event.TextDelta{Text: "Done."})
	assert.Equal(t, []string{"", "▸ " + sentence, "", "Done."}, body(m))
}

func TestTaskStopRowWithoutANameLineReadsAsATask(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, event.ToolStart{CallID: "a", Name: "TaskStop", Title: "TaskStop t3", Done: "Stopped task t3", Action: tool.Action{Verb: tool.Verb{Base: "Stop", Past: "Stopped"}, One: "task", Many: "tasks"}},
		event.ToolEnd{CallID: "a", Name: "TaskStop", Output: "Task t3 stopped."})
	assert.Equal(t, []string{"", "• Stopped task t3"}, body(m))
}

func TestAgentRowOpensToItsPromptOnlyWithAPreview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prompt := []tool.PreviewLine{{Kind: tool.Context, Text: "look for the bug"}, {Kind: tool.Context, Text: "report the file"}}
		launched := func(id string) event.ToolEnd { return event.ToolEnd{CallID: id, Name: "Agent", Summary: "launched"} }
		m, _ := newTestModel(t, 60, 30)
		send(m, event.ToolStart{CallID: "a", Name: "Agent", Title: "explore › look", Preview: prompt}, launched("a"))
		collapsed := []string{"", "• explore › look", "  ↳ launched"}
		require.Equal(t, collapsed, body(m))

		clickText(t, m, "• explore › look")
		assert.Equal(t, append(collapsed, "      look for the bug", "      report the file"), body(m))

		m, _ = newTestModel(t, 60, 30)
		send(m, agentStart("b", "look"), launched("b"))
		assert.Equal(t, hit{}, m.view().lines[len(m.view().lines)-2].hit)
	})
}

func TestRejectedRowOpensToFeedbackInFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 20)
		send(m, start("a"), event.ToolEnd{CallID: "a", IsError: true, Kind: event.EndRejected, Summary: "rejected", Body: "use b\ninstead"})
		closed := []string{"", "• a.go", "  ↳ rejected"}
		opened := append(slices.Clone(closed), "      use b", "      instead")
		require.Equal(t, closed, body(m))

		clickText(t, m, "  ↳ rejected")
		assert.Equal(t, opened, body(m))
		clickText(t, m, "• a.go")
		assert.Equal(t, closed, body(m))
		press(m, ctrlO)
		assert.Equal(t, opened, body(m))
	})
}

func TestDismissedQuestionRowIsWarningColoured(t *testing.T) {
	th := mocha()
	var tr transcript.Transcript
	tr.Apply(event.ToolStart{CallID: "a", Name: "AskUserQuestion", Title: "AskUserQuestion"})
	tr.Apply(event.ToolEnd{CallID: "a", Name: "AskUserQuestion", Kind: event.EndRejected, Summary: "dismissed", Done: "Asked"})
	var c renderCache
	got := c.lines(tr.Blocks()[0], blockFolds{expanded: []bool{false}}, nil, "", renderTime{}, 40, th)
	require.Len(t, got, 2)
	assert.Equal(t, fg(th.warning).Render("• ")+fg(th.text).Render("AskUserQuestion"), got[0].text)
	assert.Equal(t, fg(th.warning).Render("  ↳ ")+fg(th.warning).Render("dismissed"), got[1].text)
}

func TestDeniedRowWithoutDetailsHasNoHit(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, start("a"), event.ToolEnd{CallID: "a", IsError: true, Kind: event.EndDenied, Summary: "denied · plan mode"})
	assert.Equal(t, []string{"", "• a.go", "  ↳ denied · plan mode"}, body(m))
	for _, l := range m.view().lines {
		assert.Equal(t, hit{}, l.hit)
	}
}

func TestFailedRowDrawsErrorSummaryAndOpensToFullBody(t *testing.T) {
	th := mocha()
	c := transcript.Call{ID: "a", State: transcript.Failed, Title: "t", Summary: "failed", Body: "1\n2\n\n3\n4\n5\n6\n"}
	h := hit{kind: hitOutput, id: "a"}
	got := renderRow(c, blockFolds{expanded: []bool{false}}, "", renderTime{}, 40, th).rows
	assert.Equal(t, []string{"• t", "  ↳ failed"}, plainRows(texts(got)))
	assert.Equal(t, h, got[0].hit)
	assert.Equal(t, line{text: fg(th.error).Render("  ↳ ") + fg(th.error).Render("failed"), hit: h, spans: []span{{from: 4, to: 10}}}, got[1])

	got = renderRow(c, blockFolds{expanded: []bool{true}}, "", renderTime{}, 40, th).rows
	assert.Equal(t, []string{"• t", "  ↳ failed", "      1", "      2", "", "      3", "      4", "      5", "      6"}, plainRows(texts(got)))

	c.Body = ""
	got = renderRow(c, blockFolds{expanded: []bool{false}}, "", renderTime{}, 40, th).rows
	assert.Equal(t, hit{}, got[0].hit, "no body and no cut command: nothing to open")
}

func TestEditRowOpensToAllItsChangedLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var preview []tool.PreviewLine
		want := []string{"", "• Edited a.go", "  ↳ +30 -30"}
		for i := range 30 {
			preview = append(preview, tool.PreviewLine{Kind: tool.Removed, Text: fmt.Sprintf("old%d", i)})
		}
		for i := range 30 {
			preview = append(preview, tool.PreviewLine{Kind: tool.Added, Text: fmt.Sprintf("new%d", i)})
		}
		m, _ := newTestModel(t, 40, 80)
		send(m, event.ToolStart{CallID: "a", Name: "Edit", Title: "Edit a.go", Done: "Edited a.go", Change: "+30 -30", Preview: preview},
			event.ToolEnd{CallID: "a", Name: "Edit", Output: "replaced 1 occurrence"})
		require.Equal(t, want, body(m))

		clickText(t, m, "• Edited a.go")
		got := body(m)
		require.Len(t, got, 3+60)
		assert.Equal(t, "      - old0", got[3])
		assert.Equal(t, "      - old29", got[32])
		assert.Equal(t, "      + new0", got[33])
		assert.Equal(t, "      + new29", got[62])
	})
}

func TestBodyTextDropsTrailingWhitespaceOnlyLines(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"", ""},
		{" \t\n\t \n", ""},
		{"first\n \t\nlast  \t\n \n\t\n", "first\n \t\nlast  \t"},
		{"old\rnew  \r\n \t\r\n\t", "new  "},
	} {
		assert.Equal(t, tc.want, bodyText(tc.input), tc.input)
	}
}

func TestBodyTextStripsEscapeSequencesBeforeCarriageReturns(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"diagnostic\r\x1b[0m\n", "diagnostic"},
		{"old\r\x1b[2Knew\n", "new"},
		{"10%\r50%\r100%\n", "100%"},
		{"first\n\n\x1b[31mlast\x1b[0m\r\n", "first\n\nlast"},
	} {
		assert.Equal(t, tc.want, bodyText(tc.input), tc.input)
	}
}

func TestCallOutputColourFollowsToolIdentity(t *testing.T) {
	const output = "\x1b[32mresult"
	th := mocha()
	now := t0.Add(3 * time.Second)
	for _, name := range []string{"Bash", "Read"} {
		t.Run(name, func(t *testing.T) {
			title, want := "Bash make", fg(th.muted).Render("result")
			if name == "Bash" {
				title, want = "Check build", output+ansi.ResetStyle
			}
			var tr transcript.Transcript
			for _, ev := range []event.Event{
				event.ToolStart{CallID: "a", Name: name, Title: title},
				event.ToolBegan{CallID: "a", At: t0},
				event.ToolOutput{CallID: "a", Text: output},
			} {
				tr.Apply(ev)
			}
			call := tr.Blocks()[0].(transcript.Row).Call
			assert.Equal(t, []string{want}, texts(callBody(call, false, now, 54, th)))
			mutedBody := bodyLines("result", fg(th.muted), 54)
			for _, state := range []transcript.State{transcript.OK, transcript.Failed, transcript.Unfinished} {
				call.State, call.Body = state, output
				if name == "Bash" {
					assert.Equal(t, []string{want}, texts(callBody(call, true, now, 54, th)))
				} else {
					assert.Equal(t, mutedBody, callBody(call, true, now, 54, th))
				}
				assert.Empty(t, callBody(call, false, now, 54, th))
			}
			call.State = transcript.Rejected
			assert.Empty(t, callBody(call, false, now, 54, th))
			assert.Equal(t, mutedBody, callBody(call, true, now, 54, th))
		})
	}
}

func TestShellCommandAndTaskColourOnlyTheirOutput(t *testing.T) {
	const output = "\x1b[32mresult"
	th := mocha()
	for _, state := range []event.CommandState{event.CommandRunning, event.CommandExited} {
		for _, expanded := range []bool{false, true} {
			c := event.UserCommand{Command: "echo " + output, State: state, Exit: "exit 0", Output: output}
			rows := commandRows(c, commandOptions{Lines: liveRows, Expanded: expanded, Frame: spinnerFrame(t0)}, 60, th)
			assert.NotContains(t, strings.Join(texts(rows[:len(rows)-1]), "\n"), output)
			assert.Equal(t, "      "+output+ansi.ResetStyle, rows[len(rows)-1].text)
		}
	}
	for _, agent := range []string{"", "explore", "workflow"} {
		task := transcript.Task{Agent: agent, Command: "make", Status: "completed", Result: output}
		closed := renderTask(task, false, 60, th)
		require.Len(t, closed, 1)
		assert.Equal(t, hit{kind: hitOutput, id: task.Key()}, closed[0].hit)
		assert.NotContains(t, closed[0].text, output)
		rows := renderTask(task, true, 60, th)
		require.Len(t, rows, 2)
		assert.Equal(t, closed[0], rows[0])
		want := bodyLines("result", fg(th.muted), 56)[0].text
		if agent == "" {
			want = output + ansi.ResetStyle
		}
		assert.Equal(t, "    "+want, rows[len(rows)-1].text)
	}
}

func TestShellTaskWithEmptyOutputDoesNotOpen(t *testing.T) {
	th := mocha()
	for _, result := range []string{"", "\x1b[32m \t\r\n\x1b[m\n"} {
		task := transcript.Task{Command: "make", Status: "completed", Result: result}
		closed := renderTask(task, false, 60, th)
		require.Len(t, closed, 1)
		assert.Equal(t, hit{}, closed[0].hit)
		assert.Equal(t, closed, renderTask(task, true, 60, th))
	}
}

func TestBashTailDropsTrailingWhitespaceOnlyLines(t *testing.T) {
	output := "first\n\nlast diagnostic\n" + strings.Repeat(" \t\n", 6)
	tr, c, f := liveTranscript(goTest("a"), event.ToolBegan{CallID: "a", At: t0}, event.ToolOutput{CallID: "a", Text: output})
	want := []string{"      first", "", "      last diagnostic"}
	assert.Equal(t, want, shown(tr, c, f, t0.Add(3*time.Second))[2:])

	tr.Apply(event.ToolEnd{CallID: "a", Name: "Bash", IsError: true, Summary: "failed", Body: output})
	assert.Equal(t, []string{"• Bash go test ./...", "  ↳ failed"}, shown(tr, c, f, t0.Add(3*time.Second)))
	f.expanded["a"] = true
	assert.Equal(t, want, shown(tr, c, f, t0.Add(3*time.Second))[2:])
}

func TestBashTailDropsTrailingANSIOnlyLines(t *testing.T) {
	output := "first\n\x1b[0m\nold\rlast diagnostic\n" + strings.Repeat("\x1b[0m\n", 5)
	tr, c, f := liveTranscript(goTest("a"), event.ToolBegan{CallID: "a", At: t0}, event.ToolOutput{CallID: "a", Text: output})
	want := []string{"      first", "", "      last diagnostic"}
	assert.Equal(t, want, shown(tr, c, f, t0.Add(3*time.Second))[2:])

	tr.Apply(event.ToolEnd{CallID: "a", Name: "Bash", IsError: true, Summary: "failed", Body: output})
	assert.Equal(t, []string{"• Bash go test ./...", "  ↳ failed"}, shown(tr, c, f, t0.Add(3*time.Second)))
	f.expanded["a"] = true
	assert.Equal(t, want, shown(tr, c, f, t0.Add(3*time.Second))[2:])
}

func TestCarriageReturnsKeepWhatFollowsTheLast(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	send(m, start("a"), okOut("a", "3 lines", "10%\r50%\r100%\r\nline\r\nx\ry\r"))
	press(m, ctrlO)
	assert.Equal(t, []string{"", "• a.go", "  ↳ 3 lines", "      100%", "      line", "      y"}, body(m))

	var pv []tool.PreviewLine
	pv = append(pv, tool.PreviewLine{Kind: tool.Added, Text: "a\rb"})
	assert.Equal(t, line{text: "    " + fg(mocha().success).Render("+ ") + fg(mocha().success).Render("ab"), spans: []span{{from: 6, to: 8}}}, renderRow(transcript.Call{State: transcript.OK, Title: "t", Preview: pv}, blockFolds{expanded: []bool{true}}, "", renderTime{}, 40, mocha()).rows[1])
}

func TestSoloRowBreaksAGroup(t *testing.T) {
	m, _ := newTestModel(t, 60, 20)
	send(m, start("a"), ok("a", "1 line"), start("b"), ok("b", "1 line"),
		event.ToolStart{CallID: "q", Name: "AskUserQuestion", Title: "Asked about scope", Solo: true},
		event.ToolEnd{CallID: "q", Name: "AskUserQuestion", Summary: "all"},
		start("c"), ok("c", "1 line"))
	assert.Equal(t, []string{"", "▸ Read 2 files", "", "• Asked about scope", "  ↳ all", "", "• c.go", "  ↳ 1 line"}, body(m))
}

func bashStart(id, command string) event.ToolStart {
	return event.ToolStart{CallID: id, Name: "Bash", Title: "Bash first …", Command: command, Action: tool.Action{Verb: tool.Verb{Base: "Run", Past: "Ran"}, One: "command", Many: "commands"}}
}

func TestOpenedBashRowShowsTheWholeCommandBeforeItsOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 40, 30)
		send(m, bashStart("a", "first\nsecond line"), event.ToolEnd{CallID: "a", Name: "Bash", Summary: "1 line", Body: "out"})
		require.Equal(t, []string{"", "• Bash first …", "  ↳ 1 line"}, body(m))

		clickText(t, m, "• Bash first …")

		assert.Equal(t, []string{"", "• Bash first …", "  ↳ 1 line", "      $ first", "        second line", "      out"}, body(m))
	})
}

func TestBashRowWithACutCommandAndNoOutputOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 40, 30)
		send(m, bashStart("a", "first\nsecond"), event.ToolEnd{CallID: "a", Name: "Bash", Summary: "no output"})

		clickText(t, m, "• Bash first …")

		assert.Equal(t, []string{"", "• Bash first …", "  ↳ no output", "      $ first", "        second"}, body(m))
	})
}

func TestCommandLinesKeepWhatBodyTextWouldDrop(t *testing.T) {
	th := mocha()
	c := transcript.Call{ID: "a", Command: "echo a\rb\n\n  c"}
	assert.Equal(t, []string{"$ echo ab", "", "    c"}, plainRows(texts(commandLines(c, 40, th))))
	assert.Nil(t, commandLines(transcript.Call{}, 40, th))
}

func TestRefusedAndFailedRowsOpenToTheCommand(t *testing.T) {
	for name, end := range map[string]event.ToolEnd{
		"failed":      {CallID: "a", Name: "Bash", IsError: true, Summary: "exit status 1", Output: "boom", Body: "boom"},
		"denied":      {CallID: "a", Name: "Bash", IsError: true, Kind: event.EndDenied, Summary: "denied", Body: "refused"},
		"rejected":    {CallID: "a", Name: "Bash", IsError: true, Kind: event.EndRejected, Summary: "rejected"},
		"interrupted": {CallID: "a", Name: "Bash", Kind: event.EndInterrupted},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _ := newTestModel(t, 40, 30)
				send(m, bashStart("a", "first\nsecond"), end)
				closed := body(m)
				require.Equal(t, "• Bash first …", closed[1])

				clickText(t, m, "• Bash first …")
				open := body(m)
				at := slices.Index(open, "      $ first")
				require.Greater(t, at, 2, "the command follows the summary")
				assert.Equal(t, "        second", open[at+1])

				clickText(t, m, "• Bash first …")
				assert.Equal(t, closed, body(m))

				press(m, ctrlO)
				assert.Equal(t, open, body(m))
			})
		})
	}
}

func TestRefusedRowsWithoutACommandStayInert(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, end := range []event.ToolEnd{
			{CallID: "a", IsError: true, Kind: event.EndDenied, Summary: "denied"},
			{CallID: "a", IsError: true, Kind: event.EndRejected, Summary: "rejected"},
			{CallID: "a", Kind: event.EndInterrupted},
		} {
			m, _ := newTestModel(t, 40, 30)
			send(m, start("a"), end)
			want := body(m)
			for _, l := range m.view().lines {
				assert.Equal(t, hit{}, l.hit)
			}

			clickText(t, m, "• a.go")
			press(m, ctrlO)

			assert.Equal(t, want, body(m))
		}
	})
}

func TestFailedRowWithACommandAndAShortBodyOpens(t *testing.T) {
	th := mocha()
	c := transcript.Call{ID: "a", State: transcript.Failed, Title: "t", Summary: "failed", Body: "boom", Command: "a\nb"}
	got := renderRow(c, blockFolds{expanded: []bool{false}}, "", renderTime{}, 40, th).rows
	assert.Equal(t, hit{kind: hitOutput, id: "a"}, got[0].hit)
	assert.Equal(t, []string{"• t", "  ↳ failed"}, plainRows(texts(got)))

	got = renderRow(c, blockFolds{expanded: []bool{true}}, "", renderTime{}, 40, th).rows
	assert.Equal(t, []string{"• t", "  ↳ failed", "      $ a", "        b", "      boom"}, plainRows(texts(got)))
}

func commandHintRows(c event.UserCommand, o commandOptions, th theme) []string {
	rows := texts(commandRows(c, o, 80, th))
	blank := slices.Index(rows, "")
	return rows[blank+1:]
}

func TestOpenedGroupMemberShowsItsCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 30)
		send(m, bashStart("a", "first\nsecond"), event.ToolEnd{CallID: "a", Name: "Bash", Summary: "1 line", Body: "out"},
			bashStart("b", "x"), event.ToolEnd{CallID: "b", Name: "Bash", Summary: "1 line", Body: "out"},
			event.TextDelta{Text: "Done."})
		clickText(t, m, "▸ Ran 2 commands")

		clickText(t, m, "  ↳ Bash first … · 1 line")

		assert.Equal(t, []string{"", "▾ Ran 2 commands", "  ↳ Bash first … · 1 line", "      $ first", "        second", "      out", "  ↳ Bash first … · 1 line", "", "Done."}, body(m))
	})
}

func TestShadedBoxStylesSpansOnWrappedRows(t *testing.T) {
	th := mocha()
	set, _ := skill.NewSet("skill", []skill.Skill{{Name: "a"}}, nil)
	spans := func(text string) []app.Span { return app.Spans(text, set, true, false) }
	text := "hello world /skill:a ultracode end"

	flat := texts(shadedLines("❯ ", shade(th), text, nil, 20, th))
	got := texts(shadedLines("❯ ", shade(th), text, spans, 20, th))

	require.Len(t, got, len(flat))
	for i := range got {
		assert.Equal(t, ansi.Strip(flat[i]), ansi.Strip(got[i]))
	}
	assert.Equal(t, flat[1], got[1])
	assert.Contains(t, got[2], spanStyle(th, app.KindCommand).Render("/skill:a"))
	assert.Contains(t, got[2], spanStyle(th, app.KindCommand).Render("ultracode"))
}

func TestCommandHint(t *testing.T) {
	th := mocha()
	dim, muted, success, errc, warn := fg(th.dim), fg(th.muted), fg(th.success), fg(th.error), fg(th.warning)
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		c    event.UserCommand
		o    commandOptions
		want string
	}{
		{"queued", event.UserCommand{State: event.CommandQueued}, commandOptions{}, "queued"},
		{"running", event.UserCommand{State: event.CommandRunning, Started: now.Add(-12 * time.Second)}, commandOptions{Now: now, BackgroundKey: "ctrl+b", StopKey: "esc"}, "running 12s · ctrl+b to background · esc to stop"},
		{"running at one second", event.UserCommand{State: event.CommandRunning, Started: now.Add(-time.Second)}, commandOptions{Now: now, BackgroundKey: "ctrl+b"}, "running"},
		{"running before the delay", event.UserCommand{State: event.CommandRunning, Started: now.Add(-(hintDelay - 1))}, commandOptions{Now: now, BackgroundKey: "ctrl+b", StopKey: "esc"}, "running"},
		{"running at the delay", event.UserCommand{State: event.CommandRunning, Started: now.Add(-hintDelay)}, commandOptions{Now: now, BackgroundKey: "ctrl+b", StopKey: "esc"}, "running 2s · ctrl+b to background · esc to stop"},
		{"running without keys", event.UserCommand{State: event.CommandRunning, Started: now.Add(-3 * time.Second)}, commandOptions{Now: now}, "running 3s"},
		{"exited", event.UserCommand{State: event.CommandExited, Exit: "exit 0", Elapsed: 12 * time.Second}, commandOptions{}, "exit 0 · 12s"},
		{"exited unread", event.UserCommand{State: event.CommandExited, Exit: "exit 0", Elapsed: 12 * time.Second}, commandOptions{Unread: true}, "exit 0 · 12s · unread"},
		{"exited under a second", event.UserCommand{State: event.CommandExited, Exit: "exit 0", Elapsed: 10 * time.Millisecond}, commandOptions{}, "exit 0"},
		{"failed", event.UserCommand{State: event.CommandExited, Exit: "exit 1", Failed: true, Elapsed: 12 * time.Second}, commandOptions{Unread: true}, "exit 1 · 12s · unread"},
		{"stopped", event.UserCommand{State: event.CommandStopped, Elapsed: 12 * time.Second}, commandOptions{Unread: true}, "stopped after 12s · unread"},
		{"stopped under a second", event.UserCommand{State: event.CommandStopped}, commandOptions{}, "stopped"},
		{"moved", event.UserCommand{State: event.CommandMoved, Elapsed: 12 * time.Second}, commandOptions{}, "moved to background after 12s"},
		{"moved under a second", event.UserCommand{State: event.CommandMoved}, commandOptions{}, "moved to background"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.o.Frame = spinnerFrame(now)
			got := commandHintRows(tc.c, tc.o, th)
			require.Len(t, got, 1)
			assert.Equal(t, "  "+commandTone(tc.c).marker("↳", spinnerFrame(now))+" "+tc.want, ansi.Strip(got[0]))
		})
	}

	t.Run("colours", func(t *testing.T) {
		hint := func(c event.UserCommand, o commandOptions) string {
			o.Frame = spinnerFrame(now)
			return commandHintRows(c, o, th)[0]
		}
		exited := hint(event.UserCommand{State: event.CommandExited, Exit: "exit 0", Elapsed: 12 * time.Second}, commandOptions{Unread: true})
		assert.Contains(t, exited, success.Render("exit 0"))
		assert.Contains(t, exited, dim.Render(" · 12s · unread"))

		failed := hint(event.UserCommand{State: event.CommandExited, Exit: "exit 1", Failed: true, Elapsed: 12 * time.Second}, commandOptions{})
		assert.Contains(t, failed, errc.Render("exit 1 · 12s"))

		stopped := hint(event.UserCommand{State: event.CommandStopped, Elapsed: 12 * time.Second}, commandOptions{})
		assert.Contains(t, stopped, warn.Render("stopped after 12s"))

		assert.Contains(t, hint(event.UserCommand{State: event.CommandQueued}, commandOptions{}), dim.Render("queued"))
		assert.Contains(t, hint(event.UserCommand{State: event.CommandMoved, Elapsed: 12 * time.Second}, commandOptions{}), dim.Render("moved to background after 12s"))
		assert.Contains(t, hint(event.UserCommand{State: event.CommandRunning, Started: now.Add(-hintDelay)}, commandOptions{Now: now, StopKey: "esc"}), muted.Render("running 2s · esc to stop"))
	})
}

func TestCommandRowsBox(t *testing.T) {
	th := mocha()
	got := commandRows(event.UserCommand{Command: "ls -la", State: event.CommandExited, Exit: "exit 0"}, commandOptions{Lines: 10}, 20, th)
	blank := commandShade(th).Render(strings.Repeat(" ", 20))
	assert.Equal(t, blank, got[0].text)
	assert.Equal(t, blank, got[2].text)
	assert.True(t, strings.HasPrefix(got[1].text, commandShade(th).Foreground(th.error).Render("! ")), "the glyph is error on the command shade")
	assert.Contains(t, got[1].text, commandShade(th).Foreground(th.text).Render("ls -la"+strings.Repeat(" ", 12)))
	assert.Equal(t, line{}, got[3], "a blank row follows the box")
	assert.Equal(t, "  ↳ exit 0", ansi.Strip(got[4].text))
	assert.Contains(t, got[4].text, fg(th.success).Render("exit 0"))
	assert.Len(t, got, 5, "no output, no rows")
}

func TestCommandRowsOutput(t *testing.T) {
	th := mocha()
	numbered := func(n int) string {
		var ls []string
		for i := 1; i <= n; i++ {
			ls = append(ls, fmt.Sprintf("l%d", i))
		}
		return strings.Join(ls, "\n") + "\n\n"
	}
	c := event.UserCommand{Command: "seq", State: event.CommandExited, Exit: "exit 0", Output: numbered(12)}
	h := hit{kind: hitOutput, id: "k"}
	tail := func(from, to int) []string {
		var out []string
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprintf("      l%d", i))
		}
		return out
	}
	rows := func(c event.UserCommand, o commandOptions) []string {
		var out []string
		for _, l := range commandRows(c, o, 40, th)[4:] {
			out = append(out, ansi.Strip(l.text))
		}
		return out
	}

	assert.Equal(t, append([]string{"  ↳ exit 0", "      … 2 earlier lines"}, tail(3, 12)...), rows(c, commandOptions{Lines: 10}))
	assert.Equal(t, append([]string{"  ↳ exit 0"}, tail(1, 12)...), rows(c, commandOptions{Lines: 10, Expanded: true}))
	c.Output = numbered(10)
	assert.Equal(t, append([]string{"  ↳ exit 0"}, tail(1, 10)...), rows(c, commandOptions{Lines: 10}), "exactly the limit is not cut")
	c.Output = numbered(7)
	assert.Equal(t, append([]string{"  ↳ exit 0", "      … 2 earlier lines"}, tail(3, 7)...), rows(c, commandOptions{Lines: 5}))

	for _, l := range commandRows(c, commandOptions{Lines: 5, Hit: h}, 40, th)[4:5] {
		assert.Equal(t, h, l.hit, "the hint row toggles the output")
	}
	assert.Equal(t, hit{}, commandRows(c, commandOptions{Lines: 5, Hit: h}, 40, th)[1].hit)
	c.Output = ""
	assert.Equal(t, hit{}, commandRows(c, commandOptions{Hit: h}, 40, th)[4].hit, "nothing to toggle")
}

func TestUserCommandBlockShowsInTheTranscript(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.UserCommand{Command: "echo hi", State: event.CommandExited, Exit: "exit 0", Elapsed: 2 * time.Second, Output: "hi\n"})
	assert.Equal(t, []string{"", "", "! echo hi", "", "", "  ↳ exit 0 · 2s", "      hi"}, body(m))
}

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// goTest is a Bash call, "go test ./..." as typed.
func goTest(id string) event.ToolStart {
	return event.ToolStart{CallID: id, Name: "Bash", Title: "Bash go test ./...", Action: tool.Action{Verb: tool.Verb{Base: "Run", Past: "Ran"}, One: "command", Many: "commands"}}
}

func numbered(n int) string {
	var ls []string
	for i := 1; i <= n; i++ {
		ls = append(ls, fmt.Sprintf("line %d", i))
	}
	return strings.Join(ls, "\n")
}

// shown is what the transcript's blocks draw at now, as plain rows without the
// blank rows between blocks; c and f carry over between calls like the model's.
func shown(tr *transcript.Transcript, c *renderCache, f *folds, now time.Time) []string {
	var out []string
	for _, b := range tr.Blocks() {
		for _, l := range c.lines(b, f.of(b), nil, "", testRenderTime(now), 60, mocha()) {
			out = append(out, strings.TrimRight(ansi.Strip(l.text), " "))
		}
	}
	return out
}

func liveTranscript(evs ...event.Event) (*transcript.Transcript, *renderCache, *folds) {
	var tr transcript.Transcript
	for _, ev := range evs {
		tr.Apply(ev)
	}
	f := newFolds()
	return &tr, &renderCache{}, &f
}

func TestRunningRowShowsItsClockOnlyAfterHintDelay(t *testing.T) {
	for name, start := range map[string]event.ToolStart{
		"bash":     goTest("a"),
		"any tool": {CallID: "a", Name: "WebFetch", Title: "WebFetch https://go.dev/doc", Action: readAction},
	} {
		tr, c, f := liveTranscript(start, event.ToolBegan{CallID: "a", At: t0})
		spinning := func(now time.Time) string { return spinnerFrame(now) + " " + start.Title }

		assert.Equal(t, []string{spinning(t0)}, shown(tr, c, f, t0), name)
		assert.Equal(t, []string{spinning(t0.Add(hintDelay - time.Millisecond))}, shown(tr, c, f, t0.Add(hintDelay-time.Millisecond)), name)
		assert.Equal(t, []string{spinning(t0.Add(hintDelay)), "  ↳ 2s"}, shown(tr, c, f, t0.Add(hintDelay)), name)
		assert.Equal(t, []string{spinning(t0.Add(72 * time.Second)), "  ↳ 1m 12s"}, shown(tr, c, f, t0.Add(72*time.Second)), name)
		assert.Empty(t, c.entries, "a running row is never stored")
	}

	_, _, f := liveTranscript()
	row := transcript.Call{ID: "a", State: transcript.Running, Title: "Bash x", Began: t0, ActiveSince: t0}
	text, h := callLine(row, "", t0.Add(time.Minute))
	assert.Equal(t, "1m 0s", text)
	assert.Equal(t, hit{}, h, "a running row has nothing to open")
	assert.Equal(t, []bool{false}, func() []bool { f.all = true; return f.of(transcript.Row{Call: row}).expanded }(), "not even under expand-all")

	th := mocha()
	rows := renderRow(row, blockFolds{expanded: []bool{false}}, "", testRenderTime(t0.Add(time.Minute)), 40, th).rows
	assert.Equal(t, fg(th.muted).Render("  ↳ ")+fg(th.muted).Render("1m 0s"), rows[1].text, "running is muted")
}

func TestRunningWebRowShowsProgressInline(t *testing.T) {
	const title = "Fetch example.com"
	start := event.ToolStart{CallID: "w", Name: "WebFetch", Title: title}
	progress := event.ToolProgress{CallID: "w", Text: "downloading"}
	tr, c, f := liveTranscript(start, event.ToolBegan{CallID: "w", At: t0}, progress)
	early, later := t0.Add(hintDelay-time.Millisecond), t0.Add(8*time.Second)
	assert.Equal(t, []string{spinnerFrame(early) + " " + title}, shown(tr, c, f, early))
	assert.Equal(t, []string{spinnerFrame(later) + " " + title, "  ↳ downloading · 8s"}, shown(tr, c, f, later))

	progress.Text = "answering from page"
	tr.Apply(progress)
	assert.Equal(t, []string{spinnerFrame(later) + " " + title, "  ↳ answering from page · 8s"}, shown(tr, c, f, later))
	assert.Empty(t, c.entries)

	tr.Apply(event.ToolEnd{CallID: "w", Summary: "3 lines"})
	assert.Equal(t, []string{"• " + title, "  ↳ 3 lines"}, shown(tr, c, f, later))
}

func TestRunningWebGroupMemberShowsWaitBeforeProgress(t *testing.T) {
	tr, c, f := liveTranscript(start("a"), okOut("a", "1 line", "x"),
		event.ToolStart{CallID: "w", Name: "WebSearch", Title: "Search the web"},
		event.ToolWaiting{CallID: "w", On: policy.WaitApproval, Since: t0},
		event.ToolProgress{CallID: "w", Text: "searching"})
	now := t0.Add(8 * time.Second)
	assert.Contains(t, strings.Join(shown(tr, c, f, now), "\n"), "Search the web · waiting for approval")

	tr.Apply(event.ToolWaiting{CallID: "w", On: policy.NotWaiting})
	assert.Contains(t, strings.Join(shown(tr, c, f, now), "\n"), "Search the web · queued")

	tr.Apply(event.ToolBegan{CallID: "w", At: now})
	got := shown(tr, c, f, now)
	assert.Len(t, got, 3, "progress adds no body row")
	assert.Contains(t, got[2], "Search the web · searching · 0s")
}

func TestRunningBashRowShowsTheEndOfItsOutput(t *testing.T) {
	tr, c, f := liveTranscript(goTest("a"), event.ToolBegan{CallID: "a", At: t0}, event.ToolOutput{CallID: "a", Text: numbered(42) + "\n"})

	assert.Equal(t, []string{spinnerFrame(t0.Add(time.Second)) + " Bash go test ./..."}, shown(tr, c, f, t0.Add(time.Second)), "no line or output until hintDelay")
	assert.Equal(t, []string{
		spinnerFrame(t0.Add(12*time.Second)) + " Bash go test ./...", "  ↳ 12s",
		"      … 37 earlier lines", "      line 38", "      line 39", "      line 40", "      line 41", "      line 42",
	}, shown(tr, c, f, t0.Add(12*time.Second)))

	tr.Apply(event.ToolOutput{CallID: "a", Text: "short"})
	assert.Equal(t, []string{spinnerFrame(t0.Add(13*time.Second)) + " Bash go test ./...", "  ↳ 13s", "      short"}, shown(tr, c, f, t0.Add(13*time.Second)), "the newest output replaces the last")

	th := mocha()
	rows := c.lines(tr.Blocks()[0], f.of(tr.Blocks()[0]), nil, "", testRenderTime(t0.Add(13*time.Second)), 40, th)
	assert.Equal(t, fg(th.muted).Render("short"), strings.TrimLeft(rows[2].text, " "))
}

func TestSettledBashRowDropsItsClockAndOutput(t *testing.T) {
	tr, c, f := liveTranscript(goTest("a"), event.ToolBegan{CallID: "a", At: t0}, event.ToolOutput{CallID: "a", Text: numbered(42)},
		event.ToolEnd{CallID: "a", Name: "Bash", Summary: "42 lines", Body: numbered(42)})

	assert.Equal(t, []string{"• Bash go test ./...", "  ↳ 42 lines"}, shown(tr, c, f, t0.Add(time.Minute)))
}

func TestFailedAndInterruptedBashRowsHideTheirLiveOutput(t *testing.T) {
	want := []string{"      … 37 earlier lines", "      line 38", "      line 39", "      line 40", "      line 41", "      line 42"}
	for name, tc := range map[string]struct {
		end  event.ToolEnd
		line string
	}{
		"failed":      {event.ToolEnd{CallID: "a", Name: "Bash", IsError: true, Summary: "exit code 1 · 42 lines", Body: numbered(42)}, "  ↳ exit code 1 · 42 lines"},
		"interrupted": {event.ToolEnd{CallID: "a", Name: "Bash", IsError: true, Kind: event.EndInterrupted, Body: numbered(42)}, "  ↳ interrupted"},
	} {
		tr, c, f := liveTranscript(goTest("a"), event.ToolBegan{CallID: "a", At: t0}, event.ToolOutput{CallID: "a", Text: numbered(42)})
		assert.Equal(t, want, shown(tr, c, f, t0.Add(12*time.Second))[2:], name)
		tr.Apply(tc.end)

		assert.Equal(t, []string{"• Bash go test ./...", tc.line}, shown(tr, c, f, t0.Add(12*time.Second)), name)

		f.expanded["a"] = true
		opened := shown(tr, c, f, t0.Add(12*time.Second))
		assert.Len(t, opened, 2+42, "%s: opened it is the whole body", name)
		assert.Equal(t, "      line 1", opened[2])
	}
}

func TestInterruptedRowIsYellowAndClickable(t *testing.T) {
	th := mocha()
	c := transcript.Call{ID: "a", State: transcript.Unfinished, Title: "Bash x", Body: "out"}
	rows := renderRow(c, blockFolds{expanded: []bool{false}}, "", testRenderTime(t0), 40, th).rows
	assert.Equal(t, fg(th.warning).Render("  ↳ ")+fg(th.warning).Render("interrupted"), rows[1].text)
	assert.Equal(t, hit{kind: hitOutput, id: "a"}, rows[1].hit)

	c.Body = ""
	assert.Equal(t, hit{}, renderRow(c, blockFolds{expanded: []bool{false}}, "", testRenderTime(t0), 40, th).rows[1].hit, "nothing printed and no cut command")
}

func TestWaitingMarksShowOnlyAfterHintDelayAndNeverTheClock(t *testing.T) {
	tr, c, f := liveTranscript(goTest("a"), event.ToolWaiting{CallID: "a", On: policy.WaitReview, Since: t0})
	title := "• Bash go test ./..."

	assert.Equal(t, []string{title}, shown(tr, c, f, t0.Add(time.Second)))
	assert.Equal(t, []string{title, "  ↳ waiting for classifier"}, shown(tr, c, f, t0.Add(hintDelay)))

	tr.Apply(event.ToolWaiting{CallID: "a", On: policy.WaitApproval, Since: t0.Add(5 * time.Second)})
	assert.Equal(t, []string{title, "  ↳ waiting for approval"}, shown(tr, c, f, t0.Add(hintDelay)), "review turns into approval in place, still counted from the first wait")
	assert.Len(t, tr.Blocks(), 1)

	tr.Apply(event.ToolWaiting{CallID: "a", On: policy.NotWaiting})
	tr.Apply(event.ToolBegan{CallID: "a", At: t0.Add(time.Minute)})
	assert.Equal(t, []string{spinnerFrame(t0.Add(65*time.Second)) + " Bash go test ./...", "  ↳ 5s"}, shown(tr, c, f, t0.Add(65*time.Second)))
}

// TestACallDueIsNeverBlankUntilItSettles steps one call through review,
// approval, the end of the wait, its start and its run, alone and in a group:
// once its line is due, no step blanks it.
func TestACallDueIsNeverBlankUntilItSettles(t *testing.T) {
	steps := []struct {
		name string
		ev   event.Event
		want string
	}{
		{"review", event.ToolWaiting{CallID: "b", On: policy.WaitReview, Since: t0}, "waiting for classifier"},
		{"approval", event.ToolWaiting{CallID: "b", On: policy.WaitApproval, Since: t0.Add(time.Second)}, "waiting for approval"},
		{"wait ended", event.ToolWaiting{CallID: "b", On: policy.NotWaiting}, "queued"},
		{"began", event.ToolBegan{CallID: "b", At: t0.Add(5 * time.Second)}, " 0s"},
		{"output", event.ToolOutput{CallID: "b", Text: "x"}, " 0s"},
	}
	for name, lead := range map[string][]event.Event{
		"alone":    nil,
		"in group": {event.ToolStart{CallID: "a", Name: "Read", Title: "Read a.go", Action: readAction}, event.ToolEnd{CallID: "a", Summary: "1 line"}},
	} {
		t.Run(name, func(t *testing.T) {
			tr, c, f := liveTranscript(lead...)
			tr.Apply(goTest("b"))
			due := t0.Add(5 * time.Second)
			for _, step := range steps {
				tr.Apply(step.ev)
				assert.Contains(t, strings.Join(shown(tr, c, f, due), "\n"), step.want, step.name)
				assert.NotContains(t, strings.Join(shown(tr, c, f, t0.Add(time.Second)), "\n"), step.want, step.name+": not due yet")
			}
		})
	}
}

func TestACallAwaitingApprovalNeverShowsRunning(t *testing.T) {
	call := transcript.Call{ID: "a", State: transcript.Running, Title: "t", Began: t0, Waiting: policy.WaitApproval, ActiveSince: t0.Add(10 * time.Second)}
	for _, now := range []time.Duration{time.Second, 11 * time.Second, time.Minute} {
		text, _ := callLine(call, "", t0.Add(now))
		assert.Contains(t, []string{"", "waiting for approval"}, text)
	}
}

func TestRunningCallNamesTheBackgroundKeyOnlyWhenItActs(t *testing.T) {
	call := transcript.Call{ID: "a", State: transcript.Running, Title: "Bash x", Began: t0, ActiveSince: t0, Backgroundable: true}
	for name, tc := range map[string]struct {
		call transcript.Call
		bg   string
		now  time.Duration
		want string
	}{
		"with the flag and a key": {call, "ctrl+b", 12 * time.Second, "12s · ctrl+b to background"},
		"at hintDelay":            {call, "ctrl+b", hintDelay, "2s · ctrl+b to background"},
		"under hintDelay":         {call, "ctrl+b", hintDelay - time.Millisecond, ""},
		"without the flag":        {transcript.Call{ID: "a", State: transcript.Running, Title: "Bash x", Began: t0, ActiveSince: t0}, "ctrl+b", 12 * time.Second, "12s"},
		"without a key":           {call, "", 12 * time.Second, "12s"},
	} {
		text, _ := callLine(tc.call, tc.bg, t0.Add(tc.now))
		assert.Equal(t, tc.want, text, name)
	}

	waiting := call
	waiting.Waiting, waiting.ActiveSince = policy.WaitApproval, t0
	text, _ := callLine(waiting, "ctrl+b", t0.Add(12*time.Second))
	assert.Equal(t, "waiting for approval", text, "not while it waits")
	waiting.Waiting = policy.WaitReview
	text, _ = callLine(waiting, "ctrl+b", t0.Add(12*time.Second))
	assert.Equal(t, "waiting for classifier", text, "not while the classifier has it")

	th := mocha()
	rows := renderRow(call, blockFolds{expanded: []bool{false}}, "ctrl+b", testRenderTime(t0.Add(12*time.Second)), 60, th).rows
	assert.Equal(t, fg(th.muted).Render("  ↳ ")+fg(th.muted).Render("12s · ctrl+b to background"), rows[1].text)
	member := renderGroup(transcript.Group{Calls: []transcript.Call{call}}, blockFolds{open: true, expanded: []bool{false}}, "ctrl+b", testRenderTime(t0.Add(12*time.Second)), 60, th, callBody)
	frame := spinnerFrame(t0.Add(12 * time.Second))
	assert.Contains(t, plainRows(texts(member)), "  "+frame+" Bash x · 12s · ctrl+b to background")
}

func TestRowSpinsWhileItRuns(t *testing.T) {
	th := mocha()
	call := transcript.Call{ID: "a", State: transcript.Running, Title: "t", Began: t0, ActiveSince: t0}
	title := func(c transcript.Call, now time.Time) string {
		return renderRow(c, blockFolds{expanded: []bool{false}}, "", testRenderTime(now), 40, th).rows[0].text
	}
	dot := fg(th.muted).Render("• ") + fg(th.text).Render("t")
	frame := func(now time.Time) string {
		return fg(th.muted).Render(spinnerFrame(now)+" ") + fg(th.text).Render("t")
	}

	assert.Equal(t, frame(t0), title(call, t0), "from the first frame after it began")
	assert.Equal(t, frame(t0.Add(hintDelay)), title(call, t0.Add(hintDelay)))
	assert.Contains(t, spinner.MiniDot.Frames, spinnerFrame(t0.Add(hintDelay)))
	assert.NotEqual(t, title(call, t0.Add(hintDelay)), title(call, t0.Add(hintDelay+spinner.MiniDot.FPS)), "the frame advances")

	notBegun := call
	notBegun.Began = time.Time{}
	assert.Equal(t, dot, title(notBegun, t0.Add(12*time.Second)), "no spinner before it begins")

	for _, on := range []policy.Wait{policy.WaitApproval, policy.WaitReview} {
		waiting := call
		waiting.Waiting, waiting.ActiveSince = on, t0
		assert.Equal(t, dot, title(waiting, t0.Add(12*time.Second)), "no spinner while it waits")
	}
}

func TestGroupMarksItsRunningMembersAndTitle(t *testing.T) {
	th := mocha()
	muted, text, dim := fg(th.muted), fg(th.text), fg(th.dim)
	done := transcript.Call{ID: "a", State: transcript.OK, Title: "Read a.go", Summary: "1 line", Action: readAction}
	running := transcript.Call{ID: "b", State: transcript.Running, Title: "Bash x", Began: t0, ActiveSince: t0, Action: goTest("b").Action}
	waiting := transcript.Call{ID: "c", State: transcript.Running, Title: "Read c.go", Waiting: policy.WaitApproval, ActiveSince: t0, Action: readAction}
	draw := func(now time.Time) []line {
		return renderGroup(transcript.Group{Calls: []transcript.Call{done, running, waiting}}, blockFolds{expanded: []bool{false, false, false}}, "", testRenderTime(now), 60, th, callBody)
	}

	early := t0.Add(hintDelay - time.Millisecond)
	before := draw(early)
	assert.Equal(t, muted.Render("• ")+text.Render("Read 1 file")+text.Render(", ")+muted.Render("2 running"), before[0].text)
	assert.Equal(t, dim.Render("  ↳ ")+text.Render("Read a.go")+dim.Render(" · ")+dim.Render("1 line"), before[1].text, "a finished sibling keeps its dim arrow")
	assert.Equal(t, muted.Render("  "+spinnerFrame(early)+" ")+text.Render("Bash x"), before[2].text, "spins before the running hint shows")

	now := t0.Add(12 * time.Second)
	after := draw(now)
	assert.Equal(t, before[0], after[0], "the summary never spins")
	assert.Equal(t, before[1], after[1])
	assert.Equal(t, muted.Render("  "+spinnerFrame(now)+" ")+text.Render("Bash x")+dim.Render(" · ")+muted.Render("12s"), after[2].text)
	assert.Equal(t, muted.Render("  ↳ ")+text.Render("Read c.go")+dim.Render(" · ")+muted.Render("waiting for approval"), after[3].text)

	next := draw(now.Add(spinner.MiniDot.FPS))
	assert.Equal(t, after[0], next[0])
	assert.NotEqual(t, after[2].text, next[2].text, "only the executing member spins")
	assert.Equal(t, after[3], next[3])
}

func TestGroupColoursItsSummaryAndMemberStates(t *testing.T) {
	th := mocha()
	text, dim, warn, errc := fg(th.text), fg(th.dim), fg(th.warning), fg(th.error)
	g := transcript.Group{Calls: []transcript.Call{
		{ID: "a", State: transcript.Failed, Title: "a.go", Summary: "failed", Action: readAction},
		{ID: "b", State: transcript.OK, Title: "b.go", Summary: "3 lines", Action: readAction},
		{ID: "c", State: transcript.Denied, Title: "c.go", Summary: "denied"},
		{ID: "d", State: transcript.Rejected, Title: "d.go", Summary: "rejected"},
		{ID: "e", State: transcript.Unfinished, Title: "e.go"},
	}}
	for _, tc := range []struct {
		glyph        string
		sealed, open bool
		marker       lipgloss.Style
		neutral      lipgloss.Style
	}{
		{"• ", false, false, fg(th.muted), text},
		{"▸ ", true, false, dim, dim},
		{"▾ ", true, true, text, text},
	} {
		g.Sealed = tc.sealed
		n := tc.neutral
		rows := renderGroup(g, blockFolds{open: tc.open, expanded: make([]bool, len(g.Calls))}, "", renderTime{}, 80, th, callBody)
		assert.Equal(t, tc.marker.Render(tc.glyph)+errc.Render("Failed to read 1 file")+n.Render(", ")+n.Render("read 1 file")+n.Render(", ")+
			warn.Render("1 denied")+n.Render(", ")+warn.Render("1 rejected")+n.Render(", ")+warn.Render("1 interrupted"), rows[0].text)
		if tc.sealed {
			assert.Equal(t, hit{kind: hitHandle, id: g.Key()}, rows[0].hit)
		} else {
			assert.Equal(t, hit{}, rows[0].hit)
		}
		if tc.sealed && !tc.open {
			assert.Len(t, rows, 1)
			continue
		}
		require.Len(t, rows, 6)
		for i, member := range []struct {
			style lipgloss.Style
			hint  string
		}{
			{errc, "failed"}, {dim, "3 lines"}, {warn, "denied"}, {warn, "rejected"}, {warn, "interrupted"},
		} {
			assert.Equal(t, member.style.Render("  ↳ ")+text.Render(g.Calls[i].Title)+dim.Render(" · ")+member.style.Render(member.hint), rows[1+i].text)
		}
	}
}

func overflowingGroup(editFailed bool) []event.Event {
	fetch := tool.Action{Verb: tool.Verb{Base: "Fetch", Past: "Fetched"}, One: "page", Many: "pages"}
	list := tool.Action{Verb: tool.Verb{Base: "List", Past: "Listed"}, One: "directory", Many: "directories"}
	change := tool.Action{Verb: tool.Verb{Base: "Change", Past: "Changed"}, One: "file", Many: "files", Changes: true}
	return []event.Event{
		start("é"),
		event.ToolEnd{CallID: "é", IsError: true, Summary: "failed while opening 世界", Body: "output"},
		goTest("b"),
		event.ToolEnd{CallID: "b", IsError: true, Summary: "exit 1"},
		event.ToolStart{CallID: "w", Name: "WebFetch", Title: "Fetch example.com", Action: fetch},
		event.ToolEnd{CallID: "w", IsError: true},
		event.ToolStart{CallID: "l", Name: "LS", Title: "List internal", Action: list},
		event.ToolEnd{CallID: "l", IsError: true},
		event.ToolStart{CallID: "e", Name: "Edit", Title: "Edit main.go", Done: "Edited main.go", Action: change},
		event.ToolEnd{CallID: "e", IsError: editFailed},
		event.TextDelta{Text: "Done."},
	}
}

func TestGroupColoursOverflowByOutcome(t *testing.T) {
	th := mocha()
	dim, red := fg(th.dim), fg(th.error)
	head := dim.Render("▸ ") + red.Render("Failed to read 1 file") + dim.Render(", ") + red.Render("failed to run 1 command") +
		dim.Render(", ") + red.Render("failed to fetch 1 page") + dim.Render(", ")
	for _, tc := range []struct {
		name       string
		editFailed bool
		tail       string
	}{
		{"mixed", false, dim.Render("and 2 other calls") + red.Render(" (1 failed)")},
		{"all failed", true, red.Render("and 2 other calls failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, _, _ := liveTranscript(overflowingGroup(tc.editFailed)...)
			g := tr.Blocks()[0].(transcript.Group)
			rows := renderGroup(g, blockFolds{}, "", renderTime{}, 120, th, callBody)
			require.Len(t, rows, 1)
			assert.Equal(t, head+tc.tail, rows[0].text)
		})
	}
}

func TestRetryRowCountsDownThenReadsStatic(t *testing.T) {
	tr, c, f := liveTranscript(event.Retry{Attempt: 1, Max: 3, Until: t0.Add(6 * time.Second), Reason: "overloaded"})

	assert.Equal(t, []string{"κ Retrying (attempt 1/3) in 6s: overloaded"}, shown(tr, c, f, t0))
	assert.Equal(t, []string{"κ Retrying (attempt 1/3) in 6s: overloaded"}, shown(tr, c, f, t0.Add(1)), "seconds round up")
	assert.Equal(t, []string{"κ Retrying (attempt 1/3) in 1s: overloaded"}, shown(tr, c, f, t0.Add(5500*time.Millisecond)))
	assert.Equal(t, []string{"κ Retrying (attempt 1/3): overloaded"}, shown(tr, c, f, t0.Add(6*time.Second)), "due")
	assert.Empty(t, c.entries, "a counting retry is never stored")

	tr.Apply(event.TextDelta{Text: "hello"})
	assert.Equal(t, "κ Retrying (attempt 1/3): overloaded", shown(tr, c, f, t0)[0], "followed, it stops counting")
	assert.Len(t, c.entries, 2)

	tr, c, f = liveTranscript(event.Retry{Attempt: 2, Max: 3, Until: t0.Add(time.Second)})
	assert.Equal(t, []string{"κ Retrying (attempt 2/3) in 1s"}, shown(tr, c, f, t0), "no reason, no colon")
	assert.Equal(t, fg(mocha().muted).Render("κ ")+fg(mocha().muted).Render("Retrying (attempt 2/3) in 1s"), c.lines(tr.Blocks()[0], blockFolds{}, nil, "", testRenderTime(t0), 40, mocha())[0].text)
}

func TestGroupDrawsItsRunningMemberLikeARow(t *testing.T) {
	tr, c, f := liveTranscript(start("a"), okOut("a", "120 lines", "x"), start("b"), okOut("b", "80 lines", "x"), goTest("c"))
	rows := func(now time.Time) []string { return shown(tr, c, f, now) }

	assert.Equal(t, []string{"• Read 2 files, 1 running", "  ↳ a.go · 120 lines", "  ↳ b.go · 80 lines", "  ↳ Bash go test ./..."}, rows(t0), "a call that has not begun has no hint")

	*c = renderCache{}
	tr.Apply(event.ToolBegan{CallID: "c", At: t0})
	tr.Apply(event.ToolOutput{CallID: "c", Text: numbered(42)})
	frame := spinnerFrame(t0.Add(12 * time.Second))
	assert.Equal(t, []string{
		"• Read 2 files, 1 running", "  ↳ a.go · 120 lines", "  ↳ b.go · 80 lines", "  " + frame + " Bash go test ./... · 12s",
		"      … 37 earlier lines", "      line 38", "      line 39", "      line 40", "      line 41", "      line 42",
	}, rows(t0.Add(12*time.Second)))
	assert.Empty(t, c.entries, "a group with a running member that began is never stored")

	th := mocha()
	ls := c.lines(tr.Blocks()[0], f.of(tr.Blocks()[0]), nil, "", testRenderTime(t0.Add(12*time.Second)), 40, th)
	dim, muted, text := fg(th.dim), fg(th.muted), fg(th.text)
	assert.Equal(t, muted.Render("• ")+text.Render("Read 2 files")+text.Render(", ")+muted.Render("1 running"), ls[0].text)
	assert.Equal(t, dim.Render("  ↳ ")+text.Render("a.go")+dim.Render(" · ")+dim.Render("120 lines"), ls[1].text)
	assert.Equal(t, muted.Render("  "+frame+" ")+text.Render("Bash go test ./...")+dim.Render(" · ")+muted.Render("12s"), ls[3].text)
	assert.Equal(t, hit{}, ls[3].hit, "running members are inert")

	tr.Apply(event.ToolEnd{CallID: "c", Name: "Bash", Summary: "42 lines", Body: numbered(42)})
	assert.Equal(t, []string{"• Read 2 files, ran 1 command", "  ↳ a.go · 120 lines", "  ↳ b.go · 80 lines", "  ↳ Bash go test ./... · 42 lines"}, rows(t0.Add(13*time.Second)), "it succeeds in place")
}

func TestGroupMemberWaitingForApprovalAndFailing(t *testing.T) {
	tr, c, f := liveTranscript(start("a"), okOut("a", "120 lines", "x"), event.ToolStart{CallID: "w", Name: "WebFetch", Title: "WebFetch https://example.com", Action: tool.Action{Verb: tool.Verb{Base: "Fetch", Past: "Fetched"}, One: "page", Many: "pages"}},
		event.ToolWaiting{CallID: "w", On: policy.WaitApproval, Since: t0})

	assert.Equal(t, []string{"• Read 1 file, 1 running", "  ↳ a.go · 120 lines", "  ↳ WebFetch https://example.com · waiting for approval"}, shown(tr, c, f, t0.Add(3*time.Second)))
	assert.Equal(t, []string{"• Read 1 file, 1 running", "  ↳ a.go · 120 lines", "  ↳ WebFetch https://example.com"}, shown(tr, c, f, t0.Add(time.Second)))

	tr.Apply(event.ToolEnd{CallID: "w", Name: "WebFetch", IsError: true, Summary: "exit code 1", Body: "boom"})
	assert.Equal(t, []string{"• Read 1 file, failed to fetch 1 page", "  ↳ a.go · 120 lines", "  ↳ WebFetch https://example.com · exit code 1"}, shown(tr, c, f, t0.Add(4*time.Second)), "a failed call keeps its place, with no automatic output")
}

func TestRunningMemberIsNeverExpanded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 40, 30)
		send(m, start("a"), okOut("a", "1 line", "out a"), goTest("b"), event.ToolBegan{CallID: "b", At: time.Now()}, event.ToolOutput{CallID: "b", Text: "tail"})
		time.Sleep(3 * time.Second)
		m.Update(m.spinner.Tick())
		frame := spinnerFrame(time.Now())
		want := []string{"", "• Read 1 file, 1 running", "  ↳ a.go · 1 line", "  " + frame + " Bash go test ./... · 3s", "      tail"}
		require.Equal(t, want, body(m))

		clickText(t, m, "  "+frame+" Bash go test ./... · 3s")
		assert.Equal(t, want, body(m), "its line is inert")

		press(m, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
		require.True(t, m.view().folds.all)
		assert.Equal(t, []string{"", "• Read 1 file, 1 running", "  ↳ a.go · 1 line", "      out a", "  " + frame + " Bash go test ./... · 4s", "      tail"}, body(m), "expand-all opens the settled member only")
	})
}

func TestLiveGroupDoesNotWrapAnOpenedSettledMemberAgain(t *testing.T) {
	var c renderCache
	th := mocha()
	settled := transcript.Call{ID: "a", State: transcript.OK, Title: "Bash x", Summary: "1 line", Body: strings.Repeat("word ", 30)}
	running := transcript.Call{ID: "b", State: transcript.Running, Title: "Bash y", Began: t0, ActiveSince: t0, Live: "tail"}
	g := transcript.Group{Calls: []transcript.Call{settled, running}}
	f := blockFolds{expanded: []bool{true, false}}

	c.lines(g, f, nil, "", testRenderTime(t0.Add(3*time.Second)), 40, th)
	require.Empty(t, c.entries, "a live group is drawn anew")
	first := c.bodies["a"].rows
	require.NotEmpty(t, first)

	c.lines(g, f, nil, "", testRenderTime(t0.Add(4*time.Second)), 40, th)
	assert.Same(t, &first[0], &c.bodies["a"].rows[0], "a tick keeps the settled member's rows")

	assert.NotSame(t, &first[0], &c.callBody(settled, true, t0, 20, th)[0], "a new body width wraps again")
	changed := settled
	changed.Body = "other"
	assert.Equal(t, []string{"other"}, plainRows(texts(c.callBody(changed, true, t0, 20, th))), "a changed call wraps again")

	c.lines(g, f, nil, "", testRenderTime(t0), 41, th)
	assert.Len(t, c.bodies, 1, "a new width drops the memo with the cache")
	assert.NotSame(t, &first[0], &c.bodies["a"].rows[0])

	done := running
	done.State, done.Began, done.Live, done.Summary = transcript.OK, time.Time{}, "", "ok"
	c.lines(transcript.Group{Calls: []transcript.Call{settled, done}, Sealed: true}, blockFolds{open: true, expanded: []bool{true, false}}, nil, "", testRenderTime(t0), 41, th)
	assert.Empty(t, c.bodies, "a settled group keeps one copy, in its entry")
	assert.Len(t, c.entries, 1)
}

func TestCommandRowCutsItsOutputToRows(t *testing.T) {
	th := mocha()
	c := event.UserCommand{Command: "seq", State: event.CommandExited, Exit: "exit code 0", Output: numbered(12)}
	rows := plainRows(texts(commandRows(c, commandOptions{Lines: 4}, 40, th)))
	assert.Equal(t, []string{"      … 8 earlier lines", "      line 9", "      line 10", "      line 11", "      line 12"}, rows[len(rows)-5:])

	c.Output = strings.Repeat("long ", 20)
	rows = plainRows(texts(commandRows(c, commandOptions{Lines: 2}, 40, th)))
	assert.NotContains(t, strings.Join(rows, "\n"), "earlier", "a line that shows its last rows is not counted")
}

func TestCommandTailDropsTrailingBlankLines(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   []string
	}{
		{"a\nb\nc\n", []string{"      … 1 earlier lines", "      b", "      c"}},
		{"a\nb\nc\n\n", []string{"      … 1 earlier lines", "      b", "      c"}},
		{"old\rnew\r\nx\r\n\r\n", []string{"      new", "      x"}},
	} {
		c := event.UserCommand{Command: "x", State: event.CommandExited, Exit: "exit 0", Output: tc.output}
		rows := plainRows(texts(commandRows(c, commandOptions{Lines: 2}, 40, mocha())))
		assert.Equal(t, tc.want, rows[len(rows)-len(tc.want):], tc.output)
	}
}

// spanTexts is the text under each row's spans, one string per span.
func spanTexts(rows []line) [][]string {
	out := make([][]string, len(rows))
	for i, r := range rows {
		for _, s := range r.spans {
			out[i] = append(out[i], ansi.Strip(ansi.Cut(r.text, s.from, s.to)))
		}
	}
	return out
}

// spanText is the text of the spans of rows put together as their joins say,
// the first span of a row being what joins it to the row above.
func spanText(rows []line) string {
	var b strings.Builder
	started := false
	for _, r := range rows {
		for i, s := range r.spans {
			if i == 0 {
				switch {
				case s.join == joinSpace:
					b.WriteByte(' ')
				case s.join == joinLine && started:
					b.WriteByte('\n')
				}
				started = true
			}
			b.WriteString(ansi.Strip(ansi.Cut(r.text, s.from, s.to)))
		}
	}
	return b.String()
}

func TestWrapLinesRecordHowRowsJoin(t *testing.T) {
	for _, tc := range []struct {
		text  string
		width int
		want  []join
	}{
		{"one two three", 7, []join{joinLine, joinSpace}},
		{"abcdefghij", 4, []join{joinLine, joinNone, joinNone}},
		{"a\nb", 10, []join{joinLine, joinLine}},
		{"a\n\nb", 10, []join{joinLine, joinLine, joinLine}},
		{"a\tb c", 6, []join{joinLine, joinSpace}},
		{"abcde -f", 5, []join{joinLine, joinNone, joinNone}},
		{"well-known", 5, []join{joinLine, joinNone}},
	} {
		rows := wrapLines(tc.text, tc.width)
		var got []join
		for _, r := range rows {
			require.Len(t, r.spans, 1, tc.text)
			assert.Equal(t, 0, r.spans[0].from)
			assert.Equal(t, lipgloss.Width(r.text), r.spans[0].to)
			got = append(got, r.spans[0].join)
		}
		assert.Equal(t, tc.want, got, tc.text)
		assert.Equal(t, clean(tc.text), spanText(rows), "the spans give back the text")
	}
	assert.Equal(t, [][]string{{"a"}, {""}, {"b"}}, spanTexts(wrapLines("a\n\nb", 10)), "a blank line is an empty line of text")
	assert.Equal(t, joinLine, spanned("abc", []string{"xyz"})[0].spans[0].join, "a row not in the text starts a line")
}

func TestRowFitsFromTheCentreOut(t *testing.T) {
	r := row{
		head: "  ", sep: " | ",
		left:  []rowEntry{{text: "Alpha"}, {text: "Bravo"}, {text: "Chris"}},
		right: []rowEntry{{text: "Xenia"}, {text: "Yanni"}, {text: "Zelda"}},
	}
	for _, tc := range []struct {
		width int
		want  []string
	}{
		{47, []string{"Alpha", "Bravo", "Chris", "Xenia", "Yanni", "Zelda"}},
		{39, []string{"Alpha", "Bravo", "Xenia", "Yanni", "Zelda"}},
		{31, []string{"Alpha", "Bravo", "Yanni", "Zelda"}},
		{23, []string{"Alpha", "Yanni", "Zelda"}},
		{20, []string{"Alpha", "Zelda"}},
	} {
		got := r.fit(tc.width)
		assert.Equal(t, tc.want, strings.Fields(strings.ReplaceAll(got, "|", "")), "width %d", tc.width)
		assert.Len(t, got, tc.width)
		assert.True(t, strings.HasSuffix(got, "Zelda  "), "width %d", tc.width)
	}
}

func TestRowFitsJoinedStyledUnicode(t *testing.T) {
	th := mocha()
	first := fg(th.text).Render("世界 café tools") + "👩"
	second := "💻" + fg(th.text).Render("!")
	right := fg(th.success).Render("完了")
	r := row{head: "  ○ ", left: []rowEntry{{text: first}, {text: second}}, sep: "\u200d", right: []rowEntry{{text: right}}}
	whole := r.head + first + r.sep + second
	const exact = 29 // 22 cells for left, 1 for the gap and 6 for right.

	assert.Equal(t, whole+" "+right+"  ", r.fit(exact))
	assert.Equal(t, r.head+first+" "+right+"  ", r.fit(exact-1))
	assert.Equal(t, r.head+strings.Repeat(" ", exact-12)+right+"  ", r.fit(exact-2))

	r.right = nil
	assert.Equal(t, whole, r.fit(22))
	assert.Equal(t, whole, r.fit(exact), "an empty right side adds no padding")
}

func TestFlushRightUsesDisplayCellsAndKeepsStylesAndSpans(t *testing.T) {
	th := mocha()
	left := line{
		text:  "  " + fg(th.text).Bold(true).Render("世界·café!!"),
		hit:   hit{kind: hitOutput, id: "left"},
		spans: make([]span, 2, 4),
	}
	left.spans[0] = span{from: 2, to: 6, join: joinSpace}
	left.spans[1] = span{from: 7, to: 13}
	right := fg(th.success).Render("🎉 完了")
	const exact = 22 // 13 cells for left, 2 for the gap and 7 for right.

	_, ok := flushRight(left, right, exact-1)
	assert.False(t, ok, "a one-cell gap does not fit")
	for _, width := range []int{exact, 30} {
		row, ok := flushRight(left, right, width)
		require.True(t, ok)
		assert.Equal(t, left.text+strings.Repeat(" ", width-20)+right, row.text)
		assert.Equal(t, width, ansi.StringWidth(row.text))
		assert.Equal(t, left.hit, row.hit)
		assert.Equal(t, left.spans, row.spans[:2])
		s := selection{anchor: point{0, 0}, head: point{0, width}}
		assert.Equal(t, "世界café!! 🎉 完了", s.text([]line{row}), "only one cell of the gap is copied")
		row.spans[0] = span{}
		assert.Equal(t, span{from: 2, to: 6, join: joinSpace}, left.spans[0])
		assert.Zero(t, left.spans[:cap(left.spans)][2], "appending does not write into the input backing array")
	}
}

func TestShiftPlacesTextAndCopiesSpans(t *testing.T) {
	text := fg(mocha().text).Render("界")
	s := span{to: 2, join: joinSpace, cell: cell{1, 1}, edge: 3}
	h := hit{kind: hitOutput, id: "call"}
	rows := []line{{text: text, hit: h, spans: []span{s}}, {text: "rule"}}

	got := shift(rows, 3)

	assert.Equal(t, line{text: "   " + text, hit: h, spans: []span{{from: 3, to: 5, join: joinSpace, cell: cell{1, 1}, edge: 6}}}, got[0])
	assert.Equal(t, line{text: "   rule"}, got[1], "decoration stays decoration")
	got[0].text, got[0].spans[0] = "changed", span{}
	assert.Equal(t, line{text: text, hit: h, spans: []span{s}}, rows[0], "the cached row and its spans are independent")
}

func TestStateRowClipsBeforeRecordingSpans(t *testing.T) {
	th := mocha()
	lead := "  " + stateBullet(tool.TaskFailed, "", th) + " "
	label := fg(th.text).Render("…")
	meta := fg(th.muted)
	// Only one cell remains after the visible metadata, not enough for 界.
	row := stateRow(lead, "世界", "123456789012界末", minWidth, th)
	assert.Equal(t, lead+label+"  "+meta.Render("123456789012"), row.text)
	assert.Equal(t, []span{{from: 4, to: 5}, {from: 5, to: 6}, {from: 7, to: 19}}, row.spans)

	lead = strings.Repeat(" ", minWidth-4) + lead
	row = stateRow(lead, "世界", "a long status", minWidth, th)
	assert.Equal(t, ansi.Strip(lead), ansi.Strip(row.text), "the lead fills the row")
	assert.Empty(t, row.spans)
}

func TestRowSpansHoldOnlyText(t *testing.T) {
	th := mocha()
	call := transcript.Call{ID: "a", State: transcript.Failed, Title: "t", Summary: "failed", Body: "1\n\n2"}
	rows := renderRow(call, blockFolds{expanded: []bool{true}}, "", renderTime{}, 40, th).rows
	assert.Equal(t, [][]string{{"t"}, {"failed"}, {"1"}, {""}, {"2"}}, spanTexts(rows), "the glyphs and the body's columns are not text")
	assert.Equal(t, []span{{from: 2, to: 3}}, rows[0].spans)
	assert.Equal(t, []span{{from: 4, to: 10}}, rows[1].spans)
	assert.Equal(t, []span{{from: 6, to: 6}}, rows[3].spans)

	action := tool.Action{Verb: tool.Verb{Base: "Run", Past: "Ran"}, One: "command", Many: "commands"}
	g := transcript.Group{Sealed: true, Calls: []transcript.Call{
		{ID: "a", State: transcript.OK, Title: "Bash x", Summary: "1 line", Body: "out\n\nmore", Action: action},
		{ID: "b", State: transcript.OK, Title: "Bash y", Summary: "ok", Action: action},
	}}
	rows = renderGroup(g, blockFolds{open: true, expanded: []bool{true, false}}, "", renderTime{}, 40, th, callBody)
	assert.Equal(t, [][]string{{"Ran 2 commands"}, {"Bash x · 1 line"}, {"out"}, {""}, {"more"}, {"Bash y · ok"}}, spanTexts(rows))
}

func TestUserBoxSpansHoldThePrompt(t *testing.T) {
	th := mocha()
	rows := shadedLines("❯ ", shade(th), "hello world\n\nsecond line that wraps around", nil, 16, th)
	require.Len(t, rows, 7)
	assert.Equal(t, [][]string{nil, {"hello world"}, {""}, {"second line"}, {"that wraps"}, {"around"}, nil}, spanTexts(rows), "the shaded rows above and below carry none")
	assert.Equal(t, []join{joinLine, joinLine, joinLine, joinSpace, joinSpace}, []join{rows[1].spans[0].join, rows[2].spans[0].join, rows[3].spans[0].join, rows[4].spans[0].join, rows[5].spans[0].join})

	c := event.UserCommand{Command: "ls", State: event.CommandExited, Exit: "exit 0"}
	got := commandRows(c, commandOptions{Lines: 10}, 20, th)
	assert.Equal(t, line{}, got[3], "the row between the box and its hint is decoration")
}

func TestPreviewSpansSkipTheSignColumn(t *testing.T) {
	th := mocha()
	pv := []tool.PreviewLine{{Kind: tool.Context, Text: "ctx"}, {Kind: tool.Removed, Text: "old line that wraps"}, {Kind: tool.Added, Text: "new"}}
	rows := previewLines(pv, 12, th)
	assert.Equal(t, [][]string{{"ctx"}, {"old line"}, {"that wraps"}, {"new"}}, spanTexts(rows))
	assert.Equal(t, []span{{from: 2, to: 12, join: joinSpace}}, rows[2].spans, "a wrapped row's indent is not text either")

	plainRows := previewLines(pv[:1], 12, th)
	assert.Equal(t, []span{{to: 3}}, plainRows[0].spans, "an unsigned preview has no sign column")
}

func TestTailRowsStartAtALine(t *testing.T) {
	th := mocha()
	rows := tailRows(strings.Repeat("word ", 12), 3, 10, th)
	require.Len(t, rows, 3)
	assert.Equal(t, []join{joinLine, joinSpace, joinSpace}, []join{rows[0].spans[0].join, rows[1].spans[0].join, rows[2].spans[0].join}, "a cut long line starts the first kept row")

	rows = tailRows("a\nb\nc\nd", 2, 20, th)
	assert.Equal(t, [][]string{{"… 2 earlier lines"}, {"c"}, {"d"}}, spanTexts(rows), "the count is text")
}

func TestLiveGroupKeepsTheSpansOfACachedBody(t *testing.T) {
	var c renderCache
	th := mocha()
	settled := transcript.Call{ID: "a", State: transcript.OK, Title: "Bash x", Summary: "1 line", Body: strings.Repeat("word ", 30)}
	running := transcript.Call{ID: "b", State: transcript.Running, Title: "Bash y", Began: t0, ActiveSince: t0, Live: "tail"}
	g := transcript.Group{Calls: []transcript.Call{settled, running}}
	f := blockFolds{expanded: []bool{true, false}}

	c.lines(g, f, nil, "", testRenderTime(t0.Add(3*time.Second)), 40, th)
	cached := c.bodies["a"].rows
	want := spanTexts(cached)
	spans := make([][]span, len(cached))
	for i, r := range cached {
		spans[i] = slices.Clone(r.spans)
	}

	for i := range 3 {
		c.lines(g, f, nil, "", testRenderTime(t0.Add(time.Duration(4+i)*time.Second)), 40, th)
	}
	for i, r := range c.bodies["a"].rows {
		assert.Equal(t, spans[i], r.spans, "row %d", i)
	}
	assert.Equal(t, want, spanTexts(c.bodies["a"].rows))
}
