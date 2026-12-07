package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"golang.org/x/term"

	"github.com/keyute/kopi/internal/app"
)

// AskTrust asks whether to trust req's folder, before the main UI starts. The
// cancel and interrupt keys and ctx's end return app.TrustCancelled.
func AskTrust(ctx context.Context, in io.Reader, out io.Writer, opts Options, req app.TrustRequest) (app.TrustChoice, error) {
	m := newTrustModel(req, opts.Keys, opts.Themes)
	p := tea.NewProgram(m, tea.WithInput(in), tea.WithOutput(out), tea.WithoutSignalHandler(), tea.WithContext(ctx))
	// Discard already queued input, not establish a render/readiness boundary.
	// Keys arriving during Bubble Tea startup can still be accepted before the
	// first draw; that timing limitation is accepted.
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		if err := discardInput(f); err != nil {
			return app.TrustCancelled, fmt.Errorf("failed to discard typed-ahead input before the trust prompt: %w", err)
		}
	}
	if _, err := p.Run(); err != nil {
		if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
			return app.TrustCancelled, nil
		}
		return app.TrustCancelled, fmt.Errorf("failed to run the trust prompt: %w", err)
	}
	return m.choice, nil
}

type trustModel struct {
	req           app.TrustRequest
	keys          keyMap
	th            theme
	themes        Themes
	width, height int
	dialog        *dialog
	// choices[i] is what option i picks.
	choices []app.TrustChoice
	choice  app.TrustChoice
	// body is the lists drawn for bodyWidth and bodyTheme, kept across renders.
	body      []line
	bodyWidth int
	bodyTheme theme
}

func newTrustModel(req app.TrustRequest, keys map[string][]string, themes Themes) *trustModel {
	m := &trustModel{req: req, keys: newKeyMap(keys), themes: themes, th: themes.dark, dialog: &dialog{title: "Do you trust this folder?"}}
	add := func(label string, c app.TrustChoice) {
		m.dialog.options = append(m.dialog.options, option{label: label})
		m.choices = append(m.choices, c)
	}
	add("Yes, trust this folder", app.TrustFolder)
	if req.Parent != "" {
		add("Yes, trust the parent folder ("+oneLine(req.Parent)+")", app.TrustParent)
	}
	add("No, don't trust", app.TrustDeny)
	return m
}

func (m *trustModel) Init() tea.Cmd { return tea.RequestBackgroundColor }

func (m *trustModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(msg.Width, minWidth), msg.Height
	case tea.BackgroundColorMsg:
		if !msg.IsDark() {
			m.th = m.themes.light
		}
	case tea.KeyPressMsg:
		if key.Matches(msg, m.keys.dismiss) {
			return m, tea.Quit
		}
		if m.dialog.scroll.cut() {
			switch {
			case key.Matches(msg, m.keys.pageUp):
				m.dialog.scroll.page(-1)
				return m, nil
			case key.Matches(msg, m.keys.pageDown):
				m.dialog.scroll.page(1)
				return m, nil
			}
		}
		if picked, _ := m.dialog.key(msg, &m.keys); picked {
			m.choice = m.choices[m.dialog.sel]
			return m, tea.Quit
		}
	}
	return m, nil
}

// View is on the alternate screen so the terminal is left as it was for the
// main UI.
func (m *trustModel) View() tea.View {
	v := tea.View{AltScreen: true}
	if m.width == 0 || m.height == 0 {
		return v
	}
	rows := m.rows()
	// Short of the height, blank rows above put the dialog at the bottom, where
	// approvals are drawn.
	v.SetContent(strings.Join(append(make([]string, m.height-len(rows)), rows...), "\n"))
	return v
}

// untrustedLines is text from an untrusted file on one logical line, wrapped
// after prefix.
func untrustedLines(prefix, text string, st lipgloss.Style, width int) []line {
	return hangLines(prefix, st, oneLine(text), st, width)
}

func (m *trustModel) rows() []string {
	if m.body == nil || m.bodyWidth != m.width || m.bodyTheme != m.th {
		text, width := fg(m.th.text), m.width-2
		m.body = untrustedLines("", m.req.Folder, text.Bold(true), width)
		list := func(head string, entries []string) {
			if len(entries) == 0 {
				return
			}
			m.body = append(m.body, blank())
			m.body = append(m.body, hangLines("", text, head, text, width)...)
			for _, e := range entries {
				m.body = append(m.body, untrustedLines("  ", e, fg(m.th.muted), width)...)
			}
		}
		list("Its .mcp.json declares MCP servers that Kopi would start. They run with your permissions.", m.req.Servers)
		list("Kopi would add these instruction files to the model's instructions:", m.req.Instructions)
		list("Kopi would load the skills in these folders:", m.req.Skills)
		say := func(sentence string) {
			m.body = append(m.body, blank())
			m.body = append(m.body, hangLines("", text, sentence, text, width)...)
		}
		say("Trusting it also covers the instruction files in its subfolders and anything the folder adds later.")
		if !m.req.Saved {
			say("The answer holds for this run only.")
		}
		m.bodyWidth, m.bodyTheme = m.width, m.th
	}
	m.dialog.body, m.dialog.scrollHint = m.body, scrollHint(&m.keys)
	m.dialog.hints = []string{binding(m.keys.submit, "choose"), binding(m.keys.dismiss, "decide later")}
	return m.dialog.rows(m.width, m.height, m.height, m.th)
}
