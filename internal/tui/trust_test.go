package tui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
)

var trustReq = app.TrustRequest{Folder: "/w/proj", Servers: []string{"docs: npx -y docs-mcp", "remote: https://example.com/mcp"}, Saved: true}

func newTrustTestModel(req app.TrustRequest) *trustModel {
	m := newTrustModel(req, config.DefaultKeys(), testThemes)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
	return m
}

// trustScreen is the view's text, one string per row, with trailing blanks trimmed.
func trustScreen(m *trustModel) []string {
	return plainRows(strings.Split(m.View().Content, "\n"))
}

// trustPress sends msg and reports whether the program quit.
func trustPress(m *trustModel, msg tea.KeyPressMsg) bool {
	_, cmd := m.Update(msg)
	if cmd == nil {
		return false
	}
	_, quit := cmd().(tea.QuitMsg)
	return quit
}

func TestTrustRows(t *testing.T) {
	rule := strings.Repeat("─", 60)
	assert.Equal(t, append(make([]string, 12),
		rule,
		"  Do you trust this folder?",
		"  /w/proj",
		"",
		"  Its .mcp.json declares MCP servers that Kopi would",
		"  start. They run with your permissions.",
		"    docs: npx -y docs-mcp",
		"    remote: https://example.com/mcp",
		"",
		"  Trusting it also covers the instruction files in its",
		"  subfolders and anything the folder adds later.",
		"",
		"❭ 1. Yes, trust this folder",
		"  2. Yes, for this run only",
		"  3. No, don't trust",
		"",
		"  enter to choose · esc to decide later",
		rule,
	), trustScreen(newTrustTestModel(trustReq)))
	assert.True(t, newTrustTestModel(trustReq).View().AltScreen)
}

func TestTrustKeepsTheMarginOnLongPaths(t *testing.T) {
	path := "/" + strings.Repeat("a", 76)
	m := newTrustTestModel(app.TrustRequest{Folder: path, Saved: true})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	rows := plainRows(m.rows())
	rule := strings.Repeat("─", 80)
	assert.Equal(t, []string{rule, "  Do you trust this folder?", "  " + path[:76], "  a"}, rows[:4])
	assert.Equal(t, rule, rows[len(rows)-1])
}

func TestTrustRowsWithNothingToList(t *testing.T) {
	rule := strings.Repeat("─", 60)
	assert.Equal(t, append(make([]string, 17),
		rule,
		"  Do you trust this folder?",
		"  /w/scratch",
		"",
		"  Trusting it also covers the instruction files in its",
		"  subfolders and anything the folder adds later.",
		"",
		"❭ 1. Yes, trust this folder",
		"  2. Yes, for this run only",
		"  3. No, don't trust",
		"",
		"  enter to choose · esc to decide later",
		rule,
	), trustScreen(newTrustTestModel(app.TrustRequest{Folder: "/w/scratch", Saved: true})))

	assert.Equal(t, append(make([]string, 16),
		rule,
		"  Do you trust this folder?",
		"  /home/u",
		"",
		"  Trusting it also covers the instruction files in its",
		"  subfolders and anything the folder adds later.",
		"",
		"  The answer holds for this run only.",
		"",
		"❭ 1. Yes, trust this folder",
		"  2. No, don't trust",
		"",
		"  enter to choose · esc to decide later",
		rule,
	), trustScreen(newTrustTestModel(app.TrustRequest{Folder: "/home/u"})))
}

