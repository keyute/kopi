package pigruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/Pi-in-Go/PiG/coding/extension"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/tool"
)

// assistantRecord is an assistant message of provider/model, optionally
// answered by responseModel, with the usage fields given.
func assistantRecord(provider, model, responseModel string, ts int64, usage string) string {
	if responseModel != "" {
		responseModel = fmt.Sprintf(`,"responseModel":%q`, responseModel)
	}
	return fmt.Sprintf(`{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop","provider":%q,"model":%q%s,"timestamp":%d,"usage":%s}`, provider, model, responseModel, ts, usage)
}

func usageJSON(input, output, cacheRead, cacheWrite int, cost float64, extra string) string {
	return fmt.Sprintf(`{"input":%d,"output":%d,"cacheRead":%d,"cacheWrite":%d%s,"totalTokens":%d,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":%v}}`,
		input, output, cacheRead, cacheWrite, extra, input+output+cacheRead+cacheWrite, cost)
}

func TestUsageByModelEqualsTheSessionStats(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	manager := sess.inner.SessionManager()
	appendHistoryMessage(t, manager, `{"role":"user","content":"hi","timestamp":1}`)
	kept := appendHistoryMessage(t, manager, assistantRecord("p1", "m1", "", 2, usageJSON(100, 10, 0, 0, 0.5, "")))
	appendHistoryMessage(t, manager, assistantRecord("p1", "m1", "m1-2025", 3, usageJSON(200, 20, 30, 40, 0.25, "")))
	appendHistoryMessage(t, manager, assistantRecord("p2", "m2", "", 4, usageJSON(1, 2, 3, 4, 0.125, "")))
	_, err := manager.AppendCompaction("summary", kept, 1000, nil, false, &ai.Usage{Input: 7, Output: 1, Cost: ai.UsageCost{Total: 0.0625}})
	require.NoError(t, err)

	check := func(t *testing.T, sess *Session) {
		t.Helper()
		got := sess.UsageByModel()
		assert.ElementsMatch(t, []ModelUsage{
			{Model: "p1/m1", Tokens: 110, Cost: 0.5},
			{Model: "p1/m1-2025", Tokens: 290, Cost: 0.25},
			{Model: "p2/m2", Tokens: 10, Cost: 0.125},
			{Model: "", Tokens: 8, Cost: 0.0625},
		}, got.Models)
		assert.Equal(t, Tokens{Input: 308, Output: 33, CacheRead: 33, CacheWrite: 44}, got.Tokens)
		_, cost := sess.Usage()
		assert.InDelta(t, cost, got.Cost(), 1e-12)
		assert.Equal(t, 4, sess.LoggedMessages())
	}
	check(t, sess)

	require.NoError(t, sess.Close(t.Context()))
	check(t, resume(t, r, sess.ID()))
}

func TestRecordedUsageIsNotTheSessionsOwn(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	manager := sess.inner.SessionManager()
	appendHistoryMessage(t, manager, `{"role":"user","content":"hi","timestamp":1}`)
	appendHistoryMessage(t, manager, assistantRecord("p1", "m1", "", 2, usageJSON(100, 10, 0, 0, 0.5, "")))
	// PiG's own entry for one of the session's requests is not Kopi's.
	_, err := sess.inner.AppendUsage(extension.UsageRecord{Kind: "cache_warm", Provider: "p1", Model: "m1", Usage: ai.Usage{Input: 1, Cost: ai.UsageCost{Total: 0.125}}})
	require.NoError(t, err)

	check := func(t *testing.T, sess *Session) {
		t.Helper()
		_, cost := sess.Usage()
		assert.InDelta(t, 0.625, cost, 1e-12, "the session's own requests")
		assert.False(t, sess.Record().Cache.Reported, "no request of the session reported a cache")
		assert.InDelta(t, 1.0, sess.UsageByModel().Cost(), 1e-12, "the whole total")
	}
	sess.recordUsage("side", "p2", "m2", "", ai.Usage{Input: 3, CacheRead: 7, CacheWrite: 2, Cost: ai.UsageCost{Total: 0.25}})
	sess.recordUsage("subagent", "p2", "m2", "", ai.Usage{Output: 1, Cost: ai.UsageCost{Total: 0.125}})
	check(t, sess)

	require.NoError(t, sess.Close(t.Context()))
	check(t, resume(t, r, sess.ID()))
}

