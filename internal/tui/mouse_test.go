package tui

import (
	"fmt"
	"image/color"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/tool"
)

// reverseVideo is an SGR sequence that starts with reverse video.
var reverseVideo = regexp.MustCompile(`\x1b\[7[;m]`)

func pressAt(m *model, x, y int) {
	m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
}

func moveTo(m *model, x, y int) tea.Cmd {
	_, cmd := m.Update(tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft})
	return cmd
}

// releaseAt reports no button, as some terminals do.
func releaseAt(m *model, x, y int) tea.Cmd {
	_, cmd := m.Update(tea.MouseReleaseMsg{X: x, Y: y})
	return cmd
}

// runCopy runs a copy's clipboard writes, leaving its flash's tick unrun, and
// returns their messages.
func runCopy(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	require.NotNil(t, cmd)
	batch, ok := cmd().(tea.BatchMsg)
	require.True(t, ok)
	require.Len(t, batch, 2)
	writes, ok := batch[0]().(tea.BatchMsg)
	require.True(t, ok)
	var msgs []tea.Msg
	for _, c := range writes {
		msgs = append(msgs, c())
	}
	return msgs
}

func assertCopied(t *testing.T, m *model, cmd tea.Cmd, want string) {
	t.Helper()
	assert.Contains(t, runCopy(t, cmd), tea.SetClipboard(want)(), "copied through OSC 52")
	assert.Equal(t, []string{want}, m.clip.(*fakeClipboard).written, "and the system clipboard")
	assert.Contains(t, strings.Join(screen(m), "\n"), "copied", "on the status line, or with the key hints of the dialog in front")
}

// reversedRows is the screen rows drawn with reverse video, leaving out the
// fields' rows, where the cursor is reverse video too.
func reversedRows(m *model) []int {
	var out []int
	for i, r := range strings.Split(m.View().Content, "\n") {
		inField := slices.ContainsFunc(m.geo.fields, func(a fieldArea) bool { return i >= a.y && i < a.y+a.h })
		if !inField && reverseVideo.MatchString(r) {
			out = append(out, i)
		}
	}
	return out
}

// dragRow drags across row y from column x to toX and returns the release's
// command.
func dragRow(m *model, x, toX, y int) tea.Cmd {
	pressAt(m, x, y)
	moveTo(m, toX, y)
	return releaseAt(m, toX, y)
}

func TestSingleClickTogglesFoldAndCopiesNothing(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, sealedGroup()...)
	row := rowOf(t, m, "▸ Read 2 files")

	pressAt(m, 4, row)
	assert.Contains(t, screen(m), "▸ Read 2 files", "the fold toggles on release")
	cmd := releaseAt(m, 4, row)

	assert.Nil(t, cmd)
	assert.Contains(t, screen(m), "▾ Read 2 files")
	assert.True(t, m.ptr.sel.empty())
	assert.Empty(t, reversedRows(m))
	assert.Empty(t, m.clip.(*fakeClipboard).written)
}

func TestDragSelectsAcrossLinesAndCopies(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.Notice{Text: "first\nsecond"}, event.Notice{Text: "other"})
	row := rowOf(t, m, "κ first")

	pressAt(m, 2, row)
	assert.Nil(t, moveTo(m, 5, row+1))
	cmd := releaseAt(m, 5, row+1)

	assert.Equal(t, []int{row, row + 1}, reversedRows(m))
	assert.Contains(t, screen(m), "κ first", "the text is unchanged")
	assertCopied(t, m, cmd, "first\nsec")

	press(m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	assert.Empty(t, reversedRows(m))
}

func TestDragFoldHandleDoesNotToggle(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, sealedGroup()...)
	row := rowOf(t, m, "▸ Read 2 files")

	pressAt(m, 2, row)
	moveTo(m, 6, row)
	cmd := releaseAt(m, 6, row)

	assert.Contains(t, screen(m), "▸ Read 2 files")
	assertCopied(t, m, cmd, "Read")
}

func TestDoubleAndTripleClickSelectWordAndLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 40, 30)
		send(m, event.Notice{Text: "alpha beta gamma"})
		row := rowOf(t, m, "κ alpha beta gamma")
		click := func() tea.Cmd {
			pressAt(m, 9, row)
			return releaseAt(m, 9, row)
		}

		require.Nil(t, click())
		time.Sleep(300 * time.Millisecond)
		assertCopied(t, m, click(), "beta")

		time.Sleep(300 * time.Millisecond)
		cmd := click()
		assert.Equal(t, "alpha beta gamma", strings.TrimRight(m.ptr.sel.text(m.view().lines), " "))
		runCopy(t, cmd)

		time.Sleep(401 * time.Millisecond)
		assert.Nil(t, click(), "a press after 400 ms is a single click again")
		assert.Empty(t, reversedRows(m))
	})
}

func TestDragAfterMultiClickExtendsByWholeUnits(t *testing.T) {
	for _, tc := range []struct {
		name               string
		clicks             int
		x, row, toX, toRow int
		want               string
	}{
		{"words forwards", 2, 9, 0, 15, 0, "beta gamma"},
		{"words backwards", 2, 9, 0, 3, 0, "alpha beta"},
		{"lines forwards", 3, 4, 0, 5, 1, "alpha beta gamma\nsecond"},
		{"lines backwards", 3, 4, 1, 5, 0, "alpha beta gamma\nsecond"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _ := newTestModel(t, 40, 30)
				send(m, event.Notice{Text: "alpha beta gamma\nsecond"})
				first := rowOf(t, m, "κ alpha beta gamma")

				for range tc.clicks {
					pressAt(m, tc.x, first+tc.row)
					time.Sleep(300 * time.Millisecond)
				}
				moveTo(m, tc.toX, first+tc.toRow)
				cmd := releaseAt(m, tc.toX, first+tc.toRow)

				assertCopied(t, m, cmd, tc.want)
			})
		})
	}
}

func TestDragAnchorsViewportWhileDialogChangesGeometry(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	notices(m, 30)
	row := 2
	top, height := m.top(), m.transcriptHeight()
	text := screen(m)[row]
	require.True(t, m.view().follow)
	pressAt(m, 2, row)
	moveTo(m, 4, row)

	send(m, editApproval())

	require.Less(t, m.transcriptHeight(), height)
	assert.Equal(t, top, m.top())
	assert.Equal(t, text, screen(m)[row])
	moveTo(m, 5, row)
	assert.Equal(t, point{top + row, 5}, m.ptr.sel.head)
	releaseAt(m, 5, row)
	assert.Equal(t, m.maxOffset(), m.top(), "following resumes after release")
}

