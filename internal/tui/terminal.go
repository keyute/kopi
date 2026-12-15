package tui

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/tool"
)

// terminalState is what the model keeps for the terminal outside the screen:
// its focus, the program status and child records it is told, the session's
// name and the quit and resume state.
type terminalState struct {
	// title is the session's name, "" when it has none.
	title string
	// away is set while the terminal reports it is not focused. unseen is the
	// done or error state a run left while it was, until focus returns or work
	// starts; ended is how the main session's last turn ended as a program state,
	// "" before one or when it was interrupted.
	// mainEnded records that a main turn ended in the update in progress.
	away      bool
	unseen    tea.ProgramState
	ended     tea.ProgramState
	mainEnded bool
	// readsStatus is set once the terminal answers the OSC 7501 query. records
	// holds the child records the terminal has, by id, with their titles.
	readsStatus    bool
	records        map[string]string
	recordsWriting bool
	// quitting is set when the human quits, so the last view withdraws the
	// resume record that ending with the terminal keeps.
	quitting bool
	// resume is the command that brings Kopi back, without the session.
	resume []string
}

// working reports whether the session is doing anything on its own: the main
// turn, a Work the Controller still runs, a subagent or a workflow. Shells do
// not count; one may be a server that never ends.
func (m *model) working() bool {
	return m.views[app.Main].busy || m.status.Busy || m.status.Agents+m.status.Workflows > 0
}

// attention is the session-wide state the tab title glyph and the
// notifications follow, whichever view is shown. The first match wins: blocked
// on the human, even while the draft holds the request back, working, a
// finished or failed run not yet seen, idle.
func (m *model) attention() tea.ProgramStatus {
	s := tea.ProgramStatus{App: "kopi", State: tea.ProgramStateIdle}
	if first := m.first(); first != nil && first.kind.programKind() != "" {
		s.State, s.Kind = tea.ProgramStateBlocked, first.kind.programKind()
	} else if m.working() {
		s.State = tea.ProgramStateWorking
	} else if m.term.unseen != "" {
		s.State = m.term.unseen
	}
	return s
}

// programStatus is the record for the terminal: attention, except that a
// session at rest reports how the main session's last turn ended, seen or not.
func (t *terminalState) programStatus(s tea.ProgramStatus) tea.ProgramStatus {
	if s.State == tea.ProgramStateIdle && t.ended != "" {
		s.State = t.ended
	}
	return s
}

// terminalNames is the session's name, else the workspace folder, else kopi,
// the workspace folder's name and the session's name, each on one line; the
// folder is "" when the workspace has none and the name when it has none.
func (m *model) terminalNames() (label, folder, name string) {
	folder = oneLine(filepath.Base(m.status.Workspace))
	if folder == "." || folder == string(filepath.Separator) {
		folder = ""
	}
	name = oneLine(m.term.title)
	return cmp.Or(name, folder, "kopi"), folder, name
}

func (m *model) terminalTitle(state tea.ProgramState) string {
	label, folder, name := m.terminalNames()
	if name != "" && folder != "" {
		label += " · " + folder
	}
	if m.term.readsStatus {
		return "κ " + label
	}
	glyph := "κ"
	switch state {
	case tea.ProgramStateWorking:
		glyph = "◐"
	case tea.ProgramStateBlocked:
		glyph = "✋"
	case tea.ProgramStateDone:
		glyph = "✓"
	case tea.ProgramStateError:
		glyph = "✗"
	}
	return glyph + " " + label
}

// TakeResumeToken returns the terminal's resume token and removes it from the
// environment. The terminal gave it to Kopi alone; whatever Kopi starts would
// otherwise replace Kopi's record or register a command of its own.
func TakeResumeToken() string {
	token := os.Getenv(ansi.ProgramResumeTokenEnv)
	_ = os.Unsetenv(ansi.ProgramResumeTokenEnv)
	return token
}

// programResume is the command the terminal runs to bring this session back,
// nil while there is none: no command, no saved messages, or the human quit.
func (m *model) programResume() *tea.ProgramResume {
	if len(m.term.resume) == 0 || m.term.quitting || m.status.SessionID == "" || m.status.MessageCount == 0 {
		return nil
	}
	return &tea.ProgramResume{Args: append(slices.Clip(m.term.resume), "--resume", m.status.SessionID), Dir: m.status.Workspace}
}