func TestRecordUsageRecordsNothingOnceTheSessionClosed(t *testing.T) {
	sb := newSandbox(t)
	r, faux := newTestRuntime(t, sb)
	faux.SetResponses([]ai.FauxResponseStep{reply("ok")})
	sess := openTestSession(t, r)
	_, err := sess.Send(t.Context(), Prompt{Text: "hi"}, nil, nil)
	require.NoError(t, err)
	require.NoError(t, sess.Close(t.Context()))
	files := sessionFiles(t, filepath.Join(sb.runtimeDir, "sessions"))
	require.Len(t, files, 1)
	before, err := os.ReadFile(files[0])
	require.NoError(t, err)

	sess.recordUsage("side", "p1", "m1", "", ai.Usage{Input: 3, Cost: ai.UsageCost{Total: 0.25}})

	after, err := os.ReadFile(files[0])
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

func TestRecordedUsageCountsAndSurvivesAResume(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	manager := sess.inner.SessionManager()
	appendHistoryMessage(t, manager, `{"role":"user","content":"hi","timestamp":1}`)
	appendHistoryMessage(t, manager, assistantRecord("p1", "m1", "", 2, usageJSON(100, 10, 0, 0, 0.5, "")))

	record, history := sess.Record(), sess.History()
	sess.recordUsage("side", "p1", "m1", PurposeClassifier, ai.Usage{Input: 3, Output: 1, Cost: ai.UsageCost{Total: 0.25}})
	sess.recordUsage("side", "p2", "m2", "", ai.Usage{Input: 1, Output: 2, Cost: ai.UsageCost{Total: 0.125}})
	sess.recordUsage("side", "p2", "m2", "", ai.Usage{})
	sess.recordUsage("side", "p2", "m2", PurposeWeb, ai.Usage{Input: 1, Cost: ai.UsageCost{Total: 0.0625}})
	sess.recordUsage("side", "p2", "m2", PurposeTitle, ai.Usage{Input: 1, Cost: ai.UsageCost{Total: 0.03125}})
	sess.recordUsage("subagent", "p2", "m2", "compaction", ai.Usage{Input: 1, Cost: ai.UsageCost{Total: 0.5}})

	check := func(t *testing.T, sess *Session) {
		t.Helper()
		got := sess.UsageByModel()
		assert.ElementsMatch(t, []ModelUsage{
			{Model: "p1/m1", Tokens: 114, Cost: 0.75},
			{Model: "p2/m2", Tokens: 6, Cost: 0.71875},
		}, got.Models)
		assert.Equal(t, Split{Agents: 0.5, Classifier: 0.25, Web: 0.0625, Other: 0.15625}, got.Split, "an entry with no note is other")
		assert.Equal(t, Tokens{Input: 107, Output: 13}, got.Tokens)
		assert.Equal(t, 2, sess.LoggedMessages(), "usage is no message")
		assert.Equal(t, record, sess.Record(), "usage is no part of the record")
		assert.Equal(t, history, sess.History(), "usage is no part of the history")
	}
	check(t, sess)

	require.NoError(t, sess.Close(t.Context()))
	check(t, resume(t, r, sess.ID()))
}

// openChild opens a session of the provider id under parent, with a faux
// provider of its own so its rows differ from the parent's.
func openChild(t *testing.T, r *Runtime, parent *Session, id string, tools ...tool.Tool) (*Session, *ai.FauxProviderHandle) {
	t.Helper()
	faux := ai.NewFauxProvider(ai.FauxConfig{ProviderID: id, Model: "faux-1"})
	require.NoError(t, r.RegisterProvider(faux.Provider()))
	child, err := r.Open(t.Context(), OpenOptions{Model: id + "/faux-1", Parent: parent, SystemPrompt: kopiPrompt, Tools: tools, Authority: policy.NewAuthority()})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, child.Close(context.Background())) })
	return child, faux
}

