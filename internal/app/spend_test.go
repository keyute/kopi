package app

import (
	"sync/atomic"
	"testing"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/tool"
)

func TestSideAnswerChargesTheTotal(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))

	for i := range 2 {
		text, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")

		require.NoError(t, err)
		assert.Equal(t, "priced answer", text)
		assert.Equal(t, float64(i+1)*pigruntimetest.PricedModelCost, h.c.Status().TotalCost)
	}
}

// A request that ends once the session it was made for has closed records
// nothing: its log may be open again elsewhere.
func TestSideAnswerEndingAfterASessionSwitchRecordsNothing(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	reached, release := make(chan struct{}, 2), make(chan struct{}, 2)
	priced := sb.HeldPricedModel(t, reached, release)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	release <- struct{}{}
	h.turn(t, "price me")
	wait(t, reached)
	oldID := h.c.Status().SessionID
	done := make(chan error, 1)
	go func() {
		_, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")
		done <- err
	}()
	wait(t, reached)

	require.NoError(t, h.c.NewSession(t.Context()))
	release <- struct{}{}

	require.NoError(t, <-done)
	assert.Zero(t, h.c.Status().TotalCost, "the new session is not charged")
	require.NoError(t, h.c.Close(t.Context()))
	fresh := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: oldID}))
	assert.Equal(t, pigruntimetest.PricedModelCost, fresh.c.Status().TotalCost, "the closed session is not written")
}

func TestSideAnswerIsInTheTotalNotTheMainsOwnCost(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.turn(t, "price me")
	_, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")
	require.NoError(t, err)

	assert.Equal(t, 2*pigruntimetest.PricedModelCost, h.c.Status().TotalCost)
	assert.Equal(t, pigruntimetest.PricedModelCost, h.c.Agents()[0].Cost)

	id := h.c.Status().SessionID
	require.NoError(t, h.c.Close(t.Context()))
	fresh := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))
	assert.Equal(t, 2*pigruntimetest.PricedModelCost, fresh.c.Status().TotalCost)
	assert.Equal(t, pigruntimetest.PricedModelCost, fresh.c.Agents()[0].Cost)
}

func TestResumedSessionKeepsItsWholeUsage(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.turn(t, "price me")
	_, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")
	require.NoError(t, err)
	id, total := h.c.Status().SessionID, h.c.Usage()
	require.Equal(t, 2*pigruntimetest.PricedModelCost, h.c.Status().TotalCost)
	require.NoError(t, h.c.Close(t.Context()))

	fresh := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: id}))

	got := fresh.c.Usage()
	assert.Equal(t, total.Models, got.Models)
	assert.Equal(t, total.Tokens, got.Tokens)
	assert.Equal(t, 2*pigruntimetest.PricedModelCost, fresh.c.Status().TotalCost)
}

func TestSideAnswerPurposesReachTheSplit(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.turn(t, "price me")
	for _, purpose := range []string{pigruntime.PurposeClassifier, pigruntime.PurposeWeb, pigruntime.PurposeTitle, pigruntime.PurposeWeb} {
		_, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, purpose, "system", "prompt")
		require.NoError(t, err)
	}
	cost := pigruntimetest.PricedModelCost

	assert.Equal(t, Split{Classifier: cost, Web: 2 * cost, Other: cost}, h.c.Usage().Split, "the turn's own request is in none")
}

func TestNewSessionZeroesTheTotal(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	_, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")
	require.NoError(t, err)
	require.Positive(t, h.c.Status().TotalCost)

	require.NoError(t, h.c.NewSession(t.Context()))

	assert.Zero(t, h.c.Status().TotalCost)
}

func TestUsageRowsSumToTheTotal(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	h.turn(t, "price me")
	_, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")
	require.NoError(t, err)

	got := h.c.Usage()

	assert.Equal(t, h.c.Status().TotalCost, pigruntime.Usage{Models: got.Models}.Cost())
	assert.Equal(t, []ModelUsage{{Model: priced, Tokens: 2_000_000, Cost: 2 * pigruntimetest.PricedModelCost}}, got.Models, "the turn's and the side request's rows merge")
	assert.Equal(t, Tokens{Input: 2_000_000}, got.Tokens)
	assert.Equal(t, h.c.Status().SessionID, got.SessionID)
	assert.Equal(t, priced, got.Model)
	assert.Equal(t, 2, got.Messages)
}