func TestDragAtTopEdgeAutoScrolls(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	notices(m, 30)
	for range 3 {
		m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	}
	top := m.top()
	require.Positive(t, top)

	pressAt(m, 3, 2)
	tick := moveTo(m, 3, 0)
	require.NotNil(t, tick, "holding the top row starts the auto-scroll")
	assert.Nil(t, moveTo(m, 4, 0), "one tick chain at a time")
	assert.Equal(t, point{top, 4}, m.ptr.sel.head)

	_, cmd := m.Update(autoScrollMsg{})
	assert.NotNil(t, cmd, "it re-arms while held at the edge")
	assert.Equal(t, top-1, m.top())
	assert.Equal(t, point{top - 1, 4}, m.ptr.sel.head)
	assert.Equal(t, point{top + 2, 3}, m.ptr.sel.anchor)

	releaseAt(m, 4, 0)
	_, cmd = m.Update(autoScrollMsg{})
	assert.Nil(t, cmd)
	assert.Equal(t, top-1, m.top(), "a tick after release does nothing")
}

func TestTranscriptDragStaysInTheTranscript(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.Notice{Text: "first"})
	typeText(m, "draft")
	row := rowOf(t, m, "κ first")
	last := m.transcriptHeight() - 1

	pressAt(m, 0, row)
	moveTo(m, 30, m.composerTop())
	cmd := releaseAt(m, 30, m.composerTop())

	assert.Equal(t, point{m.top() + last, 30}, m.ptr.sel.head, "clamped to the last transcript row")
	assert.False(t, m.composer.ta.HasSelection())
	assert.Equal(t, "draft", m.composer.value())
	assertCopied(t, m, cmd, "first")
}

func TestComposerClickReturnsFocusFromBusyAgent(t *testing.T) {
	for _, submit := range []bool{false, true} {
		t.Run(fmt.Sprintf("submit %t", submit), func(t *testing.T) {
			m, c := focused(t, explorer("t1"))
			press(m, down)
			require.Equal(t, "t1", m.rows.focus.id)
			m.composer.paste("draft")
			m.arrange()
			shown := m.shown

			pressAt(m, 7, m.composerTop())
			releaseAt(m, 7, m.composerTop())
			assert.Equal(t, agentFocus{}, m.rows.focus)
			if submit {
				press(m, enter)
				assert.Equal(t, []string{"draft"}, c.submitted)
				assert.Equal(t, []string{shown}, c.sessions)
			} else {
				press(m, keyX)
				assert.Equal(t, "draftx", m.composer.value())
				assert.Empty(t, c.calls)
				assert.Empty(t, c.stops)
			}
			assert.Equal(t, shown, m.shown)
		})
	}
}

func TestMouseOutsideComposerKeepsAgentFocus(t *testing.T) {
	m, _ := focused(t, explorer("t1"))
	press(m, down)
	want := m.rows.focus

	pressAt(m, 0, 0)
	releaseAt(m, 0, 0)
	assert.Equal(t, want, m.rows.focus)
	m.Update(tea.MouseClickMsg{X: 0, Y: m.composerTop(), Button: tea.MouseRight})
	assert.Equal(t, want, m.rows.focus)
}

func TestComposerDragNeverSelectsTranscript(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.Notice{Text: "first"})
	typeText(m, "hello world")
	top := m.composerTop()

	pressAt(m, 7, top)
	moveTo(m, 3, rowOf(t, m, "κ first"))
	cmd := releaseAt(m, 3, 0)

	assert.True(t, m.ptr.sel.empty())
	assert.Empty(t, reversedRows(m))
	assert.True(t, m.composer.ta.HasSelection())
	assertCopied(t, m, cmd, "hello")
}

func TestPressesBelowTranscriptSelectRowsAsDrawn(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, event.TurnStart{Prompt: "go"})
	send(m, event.QueueChanged{Pending: []event.Queued{{Text: "a"}}})
	typeText(m, "draft")
	top := m.composerTop()

	for _, y := range []int{m.transcriptHeight(), top - 4, top - 2, top - 1, top + 1, len(screen(m)) - 1} {
		m.clip = &fakeClipboard{}
		want := strings.TrimRight(ansi.Cut(screen(m)[y], 3, 5), " ")
		cmd := dragRow(m, 3, 5, y)
		if want == "" {
			assert.Nil(t, cmd, "row %d", y)
		} else {
			assertCopied(t, m, cmd, want)
		}
		assert.False(t, m.composer.ta.HasSelection(), "row %d", y)
	}
	assert.Equal(t, "draft", m.composer.value())
}

func TestDialogPreviewRowsSelectAndCopy(t *testing.T) {
	for _, tc := range []struct {
		name          string
		clicks, x, to int
		want          string
	}{
		{"drag", 1, 2, 7, "old"},
		{"double click", 2, 4, 4, "old"},
		{"triple click", 3, 4, 4, "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newTestModel(t, 60, 30)
			send(m, event.TurnStart{}, editApproval())
			row := rowOf(t, m, "  - old")

			for range tc.clicks - 1 {
				pressAt(m, tc.x, row)
				releaseAt(m, tc.x, row)
			}
			assertCopied(t, m, dragRow(m, tc.x, tc.to, row), tc.want)
			assert.Equal(t, []int{row}, reversedRows(m))
		})
	}
}

func TestQueuedRowAndStatusLineCopy(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	queueTwo(m, c)
	last := len(screen(m)) - 1
	pressAt(m, 4, last)
	releaseAt(m, 4, last)
	pressAt(m, 4, last)
	assertCopied(t, m, releaseAt(m, 4, last), "model-1")
	assert.True(t, m.ptr.sel.empty(), "the flash redraws the status line")

	m.clip = &fakeClipboard{}
	assertCopied(t, m, dragRow(m, 0, 3, rowOf(t, m, "❯ a")), "a")
}

func TestOneLiveSelection(t *testing.T) {
	type surface struct {
		pick func(t *testing.T, m *model)
		has  func(m *model) bool
	}
	transcript := surface{
		func(t *testing.T, m *model) { dragRow(m, 2, 7, rowOf(t, m, "κ first")) },
		func(m *model) bool { return m.ptr.selIn == regionTranscript && !m.ptr.sel.empty() },
	}
	composer := surface{
		func(_ *testing.T, m *model) { dragRow(m, 2, 7, m.composerTop()) },
		func(m *model) bool { return m.composer.ta.HasSelection() },
	}
	rows := surface{
		func(t *testing.T, m *model) { dragRow(m, 0, 3, rowOf(t, m, "❯ a")) },
		func(m *model) bool { return m.ptr.selIn == regionRows && !m.ptr.sel.empty() },
	}
	reason := surface{
		func(_ *testing.T, m *model) { a := m.geo.fields[0]; dragRow(m, a.x, a.x+5, a.y) },
		func(m *model) bool { return m.frontDialog().field().ta.HasSelection() },
	}
	for _, tc := range []struct {
		name          string
		first, second surface
		approval      bool
	}{
		{"transcript then composer", transcript, composer, false},
		{"composer then transcript", composer, transcript, false},
		{"rows then composer", rows, composer, false},
		{"composer then rows", composer, rows, false},
		{"rows then reason field", rows, reason, true},
		{"reason field then rows", reason, rows, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, c := newTestModel(t, 60, 30)
			send(m, event.Notice{Text: "first"})
			queueTwo(m, c)
			if tc.approval {
				reasonField(t, m, "alpha beta")
			}
			typeText(m, "hello world")

			tc.first.pick(t, m)
			require.True(t, tc.first.has(m))
			tc.second.pick(t, m)

			assert.False(t, tc.first.has(m))
			assert.True(t, tc.second.has(m))
		})
	}
}