func TestChildUsageIsCountedOnceInTheRoot(t *testing.T) {
	r, faux := newTestRuntime(t, newSandbox(t))
	faux.SetResponses([]ai.FauxResponseStep{reply("root")})
	root := openTestSession(t, r)
	_, err := root.Send(t.Context(), Prompt{Text: "hi"}, nil, nil)
	require.NoError(t, err)
	own := root.UsageByModel().Models
	child, childFaux := openChild(t, r, root, "kopi-faux-child")
	grandchild, grandchildFaux := openChild(t, r, child, "kopi-faux-grandchild")
	// The child's second turn compacts its context: the first reply is
	// summarised, so the summary request is the third.
	childFaux.SetResponses([]ai.FauxResponseStep{reply("first"), reply("second"), reply("the summary")})
	grandchildFaux.SetResponses([]ai.FauxResponseStep{reply("nested")})
	for _, prompt := range []string{oldPrompt, keptPrompt} {
		_, err := child.Send(t.Context(), Prompt{Text: prompt}, nil, nil)
		require.NoError(t, err)
	}
	_, err = grandchild.Send(t.Context(), Prompt{Text: "go"}, nil, nil)
	require.NoError(t, err)

	check := func(t *testing.T, root *Session) {
		t.Helper()
		got := root.UsageByModel()
		want := slices.Concat(own, child.UsageByModel().Models, grandchild.UsageByModel().Models)
		assert.ElementsMatch(t, want, got.Models)
		var summary int
		for _, row := range got.Models {
			if row.Model == "" {
				summary++
			}
		}
		assert.Equal(t, 1, summary, "the child's compaction is a row of its own")
		assert.Equal(t, 2, root.LoggedMessages(), "usage is no message")
	}
	check(t, root)

	require.NoError(t, root.Close(t.Context()))
	check(t, resume(t, r, root.ID()))
}

func TestChildUsageDuringTheRootsTurnLeavesItAlone(t *testing.T) {
	r, faux := newTestRuntime(t, newSandbox(t))
	var root *Session
	var child *Session
	var childFaux *ai.FauxProviderHandle
	var during Usage
	faux.SetResponses([]ai.FauxResponseStep{callProbe(), reply("root done")})
	root = openTestSession(t, r, probeTool(func(ctx context.Context, _ json.RawMessage) (string, error) {
		_, err := child.Send(ctx, Prompt{Text: "go"}, nil, nil)
		during = root.UsageByModel()
		return toolOutput, err
	}))
	child, childFaux = openChild(t, r, root, "kopi-faux-child")
	childFaux.SetResponses([]ai.FauxResponseStep{reply("child done")})
	var events []event.Event
	t.Cleanup(root.Subscribe(func(ev event.Event) { events = append(events, ev) }))

	res, err := root.Send(t.Context(), Prompt{Text: "probe"}, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, event.Completed, res.Outcome.Status)
	assert.Equal(t, "root done", res.Reply)
	for _, row := range child.UsageByModel().Models {
		assert.Contains(t, during.Models, row, "the child's usage shows before it ends")
	}
	assert.Equal(t, 3, root.LoggedMessages())
	for _, ev := range events {
		assert.NotContains(t, fmt.Sprintf("%T", ev), "CopyTarget", "no recovery edit")
	}
}

