package tui

import (
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/tool"
)

// taskDialog is the /tasks dialog, drawn in the composer's slot: the
// background tasks, or one task's output while open names it.
type taskDialog struct {
	d         *dialog
	km        *keyMap
	frame     func() string
	list      []taskListRow
	finished  int // first row in the Finished section
	open      string
	info      tool.TaskInfo
	ownerName string
	// width and th are what the title and options were drawn for.
	width int
	th    theme
	// out is info's output as body rows for outWidth and outTheme, kept
	// across renders.
	out      []line
	outWidth int
	outTheme theme
}

// showTasks opens the dialog on the task list; with no tasks it only
// flashes.
func (m *model) showTasks() tea.Cmd {
	list := m.c.Tasks()
	if len(list) == 0 {
		return m.flash("no background tasks")
	}
	t := &taskDialog{d: &dialog{}, km: &m.keys, frame: m.spinnerFrame, width: m.width, th: m.th}
	t.list, t.finished = listed(list)
	t.setOptions()
	m.open(promptTasks, t)
	return nil
}

type taskListRow struct {
	tool.TaskInfo
	branch string
}

// listed keeps active work in registry order, with running commands under
// their agent. An ended agent stays with its commands until the last ends.
func listed(tasks []tool.TaskInfo) ([]taskListRow, int) {
	children := make(map[string][]tool.TaskInfo)
	for _, info := range tasks {
		if info.Agent != "" {
			children[info.ID] = nil
		}
	}
	for _, info := range tasks {
		if siblings, ok := children[info.Owner]; ok && info.Agent == "" && info.Status == tool.TaskRunning {
			children[info.Owner] = append(siblings, info)
		}
	}

	list := make([]taskListRow, 0, len(tasks))
	for _, info := range tasks {
		if _, owned := children[info.Owner]; owned && info.Agent == "" && info.Status == tool.TaskRunning {
			continue
		}
		siblings := children[info.ID]
		if info.Status != tool.TaskRunning && len(siblings) == 0 {
			continue
		}
		list = append(list, taskListRow{TaskInfo: info})
		for i, child := range siblings {
			branch := "├"
			if i == len(siblings)-1 {
				branch = "└"
			}
			list = append(list, taskListRow{TaskInfo: child, branch: branch})
		}
	}
	finished := len(list)
	for _, info := range tasks {
		if info.Status != tool.TaskRunning && len(children[info.ID]) == 0 {
			list = append(list, taskListRow{TaskInfo: info})
		}
	}
	slices.SortStableFunc(list[finished:], func(a, b taskListRow) int { return b.Ended.Compare(a.Ended) })
	return list, finished
}

// key goes to the dialog: dismiss leaves the task for the list and the list
// for the composer. Enter on a workflow opens its dialog over the list, on a
// subagent's task shows its session. Other keys it has no use for are swallowed.
func (t *taskDialog) key(m *model, msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if key.Matches(msg, m.keys.dismiss) {
		if t.open == "" {
			return nil, false
		}
		return nil, t.taskList(m, t.open)
	}
	if t.open == "" && key.Matches(msg, m.keys.stopAgent) {
		info := t.list[t.d.sel]
		if info.Agent != "" && info.Status == tool.TaskRunning {
			if err := m.c.StopTask(info.ID); err != nil {
				m.showError(err)
			}
			return nil, t.taskList(m, info.ID)
		}
		return nil, true
	}
	picked, cmd := t.d.key(msg, &m.keys)
	if !picked {
		return cmd, true
	}
	switch {
	case t.open == "":
		info := t.list[t.d.sel]
		if m.openWorkflow(info.ID) {
			return nil, true
		}
		if _, ok := m.agent(info.ID); ok && info.Agent != "" {
			m.show(info.ID)
			return nil, false
		}
		return nil, t.openTask(m, info.ID)
	case t.stoppable() && t.d.sel == 0:
		if err := m.c.StopTask(t.open); err != nil {
			m.showError(err)
		}
		return nil, t.openTask(m, t.open)
	}
	return nil, t.taskList(m, t.open)
}

