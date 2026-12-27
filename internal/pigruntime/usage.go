package pigruntime

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Pi-in-Go/PiG/agent"
	"github.com/Pi-in-Go/PiG/ai"
	"github.com/Pi-in-Go/PiG/coding"
	"github.com/Pi-in-Go/PiG/coding/extension"
)

// Tokens is what requests read and wrote, by kind.
type Tokens struct{ Input, Output, CacheRead, CacheWrite int }

// ModelUsage is what one model's requests cost. Model is "provider/id", the id
// the provider answered with when it names one; "" for the summaries a session
// writes when it compacts and any usage a tool result reports.
type ModelUsage struct {
	Model  string
	Tokens int
	Cost   float64 // dollars, estimated from the model's price
}

// Usage is what a session's requests cost.
type Usage struct {
	Tokens Tokens
	Models []ModelUsage // unordered
	// Split is the part of Models' cost that is not the session's own requests.
	Split Split
}

// Split is dollars by what the requests were for. Agents is the cost of
// subagents and workflow agents; Other is the title and /btw requests, and
// those recorded without a purpose.
type Split struct{ Agents, Classifier, Web, Other float64 }

// Cost is the dollars of every row.
func (u Usage) Cost() float64 {
	var cost float64
	for _, row := range u.Models {
		cost += row.Cost
	}
	return cost
}

// summariesKey is the key PiG's session accounting files the requests of
// compactions and branch summaries under, and the usage of any tool result.
const summariesKey = "Tools/summaries"

// UsageByModel returns what the session's requests used and cost, by model.
// It reads PiG's session accounting, which PiG keeps per model and rebuilds
// from the log on resume; the accounting keeps one token total per model.
func (s *Session) UsageByModel() Usage {
	// The split is read first: recordUsage appends to the log before it adds
	// to recorded, so the rows read after hold at least what the split does.
	s.recordedMu.Lock()
	split := s.recorded.split
	s.recordedMu.Unlock()
	accounting := s.inner.SessionManager().Accounting()
	tokens := accounting.Tokens
	u := Usage{Tokens: Tokens{Input: tokens.Input, Output: tokens.Output, CacheRead: tokens.CacheRead, CacheWrite: tokens.CacheWrite}, Split: split}
	for _, row := range accounting.UsageBreakdown {
		model := row.Key
		if model == summariesKey {
			model = ""
		}
		u.Models = append(u.Models, ModelUsage{Model: model, Tokens: row.Tokens, Cost: row.Cost})
	}
	return u
}

// LoggedMessages is how many user and assistant messages the session's log
// holds, which a compaction does not lower.
func (s *Session) LoggedMessages() int {
	accounting := s.inner.SessionManager().Accounting()
	return accounting.UserMessages + accounting.AssistantMessages
}

// Cache is what a session's requests report about the provider's prompt cache.
type Cache struct {
	// Reported is false until a request reports cache tokens; Hit is the
	// percent of the last request's prompt read from the cache.
	Reported bool
	Hit      float64
	// A miss is prompt an earlier request made cacheable that a later one paid
	// for again; MissedCost is what that cost over the cache-read price.
	Misses     int
	MissedCost float64
	// Expires is when the cache the last request left goes cold by time; zero
	// when there is no request yet, another model made the last one, or the
	// model declares no cache lifetime.
	Expires time.Time
}

// Record is what the session's whole log says beyond PiG's accounting.
type Record struct {
	Cache Cache
	// ModelTime and ToolTime are the summed durations of the session's model
	// requests and of its tool runs; a message logged without one adds nothing.
	ModelTime, ToolTime time.Duration
	Compactions         int
	// CompactedFrom is the context before the last compaction and Summary the
	// estimated tokens of its summary; zero with no compaction.
	CompactedFrom, Summary int
}

// usageMessage keeps accounting metadata without decoding message content.
type usageMessage struct {
	Role       string    `json:"role"`
	DurationMs *int64    `json:"durationMs"`
	Provider   string    `json:"provider"`
	ModelID    string    `json:"model"`
	Timestamp  int64     `json:"timestamp"`
	Usage      *ai.Usage `json:"usage"`
}