func TestCacheEqualsTheSessionAccounting(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	manager := sess.inner.SessionManager()
	assert.Equal(t, Cache{}, sess.Record().Cache, "nothing is reported before a request")

	appendHistoryMessage(t, manager, `{"role":"user","content":"hi","timestamp":1}`)
	appendHistoryMessage(t, manager, assistantRecord("p1", "m1", "", 2, usageJSON(100, 10, 0, 50000, 0.5, "")))
	appendHistoryMessage(t, manager, assistantRecord("p1", "m1", "", 3, usageJSON(50000, 10, 100, 0, 0.5, "")))

	accounting := manager.Accounting()
	require.NotNil(t, accounting.LatestCacheHitRate)
	require.Equal(t, 1, accounting.CacheWaste.MissCount, "the second request paid again for what the first made cacheable")
	got := sess.Record().Cache
	assert.True(t, got.Reported)
	assert.Equal(t, *accounting.LatestCacheHitRate, got.Hit)
	assert.Equal(t, accounting.CacheWaste.MissCount, got.Misses)
	assert.Equal(t, accounting.CacheWaste.MissedCost, got.MissedCost)
	assert.True(t, got.Expires.IsZero(), "the faux model declares no cache lifetime")
}

func TestCacheIsNotReportedWithoutCacheTokens(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	appendHistoryMessage(t, sess.inner.SessionManager(), assistantRecord("p1", "m1", "", 2, usageJSON(100, 10, 0, 0, 0.5, "")))

	assert.False(t, sess.Record().Cache.Reported)
}