func TestTrustRowsListInstructionFiles(t *testing.T) {
	rule := strings.Repeat("─", 60)
	files := []string{"/w/AGENTS.md", "/w/proj/CLAUDE.md"}
	filesOnly := app.TrustRequest{Folder: "/w/proj", Instructions: files, Saved: true}
	assert.Equal(t, append(make([]string, 12),
		rule,
		"  Do you trust this folder?",
		"  /w/proj",
		"",
		"  Kopi would add these instruction files to the model's",
		"  instructions:",
		"    /w/AGENTS.md",
		"    /w/proj/CLAUDE.md",
		"",
		"  Trusting it also covers the instruction files in its",
		"  subfolders and anything the folder adds later.",
		"",
		"❭ 1. Yes, trust this folder",
		"  2. Yes, for this run only",
		"  3. No, don't trust",
		"",
		"  enter to choose · esc to decide later",
		rule,
	), trustScreen(newTrustTestModel(filesOnly)))

	both := trustReq
	both.Instructions = files
	assert.Equal(t, append(make([]string, 7),
		rule,
		"  Do you trust this folder?",
		"  /w/proj",
		"",
		"  Its .mcp.json declares MCP servers that Kopi would",
		"  start. They run with your permissions.",
		"    docs: npx -y docs-mcp",
		"    remote: https://example.com/mcp",
		"",
		"  Kopi would add these instruction files to the model's",
		"  instructions:",
		"    /w/AGENTS.md",
		"    /w/proj/CLAUDE.md",
		"",
		"  Trusting it also covers the instruction files in its",
		"  subfolders and anything the folder adds later.",
		"",
		"❭ 1. Yes, trust this folder",
		"  2. Yes, for this run only",
		"  3. No, don't trust",
		"",
		"  enter to choose · esc to decide later",
		rule,
	), trustScreen(newTrustTestModel(both)))
}

// trustReach is every row the prompt shows while the page keys scroll its lists
// from the top to the end.
func trustReach(m *trustModel) []string {
	var seen []string
	for prev := ""; ; trustPress(m, pgDown) {
		rows := trustScreen(m)
		if strings.Join(rows, "\n") == prev {
			return seen
		}
		prev = strings.Join(rows, "\n")
		seen = append(seen, rows...)
	}
}

func TestTrustRowsScrollTheInstructionFilesBelowTheServers(t *testing.T) {
	req := trustReq
	req.Servers = []string{"a: a-mcp", "b: b-mcp", "c: c-mcp", "d: d-mcp", "e: e-mcp"}
	req.Instructions = []string{"/w/AGENTS.md"}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	rows := trustScreen(m)
	assert.Len(t, rows, 20)
	assert.Equal(t, []string{"  Its .mcp.json declares MCP servers that Kopi would", "  start. They run with your permissions.", "    a: a-mcp", "    b: b-mcp", "    c: c-mcp", "    d: d-mcp", "    e: e-mcp", "  … 7 more lines"}, rows[4:12])
	assert.Contains(t, strings.Join(rows, "\n"), scrollHint(&m.keys))
	assert.Contains(t, trustReach(m), "    /w/AGENTS.md")
}

func TestTrustRowsScrollInstructionFilesToTheHeight(t *testing.T) {
	req := app.TrustRequest{Folder: "/w/proj", Saved: true}
	for i := range 20 {
		req.Instructions = append(req.Instructions, fmt.Sprintf("/w/%d/AGENTS.md", i))
	}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 18})
	rows := trustScreen(m)
	assert.Len(t, rows, 18)
	assert.Equal(t, strings.Repeat("─", 60), rows[0])
	assert.Equal(t, "  Do you trust this folder?", rows[1])
	assert.Equal(t, "  /w/proj", rows[2])
	assert.Equal(t, []string{"    /w/0/AGENTS.md", "    /w/1/AGENTS.md", "    /w/2/AGENTS.md", "  … 20 more lines"}, rows[6:10])
	assert.Equal(t, []string{"  " + scrollHint(&m.keys) + " · enter to choose", "  esc to decide later"}, rows[15:17])
	reached := trustReach(m)
	for i := range 20 {
		assert.Contains(t, reached, fmt.Sprintf("    /w/%d/AGENTS.md", i))
	}
	rows = trustScreen(m)
	assert.Len(t, rows, 18)
	assert.Equal(t, strings.Repeat("─", 60), rows[0])
	assert.Equal(t, "❭ 1. Yes, trust this folder", rows[11])
	assert.Equal(t, []string{"  " + scrollHint(&m.keys) + " · enter to choose", "  esc to decide later"}, rows[15:17])
}

func TestTrustRowsScrollBack(t *testing.T) {
	req := trustReq
	req.Servers = []string{"a: a-mcp", "b: b-mcp", "c: c-mcp", "d: d-mcp", "e: e-mcp"}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 17})
	top := trustScreen(m)
	assert.NotContains(t, top, "    e: e-mcp")
	trustReach(m)
	assert.Contains(t, trustScreen(m), "    e: e-mcp")
	for range 10 {
		trustPress(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	}
	assert.Equal(t, top, trustScreen(m))
}

