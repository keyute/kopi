package app

import (
	"cmp"
	"context"
	"slices"

	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/tool"
)

// rootSession is the session a side request started now belongs to; nil when
// there is none. A request keeps it, so one that outlives a session switch
// still lands in the session it was made for.
func (c *Controller) rootSession() *pigruntime.Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.main.sess
}

// SideAnswer has model reply once to prompt under system, outside any session;
// its usage counts in the current session's total, as made for purpose, one of
// the pigruntime.Purpose values.
func (c *Controller) SideAnswer(ctx context.Context, model string, effort pigruntime.Effort, purpose, system, prompt string) (string, error) {
	return c.rt.Answer(ctx, c.rootSession(), model, effort, purpose, system, prompt)
}

// sideSearch has model search the web for query under system, outside any
// session; its usage counts in the current session's total.
func (c *Controller) sideSearch(ctx context.Context, model, system, query string, progress func(string)) (tool.SearchResult, error) {
	return c.rt.Search(ctx, c.rootSession(), model, pigruntime.PurposeWeb, system, query, progress)
}

// Usage returns what the current session has used, as Status.TotalCost sums it.
// It also asks for a throttled read of the plan limits, which Limits shows once
// LimitsChanged arrives.
func (c *Controller) Usage() Usage {
	c.limits.refresh()
	c.mu.Lock()
	sess, sessID := c.main.sess, c.sessID
	c.mu.Unlock()

	u := Usage{SessionID: sessID, Model: c.Model(), Limits: c.limits.get()}
	if sess != nil {
		u.ToolCalls, _ = sess.Usage()
		u.Messages = sess.LoggedMessages()
		if tokens, window, ok := sess.ContextUsage(); ok {
			u.ContextTokens, u.ContextWindow = tokens, window
			parts, tools := sess.ContextSizes()
			u.Context = contextOf(tokens, parts, tools)
		}
		u.CompactAt, _ = sess.CompactAt()
		rec := sess.Record()
		u.Cache, u.Compactions, u.ModelTime, u.ToolTime = rec.Cache, rec.Compactions, rec.ModelTime, rec.ToolTime
		u.CompactedFrom, u.Summary = rec.CompactedFrom, rec.Summary
		used := sess.UsageByModel()
		u.Tokens, u.Models, u.Split = used.Tokens, used.Models, used.Split
	}
	slices.SortFunc(u.Models, func(a, b ModelUsage) int {
		return cmp.Or(cmp.Compare(b.Cost, a.Cost), cmp.Compare(a.Model, b.Model))
	})
	return u
}