func TestCacheExpiresAfterTheModelsLifetime(t *testing.T) {
	t.Setenv("PI_CACHE_RETENTION", "")
	sb := newSandbox(t)
	writeAgentFile(t, sb, "models.json", `{"providers":{"kopi-cache":{"baseUrl":"http://127.0.0.1:1","api":"openai-responses","apiKey":"synthetic-key","models":[
		{"id":"cached-1","promptCache":{"short":300,"long":3600}},
		{"id":"plain-1"}]}}}`)
	r, _ := newTestRuntime(t, sb)
	const started = int64(1_700_000_000_000)
	// open returns a session of model holding messages, resumed from its log.
	open := func(t *testing.T, model string, messages ...string) *Session {
		t.Helper()
		opts := OpenOptions{Model: model, SystemPrompt: kopiPrompt, Authority: policy.NewAuthority()}
		sess, err := r.Open(t.Context(), opts)
		require.NoError(t, err)
		if len(messages) == 0 {
			t.Cleanup(func() { assert.NoError(t, sess.Close(t.Context())) })
			return sess
		}
		for _, m := range messages {
			appendHistoryMessage(t, sess.inner.SessionManager(), m)
		}
		require.NoError(t, sess.Close(t.Context()))
		opts.ResumeID = sess.ID()
		resumed, err := r.Open(t.Context(), opts)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, resumed.Close(t.Context())) })
		return resumed
	}
	user := `{"role":"user","content":"hi","timestamp":1}`

	assert.True(t, open(t, "kopi-cache/cached-1").Record().Cache.Expires.IsZero(), "no request yet")

	short := open(t, "kopi-cache/cached-1", user, assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 100, 0, 0, "")))
	assert.Equal(t, time.UnixMilli(started).Add(5*time.Minute), short.Record().Cache.Expires)

	long := open(t, "kopi-cache/cached-1", user, assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 0, 100, 0, `,"cacheWrite1h":100`)))
	assert.Equal(t, time.UnixMilli(started).Add(time.Hour), long.Record().Cache.Expires)

	last := open(t, "kopi-cache/cached-1", user,
		assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 0, 100, 0, `,"cacheWrite1h":100`)),
		assistantRecord("kopi-cache", "cached-1", "", started+60_000, usageJSON(10, 1, 100, 0, 0, "")))
	assert.Equal(t, time.UnixMilli(started+60_000).Add(time.Hour), last.Record().Cache.Expires, "a read keeps the tier of the latest write")

	t.Run("compaction and resume", func(t *testing.T) {
		manager := last.inner.SessionManager()
		kept := appendHistoryMessage(t, manager, assistantRecord("kopi-cache", "cached-1", "", started+120_000, usageJSON(10, 1, 100, 0, 0, "")))
		_, err := manager.AppendCompaction("summary", kept, 1000, nil, false, nil)
		require.NoError(t, err)
		want := time.UnixMilli(started + 120_000).Add(time.Hour)
		assert.Equal(t, want, last.Record().Cache.Expires)
		require.NoError(t, last.Close(t.Context()))
		resumed, err := r.Open(t.Context(), OpenOptions{Model: "kopi-cache/cached-1", ResumeID: last.ID(), SystemPrompt: kopiPrompt, Authority: policy.NewAuthority()})
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, resumed.Close(t.Context())) })
		for _, msg := range resumed.inner.Messages() {
			if m := msg.Assistant; m != nil && m.Usage != nil {
				assert.Zero(t, m.Usage.CacheWrite, "the write is no longer in active context")
			}
		}
		assert.Equal(t, want, resumed.Record().Cache.Expires, "full branch history keeps the hourly tier")
	})

	rewritten := open(t, "kopi-cache/cached-1", user,
		assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 0, 100, 0, `,"cacheWrite1h":100`)),
		assistantRecord("kopi-cache", "cached-1", "", started+60_000, usageJSON(10, 1, 0, 100, 0, "")))
	assert.Equal(t, time.UnixMilli(started+60_000).Add(5*time.Minute), rewritten.Record().Cache.Expires, "the latest write decides the tier")

	switched := open(t, "kopi-cache/cached-1", user, assistantRecord("kopi-cache", "plain-1", "", started, usageJSON(10, 1, 100, 0, 0, "")))
	require.Equal(t, "cached-1", switched.inner.Model().ID)
	assert.True(t, switched.Record().Cache.Expires.IsZero(), "another model made the last request")

	switchedAway := open(t, "kopi-cache/plain-1", user, assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 100, 0, 0, "")))
	assert.True(t, switchedAway.Record().Cache.Expires.IsZero(), "the session's model is not the one whose cache was left")

	failed := open(t, "kopi-cache/cached-1", user,
		assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 100, 0, 0, "")),
		assistantRecord("kopi-cache", "cached-1", "", started+600_000, usageJSON(0, 0, 0, 0, 0, "")))
	assert.Equal(t, time.UnixMilli(started).Add(5*time.Minute), failed.Record().Cache.Expires, "a later message that sent no prompt is skipped")

	plain := open(t, "kopi-cache/plain-1", user, assistantRecord("kopi-cache", "plain-1", "", started, usageJSON(10, 1, 100, 0, 0, "")))
	assert.True(t, plain.Record().Cache.Expires.IsZero(), "the model declares no cache lifetime")

	for _, tc := range []struct {
		name, process, provider string
		lifetime                time.Duration
	}{
		{"process long", "long", "", time.Hour},
		{"process short", "short", "", 5 * time.Minute},
		{"provider long", "short", "long", time.Hour},
		{"provider short", "long", "short", 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PI_CACHE_RETENTION", tc.process)
			_, err := r.svcs.Credentials().Modify(t.Context(), "kopi-cache", func(*ai.Credential) (*ai.Credential, error) {
				return &ai.Credential{Type: ai.CredentialAPIKey, Key: "synthetic-key", Env: map[string]string{"PI_CACHE_RETENTION": tc.provider}}, nil
			})
			require.NoError(t, err)
			sess := open(t, "kopi-cache/cached-1", user, assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 100, 0, 0, "")))
			assert.Equal(t, time.UnixMilli(started).Add(tc.lifetime), sess.Record().Cache.Expires, "Responses usage has no hourly cache-write split")
		})
	}
}