// reasonField opens an approval, types draft into its reason field and
// returns where the field is drawn.
func reasonField(t *testing.T, m *model, draft string) fieldArea {
	t.Helper()
	send(m, editApproval())
	press(m, digit('3'))
	keys(m, draft)
	require.Len(t, m.geo.fields, 1)
	return m.geo.fields[0]
}

func TestReasonFieldDragCopies(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	a := reasonField(t, m, "alpha beta")
	require.True(t, strings.HasPrefix(screen(m)[a.y], "❭ 3. No  alpha beta"))

	assertCopied(t, m, dragRow(m, a.x, a.x+5, a.y), "alpha")
	assert.Equal(t, "alpha", m.frontDialog().field().ta.SelectedText())
	assert.True(t, m.ptr.sel.empty())
}

func TestReasonFieldSelectionIsReplaced(t *testing.T) {
	for name, replace := range map[string]func(m *model){
		"typing": func(m *model) { keys(m, "gamma") },
		"paste":  func(m *model) { pasteText(m, "gamma") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _ := newTestModel(t, 60, 30)
				a := reasonField(t, m, "alpha beta")

				clickTimes(m, 2, a.x+7, a.y)
				releaseAt(m, a.x+7, a.y)
				require.Equal(t, "beta", m.frontDialog().field().ta.SelectedText())
				replace(m)

				assert.Equal(t, "alpha gamma", m.frontDialog().text())
			})
		})
	}
}

func TestPressOnUnselectedFieldSelectsItsOption(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, editApproval())
	require.Len(t, m.geo.fields, 1)
	a := m.geo.fields[0]
	require.Equal(t, "  3. No  What should change?", screen(m)[a.y])

	pressAt(m, a.x, a.y)
	releaseAt(m, a.x, a.y)

	assert.Equal(t, 2, m.frontDialog().sel)
	assert.True(t, strings.HasPrefix(screen(m)[a.y], "❭ 3. No"))
	keys(m, "hi")
	assert.Equal(t, "hi", m.frontDialog().text(), "the cursor is in the field")
}

func TestApprovalEndedDuringReasonDragCopiesNothing(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	a := reasonField(t, m, "alpha beta")
	pressAt(m, a.x, a.y)
	moveTo(m, a.x+5, a.y)

	send(m, event.ApprovalEnded{Token: 1})

	assert.Nil(t, moveTo(m, a.x+7, a.y))
	assert.Nil(t, releaseAt(m, a.x+7, a.y))
	assert.Empty(t, m.clip.(*fakeClipboard).written)
}

func TestRowSelectionClearsWhenItsRowsChange(t *testing.T) {
	m, c := newTestModel(t, 60, 30)
	queueTwo(m, c)
	row := rowOf(t, m, "❯ a")
	dragRow(m, 0, 3, row)
	require.Equal(t, []int{row}, reversedRows(m))

	send(m, event.QueueChanged{Pending: []event.Queued{{Text: "c"}, {Text: "b"}}})

	require.Equal(t, row, rowOf(t, m, "❯ c"), "the rows keep their count")
	assert.True(t, m.ptr.sel.empty())
	assert.Empty(t, reversedRows(m))
}

func TestRowSelectionClearsWhenTheWorkingRowTakesItsPlace(t *testing.T) {
	m, _ := newTestModel(t, 40, 14)
	send(m, event.QueueChanged{Pending: []event.Queued{{Text: linesOf(8)}, {Text: "b"}}})
	n := len(m.below)
	y := m.transcriptHeight() + 1 + len(m.pending) - busyRows
	dragRow(m, 0, 10, y)
	require.Equal(t, regionRows, m.ptr.selIn)

	send(m, event.TurnStart{Prompt: "go"})

	require.Len(t, m.below, n, "the busy rows are paid for by queue rows")
	require.True(t, strings.HasPrefix(afterFrame(screen(m)[y]), "Working"))
	assert.True(t, m.ptr.sel.empty())
}

func TestRowSelectionSurvivesSpinnerTicks(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, m *model, c *fakeController){
		"dialog preview": func(t *testing.T, m *model, _ *fakeController) {
			send(m, event.TurnStart{}, editApproval())
			dragRow(m, 2, 7, rowOf(t, m, "  - old"))
		},
		"across the working row": func(t *testing.T, m *model, c *fakeController) {
			queueTwo(m, c)
			from := rowOf(t, m, "  ↳ queued · ctrl+enter to send now · up to edit")
			pressAt(m, 2, from)
			moveTo(m, 0, from+3)
			releaseAt(m, 0, from+3)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, c := newTestModel(t, 60, 30)
				setup(t, m, c)
				reversed := reversedRows(m)
				require.NotEmpty(t, reversed)
				working := screen(m)[m.geo.transcript+len(m.pending)+1]

				time.Sleep(spinner.MiniDot.FPS)
				m.Update(m.spinner.Tick())

				require.NotEqual(t, working, screen(m)[m.geo.transcript+len(m.pending)+1], "the spinner moved")
				assert.Equal(t, reversed, reversedRows(m))
			})
		})
	}
}

func TestWorkingRowSelectionIgnoresOnlyTheSpinner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 30)
		send(m, event.TurnStart{})
		time.Sleep(9 * time.Second)
		tick(m)
		const want = "Working… 9s"
		row := rowWith(t, m, want)
		before := screen(m)[row]
		end := m.width - 1
		pressAt(m, 0, row)
		moveTo(m, end, row)

		time.Sleep(spinner.MiniDot.FPS)
		tick(m)

		require.NotEqual(t, before, screen(m)[row], "the spinner advanced")
		require.Equal(t, want, afterFrame(screen(m)[row]), "only the frame changed")
		assertCopied(t, m, releaseAt(m, end, row), want)
		assert.Equal(t, []int{row}, reversedRows(m))

		time.Sleep(time.Second - spinner.MiniDot.FPS)
		tick(m)

		require.Equal(t, "Working… 10s", afterFrame(screen(m)[row]))
		assert.Equal(t, regionNone, m.ptr.selIn, "the elapsed text changed")
		assert.Empty(t, reversedRows(m))
	})
}

func TestDialogDragAndCopySurviveSpinnerFrames(t *testing.T) {
	for _, tc := range []struct {
		name, label, nextTime string
		open                  func(*testing.T) *model
	}{
		{"task", "sleep 30", "1m 3s", func(t *testing.T) *model {
			m, _ := tasksModel(t)
			submitText(m, "/tasks")
			return m
		}},
		{"workflow phase agent", "reviewer › users.ts", "49s", func(t *testing.T) *model {
			m, _ := workflowModel(t, 60)
			openFromRow(t, m)
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := tc.open(t)
				row := rowWith(t, m, tc.label)
				end := colOf(t, m, row, tc.label) + ansi.StringWidth(tc.label)
				advanceFrame := func() {
					before := screen(m)[row]
					time.Sleep(spinner.MiniDot.FPS)
					tick(m)
					require.NotEqual(t, before, screen(m)[row], "the selected row's spinner advanced")
				}

				pressAt(m, 0, row)
				advanceFrame()
				require.Equal(t, regionRows, m.ptr.drag.region, "the press is still held")
				moveTo(m, end, row)
				advanceFrame()
				require.Equal(t, []int{row}, reversedRows(m))
				assertCopied(t, m, releaseAt(m, end, row), tc.label)
				advanceFrame()
				assert.Equal(t, []int{row}, reversedRows(m))

				time.Sleep(time.Second)
				tick(m)
				require.Contains(t, screen(m)[row], tc.nextTime)
				assert.Equal(t, regionNone, m.ptr.selIn, "the elapsed time is selectable text")
				assert.Empty(t, reversedRows(m))
			})
		})
	}
}