func TestTrustRowsKeepTheFolderAndPagingAtShortHeights(t *testing.T) {
	for _, height := range []int{9, 10} {
		m := newTrustTestModel(trustReq)
		m.Update(tea.WindowSizeMsg{Width: 60, Height: height})
		rows := trustScreen(m)
		rule := strings.Repeat("─", 60)
		assert.Len(t, rows, height)
		assert.Equal(t, rule, rows[0])
		assert.Equal(t, rule, rows[len(rows)-1])
		assert.Contains(t, rows, "  /w/proj")
		assert.Contains(t, rows, "❭ 1. Yes, trust this folder")
		assert.Contains(t, rows, "  2. Yes, for this run only")
		assert.Contains(t, rows, "  3. No, don't trust")
		assert.Contains(t, strings.Join(rows, "\n"), scrollHint(&m.keys))
		assert.Positive(t, m.dialog.scroll.visible)
	}
}

func TestTrustRowsShowTheScrollHintOnlyWhileCut(t *testing.T) {
	m := newTrustTestModel(trustReq)
	assert.NotContains(t, strings.Join(trustScreen(m), "\n"), "to scroll")
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 14})
	assert.Contains(t, strings.Join(trustScreen(m), "\n"), scrollHint(&m.keys))
}

func TestTrustRowsScrollWrappedInstructionPaths(t *testing.T) {
	path := "/w/" + strings.Repeat("a", 60) + "/AGENTS.md"
	req := app.TrustRequest{Folder: "/w/proj", Instructions: []string{path, path, "/w/AGENTS.md"}, Saved: true}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 17})
	rows := trustScreen(m)
	assert.Equal(t, "  /w/proj", rows[2])
	assert.Equal(t, []string{"    /w/" + strings.Repeat("a", 51), "    " + strings.Repeat("a", 9) + "/AGENTS.md", "  … 6 more lines"}, rows[6:9])
	assert.Contains(t, trustReach(m), "    /w/AGENTS.md")

	m.Update(tea.WindowSizeMsg{Width: 60, Height: 23})
	rows = trustScreen(m)
	assert.Equal(t, rows[8:10], rows[10:12])
	assert.Contains(t, rows, "    /w/AGENTS.md")
	assert.NotContains(t, strings.Join(rows, "\n"), "more lines")
}

func TestTrustRowsScrollWrappedInstructionPathsAtANarrowWidth(t *testing.T) {
	path := "/w/" + strings.Repeat("a", 30) + "/AGENTS.md"
	req := app.TrustRequest{Folder: "/w/proj", Saved: true}
	for range 20 {
		req.Instructions = append(req.Instructions, path)
	}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 30, Height: 27})
	rows := trustScreen(m)
	require.Len(t, rows, 27)
	assert.Equal(t, strings.Repeat("─", 30), rows[0])
	assert.Equal(t, "  Do you trust this folder?", rows[1])
	assert.Equal(t, "  /w/proj", rows[2])
	assert.Equal(t, "  … 36 more lines", rows[17])
	assert.Equal(t, []string{
		"",
		"❭ 1. Yes, trust this folder",
		"  2. Yes, for this run only",
		"  3. No, don't trust",
		"",
		"  pgup/pgdown to scroll",
		"  enter to choose",
		"  esc to decide later",
		strings.Repeat("─", 30),
	}, rows[18:])
	reached := trustReach(m)
	assert.Contains(t, reached, "    /w/"+strings.Repeat("a", 21))
	assert.Contains(t, reached, "    "+strings.Repeat("a", 9)+"/AGENTS.md")
}

func TestTrustRowsKeepTheServersInViewWhileInstructionFilesScroll(t *testing.T) {
	req := trustReq
	for range 20 {
		req.Instructions = append(req.Instructions, "/w/AGENTS.md")
	}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	rows := trustScreen(m)
	assert.Len(t, rows, 20)
	assert.Equal(t, "  Do you trust this folder?", rows[1])
	assert.Equal(t, "  /w/proj", rows[2])
	assert.Contains(t, rows, "  Its .mcp.json declares MCP servers that Kopi would")
	assert.Contains(t, rows, "  start. They run with your permissions.")
	assert.Contains(t, rows, "    docs: npx -y docs-mcp")
	assert.Contains(t, rows, "  … 23 more lines")
	assert.Contains(t, strings.Join(rows, "\n"), scrollHint(&m.keys))
	assert.Contains(t, trustReach(m), "    /w/AGENTS.md")
}