// Record reads the session's whole log once. The cache's Hit and misses are
// PiG's accounting; its Expires is estimated by time alone, so a compaction
// still leaves it warm.
func (s *Session) Record() Record {
	manager := s.inner.SessionManager()
	accounting := manager.Accounting()
	tokens := accounting.Tokens
	s.recordedMu.Lock()
	tokens.CacheRead -= s.recorded.cacheRead
	tokens.CacheWrite -= s.recorded.cacheWrite
	s.recordedMu.Unlock()
	rec := Record{Cache: Cache{
		Misses:     accounting.CacheWaste.MissCount,
		MissedCost: accounting.CacheWaste.MissedCost,
	}}
	// The footer rule of PiG: a share is shown once the session has cache tokens.
	if rate := accounting.LatestCacheHitRate; rate != nil && (tokens.CacheRead > 0 || tokens.CacheWrite > 0) {
		rec.Cache.Reported, rec.Cache.Hit = true, *rate
	}
	entries := manager.GetBranch()
	current := s.inner.Model()
	cacheable := current != nil && len(current.PromptCache) > 0
	omitted := make(map[string]bool)
	for _, entry := range entries {
		if entry.Base().Type == "compaction" {
			rec.Compactions++
			var compaction struct {
				Summary      string `json:"summary"`
				TokensBefore int    `json:"tokensBefore"`
			}
			if err := json.Unmarshal(entry.Raw(), &compaction); err == nil {
				rec.CompactedFrom, rec.Summary = compaction.TokensBefore, ai.EstimateTextTokens(compaction.Summary)
			}
		}
		if cacheable && entry.Base().Type == "context_edit" {
			var edit struct {
				TargetID    string          `json:"targetId"`
				Replacement json.RawMessage `json:"replacement"`
			}
			if err := json.Unmarshal(entry.Raw(), &edit); err != nil || edit.TargetID == "" || len(edit.Replacement) == 0 {
				cacheable = false
				continue
			}
			// Non-null replacements change context, not the logged request.
			omitted[edit.TargetID] = strings.TrimSpace(string(edit.Replacement)) == "null"
		}
	}
	var messages []usageMessage
	var model, tools int64
	// PiG recovery omits failed attempts with context edits; their time still
	// belongs to the session even though history no longer displays them.
	for _, entry := range entries {
		if entry.Base().Type != "message" {
			continue
		}
		var record struct {
			Message usageMessage `json:"message"`
		}
		if err := json.Unmarshal(entry.Raw(), &record); err != nil {
			continue
		}
		m := record.Message
		if cacheable && m.Role == "assistant" && !omitted[entry.Base().ID] {
			messages = append(messages, m)
		}
		if m.DurationMs == nil {
			continue
		}
		switch m.Role {
		case "assistant":
			model += *m.DurationMs
		case "toolResult":
			tools += *m.DurationMs
		}
	}
	rec.ModelTime, rec.ToolTime = time.Duration(model)*time.Millisecond, time.Duration(tools)*time.Millisecond
	if cacheable {
		rec.Cache.Expires = s.cacheExpires(current, messages)
	}
	return rec
}

// cacheExpires dates the last request in messages that sent a prompt, when the
// session's model made it. Kopi sets no explicit retention, so its tier comes
// from the provider/process environment unless a cache write reports its tier.
// OpenAI Responses never reports CacheWrite1h. messages is the full branch
// history, which keeps that evidence when compaction drops active messages.
func (s *Session) cacheExpires(model *ai.Model, messages []usageMessage) time.Time {
	var last *usageMessage
	var tier string
	for i := len(messages) - 1; i >= 0; i-- {
		m := &messages[i]
		if m.Usage == nil || agent.CalculatePromptTokens(*m.Usage) == 0 {
			continue
		}
		if last == nil {
			last = m
		}
		if m.Provider != last.Provider || m.ModelID != last.ModelID || m.Usage.CacheWrite == 0 {
			continue
		}
		if m.Usage.CacheWrite1h != nil {
			tier = "short"
			if *m.Usage.CacheWrite1h > 0 {
				tier = "long"
			}
		}
		break
	}
	// Another model's cache is not one the session's model can hit.
	if last == nil || last.Provider != model.ProviderMeta.ProviderID || last.ModelID != model.ID || last.Timestamp <= 0 {
		return time.Time{}
	}
	opts := ai.StreamOptions{CacheRetention: ai.CacheRetention(tier)}
	if tier == "" {
		env, err := ai.CredentialStoreProviderEnv(context.Background(), s.inner.Services().Credentials(), model.ProviderMeta.ProviderID)
		if err != nil {
			return time.Time{}
		}
		opts.Env = env
	}
	ttlMs, ok := ai.GetPromptCacheTtlMs(model, opts)
	if !ok {
		return time.Time{}
	}
	return time.UnixMilli(last.Timestamp).Add(time.Duration(ttlMs * float64(time.Millisecond)))
}

// Size is the estimated tokens of one named prompt part or tool definition.
type Size struct {
	Name   string
	Tokens int
}