func TestDragStaysInItsSurface(t *testing.T) {
	t.Run("rows", func(t *testing.T) {
		m, c := newTestModel(t, 60, 30)
		send(m, event.Notice{Text: "first"})
		queueTwo(m, c)
		row := rowOf(t, m, "❯ a")

		pressAt(m, 2, row)
		moveTo(m, 1, rowOf(t, m, "κ first"))

		assert.Equal(t, regionRows, m.ptr.selIn)
		assert.Equal(t, point{0, 1}, m.ptr.sel.head, "clamped to the first lower row")
		for _, r := range reversedRows(m) {
			assert.GreaterOrEqual(t, r, m.transcriptHeight())
		}
	})
	t.Run("composer", func(t *testing.T) {
		m, _ := newTestModel(t, 40, 30)
		typeText(m, "hello world")
		last := len(screen(m)) - 1

		pressAt(m, 2, m.composerTop())
		moveTo(m, 7, last)
		cmd := releaseAt(m, 7, last)

		assert.True(t, m.ptr.sel.empty())
		assertCopied(t, m, cmd, "hello world")
	})
}

func TestWheelInvalidatesHeldFoldClickOnlyWhenViewportMoves(t *testing.T) {
	for _, scrolls := range []bool{false, true} {
		t.Run(fmt.Sprint(scrolls), func(t *testing.T) {
			m, _ := newTestModel(t, 40, 30)
			if scrolls {
				notices(m, 30)
			}
			send(m, sealedGroup()...)
			row := rowOf(t, m, "▸ Read 2 files")
			pressAt(m, 4, row)
			top := m.top()
			m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
			if scrolls {
				require.NotEqual(t, top, m.top())
				assert.Equal(t, hit{}, m.ptr.drag.hit, "the click is cleared")
				assert.Equal(t, regionTranscript, m.ptr.drag.region, "the drag goes on")
			} else {
				require.Equal(t, top, m.top())
			}
			assert.Nil(t, releaseAt(m, 4, row))
			if scrolls {
				m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
				assert.Contains(t, screen(m), "▸ Read 2 files")
			} else {
				assert.Contains(t, screen(m), "▾ Read 2 files")
			}
			assert.Empty(t, m.clip.(*fakeClipboard).written)
		})
	}
}

func TestWheelKeepsSelectionOnItsText(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	notices(m, 30)
	row := rowOf(t, m, "κ n25")
	pressAt(m, 2, row)
	moveTo(m, 4, row)
	releaseAt(m, 4, row)
	require.Equal(t, []int{row}, reversedRows(m))

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})

	moved := rowOf(t, m, "κ n25")
	assert.Equal(t, row+wheelStep, moved)
	assert.Equal(t, []int{moved}, reversedRows(m))
}

func TestSelectionClearsOnResizeFoldSessionAndTheme(t *testing.T) {
	for name, clear := range map[string]func(m *model){
		"resize":     func(m *model) { m.Update(tea.WindowSizeMsg{Width: 50, Height: 30}) },
		"expand all": func(m *model) { press(m, ctrlO) },
		"session":    func(m *model) { send(m, event.SessionChanged{}) },
		"theme":      func(m *model) { m.Update(tea.BackgroundColorMsg{Color: color.White}) },
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := newTestModel(t, 40, 30)
			send(m, sealedGroup()...)
			row := rowOf(t, m, "Done.")
			pressAt(m, 0, row)
			moveTo(m, 3, row)
			releaseAt(m, 3, row)
			require.NotEmpty(t, reversedRows(m))

			clear(m)

			assert.True(t, m.ptr.sel.empty())
			assert.Empty(t, reversedRows(m))
		})
	}
}

func TestSelectionSurvivesABackgroundThatKeepsTheTheme(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, sealedGroup()...)
	row := rowOf(t, m, "Done.")
	pressAt(m, 0, row)
	moveTo(m, 3, row)
	releaseAt(m, 3, row)
	require.NotEmpty(t, reversedRows(m))

	m.Update(tea.BackgroundColorMsg{Color: color.Black})

	assert.NotEmpty(t, reversedRows(m))
}

func TestActiveTranscriptDragClearsWhenCoordinatesChange(t *testing.T) {
	for name, invalidate := range map[string]func(*model){
		"resize":     func(m *model) { m.Update(tea.WindowSizeMsg{Width: 50, Height: 30}) },
		"theme":      func(m *model) { m.Update(tea.BackgroundColorMsg{Color: color.White}) },
		"session":    func(m *model) { send(m, event.SessionChanged{}) },
		"expand all": func(m *model) { press(m, ctrlO) },
		"fold":       func(m *model) { m.holdTop(m.view().folds.toggleAll) },
		"key":        func(m *model) { press(m, left) },
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := newTestModel(t, 40, 30)
			notices(m, 30)
			pressAt(m, 2, 2)
			require.NotNil(t, moveTo(m, 6, 0))
			require.False(t, m.ptr.sel.empty())
			require.True(t, m.ptr.ticking)

			invalidate(m)

			assert.Equal(t, drag{}, m.ptr.drag)
			assert.True(t, m.ptr.sel.empty())
			top := m.top()
			_, cmd := m.Update(autoScrollMsg{})
			assert.Nil(t, cmd, "a late tick cannot restart the drag")
			assert.Equal(t, top, m.top())
			assert.False(t, m.ptr.ticking)
			assert.Nil(t, moveTo(m, 10, 1))
			assert.Nil(t, releaseAt(m, 10, 1))
			assert.True(t, m.ptr.sel.empty())
			assert.Empty(t, reversedRows(m))
			assert.Empty(t, m.clip.(*fakeClipboard).written)
		})
	}
}