func TestTrustRowsListSkillFolders(t *testing.T) {
	rule := strings.Repeat("─", 60)
	skillsOnly := app.TrustRequest{Folder: "/w/proj", Skills: []string{"/w/.agents/skills", "/w/proj/.agents/skills"}, Saved: true}
	assert.Equal(t, append(make([]string, 13),
		rule,
		"  Do you trust this folder?",
		"  /w/proj",
		"",
		"  Kopi would load the skills in these folders:",
		"    /w/.agents/skills",
		"    /w/proj/.agents/skills",
		"",
		"  Trusting it also covers the instruction files in its",
		"  subfolders and anything the folder adds later.",
		"",
		"❭ 1. Yes, trust this folder",
		"  2. Yes, for this run only",
		"  3. No, don't trust",
		"",
		"  enter to choose · esc to decide later",
		rule,
	), trustScreen(newTrustTestModel(skillsOnly)))

	all := trustReq
	all.Instructions = []string{"/w/AGENTS.md"}
	all.Skills = []string{"/w/proj/.agents/skills"}
	rows := trustScreen(newTrustTestModel(all))
	assert.Equal(t, []string{
		"  Its .mcp.json declares MCP servers that Kopi would",
		"  start. They run with your permissions.",
		"    docs: npx -y docs-mcp",
		"    remote: https://example.com/mcp",
		"",
		"  Kopi would add these instruction files to the model's",
		"  instructions:",
		"    /w/AGENTS.md",
		"",
		"  Kopi would load the skills in these folders:",
		"    /w/proj/.agents/skills",
		"",
		"  Trusting it also covers the instruction files in its",
		"  subfolders and anything the folder adds later.",
		"",
	}, rows[slices.Index(rows, "  Do you trust this folder?")+3:][:15])
}

func TestTrustRowsScrollSkillFolders(t *testing.T) {
	req := app.TrustRequest{Folder: "/w/proj", Skills: []string{"/a/.agents/skills", "/b/.agents/skills", "/c/.agents/skills"}, Saved: true}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 13})
	rows := trustScreen(m)
	assert.Len(t, rows, 13)
	assert.NotContains(t, rows, "    /c/.agents/skills")
	reached := trustReach(m)
	assert.Contains(t, reached, "    /a/.agents/skills")
	assert.Contains(t, reached, "    /c/.agents/skills")
}

func TestTrustChoices(t *testing.T) {
	unsaved := trustReq
	unsaved.Saved = false
	for _, tt := range []struct {
		name string
		req  app.TrustRequest
		keys []tea.KeyPressMsg
		want app.TrustChoice
	}{
		{name: "enter trusts the folder", req: trustReq, keys: []tea.KeyPressMsg{enter}, want: app.TrustFolder},
		{name: "down then enter trusts for this run", req: trustReq, keys: []tea.KeyPressMsg{down, enter}, want: app.TrustRun},
		{name: "digit 3 denies", req: trustReq, keys: []tea.KeyPressMsg{digit('3')}, want: app.TrustDeny},
		{name: "unsaved 2 denies", req: unsaved, keys: []tea.KeyPressMsg{digit('2')}, want: app.TrustDeny},
		{name: "unsaved 3 does nothing", req: unsaved, keys: []tea.KeyPressMsg{digit('3'), up, enter}, want: app.TrustFolder},
		{name: "cancel", req: trustReq, keys: []tea.KeyPressMsg{down, ctrlC}, want: app.TrustCancelled},
		{name: "interrupt cancels", req: trustReq, keys: []tea.KeyPressMsg{escape}, want: app.TrustCancelled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newTrustTestModel(tt.req)
			quit := false
			for _, k := range tt.keys {
				require.False(t, quit, "a key after the prompt ended")
				quit = trustPress(m, k)
			}
			assert.True(t, quit)
			assert.Equal(t, tt.want, m.choice)
		})
	}
}

func TestTrustRowsHideTheRunOptionWhenNothingIsSaved(t *testing.T) {
	req := trustReq
	req.Saved = false
	rows := trustScreen(newTrustTestModel(req))
	assert.Equal(t, []string{"❭ 1. Yes, trust this folder", "  2. No, don't trust"}, rows[len(rows)-5:len(rows)-3])
	assert.NotContains(t, strings.Join(rows, "\n"), "Yes, for this run only")
}