// recordsWrittenMsg acknowledges the snapshot after Bubble Tea prints its raw write.
type recordsWrittenMsg map[string]string

// syncRecords reports a record for each running subagent and workflow that is
// new or retitled, and clears each that ended, in one write sorted by id.
func (m *model) syncRecords() tea.Cmd {
	if m.term.recordsWriting {
		return nil
	}
	live := make(map[string]string, len(m.agents)+len(m.workflows))
	for _, a := range m.agents {
		if a.ID != app.Main && a.State == tool.TaskRunning {
			live[a.ID] = agentTitle(a.Agent, a.Description)
		}
	}
	for _, w := range m.workflows {
		live[w.ID] = agentTitle(tool.WorkflowAgent, w.Description)
	}
	ids := slices.Collect(maps.Keys(live))
	for id := range m.term.records {
		if _, ok := live[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var out strings.Builder
	for _, id := range ids {
		title, ok := live[id]
		switch {
		case !ok:
			out.WriteString(ansi.ClearProgramStatusID(id))
		case m.term.records[id] != title:
			out.WriteString(ansi.SetProgramStatus(ansi.ProgramStatus{State: ansi.ProgramStateWorking, ID: id, App: "kopi", Title: title}))
		}
	}
	if out.Len() == 0 {
		return nil
	}
	// Commands from different updates run concurrently. Keep the write in flight
	// until its acknowledgement, then reconcile the latest children.
	m.term.recordsWriting = true
	return tea.Sequence(m.raw(out.String()), func() tea.Msg { return recordsWrittenMsg(live) })
}

// attend follows the terminal's focus, keeps unseen, and returns the
// notification when the state changed from was into one that needs the human
// or a fresh main turn finished while away. It runs after update, with was
// taken before it.
func (m *model) attend(msg tea.Msg, was tea.ProgramStatus) tea.Cmd {
	switch msg.(type) {
	case tea.BlurMsg:
		m.term.away = true
	case tea.FocusMsg:
		m.term.away = false
	}
	// A turn that starts and ends in one update is never seen working.
	switch {
	case !m.term.away || m.working():
		m.term.unseen = ""
	case m.term.ended != "" && (was.State == tea.ProgramStateWorking || m.term.mainEnded) && m.attention().State != tea.ProgramStateBlocked:
		m.term.unseen = m.term.ended
	}
	fresh := m.term.mainEnded && m.term.ended != ""
	m.term.mainEnded = false
	now := m.attention()
	fresh = fresh && (now.State == tea.ProgramStateDone || now.State == tea.ProgramStateError)
	if !m.term.away || (now == was && !fresh) {
		return nil
	}
	// A move between prompts is the same wait, but a login sent no notification.
	if was.State == tea.ProgramStateBlocked && was.Kind != tea.ProgramStatusKindAuth && now.State == tea.ProgramStateBlocked {
		return nil
	}
	var text string
	switch {
	case now.State == tea.ProgramStateBlocked && now.Kind != tea.ProgramStatusKindAuth:
		text = "Waiting for you: "
	case now.State == tea.ProgramStateDone:
		text = "Finished: "
	case now.State == tea.ProgramStateError:
		text = "Failed: "
	default:
		return nil
	}
	label, _, _ := m.terminalNames()
	return m.notify(text + label)
}

func (m *model) notify(text string) tea.Cmd {
	osc9 := false
	switch m.terminal.Notifications {
	case "off":
		return nil
	case "osc9":
		osc9 = true
	case "auto":
		osc9 = m.getenv("TMUX") == "" && (slices.Contains([]string{"ghostty", "iTerm.app", "WarpTerminal", "WezTerm"}, m.getenv("TERM_PROGRAM")) ||
			slices.Contains([]string{"xterm-kitty", "xterm-ghostty"}, m.getenv("TERM")))
	}
	if osc9 {
		return m.raw(ansi.Notify(text))
	}
	// ansi.BEL is an integer constant, which tea.Raw would print as 7.
	return m.raw("\a")
}