func TestTranscriptDragWhenCandidatesConsumeViewport(t *testing.T) {
	for _, height := range []int{10, 12} {
		for _, clicks := range []int{2, 3} {
			t.Run(fmt.Sprintf("height%d/clicks%d", height, clicks), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					m, c := newMenuModel(t, 40, height)
					c.files = append(c.files, c.files[0])
					notices(m, 30)
					load := keys(m, "@")
					require.True(t, m.menu.open)
					require.Zero(t, m.menuHeight())
					m.scroll(-len(m.view().lines))
					require.Zero(t, m.top())
					for range clicks {
						pressAt(m, 8, 2)
					}
					require.Equal(t, clicks, m.ptr.drag.count)
					tick := moveTo(m, 10, m.transcriptHeight()-1)
					require.NotNil(t, tick)
					require.True(t, m.ptr.ticking)
					require.False(t, m.ptr.sel.empty())

					settle(m, load)

					require.Equal(t, 5, m.menuHeight())
					require.Zero(t, m.top())
					if height == 10 {
						require.Zero(t, m.transcriptHeight())
						require.NotPanics(t, func() { assert.Nil(t, moveTo(m, 12, 0)) })
						assert.Equal(t, drag{}, m.ptr.drag)
						assert.True(t, m.ptr.sel.empty())
						_, cmd := m.Update(tick())
						assert.Nil(t, cmd, "a pending tick cannot restart the drag")
						assert.False(t, m.ptr.ticking)
						assert.Zero(t, m.top())
						assert.Nil(t, releaseAt(m, 12, 0))
						assert.Empty(t, m.clip.(*fakeClipboard).written)
					} else {
						require.Positive(t, m.transcriptHeight())
						assert.Equal(t, regionTranscript, m.ptr.drag.region)
						assert.Nil(t, moveTo(m, 12, 0))
						assert.False(t, m.ptr.sel.empty())
						assert.NotNil(t, releaseAt(m, 12, 0))
						_, cmd := m.Update(tick())
						assert.Nil(t, cmd)
						assert.False(t, m.ptr.ticking)
					}
				})
			})
		}
	}
}

func TestActiveTranscriptDragHoldsTheLinesAndReleaseCopiesWhatWasShown(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, start("a"), okOut("a", "3 lines", "a1\na2\n"), start("b"), ok("b", "1 line"))
	row := rowOf(t, m, "  ↳ b.go · 1 line")
	pressAt(m, 4, row)
	moveTo(m, 8, row)
	held := slices.Clone(m.view().lines)

	send(m, event.TextDelta{Text: "Done."})

	assert.Equal(t, held, m.view().lines, "the group sealing waits for the drag")
	assert.True(t, m.ptr.stale)
	assert.Equal(t, regionTranscript, m.ptr.drag.region)
	assert.False(t, m.ptr.sel.empty())

	assertCopied(t, m, releaseAt(m, 8, row), "b.go")

	assert.False(t, m.ptr.stale)
	assert.NotEqual(t, held, m.view().lines, "released, the lines catch up")
	assert.True(t, m.ptr.sel.empty(), "the lines above the selection changed")
}

func TestSelectionClearsWhenLinesAboveChange(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, start("a"), okOut("a", "3 lines", "a1\na2\n"), start("b"), ok("b", "1 line"))
	row := rowOf(t, m, "  ↳ b.go · 1 line")
	pressAt(m, 4, row)
	moveTo(m, 8, row)
	releaseAt(m, 8, row)
	require.Equal(t, []int{row}, reversedRows(m))

	send(m, event.TextDelta{Text: "Done."})

	assert.True(t, m.ptr.sel.empty())
	assert.Empty(t, reversedRows(m))
}

func TestSelectionSurvivesBlockAppendedBelow(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.Notice{Text: "first"})
	row := rowOf(t, m, "κ first")
	pressAt(m, 2, row)
	moveTo(m, 7, row)
	releaseAt(m, 7, row)

	send(m, event.Notice{Text: "other"})

	assert.Equal(t, "first", m.ptr.sel.text(m.view().lines))
	assert.Equal(t, []int{row}, reversedRows(m))
}

func TestWheelOverAQuestionDialogScrollsItsPreview(t *testing.T) {
	var lines []string
	for i := range 20 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	m, _ := newTestModel(t, 90, 20)
	notices(m, 30)
	send(m, event.QuestionRequested{Token: 7, Questions: previewQuestion(strings.Join(lines, "\n\n"))})
	top := m.top()
	require.Contains(t, strings.Join(screen(m), "\n"), "more lines")

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 10, Y: m.geo.composerTop})
	assert.Contains(t, strings.Join(screen(m), "\n"), "earlier lines", "the wheel over the dialog scrolls the preview")
	assert.Equal(t, top, m.top(), "and not the transcript")

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 10, Y: m.geo.composerTop})
	assert.NotContains(t, strings.Join(screen(m), "\n"), "earlier lines")

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 10, Y: 0})
	assert.Equal(t, top-wheelStep, m.top(), "above the dialog it scrolls the transcript")
	assert.NotContains(t, strings.Join(screen(m), "\n"), "earlier lines")
}

func TestWheelOverAnApprovalAboveAQuestionScrollsTheTranscript(t *testing.T) {
	m, _ := newTestModel(t, 90, 20)
	notices(m, 30)
	send(m, event.QuestionRequested{Token: 7, Questions: previewQuestion("x")})
	send(m, event.ApprovalRequested{Title: "Bash"})
	require.NotNil(t, approvalOf(m))
	top := m.top()
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 10, Y: m.geo.composerTop})
	assert.Equal(t, top-wheelStep, m.top())
}

func TestWheelOverACutApprovalScrollsItsPreview(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	notices(m, 30)
	send(m, longApproval(50))
	top := m.top()

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 10, Y: m.geo.composerTop})
	assert.Equal(t, wheelStep, approvalOf(m).d.scroll.off)
	assert.Equal(t, top, m.top(), "and not the transcript")

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 10, Y: m.geo.composerTop})
	assert.Zero(t, approvalOf(m).d.scroll.off)

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 10, Y: 0})
	assert.Equal(t, top-wheelStep, m.top(), "above the dialog it scrolls the transcript")
	assert.Zero(t, approvalOf(m).d.scroll.off)
}

func TestWheelOverAnApprovalWhosePreviewFitsScrollsTheTranscript(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	notices(m, 30)
	send(m, editApproval())
	top := m.top()

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 10, Y: m.geo.composerTop})
	assert.Equal(t, top-wheelStep, m.top())
	assert.Zero(t, approvalOf(m).d.scroll.off)
}

// liveDrag holds a drag across the title of a running command that began 3 s
// ago, with a notice below it, and returns the row the drag is on. It must run
// in a synctest bubble.
func liveDrag(t *testing.T) (*model, int) {
	t.Helper()
	m, _ := newTestModel(t, 60, 30)
	send(m, goTest("a"), event.ToolBegan{CallID: "a", At: time.Now()}, event.Notice{Text: "below"})
	time.Sleep(3 * time.Second)
	m.Update(m.spinner.Tick())
	row := rowOf(t, m, spinnerFrame(time.Now())+" Bash go test ./...")
	pressAt(m, 2, row)
	moveTo(m, 6, row)
	require.Equal(t, regionTranscript, m.ptr.drag.region)
	return m, row
}

func TestTranscriptDragAndCopySurviveSpinnerFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, row := liveDrag(t)
		before := screen(m)[row]

		time.Sleep(spinner.MiniDot.FPS)
		tick(m)

		require.Equal(t, before, screen(m)[row], "the transcript freezes during the drag")
		assertCopied(t, m, releaseAt(m, 6, row), "Bash")
		require.NotEqual(t, before, screen(m)[row], "the frame catches up on release")
		assert.Equal(t, []int{row}, reversedRows(m))

		time.Sleep(spinner.MiniDot.FPS)
		tick(m)
		assert.Equal(t, []int{row}, reversedRows(m))
	})
}