func TestUsageMessageReadsOnlyMetadata(t *testing.T) {
	var record struct {
		Message usageMessage `json:"message"`
	}
	body := strings.Repeat("tool output ", 10000)
	err := json.Unmarshal([]byte(fmt.Sprintf(`{"message":{"role":"toolResult","durationMs":250,"content":[{"type":"text","text":%q}]}}`, body)), &record)
	require.NoError(t, err)
	assert.Equal(t, "toolResult", record.Message.Role)
	require.NotNil(t, record.Message.DurationMs)
	assert.EqualValues(t, 250, *record.Message.DurationMs)
	assert.Nil(t, record.Message.Usage)
}

func TestCacheExpiryHonorsContextEdits(t *testing.T) {
	t.Setenv("PI_CACHE_RETENTION", "short")
	sb := newSandbox(t)
	writeAgentFile(t, sb, "models.json", `{"providers":{"kopi-cache":{"baseUrl":"http://127.0.0.1:1","api":"openai-responses","apiKey":"synthetic-key","models":[{"id":"cached-1","promptCache":{"short":300,"long":3600}}]}}}`)
	r, _ := newTestRuntime(t, sb)
	sess, err := r.Open(t.Context(), OpenOptions{Model: "kopi-cache/cached-1", SystemPrompt: kopiPrompt, Authority: policy.NewAuthority()})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, sess.Close(t.Context())) })
	manager := sess.inner.SessionManager()
	const started = int64(1_700_000_000_000)
	first := appendHistoryMessage(t, manager, assistantRecord("kopi-cache", "cached-1", "", started, usageJSON(10, 1, 0, 100, 0, `,"cacheWrite1h":100`)))
	latest := appendHistoryMessage(t, manager, assistantRecord("kopi-cache", "cached-1", "", started+60_000, usageJSON(10, 1, 100, 0, 0, "")))

	_, err = manager.AppendContextEdit(first, nil)
	require.NoError(t, err)
	assert.Equal(t, time.UnixMilli(started+60_000).Add(5*time.Minute), sess.Record().Cache.Expires, "an omitted write cannot select the hourly tier")

	_, err = manager.AppendContextEdit(latest, nil)
	require.NoError(t, err)
	assert.True(t, sess.Record().Cache.Expires.IsZero(), "no visible request remains")

	_, err = manager.AppendContextEdit(first, &extension.ContextEditReplacement{Content: json.RawMessage(`[{"type":"text","text":"replacement"}]`)})
	require.NoError(t, err)
	assert.Equal(t, time.UnixMilli(started).Add(time.Hour), sess.Record().Cache.Expires, "a non-null replacement restores the original logged request's metadata")
}

func TestRecordSumsDurationsAndCountsCompactions(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	manager := sess.inner.SessionManager()
	assert.Equal(t, Record{}, sess.Record(), "an empty log says nothing")

	timed := func(record string, ms int) string {
		return strings.Replace(record, `"timestamp"`, fmt.Sprintf(`"durationMs":%d,"timestamp"`, ms), 1)
	}
	appendHistoryMessage(t, manager, timed(`{"role":"user","content":"hi","timestamp":1}`, 5000))
	kept := appendHistoryMessage(t, manager, timed(assistantRecord("p1", "m1", "", 2, usageJSON(100, 10, 0, 0, 0.5, "")), 1500))
	appendHistoryMessage(t, manager, timed(`{"role":"toolResult","toolCallId":"call-1","toolName":"Probe","content":[{"type":"text","text":"out"}],"isError":false,"timestamp":3}`, 250))
	appendHistoryMessage(t, manager, `{"role":"toolResult","toolCallId":"call-2","toolName":"Probe","content":[{"type":"text","text":"never ran"}],"isError":true,"timestamp":4}`)
	appendHistoryMessage(t, manager, timed(assistantRecord("p1", "m1", "", 5, usageJSON(200, 20, 0, 0, 0.5, "")), 2000))
	_, err := manager.AppendCompaction("summary", kept, 1000, nil, false, nil)
	require.NoError(t, err)
	const latest = "a later and longer summary of the session"
	_, err = manager.AppendCompaction(latest, kept, 2000, nil, false, nil)
	require.NoError(t, err)

	check := func(t *testing.T, sess *Session) {
		t.Helper()
		got := sess.Record()
		assert.Equal(t, 3500*time.Millisecond, got.ModelTime)
		assert.Equal(t, 250*time.Millisecond, got.ToolTime, "a call that did not run adds nothing")
		assert.Equal(t, 2, got.Compactions)
		assert.Equal(t, 2000, got.CompactedFrom, "the last compaction's")
		assert.Equal(t, ai.EstimateTextTokens(latest), got.Summary, "the last compaction's")
	}
	check(t, sess)

	require.NoError(t, sess.Close(t.Context()))
	check(t, resume(t, r, sess.ID()))
}