// taskReading reports that a /tasks dialog shows a running task, whose time and
// output change with the clock.
func (m *model) taskReading() bool {
	return slices.ContainsFunc(m.prompts, func(h held) bool {
		t, ok := h.prompt.(*taskDialog)
		return ok && t.running()
	})
}

// running reports whether the dialog shows a running task: the open one, or one
// in the list.
func (t *taskDialog) running() bool {
	if t.open != "" {
		return t.stoppable()
	}
	return t.finished > 0
}

// seen ends the dialog with a session switch. A change of tasks has it read what
// it shows again, keeping the selected task. A tick draws the times anew and,
// while the output of an open running task is shown at its end, reads it again;
// scrolled off its end the output holds still.
func (t *taskDialog) seen(m *model, msg tea.Msg) bool {
	switch msg.(type) {
	case spinner.TickMsg:
		if !t.running() {
			break
		}
		if t.open != "" && t.d.scroll.atEnd() {
			if info, err := m.c.TaskOutput(t.open); err == nil {
				t.load(info)
			}
		}
		t.setOptions()
	case event.SessionChanged:
		return false
	case event.TasksChanged:
		if t.open != "" {
			return t.openTask(m, t.open)
		}
		return t.taskList(m, t.list[t.d.sel].ID)
	}
	return true
}

// openTask shows task id's output, or the list when it cannot be read. A
// task newly opened starts on its first option. It reports whether the dialog
// stays open.
func (t *taskDialog) openTask(m *model, id string) bool {
	info, err := m.c.TaskOutput(id)
	if err != nil {
		m.showError(err)
		return t.taskList(m, id)
	}
	if id != t.open {
		t.d.sel, t.d.scroll = 0, scroller{}
		t.ownerName = ""
		if i := slices.IndexFunc(t.list, func(row taskListRow) bool { return row.ID == info.Owner }); i >= 0 {
			t.ownerName = oneLine(t.list[i].Agent)
		}
	}
	if id == t.open && t.stoppable() && info.Status == tool.TaskRunning && !t.d.scroll.atEnd() {
		info.Output = t.info.Output
	}
	t.open = id
	t.load(info)
	t.setOptions()
	return true
}

// taskList shows the list with task id selected. It reports whether the dialog
// stays open: with no tasks it does not.
func (t *taskDialog) taskList(m *model, id string) bool {
	list, finished := listed(m.c.Tasks())
	if len(list) == 0 {
		return false
	}
	sel := slices.IndexFunc(list, func(row taskListRow) bool { return row.ID == id })
	t.list, t.finished, t.open, t.d.sel = list, finished, "", max(0, sel)
	t.d.scroll = scroller{}
	t.setOptions()
	return true
}

func (m *model) showError(err error) {
	m.view().tr.Apply(event.Error{Err: err})
	m.relayout()
}

func (t *taskDialog) stoppable() bool { return t.info.Status == tool.TaskRunning }

// setOptions draws the title and options for the dialog's width and theme as of
// now: the task list or an open task's choices.
func (t *taskDialog) setOptions() {
	d := t.d
	d.options = d.options[:0]
	now := time.Now()
	if t.open != "" {
		d.title = taskLine(t.info, t.ownerName, now, dialogContentWidth(t.width))
		if t.stoppable() {
			d.options = append(d.options, option{label: "Stop"})
		}
		d.options = append(d.options, option{label: "Back"})
	} else {
		d.title = "Background tasks"
		frame := t.frame()
		for i, row := range t.list {
			var rows []line
			if i == t.finished {
				rows = append(rows, inset(dialogGutter+fg(t.th.muted).Render("Finished"), dialogInset))
			}
			d.options = append(d.options, option{drawn: append(rows, taskRow(row, i < t.finished, now, frame, dialogRowWidth(t.width), t.th))})
		}
	}
	d.sel = min(d.sel, len(d.options)-1)
}