// liveChanges is what would change the transcript's lines while a drag is held:
// a tick, output, a new block.
func liveChanges(m *model) {
	time.Sleep(time.Second)
	m.Update(m.spinner.Tick())
	send(m, event.ToolOutput{CallID: "a", Text: "one\ntwo"})
	send(m, event.Notice{Text: "newest"})
}

func TestHeldTranscriptDragKeepsItsLinesThroughLiveChangesThenCatchesUp(t *testing.T) {
	for name, end := range map[string]func(m *model, row int){
		"release":    func(m *model, row int) { releaseAt(m, 6, row) },
		"key":        func(m *model, _ int) { press(m, tea.KeyPressMsg{Code: 'x', Text: "x"}) },
		"next press": func(m *model, row int) { pressAt(m, 2, row) },
		"blur":       func(m *model, _ int) { m.Update(tea.BlurMsg{}) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, row := liveDrag(t)
				held := slices.Clone(m.view().lines)

				liveChanges(m)

				assert.Equal(t, held, m.view().lines, "the lines hold")
				assert.True(t, m.ptr.stale)
				assert.Equal(t, regionTranscript, m.ptr.drag.region)

				end(m, row)

				assert.False(t, m.ptr.stale)
				assert.NotEqual(t, held, m.view().lines)
				assert.Contains(t, body(m), "κ newest")
				assert.Contains(t, body(m), "      two")
			})
		})
	}
}

func TestReleaseCopiesWhatWasShownAndBlurCopiesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, row := liveDrag(t)
		liveChanges(m)

		assertCopied(t, m, releaseAt(m, 6, row), "Bash")
	})
	synctest.Test(t, func(t *testing.T) {
		m, _ := liveDrag(t)
		liveChanges(m)

		m.Update(tea.BlurMsg{})

		assert.Equal(t, drag{}, m.ptr.drag)
		assert.Empty(t, m.clip.(*fakeClipboard).written)
	})
}

func TestPressAfterAHoldLandsOnCurrentLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := liveDrag(t)
		stale := screen(m)
		liveChanges(m)
		below := rowOf(t, m, "κ below")

		pressAt(m, 2, below)

		require.False(t, m.ptr.stale)
		text := strings.TrimRight(ansi.Strip(m.view().lines[m.ptr.sel.anchor.line].text), " ")
		assert.Equal(t, screen(m)[below], text, "the press selects what is drawn under it")
		assert.NotEqual(t, stale[below], screen(m)[below], "which is not what the held lines had there")
	})
}

func TestWheelAndAutoScrollStayOnTheHeldLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 12)
		send(m, goTest("a"), event.ToolBegan{CallID: "a", At: time.Now()}, event.TextDelta{Text: linesOf(40)})
		time.Sleep(3 * time.Second)
		m.Update(m.spinner.Tick())
		pressAt(m, 2, 5)
		moveTo(m, 6, 5)
		held := slices.Clone(m.view().lines)

		liveChanges(m)
		m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
		moveTo(m, 6, 0)
		m.Update(autoScrollMsg{})

		assert.Equal(t, held, m.view().lines)
		assert.LessOrEqual(t, m.top(), len(held)-m.transcriptHeight())
		releaseAt(m, 6, 0)
		assert.False(t, m.ptr.stale)
	})
}

func TestReplacementPressDoesNotToggleUnseenFold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 40, 14)
		live, _ := newTestModel(t, 40, 14)
		for _, v := range []*model{m, live} {
			send(v, start("a"), okOut("a", "one", "output a"), event.Notice{Text: "between"}, start("b"), okOut("b", "two", "output b"))
		}
		row := rowOf(t, m, "• a.go")
		old := m.foldHit(tea.Mouse{X: 4, Y: row, Button: tea.MouseLeft})
		require.NotEqual(t, hitNone, old.kind)
		pressAt(m, 0, 0)
		moveTo(m, 2, 0)
		var next hit
		for i := 0; i < 20; i++ {
			ev := event.Notice{Text: fmt.Sprintf("new %d", i)}
			send(m, ev)
			send(live, ev)
			next = live.foldHit(tea.Mouse{X: 4, Y: row, Button: tea.MouseLeft})
			if next.kind != hitNone && next != old {
				break
			}
		}
		require.NotEqual(t, hitNone, next.kind)
		require.NotEqual(t, old, next)
		require.True(t, m.ptr.stale)
		time.Sleep(time.Second)
		pressAt(m, 4, row)
		require.Equal(t, next, m.foldHit(tea.Mouse{X: 4, Y: row, Button: tea.MouseLeft}))
		require.Equal(t, regionTranscript, m.ptr.drag.region)
		releaseAt(m, 4, row)
		assert.False(t, m.view().folds.expanded[next.id])
		assert.False(t, m.view().folds.open[next.id])
	})
}

func TestFoldClickKeepsHeldTopWhenDialogChangesGeometry(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	notices(m, 30)
	send(m, sealedGroup()...)
	notices(m, 5)
	row := rowOf(t, m, "▸ Read 2 files")
	top, height := m.top(), m.transcriptHeight()
	require.True(t, m.view().follow)
	pressAt(m, 4, row)
	send(m, editApproval())
	require.Less(t, m.transcriptHeight(), height)
	require.Less(t, row, m.transcriptHeight())
	releaseAt(m, 4, row)
	assert.Equal(t, top, m.top())
	assert.Contains(t, screen(m), "▾ Read 2 files")
}

// rowWith is the screen row that contains text.
func rowWith(t *testing.T, m *model, text string) int {
	t.Helper()
	i := slices.IndexFunc(screen(m), func(r string) bool { return strings.Contains(r, text) })
	require.GreaterOrEqual(t, i, 0, "%q is not on screen", text)
	return i
}

// colOf is the cell where text starts on screen row y.
func colOf(t *testing.T, m *model, y int, text string) int {
	t.Helper()
	i := strings.Index(screen(m)[y], text)
	require.GreaterOrEqual(t, i, 0, "%q is not on row %d", text, y)
	return ansi.StringWidth(screen(m)[y][:i])
}

// dragBetween presses at (x, y), moves to (toX, toY) and releases there.
func dragBetween(m *model, x, y, toX, toY int) tea.Cmd {
	pressAt(m, x, y)
	moveTo(m, toX, toY)
	return releaseAt(m, toX, toY)
}

const tableReply = "| name | value |\n|---|---|\n| a | 1 |\n| long cell text that wraps around | 2 |"

func TestDragInATableCellCopiesItsText(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.TextDelta{Text: tableReply})
	row := rowWith(t, m, "│ name")
	x := colOf(t, m, row, "value")

	cmd := dragBetween(m, x, row, x+5, row)

	assertCopied(t, m, cmd, "value")
	assert.Equal(t, []int{row}, reversedRows(m))
}