func TestRecordIncludesRetryAttemptsOmittedFromHistory(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	manager := sess.inner.SessionManager()
	appendHistoryMessage(t, manager, `{"role":"user","content":"hi","timestamp":1}`)
	failed := appendHistoryMessage(t, manager, `{"role":"assistant","content":[],"stopReason":"error","errorMessage":"retry","durationMs":1500,"timestamp":2}`)
	_, err := manager.AppendContextEdit(failed, nil)
	require.NoError(t, err)
	appendHistoryMessage(t, manager, `{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop","durationMs":2000,"timestamp":3}`)

	assert.Equal(t, 3500*time.Millisecond, sess.Record().ModelTime)
	require.NoError(t, sess.Close(t.Context()))
	assert.Equal(t, 3500*time.Millisecond, resume(t, r, sess.ID()).Record().ModelTime)
}

func TestContextSizesNameThePartsAndTheLoadedTools(t *testing.T) {
	sb := newSandbox(t)
	r, faux := newTestRuntime(t, sb)
	var ran atomic.Bool
	sess := openTestSession(t, r, loaderTool(), deferredTool(&ran))
	names := func(sizes []Size) []string {
		out := make([]string, 0, len(sizes))
		for _, size := range sizes {
			assert.Positive(t, size.Tokens, size.Name)
			out = append(out, size.Name)
		}
		return out
	}

	parts, tools := sess.ContextSizes()
	assert.Empty(t, parts, "PiG writes the prompt into the context with the first request")
	assert.Empty(t, tools)

	faux.SetResponses([]ai.FauxResponseStep{reply("ok")})
	_, err := sess.Send(t.Context(), Prompt{Text: "hello"}, nil, nil)
	require.NoError(t, err)
	parts, tools = sess.ContextSizes()
	assert.Equal(t, []Size{{Name: kopiPrompt[0].Name, Tokens: ai.EstimateTextTokens(kopiPrompt[0].Text)}}, parts)
	assert.Equal(t, []string{"Load"}, names(tools), "a deferred tool is not in the context")

	faux.SetResponses([]ai.FauxResponseStep{
		ai.FauxAssistantMessage(
			ai.FauxContentBlocks{ai.FauxToolCall("Load", map[string]any{}, &ai.FauxToolCallOptions{ID: "call-1"})},
			ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
		),
		reply("done"),
	})
	_, err = sess.Send(t.Context(), Prompt{Text: "load it"}, nil, nil)
	require.NoError(t, err)
	_, tools = sess.ContextSizes()
	assert.Equal(t, []string{"Load", "Deferred"}, names(tools))
}

func TestCompactAtIsTheWindowLessTheReserve(t *testing.T) {
	sb := newSandbox(t)
	r, _ := newTestRuntime(t, sb)
	sess := openTestSession(t, r)
	_, window, ok := sess.ContextUsage()
	require.True(t, ok)

	at, ok := sess.CompactAt()

	require.True(t, ok)
	assert.Equal(t, window-16384, at, "PiG's default reserve")
}
