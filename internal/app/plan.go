package app

import (
	"context"
	"log/slog"
	"strings"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

func (c *Controller) reviewPlan(ctx context.Context, plan string) (tool.PlanAnswer, policy.Mode, error) {
	a, err := request(c, ctx, &c.plan,
		func(token uint64) event.Event {
			return event.PlanRequested{Token: token, Path: c.cfg.Plans.Path(), Plan: plan}
		},
		func(token uint64) event.Event { return event.PlanEnded{Token: token} })
	if err != nil {
		return tool.PlanAnswer{}, policy.Plan, err
	}
	return a, c.mode(), nil
}

func (c *Controller) mode() policy.Mode {
	mode, _ := c.authority.Snapshot()
	return mode
}

// AnswerPlan resolves the pending plan for token and reports whether one was
// pending. Approval switches the session to execute mode and lets the turn
// continue; feedback returns it to the model with the mode unchanged; neither
// dismisses the plan, which also interrupts the turn, handing queued input back.
// The model sees the dismissal as the call's result. This is the only way a
// plan call changes the mode.
func (c *Controller) AnswerPlan(token uint64, a tool.PlanAnswer) bool {
	a.Feedback = strings.TrimSpace(a.Feedback)
	dismissed := !a.Approved && a.Feedback == ""
	return resolve(c, &c.plan, token, a, dismissed, func() {
		if a.Approved {
			// The call's result tells the model the mode, so no mode line follows.
			c.main.told = modeLine(policy.Execute, "", false)
			c.enterExecute()
		}
	})
}

// RefreshPlan reads the plan file again while the plan for token is pending
// and emits PlanRequested for it with the new text, for after the human edited
// the file. It reports whether it did.
func (c *Controller) RefreshPlan(token uint64) bool {
	plan, err := c.cfg.Plans.Read()
	if err != nil {
		slog.Warn("failed to read the plan file", "err", err)
		return false
	}
	c.queue.Lock()
	defer c.queue.Unlock()
	c.mu.Lock()
	p := c.plan
	live := p != nil && p.token == token && p.live()
	c.mu.Unlock()
	if !live {
		return false
	}
	p.emit(event.PlanRequested{Token: token, Path: c.cfg.Plans.Path(), Plan: plan})
	return true
}

// PlanFile is the current session's plan file; "" when it has none.
func (c *Controller) PlanFile() string {
	return c.cfg.Plans.Path()
}

// modeLine is what the model is told about the session's mode. Plan mode with
// a plan file says how the mode is left: with approval, through ExitPlanMode.
func modeLine(mode policy.Mode, planPath string, approval bool) string {
	switch {
	case mode != policy.Plan || planPath == "":
		return "The session is in " + mode.String() + " mode."
	case !approval:
		return "The session is in plan mode. Its plan file is " + planPath + "; Read, Write and Edit work on that file in both modes."
	}
	return "Plan mode is on: do not change the workspace. Research the request; if it asks for changes, write them as a plan to " + planPath +
		" (Read, Write and Edit work on that file in both modes) and call ExitPlanMode for the user's approval instead of ending your turn. " +
		"Otherwise, just answer."
}

// recall is what the main session's model is told again after a compaction,
// which may have summarised it away: the mode line, in execute mode the plan
// file when it has content, the tasks still running, and the directories it has
// read. The call clears the mode line told, so the next prompt handed over
// carries the current line. read records the recall's line as told, and is for
// when the model has read text.
func (c *Controller) recall() (text string, read func()) {
	mode, path := c.mode(), c.cfg.Plans.Path()
	line := modeLine(mode, path, c.planApproval())
	text = line
	c.mu.Lock()
	sess := c.main.sess
	c.mu.Unlock()
	read = func() {
		c.queue.Lock()
		defer c.queue.Unlock()
		c.mu.Lock()
		current := c.main.sess == sess
		c.mu.Unlock()
		if current {
			c.main.told = line
		}
	}
	// The runtime calls recall during a compaction, with queue free; the
	// directory changes not yet read arrive with the next prompt.
	c.queue.Lock()
	told := c.main.dirsTold
	c.main.told = ""
	c.queue.Unlock()
	if mode == policy.Execute && path != "" {
		if plan, err := c.cfg.Plans.Read(); err == nil && strings.TrimSpace(plan) != "" {
			text += " Its plan file is " + path + "."
		}
	}
	// No session is called for the roster: PiG may hold its lock here.
	var running []string
	for _, info := range c.cfg.Tasks.List() {
		if info.Status != tool.TaskRunning {
			continue
		}
		task := info.ID + " " + tool.TaskName(info)
		if info.OutputFile != "" {
			task += " [output: " + info.OutputFile + "]"
		}
		running = append(running, task)
	}
	if len(running) > 0 {
		text += "\nRunning when the context was compacted:\n" + strings.Join(running, "\n")
	}
	if dirs := c.dirsText(0, told, true); dirs != "" {
		text += "\n" + dirs
	}
	return text, read
}

// planApproval reports whether the session offers ExitPlanMode.
func (c *Controller) planApproval() bool {
	return c.cfg.Plans != nil && !c.cfg.Unattended && !c.cfg.Rules.Removes("ExitPlanMode")
}

// tell attaches to the last of ps what the model has not read yet: the current
// mode line, for the main session only, and the directories added to the
// workspace or removed from it since the model last read any. ps carry no line
// of their own. It records nothing as told: the prompt's ModeRead does once the
// model reads the line, so text that was not read is offered again by the next
// tell. It must be called with queue held.
//
// Every prompt about to be sent to the main session's model passes through tell,
// so it is also where the session's first human prompt is noticed for its title.
func (r *runner) tell(ps []pigruntime.Prompt) []pigruntime.Prompt {
	if len(ps) == 0 {
		return ps
	}
	c := r.c
	main := r == c.main
	if main {
		c.nameSessionLocked(ps)
	}
	ps = append([]pigruntime.Prompt(nil), ps...)
	for i := range ps {
		ps[i].Mode, ps[i].ModeRead = "", nil
	}
	var lines []string
	var line string
	if main {
		if l := modeLine(c.mode(), c.cfg.Plans.Path(), c.planApproval()); l != r.told {
			line = l
			lines = append(lines, l)
		}
	}
	n := c.dirCount()
	if n > r.dirsTold {
		if text := c.dirsText(r.dirsTold, n, !r.noFiles); text != "" {
			lines = append(lines, text)
		}
	}
	if len(lines) == 0 {
		return ps
	}
	c.mu.Lock()
	sess := r.sess
	c.mu.Unlock()
	last := &ps[len(ps)-1]
	last.Mode = strings.Join(lines, "\n")
	last.ModeRead = func() {
		c.queue.Lock()
		defer c.queue.Unlock()
		c.mu.Lock()
		current, id := r.sess == sess, c.sessID
		c.mu.Unlock()
		if !current {
			return
		}
		if line != "" {
			r.told = line
		}
		r.dirsTold = max(r.dirsTold, n)
		if main {
			if c.dirsToldBy == nil {
				c.dirsToldBy = map[string]int{}
			}
			c.dirsToldBy[id] = r.dirsTold
		}
	}
	return ps
}