func TestDragInAShortCellStaysInIt(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.TextDelta{Text: tableReply})
	row := rowWith(t, m, "│ long cell")
	x := colOf(t, m, row, "2")

	cmd := dragBetween(m, x, row, x+5, row+1)

	assertCopied(t, m, cmd, "2")
}

func TestDragOutOfATableCellWidens(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.TextDelta{Text: tableReply})
	row := rowWith(t, m, "│ long cell")
	x := colOf(t, m, row, "2")

	cmd := dragBetween(m, x+1, row, 3, rowWith(t, m, "│ a"))

	assertCopied(t, m, cmd, "1\nlong cell text that wraps\t2")
}

func TestDragOverATableCopiesCellsTabSeparated(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.TextDelta{Text: tableReply})
	top := rowWith(t, m, "┌")
	bottom := rowWith(t, m, "└")

	cmd := dragBetween(m, 0, top, 39, bottom)

	assertCopied(t, m, cmd, "name\tvalue\na\t1\nlong cell text that wraps around\t2")
	for _, r := range reversedRows(m) {
		assert.NotContains(t, []int{top, bottom}, r, "no border is lit")
	}
}

func TestDragAcrossAWrappedQuoteCopiesOneLine(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.TextDelta{Text: "> a quote that is long enough to wrap around the row"})
	row := rowWith(t, m, "│ a quote")

	cmd := dragBetween(m, 0, row, 39, row+1)

	assertCopied(t, m, cmd, "a quote that is long enough to wrap around the row")
}

func TestDragOverANestedListKeepsItsIndent(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.TextDelta{Text: "- item that is long enough to wrap around\n  - nested\n\n    code"})
	row := rowWith(t, m, "- item")

	cmd := dragBetween(m, 0, row, 39, rowWith(t, m, "    code"))

	assertCopied(t, m, cmd, "- item that is long enough to wrap around\n  - nested\n\n    code")
}

func TestDragOverAToolRowCopiesWithoutItsGutter(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, start("a"), event.ToolEnd{CallID: "a", IsError: true, Summary: "exit code 1", Output: "boom\nbang", Body: "boom\nbang"})
	press(m, ctrlO)
	title := rowWith(t, m, "• a.go")

	cmd := dragBetween(m, 0, title, 39, rowWith(t, m, "      bang"))

	assertCopied(t, m, cmd, "a.go\nexit code 1\nboom\nbang")
	lit := reverseVideo.FindStringIndex(strings.Split(m.View().Content, "\n")[title])
	require.NotNil(t, lit)
	assert.Equal(t, "• ", ansi.Strip(strings.Split(m.View().Content, "\n")[title][:lit[0]]), "the glyph is not lit")
}

func TestWrappedMixedGroupKeepsCopyTextAndFoldHits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, minWidth, 30)
		send(m, start("a"), ok("a", "1 line"), start("é"),
			event.ToolEnd{CallID: "é", IsError: true, Summary: "failed while opening 世界", Body: "output"}, event.TextDelta{Text: "Done."})
		top := rowWith(t, m, "▸ Read 1 file")
		assertCopied(t, m, dragBetween(m, 0, top, minWidth-1, top+1), "Read 1 file, 1 failed")
		assert.Contains(t, screen(m)[top], "▸")

		clickRow(m, top+1)
		assert.Contains(t, screen(m)[top], "▾")
		first, last := rowWith(t, m, "é.go"), rowWith(t, m, "世界")
		require.Greater(t, last, first)
		m.clip = &fakeClipboard{}
		assertCopied(t, m, dragBetween(m, 0, first, minWidth-1, last), "é.go · failed while opening 世界")
		assert.NotContains(t, body(m), "      output")

		clickRow(m, last)
		assert.Contains(t, body(m), "      output")
	})
}

func TestTripleClickTakesTheWholeLineAcrossWraps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 20, 30)
		send(m, event.Notice{Text: "alpha beta gamma delta epsilon zeta"})
		row := rowWith(t, m, "κ alpha beta gamma")
		var cmd tea.Cmd
		for range 3 {
			pressAt(m, 9, row+1)
			cmd = releaseAt(m, 9, row+1)
		}

		assertCopied(t, m, cmd, "alpha beta gamma delta epsilon zeta")
	})
}

func TestWheelBelowAHeldDragDoesNotJumpBack(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	notices(m, 30)
	send(m, editApproval())
	pressAt(m, 2, 3)
	held := m.top()
	send(m, event.ApprovalEnded{Token: 1})
	require.Less(t, m.maxOffset(), held, "the transcript grew under the drag")

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	assert.Equal(t, held, m.top())
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	assert.Equal(t, held-wheelStep, m.top())
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	assert.Equal(t, held-wheelStep, m.top(), "no further than where the view was")
	releaseAt(m, 2, 3)
	assert.True(t, m.view().follow)
}

func TestPressWheelDragSelectsFromThePress(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	notices(m, 30)
	row := rowOf(t, m, "κ n25")
	pressAt(m, 2, row)
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	require.Equal(t, regionTranscript, m.ptr.drag.region)

	cmd := dragBetween(m, 2, row+wheelStep, 4, row+wheelStep)

	assertCopied(t, m, cmd, "n2")
}

func TestWheelUnderAMovedDragExtendsItsHead(t *testing.T) {
	m, _ := newTestModel(t, 40, 20)
	notices(m, 30)
	row := rowOf(t, m, "κ n25")
	pressAt(m, 2, row)
	moveTo(m, 5, row)
	anchor := m.ptr.sel.anchor

	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})

	assert.Equal(t, point{m.top() + row, 5}, m.ptr.sel.head, "the pointer is over a line three above")
	assert.Equal(t, anchor, m.ptr.sel.anchor)
}

func TestRowAboveTickingKeepsASelection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := newTestModel(t, 60, 30)
		send(m, goTest("a"), event.ToolBegan{CallID: "a", At: time.Now()}, event.Notice{Text: "below"})
		time.Sleep(3 * time.Second)
		m.Update(m.spinner.Tick())
		row := rowOf(t, m, "κ below")
		before := screen(m)
		dragBetween(m, 2, row, 6, row)
		require.Equal(t, []int{row}, reversedRows(m))

		time.Sleep(time.Second)
		m.Update(m.spinner.Tick())

		assert.NotEqual(t, before, screen(m), "a row above changed")
		assert.Equal(t, []int{row}, reversedRows(m))
	})
}

func TestSelectionPastTheNewEndIsCleared(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	send(m, event.Notice{Text: "first"})
	m.ptr.sel, m.ptr.selIn = selection{anchor: point{40, 0}, head: point{41, 3}}, regionTranscript

	m.relayout()

	assert.True(t, m.ptr.sel.empty())
}

func TestDragOverTwoTablesKeepsThemApart(t *testing.T) {
	m, _ := newTestModel(t, 40, 40)
	send(m, event.TextDelta{Text: "- | a |\n  |---|\n  | 1 |\n- | b |\n  |---|\n  | 2 |"})
	top := rowWith(t, m, "┌")

	cmd := dragBetween(m, 0, top, 39, rowWith(t, m, "└")+10)

	assertCopied(t, m, cmd, "a\n1\nb\n2")
}