// dialog is the task list or, for an open task, its output, which fills what
// the other rows leave, from its end until it is scrolled.
func (t *taskDialog) dialog(width int, th theme) *dialog {
	if width != t.width || th != t.th {
		t.width, t.th = width, th
		t.setOptions()
	}
	t.d.body, t.d.tail = nil, t.open != ""
	if t.open != "" {
		t.d.body, t.d.hints = t.wrapped(dialogContentWidth(width), th), []string{binding(t.km.submit, "choose"), binding(t.km.dismiss, "go back")}
		return t.d
	}
	t.d.hints = []string{binding(t.km.submit, "view")}
	if info := t.list[t.d.sel]; info.Agent != "" && info.Status == tool.TaskRunning {
		t.d.hints = append(t.d.hints, binding(t.km.stopAgent, "stop agent"))
	}
	t.d.hints = append(t.d.hints, binding(t.km.dismiss, "close"))
	return t.d
}

// load holds info as the open task, drawing its output again only when that
// changed.
func (t *taskDialog) load(info tool.TaskInfo) {
	if info.ID != t.info.ID || info.Output != t.info.Output {
		t.out = nil
	}
	t.info = info
}

// wrapped is the output as body rows for width and th.
func (t *taskDialog) wrapped(width int, th theme) []line {
	if t.out == nil || t.outWidth != width || t.outTheme != th {
		text := strings.TrimRight(t.info.Output, "\n")
		if t.info.Agent == "" {
			t.out = shift(shellOutput(text, false).rows(width-2, th), 2)
		} else {
			t.out = hangLines("  ", fg(th.muted), text, fg(th.muted), width)
		}
		t.outWidth, t.outTheme = width, th
	}
	return t.out
}

// taskWhat is what a task is: its command's first line, an agent's shown as
// "<agent> › <description>".
func taskWhat(info tool.TaskInfo) string {
	command, _, _ := strings.Cut(info.Command, "\n")
	what := oneLine(command)
	if info.Agent != "" {
		what = oneLine(info.Agent) + " › " + what
	}
	return what
}

// taskTime is how long a task has run at now, or ran.
func taskTime(info tool.TaskInfo, now time.Time) string {
	end := info.Ended
	if info.Status == tool.TaskRunning {
		end = now
	}
	return formatDuration(end.Sub(info.Started))
}

// taskLine puts a command's ID and owner before its state, time and label.
func taskLine(info tool.TaskInfo, ownerName string, now time.Time, width int) string {
	title := string(info.Status) + " · " + taskTime(info, now) + " · " + taskWhat(info)
	if info.Agent == "" {
		prefix := oneLine(info.ID) + " · "
		owner := "main"
		if info.Owner != "" {
			owner = oneLine(info.Owner)
			if ownerName != "" {
				named := ownerName + " " + owner
				// Leave a cell for the ellipsis if the rest of the title is cut.
				if ansi.StringWidth(prefix+named) < width {
					owner = named
				}
			}
		}
		title = prefix + owner + " · " + title
	}
	return cut(title, width)
}

func taskRow(row taskListRow, active bool, now time.Time, frame string, width int, th theme) line {
	info := row.TaskInfo
	lead := dialogGutter
	if row.branch != "" {
		lead += "  " + fg(th.muted).Render(row.branch) + " "
	}
	var bullet string
	retained := active && info.Status != tool.TaskRunning
	if retained {
		bullet = fg(th.muted).Render("•")
		th.text = th.muted
	} else {
		bullet = stateBullet(info.Status, frame, th)
	}
	meta := taskTime(info, now)
	if retained || info.Status == tool.TaskFailed || info.Status == tool.TaskStopped {
		meta = string(info.Status) + " · " + meta
	}
	return stateRow(lead+bullet+" ", taskWhat(info), meta, width, th)
}