// ContextSizes estimates what the prompt parts and the loaded tool definitions
// hold of the session's context, in the order PiG sends them. The figures are
// PiG's character estimate, not the provider's count ContextUsage starts from.
func (s *Session) ContextSizes() (parts, tools []Size) {
	current := ai.GetCurrentSystemMessage(s.inner.Messages())
	if current == nil {
		return nil, nil
	}
	for _, section := range current.Sections {
		parts = append(parts, Size{Name: section.Name, Tokens: ai.EstimateTextTokens(*section.Value)})
	}
	for _, schema := range current.ToolsAdded {
		tools = append(tools, Size{Name: schema.Name, Tokens: ai.EstimateMessageTokens(ai.SystemMessage{ToolsAdded: []ai.ToolSchema{schema}})})
	}
	return parts, tools
}

// recordedKinds are the Kind values of the usage entries Kopi writes; PiG
// writes others, such as "cache_warm", for the session's own requests.
var recordedKinds = []string{"side", "subagent"}

// The purposes of a side request, recorded as the note of its usage entry.
const (
	PurposeClassifier = "classifier"
	PurposeWeb        = "web"
	PurposeTitle      = "title"
	PurposeBtw        = "btw"
)

// recordedUsage is the part of a session's accounting that is usage Kopi
// recorded for requests other than the session's own.
type recordedUsage struct {
	cost                  float64
	cacheRead, cacheWrite int
	split                 Split
}

// add counts u under the kind and note of the entry it was recorded as.
func (r *recordedUsage) add(kind, note string, u ai.Usage) {
	r.cost += u.Cost.Total
	r.cacheRead += u.CacheRead
	r.cacheWrite += u.CacheWrite
	switch {
	case kind == "subagent":
		r.split.Agents += u.Cost.Total
	case note == PurposeClassifier:
		r.split.Classifier += u.Cost.Total
	case note == PurposeWeb:
		r.split.Web += u.Cost.Total
	default:
		r.split.Other += u.Cost.Total
	}
}

// recordedIn reads what the log of m already holds of recorded usage.
func recordedIn(m *coding.SessionManager) recordedUsage {
	var r recordedUsage
	for _, entry := range m.GetEntries() {
		if entry.Base().Type != "usage" {
			continue
		}
		var e struct {
			Kind  string    `json:"kind"`
			Note  string    `json:"note"`
			Usage *ai.Usage `json:"usage"`
		}
		if err := json.Unmarshal(entry.Raw(), &e); err == nil && e.Usage != nil && slices.Contains(recordedKinds, e.Kind) {
			r.add(e.Kind, e.Note, *e.Usage)
		}
	}
	return r
}

// ownCost is total, the cost PiG's accounting counts, less the recorded usage.
// Float sums leave a residue where nothing is left, which is dropped.
func (s *Session) ownCost(total float64) float64 {
	s.recordedMu.Lock()
	defer s.recordedMu.Unlock()
	if own := total - s.recorded.cost; own > 1e-9 {
		return own
	}
	return 0
}

// recordUsage appends a request's usage to the log of s, under the provider and
// model PiG's accounting keys it by, so it counts in UsageByModel and is
// rebuilt on resume without reaching the model. The usage of a request that
// used nothing is not recorded, nor is any once s has begun to close. A failure
// is logged: the request is done and the log may since have closed.
func (s *Session) recordUsage(kind, provider, model, note string, u ai.Usage) {
	if u.Input+u.Output+u.CacheRead+u.CacheWrite == 0 && u.Cost.Total == 0 {
		return
	}
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed {
		return
	}
	if _, err := s.inner.AppendUsage(extension.UsageRecord{Kind: kind, Provider: provider, Model: model, Usage: u, Note: note}); err != nil {
		slog.Warn("failed to record usage", "kind", kind, "provider", provider, "model", model, "error", err)
		return
	}
	s.recordedMu.Lock()
	s.recorded.add(kind, note, u)
	s.recordedMu.Unlock()
}

// recordInRoot has every request of the child session s record its usage in its
// root session's log as its message or compaction ends, so the root's
// UsageByModel counts the whole run, nested children included.
func (s *Session) recordInRoot() {
	root := s.root
	s.inner.Subscribe(func(ev agent.AgentEvent) {
		switch ev := ev.(type) {
		case agent.MessageEndEvent:
			if a := ev.Message.Assistant; a != nil && a.Usage != nil {
				root.recordUsage("subagent", a.Provider, cmp.Or(a.ResponseModel, a.ModelID), "", *a.Usage)
			}
		case agent.CompactionEndEvent:
			// The event names no model, so the request is filed as PiG's accounting
			// files a session's own compactions.
			if ev.Usage != nil {
				provider, model, _ := strings.Cut(summariesKey, "/")
				root.recordUsage("subagent", provider, model, "compaction", *ev.Usage)
			}
		}
	})
}