func TestTrustRowsKeepHostileTextOnItsLine(t *testing.T) {
	clean := trustScreen(newTrustTestModel(trustReq))
	for name, attack := range map[string]string{
		"CSI":      "\x1b[2J",
		"OSC":      "\x1b]52;c;c2VjcmV0\a",
		"controls": "\x00\a\b\v\f\x7f\u009b",
	} {
		t.Run(name, func(t *testing.T) {
			req := trustReq
			req.Servers = []string{attack + "docs: npx -y docs-mcp", "remote: https://example.com/mcp" + attack}
			req.Folder = attack + req.Folder
			assert.Equal(t, clean, trustScreen(newTrustTestModel(req)))
		})
	}

	req := trustReq
	req.Servers = []string{"docs: a\nfake: b\r\nc", "remote: https://example.com/mcp"}
	rows := trustScreen(newTrustTestModel(req))
	assert.Contains(t, rows, "    docs: a fake: b c", "a line break cannot start a new server line")
	for _, r := range newTrustTestModel(req).rows() {
		assert.LessOrEqual(t, ansi.StringWidth(r), 60)
	}
}

func TestTrustRowsScrollTheServersToTheHeight(t *testing.T) {
	req := trustReq
	req.Servers = []string{"a: a-mcp", "b: b-mcp", "c: c-mcp", "d: d-mcp", "e: e-mcp"}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	rule := strings.Repeat("─", 60)
	assert.Equal(t, []string{
		rule,
		"  Do you trust this folder?",
		"  /w/proj",
		"",
		"  Its .mcp.json declares MCP servers that Kopi would",
		"  start. They run with your permissions.",
		"    a: a-mcp",
		"  … 7 more lines",
		"",
		"❭ 1. Yes, trust this folder",
		"  2. Yes, for this run only",
		"  3. No, don't trust",
		"",
		"  " + scrollHint(&m.keys) + " · enter to choose",
		"  esc to decide later",
		rule,
	}, trustScreen(m))

	for _, height := range []int{15, 17, 19, 20} {
		m.Update(tea.WindowSizeMsg{Width: 60, Height: height})
		rows := trustScreen(m)
		assert.Len(t, rows, height)
		assert.Equal(t, rule, rows[len(rows)-1], "height %d", height)
		assert.Contains(t, rows, "❭ 1. Yes, trust this folder", "height %d", height)
		assert.Contains(t, trustReach(m), "    e: e-mcp", "height %d", height)
	}
}

func TestTrustPagingReachesTheLastServerAndReturns(t *testing.T) {
	req := trustReq
	req.Servers = []string{"a: a-mcp", "b: b-mcp", "c: c-mcp", "d: d-mcp", "e: e-mcp"}
	m := newTrustTestModel(req)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 17})
	top := trustScreen(m)
	assert.NotContains(t, top, "    e: e-mcp")
	for range 5 {
		assert.False(t, trustPress(m, pgDown))
	}
	assert.Contains(t, trustScreen(m), "    e: e-mcp")
	for range 5 {
		assert.False(t, trustPress(m, tea.KeyPressMsg{Code: tea.KeyPgUp}))
	}
	assert.Equal(t, top, trustScreen(m))
}