func TestUsageReadsTheMainSession(t *testing.T) {
	var ran atomic.Int32
	h, _ := openHarness(t, Config{Tools: []tool.Tool{execTool(&ran)}})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Exec", "call-1")), pigruntimetest.Text("ok")})
	h.turn(t, "run it")

	got := h.c.Usage()

	assert.Equal(t, 1, got.ToolCalls)
	tokens, window, ok := h.c.main.sess.ContextUsage()
	require.True(t, ok)
	assert.Positive(t, tokens)
	assert.Equal(t, tokens, got.ContextTokens)
	assert.Equal(t, window, got.ContextWindow)
	assert.True(t, got.Cache.Reported, "the second request read what the first cached")
	rec := h.c.main.sess.Record()
	assert.Equal(t, rec.Cache, got.Cache)
	assert.Equal(t, rec.ModelTime, got.ModelTime)
	assert.Equal(t, rec.ToolTime, got.ToolTime)
	assert.Zero(t, got.Compactions)
	assert.Zero(t, got.CompactedFrom)
	assert.Zero(t, got.Summary)
	at, ok := h.c.main.sess.CompactAt()
	require.True(t, ok)
	assert.Equal(t, at, got.CompactAt)
	c := got.Context
	assert.Positive(t, c.SystemPrompt)
	assert.Positive(t, c.Tools)
	sum := c.SystemPrompt + c.Tools + c.Instructions + c.Skills + c.Agents + c.MCP + c.Messages
	assert.LessOrEqual(t, sum, tokens)
	assert.Less(t, tokens-sum, 6, "the categories are the whole context, each short by under a token where scaled")
}

func TestUsageCountsARunningSubagent(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	reached, release := make(chan struct{}), make(chan struct{}, 1)
	def := agentDef("explorer")
	def.Model = sb.HeldPricedModel(t, reached, release)
	a := newAgentHarness(t, sb, Config{}, def)
	a.rootAcks(1)
	ends := turnEnds(a.c)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, reached)
	release <- struct{}{}
	a.untilStatus(t, id, tool.TaskCompleted)
	receiveEnd(t, ends)
	_, err := a.c.message(t.Context(), id, "again")
	require.NoError(t, err)
	wait(t, reached)

	got := a.c.Usage()

	assert.Contains(t, got.Models, ModelUsage{Model: def.Model, Tokens: 1_000_000, Cost: pigruntimetest.PricedModelCost}, "the second request is still held")
	assert.Equal(t, a.c.Status().TotalCost, pigruntime.Usage{Models: got.Models}.Cost())
	close(release)
}

func TestUsageSortsRowsByCostThenModel(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	other, otherModel := pigruntimetest.RegisterFaux(t, h.c.rt, "kopi-aaa")
	other.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("free")})
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("free")})
	free := fauxProvider + "/faux-1"
	for _, model := range []string{free, otherModel, priced} {
		_, err := h.c.SideAnswer(t.Context(), model, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")
		require.NoError(t, err)
	}

	got := h.c.Usage()

	var order []string
	for _, row := range got.Models {
		order = append(order, row.Model)
	}
	assert.Equal(t, []string{priced, otherModel, free}, order)
}

func TestNewSessionEmptiesTheUsage(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	priced := sb.PricedModel(t)
	h := newHarness(t, sb, Config{Model: priced})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	_, err := h.c.SideAnswer(t.Context(), priced, pigruntime.DefaultEffort, pigruntime.PurposeWeb, "system", "prompt")
	require.NoError(t, err)
	require.NotEmpty(t, h.c.Usage().Models)

	require.NoError(t, h.c.NewSession(t.Context()))

	got := h.c.Usage()
	assert.Empty(t, got.Models)
}
