package tui

import (
	"context"
	"errors"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/keyute/kopi/internal/event"
)

// btwDialog is the /btw dialog, drawn in the composer's slot: the question and,
// once its SideQuestionEnded arrives, the answer or the error.
type btwDialog struct {
	d        *dialog
	km       *keyMap
	id       int
	question string
	answer   string
	err      error
	ended    bool
	// d holds the rows rendered for width and th.
	width int
	th    theme
}

func newBtwDialog(ev event.SideQuestionAsked, km *keyMap) *btwDialog {
	return &btwDialog{d: &dialog{}, km: km, id: ev.ID, question: ev.Question}
}

// key dismisses: while the answer is pending that also stops the request.
// Every other key is swallowed.
func (b *btwDialog) key(m *model, msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if !key.Matches(msg, m.keys.dismiss) {
		return nil, true
	}
	if !b.ended {
		m.c.StopSideQuestion(b.id)
	}
	return nil, false
}

// seen fills the dialog with its own SideQuestionEnded; a session switch or a
// newer question ends it. A cancelled request leaves it as it is, for the
// switch or the newer question that cancelled it to close.
func (b *btwDialog) seen(_ *model, msg tea.Msg) bool {
	switch ev := msg.(type) {
	case event.SessionChanged, event.SideQuestionAsked:
		return false
	case event.SideQuestionEnded:
		if ev.ID == b.id && !errors.Is(ev.Err, context.Canceled) {
			b.answer, b.err, b.ended, b.width = ev.Answer, ev.Err, true, 0
		}
	}
	return true
}

func (b *btwDialog) dialog(width int, th theme) *dialog {
	if b.width == width && b.th == th {
		return b.d
	}
	b.width, b.th = width, th
	b.d.body = b.rows(dialogContentWidth(width), th)
	const title = "Side question"
	if b.ended {
		b.d.head, b.d.title = nil, title
		b.d.hints = []string{binding(b.km.dismiss, "close")}
	} else {
		left := inset(dialogGutter+fg(th.text).Bold(true).Render(title), dialogInset)
		status := fg(th.dim).Render("Answering…")
		if combined, ok := flushRight(left, status, dialogRowWidth(width)); ok {
			b.d.head = []line{combined}
		} else {
			b.d.head = []line{left, inset(dialogGutter+status, dialogInset)}
		}
		b.d.title = ""
		b.d.hints = []string{binding(b.km.dismiss, "cancel")}
	}
	return b.d
}

// rows is the question, then the answer or error separated by a blank row.
func (b *btwDialog) rows(width int, th theme) []line {
	muted := fg(th.muted)
	rows := []line{blank()}
	rows = append(rows, hangLines("", muted, b.question, muted, width)...)
	if !b.ended {
		return rows
	}
	rows = append(rows, blank())
	if b.err != nil {
		red := fg(th.error)
		return append(rows, hangLines("", red, b.err.Error(), red, width)...)
	}
	return append(rows, newMarkdown(width, th).rows("", b.answer)...)
}