func TestTrustPagingShowsContentAtShortNarrowSizes(t *testing.T) {
	req := app.TrustRequest{Folder: "/w/proj", Servers: []string{"docs-mcp", "agent-mcp"}, Instructions: []string{"/w/AGENTS.md"}, Skills: []string{"/w/skills"}, Saved: true}
	for _, width := range []int{minWidth, 28, 29} {
		full := newTrustTestModel(req)
		full.Update(tea.WindowSizeMsg{Width: width, Height: 100})
		preferred := len(full.rows())
		require.False(t, full.dialog.scroll.cut(), "the preferred layout fits the entire body at width %d", width)
		body := plainRows(texts(shift(full.body, dialogInset)))
		rule := strings.Repeat("─", width)
		for height := 4; height <= preferred; height++ {
			t.Run(fmt.Sprintf("%dx%d", width, height), func(t *testing.T) {
				m := newTrustTestModel(req)
				m.Update(tea.WindowSizeMsg{Width: width, Height: height})
				top := trustScreen(m)
				require.Len(t, top, height)
				assert.Contains(t, top, "  /w/proj")
				assert.True(t, slices.ContainsFunc(top, func(row string) bool { return strings.HasPrefix(row, "❭ 1. ") }))
				if width == 28 && height >= 13 && height <= 16 {
					assert.Contains(t, top, "  "+scrollHint(&m.keys))
					if height == 13 {
						assert.NotContains(t, top, "", "the folder and hints take the space of the gaps")
						require.False(t, trustPress(m, pgDown))
						next := trustScreen(m)
						assert.Contains(t, next, body[2], "the first Page Down crosses the spacer after the folder")
						assert.NotContains(t, next, "", "the page has real content")
						require.False(t, trustPress(m, tea.KeyPressMsg{Code: tea.KeyPgUp}))
						assert.Equal(t, top, trustScreen(m))
					}
				}

				page := top
				for _, k := range []tea.KeyPressMsg{pgDown, {Code: tea.KeyPgUp}} {
					seen := make(map[string]bool)
					for range len(body) + 1 {
						first := slices.Index(page, rule)
						require.GreaterOrEqual(t, first, 0)
						assert.Equal(t, rule, page[len(page)-1])
						for _, row := range page[first+1:] {
							seen[row] = true
						}
						require.False(t, trustPress(m, k))
						page = trustScreen(m)
					}
					for _, row := range body {
						if row != "" {
							assert.True(t, seen[row], "%s never showed %q", k, row)
						}
					}
					if k.Code == tea.KeyPgDown {
						assert.Contains(t, page, body[len(body)-1], "Page Down reaches the final line")
					}
				}
				assert.Equal(t, top, page, "Page Up returns to the folder")
			})
		}
	}
}

func TestTrustRowsWrapOncePerWidthAndTheme(t *testing.T) {
	m := newTrustTestModel(trustReq)
	m.rows()
	require.NotEmpty(t, m.body)
	body := &m.body[0]
	m.rows()
	assert.Same(t, body, &m.body[0])
	m.Update(tea.WindowSizeMsg{Width: 50, Height: 30})
	m.rows()
	assert.NotSame(t, body, &m.body[0])
}

func TestTrustRowsKeepBothRulesWhenTheFixedRowsDoNotFit(t *testing.T) {
	for _, instructions := range [][]string{nil, {"/w/AGENTS.md", "/w/proj/AGENTS.md"}} {
		req := trustReq
		req.Instructions = instructions
		m := newTrustTestModel(req)
		m.Update(tea.WindowSizeMsg{Width: 60, Height: 4})
		rows := trustScreen(m)
		rule := strings.Repeat("─", 60)
		assert.Equal(t, []string{rule, "  /w/proj", "❭ 1. Yes, trust this folder", rule}, rows)
	}
}

func TestTrustHintNamesBoundKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys map[string][]string
		want string
	}{
		{"rebound", map[string][]string{"submit": {"ctrl+j", "enter"}, "interrupt": {"ctrl+g"}}, "  ctrl+j to choose · ctrl+g to decide later"},
		{"no interrupt", map[string][]string{"submit": {"enter"}}, "  enter to choose"},
		{"neither", map[string][]string{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTrustModel(trustReq, tc.keys, testThemes)
			m.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
			rows := trustScreen(m)
			if tc.want == "" {
				assert.NotContains(t, strings.Join(rows, "\n"), " to ")
				return
			}
			assert.Contains(t, rows, tc.want)
		})
	}
}

func TestAskTrustReturnsCancelledWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan app.TrustChoice, 1)
	errs := make(chan error, 1)
	// The input never ends, so only ctx stops the prompt.
	in, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	go func() {
		c, err := AskTrust(ctx, in, &lockedBuffer{}, testOptions(), trustReq)
		errs <- err
		done <- c
	}()
	cancel()
	select {
	case err := <-errs:
		require.NoError(t, err)
		assert.Equal(t, app.TrustCancelled, <-done)
	case <-time.After(waitLimit):
		t.Fatal("AskTrust did not return")
	}
}

func TestAskTrustReturnsThePick(t *testing.T) {
	c, err := AskTrust(t.Context(), strings.NewReader("3"), &bytes.Buffer{}, testOptions(), trustReq)
	require.NoError(t, err)
	assert.Equal(t, app.TrustDeny, c)
}