func TestDragOverAnArgumentsPreviewCopiesValuesAndBlocksWithoutTheirFrame(t *testing.T) {
	m, _ := newTestModel(t, 40, 30)
	body := "a long body that wraps around it and goes on"
	a := event.ApprovalRequested{Token: 1, CallID: "c1", Title: "github/create_issue", Preview: []tool.PreviewLine{
		{Label: "title:", Text: "x"},
		{Label: "body:", Text: body},
		{Label: "notes:"},
		{Depth: 1, Text: "line one"},
		{Depth: 1, Text: "line two"},
		{Label: "reviewers:"},
		{Depth: 1, Label: "- login:", Text: "ann"},
		{Depth: 2, Label: "role:", Text: "lead"},
	}}
	send(m, event.TurnStart{}, a)
	title, bodyTop := rowWith(t, m, "title: x"), rowWith(t, m, "body: a long")
	require.Greater(t, rowWith(t, m, "notes:")-bodyTop, 1, "the value wraps")

	assertCopied(t, m, dragBetween(m, 0, title, 39, rowWith(t, m, "notes:")-1), "title: x\nbody: "+body)

	one, two := rowWith(t, m, "│ line one"), rowWith(t, m, "│ line two")
	assertCopied2 := func(cmd tea.Cmd, want string) {
		t.Helper()
		m.clip.(*fakeClipboard).written = nil
		assertCopied(t, m, cmd, want)
	}
	assertCopied2(dragBetween(m, 0, one, 39, two), "line one\nline two")

	login, role := rowWith(t, m, "- login: ann"), rowWith(t, m, "role: lead")
	assertCopied2(dragBetween(m, 0, login, 39, role), "  - login: ann\n    role: lead")
}

func TestDragOverTwoOptionRowsCopiesTheirLabels(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, event.TurnStart{}, editApproval())
	first, second := rowOf(t, m, "❭ 1. Yes"), rowOf(t, m, "  2. Yes, allow all edits this session")

	cmd := dragBetween(m, 0, first, 59, second)

	assertCopied(t, m, cmd, "1. Yes\n2. Yes, allow all edits this session")
}

func TestDragOverABtwTableCopiesCellsTabSeparated(t *testing.T) {
	m, _ := newTestModel(t, 40, 60)
	asked(m, 1, "q")
	send(m, event.SideQuestionEnded{ID: 1, Answer: "| name | value |\n|---|---|\n| a | 1 |"})
	top, bottom := rowWith(t, m, "┌"), rowWith(t, m, "└")

	cmd := dragBetween(m, 0, top, 39, bottom)

	assertCopied(t, m, cmd, "name\tvalue\na\t1")
}

func TestDragInABtwTableCellCopiesItsText(t *testing.T) {
	m, _ := newTestModel(t, 40, 60)
	asked(m, 1, "q")
	send(m, event.SideQuestionEnded{ID: 1, Answer: "| name | value |\n|---|---|\n| a | 1 |"})
	row := rowWith(t, m, "│ name")
	x := colOf(t, m, row, "value")

	cmd := dragBetween(m, x, row, x+5, row)

	assertCopied(t, m, cmd, "value")
}

// openPreviewQuestion shows a question whose first option has a code preview
// beside the options. It returns the screen row and column of the box's top
// left frame cell.
func openPreviewQuestion(t *testing.T) (m *model, top, left int) {
	t.Helper()
	m, _ = openQuestion(t, previewQuestion("```go\nfunc main() {\n  run()\n}\n```")...)
	top = rowWith(t, m, "┌")
	return m, top, colOf(t, m, top, "┌")
}

func TestDragInAPreviewBesideTheOptionsCopiesOnlyThePreview(t *testing.T) {
	m, top, left := openPreviewQuestion(t)

	cmd := dragBetween(m, left+2, top+1, left+16, top+3)

	assertCopied(t, m, cmd, "func main() {\n  run()\n}")
	assert.Equal(t, regionPane, m.ptr.selIn)
	assert.Equal(t, []int{top + 1, top + 2, top + 3}, reversedRows(m))
}

func TestDragOverTheOptionsBesideAPreviewCopiesOnlyTheLabels(t *testing.T) {
	m, top, _ := openPreviewQuestion(t)

	cmd := dragBetween(m, 0, top, 69, top+3)

	assertCopied(t, m, cmd, "1. Postgres\nabout Postgres\n2. SQLite\nabout SQLite")
	assert.Equal(t, regionRows, m.ptr.selIn)
}

func TestDragFromAPreviewOutOfItStaysInIt(t *testing.T) {
	m, top, left := openPreviewQuestion(t)

	cmd := dragBetween(m, left+4, top+1, 0, top+1)
	assertCopied(t, m, cmd, "fu")

	m.clip = &fakeClipboard{}
	cmd = dragBetween(m, left+2, top+1, left+2, top+20)
	assertCopied(t, m, cmd, "func main() {\n  run()\n}")
}

func TestPressInAPreviewOnTheCustomFieldRowSelectsThePreview(t *testing.T) {
	m, top, left := openPreviewQuestion(t)
	field := rowWith(t, m, "Type something.")
	require.GreaterOrEqual(t, field, top)
	require.LessOrEqual(t, field, top+4, "the field's row is within the box's rows")
	d := questionOf(m).current()

	pressAt(m, left+2, field)

	assert.Equal(t, regionPane, m.ptr.drag.region)
	assert.Zero(t, d.sel, "the dialog's selection stays")
	cmd := dragBetween(m, left+2, field, left+2, top+1)
	assertCopied(t, m, cmd, "func main() {\n  run()\n}")
	assert.Zero(t, d.sel)
}

func TestPressOnAPreviewsFrameThenDragSelectsItsText(t *testing.T) {
	m, top, left := openPreviewQuestion(t)

	cmd := dragBetween(m, left, top+1, left+16, top+3)

	assertCopied(t, m, cmd, "func main() {\n  run()\n}")
}

func TestPressBetweenTheOptionsAndAPreviewIsNotInIt(t *testing.T) {
	m, top, left := openPreviewQuestion(t)

	pressAt(m, left-1, top+1)

	assert.Equal(t, regionRows, m.ptr.drag.region)
}

func TestDoubleClickAWordInAPreviewCopiesIt(t *testing.T) {
	m, top, left := openPreviewQuestion(t)

	pressAt(m, left+3, top+1)
	releaseAt(m, left+3, top+1)
	cmd := dragRow(m, left+3, left+3, top+1)

	assertCopied(t, m, cmd, "func")
}

func TestDragOverAnApprovalsThreeOptionRowsCopiesTheLabelsAndTheFieldsText(t *testing.T) {
	m, _ := newTestModel(t, 60, 30)
	send(m, event.TurnStart{}, editApproval())
	first, third := rowOf(t, m, "❭ 1. Yes"), rowWith(t, m, "3. No")

	cmd := dragBetween(m, 0, first, 59, third)

	assertCopied(t, m, cmd, "1. Yes\n2. Yes, allow all edits this session\n3. No  What should change?")
}
