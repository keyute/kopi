package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/classifier"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/subagent"
	"github.com/keyute/kopi/internal/tool"
	"github.com/keyute/kopi/internal/trust"
)

// childProvider serves the subagents, so the root's and their scripted
// responses never interleave.
const childProvider = "kopi-child"

type agentHarness struct {
	*harness
	child *ai.FauxProviderHandle
	tasks *tool.Tasks
	// changed holds one pending TasksChanged, however many arrived.
	changed chan struct{}
	// delivered holds one pending delivery of an end notice to the main model.
	delivered chan struct{}
}

func agentDef(name string) subagent.Definition {
	return subagent.Definition{Name: name, Description: name + " agent", Model: childProvider + "/faux-1", Instructions: true}
}

// newAgentHarness builds a controller with the definitions defs over the real
// task registry and opens its session.
func newAgentHarness(t *testing.T, sb pigruntimetest.Sandbox, cfg Config, defs ...subagent.Definition) *agentHarness {
	t.Helper()
	cfg.Agents = defs
	tasks, _ := cfg.Tasks.(*tool.Tasks)
	if tasks == nil {
		tasks = tool.NewTasks()
		cfg.Tasks = tasks
	}
	h := newHarness(t, sb, cfg)
	child := ai.NewFauxProvider(ai.FauxConfig{ProviderID: childProvider, Models: []ai.FauxModelDefinition{{ID: "faux-1", Reasoning: true}}})
	require.NoError(t, h.c.rt.RegisterProvider(child.Provider()))
	a := &agentHarness{harness: h, child: child, tasks: tasks, changed: make(chan struct{}, 1), delivered: make(chan struct{}, 1)}
	h.c.Subscribe(func(ev event.Event) {
		var ch chan struct{}
		switch ev.(type) {
		case event.TasksChanged:
			ch = a.changed
		case event.TaskEnded:
			ch = a.delivered
		}
		if ch == nil {
			return
		}
		select {
		case ch <- struct{}{}:
		default:
		}
	})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	return a
}

func (a *agentHarness) launch(t *testing.T, agent, description, prompt string) string {
	t.Helper()
	id, err := a.c.launch(t.Context(), agent, description, prompt)
	require.NoError(t, err)
	return id
}

func (a *agentHarness) info(t *testing.T, id string) tool.TaskInfo {
	t.Helper()
	info, err := a.tasks.Output(id)
	require.NoError(t, err)
	return info
}

// until waits for cond, which changes only together with a TasksChanged.
func (a *agentHarness) until(t *testing.T, cond func() bool) {
	t.Helper()
	for !cond() {
		select {
		case <-a.changed:
		case <-time.After(waitLimit):
			t.Fatal("timed out waiting for the tasks to change")
		}
	}
}

// untilRead waits until the main model has read the end notice of the child id.
func (a *agentHarness) untilRead(t *testing.T, id string) {
	t.Helper()
	for a.unread(id) {
		select {
		case <-a.delivered:
		case <-time.After(waitLimit):
			t.Fatal("timed out waiting for the end notice to be read")
		}
	}
}

func (a *agentHarness) unread(id string) bool {
	a.c.queue.Lock()
	defer a.c.queue.Unlock()
	return a.c.children[id].unread != (event.TaskEnded{})
}

func (a *agentHarness) untilStatus(t *testing.T, id string, status tool.TaskStatus) {
	t.Helper()
	a.until(t, func() bool { return a.info(t, id).Status == status })
}

func (a *agentHarness) live() int {
	a.c.queue.Lock()
	defer a.c.queue.Unlock()
	return a.c.live
}

func (a *agentHarness) childOf(id string) *runner {
	a.c.queue.Lock()
	defer a.c.queue.Unlock()
	return a.c.children[id]
}

// workOf returns the run r has registered, nil when it has none.
func (a *agentHarness) workOf(r *runner) *Work {
	a.c.queue.Lock()
	defer a.c.queue.Unlock()
	a.c.mu.Lock()
	defer a.c.mu.Unlock()
	return r.work
}

type childRequest struct {
	system   string
	tools    []string
	thinking ai.ThinkingLevel
	raw      string
}

// captureChild answers text once gate, if not nil, is closed, and sends the
// request it received to requests.
func captureChild(requests chan<- childRequest, gate <-chan struct{}, text string) ai.FauxResponseStep {
	return ai.FauxFactoryStep(func(tc ai.TranscriptContext, o ai.StreamOptions, _ *ai.FauxProviderState, _ *ai.Model) (ai.AssistantMessage, error) {
		msgs := tc.Messages()
		raw, _ := json.Marshal(msgs)
		req := childRequest{system: ai.GetCurrentSystemPrompt(msgs), thinking: o.Thinking, raw: string(raw)}
		for _, ts := range ai.GetCurrentTools(msgs) {
			req.tools = append(req.tools, ts.Name)
		}
		requests <- req
		if gate != nil {
			<-gate
		}
		return ai.FauxAssistantMessage(ai.FauxContentString(text), ai.FauxAssistantMessageOptions{}), nil
	})
}

func receiveChild(t *testing.T, requests <-chan childRequest) childRequest {
	t.Helper()
	select {
	case req := <-requests:
		return req
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for a subagent request")
		return childRequest{}
	}
}

func TestNoDefinitionsMeansNoAgentTools(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	read := readTool(t, sb)
	h := newHarness(t, sb, Config{Tools: []tool.Tool{read}})
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 1)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "done")})

	h.turn(t, "hi")

	req := receive(t, requests)
	assert.Equal(t, []string{"Read", "TaskWait", "AskUserQuestion"}, req.ToolNames)
	assert.Equal(t, joinPrompt(buildPrompt(sb.Workspace, []tool.Tool{read, tool.NewTaskWait(nil), tool.NewAskUserQuestion(nil)}, nil, nil, nil, promptOptions{screen: true})), req.SystemPrompt)
}

func TestDefinitionsAddAgentAndSendMessageUnlessRuleRemovesThem(t *testing.T) {
	specs := map[string]policy.ToolSpec{"Agent": {}, "SendMessage": {}}
	for _, tc := range []struct {
		name string
		deny string
		want []string
		// listed is whether the Workflow description lists agent types.
		listed bool
	}{
		{"no rule", "", []string{"TaskWait", "AskUserQuestion", "WebSearch", "Agent", "SendMessage", "Workflow"}, false},
		{"agent", "Agent", []string{"TaskWait", "AskUserQuestion", "WebSearch", "Workflow"}, true},
		{"send message", "SendMessage", []string{"TaskWait", "AskUserQuestion", "WebSearch", "Agent", "Workflow"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb := pigruntimetest.NewSandbox(t)
			var cfg Config
			if tc.deny != "" {
				rules, err := policy.NewRules(sb.Workspace, sb.Home, specs, policy.Source{Name: "test", Deny: []string{tc.deny}})
				require.NoError(t, err)
				cfg.Rules = rules
			}
			a := newAgentHarness(t, sb, cfg, agentDef("explorer"))
			assert.Equal(t, tc.want, toolNames(a.c.offer.Load().tools))
			i := slices.IndexFunc(a.c.offer.Load().tools, func(t tool.Tool) bool { return t.Name == "Workflow" })
			require.NotEqual(t, -1, i)
			assert.Equal(t, tc.listed, strings.Contains(a.c.offer.Load().tools[i].Description, "Agent types:"))
		})
	}
}

func TestAgentToolsAreResolvedPerDefinition(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	read := readTool(t, sb)
	agentTools := []tool.Tool{
		read, execTool(new(atomic.Int32)), testTool("Gone", policy.Read, nil), testTool("Agent", policy.Read, nil),
		testTool("SendMessage", policy.Read, nil), testTool("TaskStop", policy.Read, nil),
		tool.NewToolSearch(nil, nil, nil, nil),
	}
	specs := map[string]policy.ToolSpec{"Read": {}, "Exec": {}, "Gone": {}, "ToolSearch": {}}
	plain, named, all := agentDef("plain"), agentDef("named"), agentDef("all")
	plain.Tools = []string{"Read"}
	named.Tools = []string{"Read", "Gone", "Agent", "TaskStop", "mcp__s__a", "mcp__missing__x"}
	statuses := func() Servers {
		return servers(
			pigruntime.ServerStatus{Name: "s", Instructions: "use s", Tools: []tool.Tool{serverTool("mcp__s__a"), serverTool("mcp__s__b")}},
			pigruntime.ServerStatus{Name: "t", Tools: []tool.Tool{serverTool("mcp__t__c")}},
		)
	}

	t.Run("rules removing a tool", func(t *testing.T) {
		rules, err := policy.NewRules(sb.Workspace, sb.Home, specs, policy.Source{Name: "test", Deny: []string{"Gone"}})
		require.NoError(t, err)
		a := newAgentHarness(t, sb, Config{Tools: []tool.Tool{read}, AgentTools: agentTools, Rules: rules, Servers: statuses()}, all, named, plain)

		require.Len(t, a.c.offer.Load().agents, 3)
		assert.Equal(t, []string{"Read", "Exec", "WebSearch", "ToolSearch", "mcp__s__a", "mcp__s__b", "mcp__t__c"}, toolNames(a.c.offer.Load().agents[0].tools))
		assert.Equal(t, []string{"Read", "ToolSearch", "mcp__s__a"}, toolNames(a.c.offer.Load().agents[1].tools))
		assert.Equal(t, []string{"Read"}, toolNames(a.c.offer.Load().agents[2].tools))

		assert.Equal(t, []string{"preamble", "mcp-servers"}, partNames(a.c.offer.Load().agents[0].prompt))
		assert.Contains(t, a.c.offer.Load().agents[0].prompt[1].Text, "MCP server t tools, loaded by ToolSearch: mcp__t__c.")
		assert.Equal(t, []string{"preamble", "mcp-servers"}, partNames(a.c.offer.Load().agents[1].prompt))
		assert.Equal(t, "MCP server s tools, loaded by ToolSearch: mcp__s__a.\nInstructions from MCP server s:\nuse s", a.c.offer.Load().agents[1].prompt[1].Text)
		assert.Equal(t, []string{"preamble"}, partNames(a.c.offer.Load().agents[2].prompt))
	})

	t.Run("rule removing ToolSearch", func(t *testing.T) {
		rules, err := policy.NewRules(sb.Workspace, sb.Home, specs, policy.Source{Name: "test", Deny: []string{"ToolSearch"}})
		require.NoError(t, err)
		a := newAgentHarness(t, sb, Config{Tools: []tool.Tool{read}, AgentTools: agentTools, Rules: rules, Servers: statuses()}, all)

		assert.Equal(t, []string{"Read", "Exec", "Gone", "WebSearch"}, toolNames(a.c.offer.Load().agents[0].tools), "the deferred tools cannot be loaded, so the child has none")
		assert.Equal(t, []string{"preamble"}, partNames(a.c.offer.Load().agents[0].prompt))
	})
}

func TestSubagentStartedAfterAServerSettlesHasItsTools(t *testing.T) {
	srv := holdServers("s")
	h := newHarness(t, pigruntimetest.NewSandbox(t), Config{Servers: srv, Agents: []subagent.Definition{agentDef("all")}})
	require.NoError(t, h.c.Start(t.Context(), OpenRequest{}))
	assert.Equal(t, []string{"WebSearch"}, toolNames(h.c.offer.Load().agents[0].tools))

	srv.settle(pigruntime.ServerStatus{Name: "s", Tools: []tool.Tool{serverTool("mcp__s__t")}})

	assert.Equal(t, []string{"WebSearch", "ToolSearch", "mcp__s__t"}, toolNames(h.c.offer.Load().agents[0].tools))
	assert.Equal(t, []string{"WebSearch", "ToolSearch", "mcp__s__t"}, toolNames(h.c.offer.Load().workflowSpecs[0].tools))
}

func TestLaunchReturnsAtOnceWhileChildRunsWithItsDefinition(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	def := agentDef("explorer")
	def.Effort, def.Prompt = "high", "AGENT_BODY"
	a := newAgentHarness(t, sb, Config{AgentTools: []tool.Tool{readTool(t, sb)}}, def)
	requests, gate := make(chan childRequest, 1), make(chan struct{})
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, gate, "final")})
	a.rootAcks(1)

	id := a.launch(t, "explorer", "find it", "go find it")

	assert.Equal(t, "t1", id)
	req := receiveChild(t, requests)
	assert.Equal(t, ai.ThinkingLevelHigh, req.thinking)
	assert.Equal(t, []string{"Read", "TaskList", "TaskStop", "TaskWait"}, req.tools)
	assert.Equal(t, joinPrompt(a.c.offer.Load().agents[0].prompt), req.system)
	assert.Contains(t, req.system, "You are the subagent explorer")
	assert.Contains(t, req.system, "AGENT_BODY")
	assert.Zero(t, a.faux.CallCount(), "the definition's model serves the child, not the root's")
	assert.Equal(t, tool.TaskRunning, a.info(t, id).Status)
	assert.Equal(t, 1, a.c.Status().Agents)

	close(gate)
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Equal(t, "final", a.info(t, id).Result)
	a.until(t, func() bool { return a.live() == 0 })
}

func TestChildWithoutModelUsesTheRootsModel(t *testing.T) {
	def := agentDef("explorer")
	def.Model = ""
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, def)
	requests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "final"), pigruntimetest.Capture(t, requests, "ack")})

	a.launch(t, "explorer", "find it", "go")

	assert.Equal(t, []string{"go"}, receive(t, requests).UserTexts)
	assert.Contains(t, receive(t, requests).UserTexts[0], "completed: find it")
}

func TestSubagentsAreOfferedWebSearchForASearchingSmallModel(t *testing.T) {
	plain, named := agentDef("plain"), agentDef("named")
	named.Tools = []string{"Read"}
	a := newAgentHarness(t, searchSandbox(t), Config{SmallModel: "kopi-search/search-1"}, plain, named)

	requests := make(chan childRequest, 2)
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, nil, "final"), captureChild(requests, nil, "final")})
	a.rootAcks(2)

	a.launch(t, "plain", "find it", "go")
	assert.Contains(t, receiveChild(t, requests).tools, "WebSearch")
	a.launch(t, "named", "find it", "go")
	assert.NotContains(t, receiveChild(t, requests).tools, "WebSearch")
}

func TestSubagentWebSearchIsCallableOnlyForASearchingSmallModel(t *testing.T) {
	for _, tc := range []struct {
		name, small string
		want        []string
	}{
		{"searching", "kopi-search/search-1", []string{"TaskList", "TaskStop", "TaskWait", "WebSearch"}},
		{"not searching", "", []string{"TaskList", "TaskStop", "TaskWait"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAgentHarness(t, searchSandbox(t), Config{SmallModel: tc.small}, agentDef("explorer"))
			requests := make(chan childRequest, 1)
			a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, nil, "final")})
			a.rootAcks(1)

			a.launch(t, "explorer", "find it", "go")

			assert.Equal(t, tc.want, receiveChild(t, requests).tools)
		})
	}
}

func TestSubagentLaunchedAfterModelCommandFollowsTheNewModelsSearch(t *testing.T) {
	a := newAgentHarness(t, searchSandbox(t), Config{Model: "kopi-search/search-1"}, agentDef("explorer"))
	requests := make(chan childRequest, 1)
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, nil, "final")})
	a.rootAcks(1)
	changed := subscribeTo[event.ModelChanged](a.c)

	_, err := a.c.Submit(t.Context(), Main, "/model "+fauxProvider+"/faux-1")
	require.NoError(t, err)
	receiveEvent(t, changed)
	a.launch(t, "explorer", "find it", "go")

	assert.Equal(t, []string{"TaskList", "TaskStop", "TaskWait"}, receiveChild(t, requests).tools)
}

func TestSubagentLaunchedAfterModelCommandOffersTheNewModelsSearch(t *testing.T) {
	a := newAgentHarness(t, searchSandbox(t), Config{Model: fauxProvider + "/faux-1"}, agentDef("explorer"))
	requests := make(chan childRequest, 1)
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, nil, "final")})
	a.rootAcks(1)
	changed := subscribeTo[event.ModelChanged](a.c)

	_, err := a.c.Submit(t.Context(), Main, "/model kopi-search/search-1")
	require.NoError(t, err)
	receiveEvent(t, changed)
	a.launch(t, "explorer", "find it", "go")

	assert.Equal(t, []string{"TaskList", "TaskStop", "TaskWait", "WebSearch"}, receiveChild(t, requests).tools)
}

func TestStatusTotalCostKeepsAnEndedSubagent(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	def := agentDef("explorer")
	def.Model = sb.PricedModel(t)
	a := newAgentHarness(t, sb, Config{}, def)

	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, pigruntimetest.PricedModelCost, a.c.Status().TotalCost)
}

func TestSubagentUsageIsInTheTotalNotTheMainsOwnCost(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	def := agentDef("explorer")
	def.Model = sb.PricedModel(t)
	a := newAgentHarness(t, sb, Config{}, def)
	a.rootAcks(1)
	ends := turnEnds(a.c)
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	receiveEnd(t, ends)

	assert.Equal(t, pigruntimetest.PricedModelCost, a.c.Status().TotalCost)
	assert.Zero(t, a.c.Agents()[0].Cost)

	sessID := a.c.Status().SessionID
	require.NoError(t, a.c.Close(t.Context()))
	fresh := newHarness(t, sb, Config{})
	require.NoError(t, fresh.c.Open(t.Context(), OpenRequest{ResumeID: sessID}))
	assert.Equal(t, pigruntimetest.PricedModelCost, fresh.c.Status().TotalCost)
	assert.Zero(t, fresh.c.Agents()[0].Cost)
}

func TestChildWithoutModelRunsUnderTheResolvedDefaultModel(t *testing.T) {
	def := agentDef("explorer")
	def.Model = ""
	h := newUnsetHarness(t, Config{Agents: []subagent.Definition{def}, Tasks: tool.NewTasks()}, true)
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	requests := make(chan pigruntimetest.Request, 2)
	h.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "final"), pigruntimetest.Capture(t, requests, "ack")})

	_, err := h.c.launch(t.Context(), "explorer", "find it", "go")
	require.NoError(t, err)

	assert.Equal(t, []string{"go"}, receive(t, requests).UserTexts)
	assert.Contains(t, receive(t, requests).UserTexts[0], "completed: find it")
}

func TestCompletionNoticeCarriesFullFinalMessageAndWakesRoot(t *testing.T) {
	for _, wake := range []bool{false, true} {
		t.Run(fmt.Sprintf("wake=%t", wake), func(t *testing.T) {
			a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{Wake: wake}, agentDef("explorer"))
			final := strings.Repeat("line\n", 30) + "last"
			a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text(final)})
			requests := make(chan pigruntimetest.Request, 1)
			a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ack")})
			ends := turnEnds(a.c)

			id := a.launch(t, "explorer", "find it", "go")
			receiveEnd(t, ends)

			assert.Equal(t, []string{fmt.Sprintf("Agent %s (explorer) completed: find it\n%s", id, final)}, receive(t, requests).UserTexts)
			assert.Equal(t, 1, a.faux.CallCount())
		})
	}
}

func TestFailedChildNoticeNamesTheReason(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ProviderError("boom")})
	requests := make(chan pigruntimetest.Request, 1)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, requests, "ack")})
	ends := turnEnds(a.c)

	id := a.launch(t, "explorer", "find it", "go")
	receiveEnd(t, ends)

	assert.Equal(t, tool.TaskFailed, a.info(t, id).Status)
	assert.Equal(t, []string{fmt.Sprintf("Agent %s (explorer) failed (boom): find it", id)}, receive(t, requests).UserTexts)
}

func TestLaunchAndRerunRefuseOverTheCap(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done")})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })
	a.untilRead(t, id)
	a.c.queue.Lock()
	a.c.live = maxAgents
	a.c.queue.Unlock()

	_, err := a.c.launch(t.Context(), "explorer", "more", "go")
	assert.ErrorIs(t, err, ErrTooManyAgents)
	_, err = a.c.message(t.Context(), id, "again")
	assert.ErrorIs(t, err, ErrTooManyAgents)
	assert.Equal(t, maxAgents, a.live(), "a refusal holds no slot")
	assert.Len(t, a.tasks.List(), 1)
}

func TestMessageToRunningChildArrivesAtItsNextTurnBoundary(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Capture(t, requests, "done")})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	outcome, err := a.c.message(t.Context(), id, "also check b")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageQueued, outcome)
	close(release)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, []string{"go", "also check b"}, receive(t, requests).UserTexts)
	assert.Contains(t, a.info(t, id).Output, "› also check b\n")
}

func TestAgentSentPromptIsDeliveredAndNeverListed(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Capture(t, requests, "done")})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	_, err := a.c.message(t.Context(), id, "also check b")
	require.NoError(t, err)
	close(release)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, []string{"go", "also check b"}, receive(t, requests).UserTexts)
	ch := a.childOf(id)
	a.c.queue.Lock()
	assert.Empty(t, ch.queued)
	a.c.queue.Unlock()
	for _, ev := range a.rec.all() {
		if s, ok := ev.(event.Session); ok && s.ID == id {
			if q, ok := s.Event.(event.QueueChanged); ok {
				assert.Empty(t, q.Pending)
			}
		}
	}
}

func TestFailedTurnReportsAMessageQueuedMeanwhileAsUndelivered(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	started, gate := make(chan struct{}), make(chan struct{})
	childRequests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			close(started)
			<-gate
			return ai.FauxAssistantMessage(ai.FauxContentString(""), ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonError), ErrorMessage: "boom"}), nil
		}),
		pigruntimetest.Capture(t, childRequests, "unexpected"),
	})
	rootRequests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, rootRequests, "ack"), pigruntimetest.Capture(t, rootRequests, "ack")})
	ends := turnEnds(a.c)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	outcome, err := a.c.message(t.Context(), id, "also check b")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageQueued, outcome)
	close(gate)
	a.untilStatus(t, id, tool.TaskFailed)
	a.until(t, func() bool { return a.live() == 0 })
	receiveEnd(t, ends)

	assert.Equal(t, "boom", a.info(t, id).Reason)
	assert.Equal(t, []string{fmt.Sprintf("Agent %s (explorer) failed (boom): find it\nUndelivered messages:\nalso check b", id)}, receive(t, rootRequests).UserTexts)
	assert.Empty(t, childRequests, "a failed turn is not continued with the queued message")
	assert.Empty(t, rootRequests, "one end notice")
}

func TestMessageToFinishedChildContinuesItsContextUnderTheSameID(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	childRequests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Capture(t, childRequests, "second")})
	rootRequests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, rootRequests, "ack"), pigruntimetest.Capture(t, rootRequests, "ack")})
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	first := receive(t, rootRequests)

	outcome, err := a.c.message(t.Context(), id, "again")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, []string{"go", "again"}, receive(t, childRequests).UserTexts, "the context is kept")
	assert.Equal(t, []string{fmt.Sprintf("Agent %s (explorer) completed: find it\nfirst", id)}, first.UserTexts)
	second := receive(t, rootRequests)
	assert.Contains(t, second.UserTexts, fmt.Sprintf("Agent %s (explorer) completed: find it\nsecond", id))
	assert.Len(t, a.tasks.List(), 1)
	assert.Equal(t, "second", a.info(t, id).Result)
	assert.Contains(t, a.info(t, id).Output, "› go\nfirst\n› again\nsecond")
}

func TestSendMessageResultNamesTheAgent(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Text("second")})
	a.rootAcks(2)
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)

	admit := func(policy.Target) (policy.Mode, error) { return policy.Execute, nil }
	raw := json.RawMessage(fmt.Sprintf(`{"to":%q,"message":"again"}`, id))
	a.untilRead(t, id)
	result, err := tool.NewSendMessage(agentLauncher{a.c}).Run(t.Context(), raw, admit)
	require.NoError(t, err)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, fmt.Sprintf("Agent %s continued. [named task]\nAgent: explorer › find it", id), result.Text)
}

func TestSendMessageResultNamesTheAgentWhoseReportIsUnread(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first")})
	a.rootAcks(1)
	a.holdNotices()
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })

	admit := func(policy.Target) (policy.Mode, error) { return policy.Execute, nil }
	raw := json.RawMessage(fmt.Sprintf(`{"to":%q,"message":"again"}`, id))
	result, err := tool.NewSendMessage(agentLauncher{a.c}).Run(t.Context(), raw, admit)
	require.NoError(t, err)

	assert.Equal(t, fmt.Sprintf("Agent %s has ended; this message was not delivered. Its report follows. [named task]\nAgent: explorer › find it", id), result.Text)
}

func TestSendMessageResultNamesARunningAgentAsQueued(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Text("first"), pigruntimetest.Text("second")})
	a.rootAcks(2)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	admit := func(policy.Target) (policy.Mode, error) { return policy.Execute, nil }
	raw := json.RawMessage(fmt.Sprintf(`{"to":%q,"message":"again"}`, id))
	result, err := tool.NewSendMessage(agentLauncher{a.c}).Run(t.Context(), raw, admit)
	close(release)
	require.NoError(t, err)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, fmt.Sprintf("Message queued for %s. [named task]\nAgent: explorer › find it", id), result.Text)
}

func TestMessageToOtherTasksIsUnknown(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	a := newAgentHarness(t, sb, Config{}, agentDef("explorer"))
	shell, err := a.tasks.Start(t.Context(), tool.NewShell(sb.Workspace, nil), "true")
	require.NoError(t, err)

	for _, id := range []string{"t99", shell.ID} {
		_, err := a.c.message(t.Context(), id, "hello")
		assert.ErrorIs(t, err, tool.ErrUnknownTask, id)
	}
}

func TestRegistryStopQueuesNoNoticeButStopTaskQueuesANonWakingOne(t *testing.T) {
	started := make(chan struct{}, 2)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1")), pigruntimetest.ToolCalls(call("Block", "c2"))})

	byModel := a.launch(t, "explorer", "first", "go")
	wait(t, started)
	_, _, err := a.tasks.Stop(byModel)
	require.NoError(t, err)
	a.until(t, func() bool { return a.live() == 0 })
	assert.Empty(t, a.queuedNotices(), "the model's own tool result covers it")

	byHuman := a.launch(t, "explorer", "second", "go")
	wait(t, started)
	require.NoError(t, a.c.StopTask(byHuman))
	a.until(t, func() bool { return a.live() == 0 })

	queued := a.queuedNotices()
	require.Len(t, queued, 1)
	assert.Equal(t, fmt.Sprintf("Agent %s (explorer) stopped by the user: second", byHuman), queued[0].Text)
	assert.True(t, a.idle())
	assert.Zero(t, a.faux.CallCount(), "a stop wakes nobody")
}

func TestHumanStopOfAStoppingChildReportsAMessageTheModelSent(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	ch := a.childOf(id)
	first := a.workOf(ch)

	a.c.queue.Lock()
	sendDone := first.sendCtx.Done()
	a.c.queue.Unlock()
	stopped := make(chan error, 1)
	go func() {
		_, _, err := a.tasks.Stop(id)
		stopped <- err
	}()
	wait(t, sendDone)
	outcome, err := a.c.message(t.Context(), id, "b")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
	require.True(t, a.c.Interrupt(id))
	close(release)
	require.NoError(t, receiveError(t, stopped))
	a.until(t, func() bool { return a.live() == 0 })

	queued := a.queuedNotices()
	require.Len(t, queued, 1)
	assert.Contains(t, queued[0].Text, "stopped by the user: find it")
	assert.Contains(t, queued[0].Text, "\nUndelivered messages:\nb")
	assert.Equal(t, 1, a.child.CallCount(), "the message did not start another run")
}

func TestStoppedChildFinalizationOverridesTheSendOutcome(t *testing.T) {
	for _, status := range []event.Status{event.Completed, event.Failed} {
		for _, byHuman := range []bool{false, true} {
			t.Run(fmt.Sprintf("status=%s/human=%t", status, byHuman), func(t *testing.T) {
				a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{Wake: true}, agentDef("explorer"))
				a.rootAcks(1)
				task := a.tasks.StartAgent("explorer", "find it", nil)
				role := &subagentRole{r: &runner{c: a.c}, task: task, parent: a.c.main.sess}
				w := &Work{
					stopped: true,
					byHuman: byHuman,
					outcome: event.Outcome{Status: status, Message: "late failure"},
					reply:   "late reply",
				}

				// The send returned before a stop won the queue; the registry has not been stopped.
				a.c.queue.Lock()
				a.c.live++
				role.end(w, []pigruntime.Prompt{{Text: "also check b", FromAgent: true}})
				a.c.queue.Unlock()

				info := a.info(t, task.ID())
				assert.Equal(t, tool.TaskStopped, info.Status)
				assert.Empty(t, info.Reason)
				assert.Zero(t, a.live())
				queued := a.queuedNotices()
				if byHuman {
					require.Len(t, queued, 1)
					assert.Contains(t, queued[0].Text, "stopped by the user: find it")
					assert.Contains(t, queued[0].Text, "\nUndelivered messages:\nalso check b")
					assert.Equal(t, string(tool.TaskStopped), queued[0].Shown.(event.TaskEnded).Status)
				} else {
					assert.Empty(t, queued, "the model's stop remains silent")
				}
				assert.True(t, a.idle(), "a stop wakes nobody")
				assert.Zero(t, a.faux.CallCount())
			})
		}
	}
}

func TestRootInterruptLeavesChildrenRunning(t *testing.T) {
	rootStarted, childStarted, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{Tools: []tool.Tool{blockTool(rootStarted)}, AgentTools: []tool.Tool{releaseTool(childStarted, release)}}, agentDef("explorer"))
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "r1"))})
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Text("done")})
	w, err := a.c.Submit(t.Context(), Main, "go")
	require.NoError(t, err)
	wait(t, rootStarted)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, childStarted)

	require.True(t, a.c.Interrupt(Main))
	wait(t, w.Done())

	assert.Equal(t, tool.TaskRunning, a.info(t, id).Status)
	close(release)
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })
	assert.Len(t, a.queuedNotices(), 1, "after the interrupt the notice waits for the next prompt")
}

func TestSwitchAndCloseStopChildrenAndCloseTheirSessions(t *testing.T) {
	for _, transition := range []string{"new session", "close"} {
		t.Run(transition, func(t *testing.T) {
			started := make(chan struct{}, 1)
			a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
			a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
			id := a.launch(t, "explorer", "find it", "go")
			wait(t, started)
			ch := a.childOf(id)
			require.NotNil(t, ch)

			if transition == "close" {
				require.NoError(t, a.c.Close(t.Context()))
			} else {
				require.NoError(t, a.c.NewSession(t.Context()))
			}

			assert.Nil(t, a.childOf(id))
			assert.Zero(t, a.live())
			assert.Empty(t, a.tasks.List())
			assert.Empty(t, a.queuedNotices())
			_, err := ch.sess.Send(t.Context(), pigruntime.Prompt{Text: "still there?"}, nil, nil)
			assert.Error(t, err, "the child's session is closed")
		})
	}
}

// switchProbe begins a session switch when the context is first used, which
// is while the session is being opened for the child.
type switchProbe struct {
	context.Context
	once   sync.Once
	onUsed func()
}

func (p *switchProbe) use() { p.once.Do(p.onUsed) }

func (p *switchProbe) Done() <-chan struct{} { p.use(); return p.Context.Done() }

func (p *switchProbe) Err() error { p.use(); return p.Context.Err() }

func (p *switchProbe) Value(key any) any { p.use(); return p.Context.Value(key) }

func TestLaunchRacingASwitchLeavesNothingRunning(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	tasks := tool.NewTasks()
	h := newHarness(t, sb, Config{Agents: []subagent.Definition{agentDef("explorer")}, Tasks: tasks})
	child := ai.NewFauxProvider(ai.FauxConfig{ProviderID: childProvider, Model: "faux-1"})
	require.NoError(t, h.c.rt.RegisterProvider(child.Provider()))
	require.NoError(t, h.c.Open(t.Context(), OpenRequest{}))
	ctx := &switchProbe{Context: t.Context(), onUsed: func() {
		h.c.mu.Lock()
		h.c.switching = &sessionSwitch{}
		h.c.mu.Unlock()
	}}

	_, err := h.c.launch(ctx, "explorer", "find it", "go")

	require.ErrorIs(t, err, ErrBusy)
	h.c.mu.Lock()
	h.c.switching = nil
	h.c.mu.Unlock()
	h.c.queue.Lock()
	assert.Empty(t, h.c.children)
	assert.Zero(t, h.c.live)
	h.c.queue.Unlock()
	assert.Empty(t, tasks.List(), "a child that did not start leaves no task behind")
}

func TestPlanPinnedChildIsRefusedWritesWhileOthersFollowTheMode(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	var ran atomic.Int32
	rules, err := policy.NewRules(sb.Workspace, sb.Home, map[string]policy.ToolSpec{"Exec": {}}, policy.Source{Name: "test", Allow: []string{"Exec"}})
	require.NoError(t, err)
	planner, worker := agentDef("planner"), agentDef("worker")
	planner.Plan = true
	a := newAgentHarness(t, sb, Config{AgentTools: []tool.Tool{execTool(&ran)}, Rules: rules}, planner, worker)
	a.c.enterExecute()
	requests := make(chan pigruntimetest.Request, 1)
	a.rootAcks(2)

	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Exec", "c1")), pigruntimetest.Capture(t, requests, "done")})
	id := a.launch(t, "planner", "plan it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Zero(t, ran.Load())
	require.Len(t, receive(t, requests).ToolResults, 1)

	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Exec", "c2")), pigruntimetest.Capture(t, requests, "done")})
	id = a.launch(t, "worker", "do it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Equal(t, int32(1), ran.Load())
	assert.Equal(t, []string{execOutput}, receive(t, requests).ToolResults)
}

func TestRulesApplyToAChildsCalls(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, "secret.txt"), []byte("alpha\n"), 0o600))
	ws, err := tool.NewWorkspace(sb.Workspace, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	edit := tool.NewEdit(ws)
	rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.Specs([]tool.Tool{edit}), policy.Source{Name: "test", Deny: []string{"Edit(secret.txt)"}})
	require.NoError(t, err)
	a := newAgentHarness(t, sb, Config{AgentTools: []tool.Tool{edit}, Rules: rules}, agentDef("worker"))
	a.c.enterExecute()
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(editCall("c1", "secret.txt")), pigruntimetest.Capture(t, requests, "done")})
	a.rootAcks(1)

	id := a.launch(t, "worker", "edit it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)

	results := receive(t, requests).ToolResults
	require.Len(t, results, 1)
	assert.Contains(t, results[0], "denied by rule")
	assert.Equal(t, "alpha\n", fileText(t, sb, "secret.txt"))
}

func TestChildClassifierRecordHoldsTheChildsTask(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{Classifier: reviewing("", make(chan string, 1))}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done")})
	a.rootAcks(1)

	id := a.launch(t, "explorer", "find it", "find the config loader")
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, classifier.Conversation{Assigned: "find the config loader"}, a.childOf(id).rec.Conversation(""))
}

func TestTaskOutputHasPromptToolAndTextLines(t *testing.T) {
	look := testTool("Look", policy.Read, func(context.Context, json.RawMessage) (string, error) { return "seen", nil })
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{look}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Look", "c1")), pigruntimetest.Text("the answer")})
	a.rootAcks(1)

	id := a.launch(t, "explorer", "find it", "do it")
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, "› do it\n• Call Look\nthe answer", a.info(t, id).Output)
}

// rootAcks scripts n answers for the root turns its children's notices wake.
func (a *agentHarness) rootAcks(n int) {
	steps := make([]ai.FauxResponseStep, n)
	for i := range steps {
		steps[i] = pigruntimetest.Text("ack")
	}
	a.faux.SetResponses(steps)
}

// blockingTool signals started on each call and blocks until its ctx is cancelled.
func blockingTool(started chan<- struct{}) tool.Tool {
	return testTool("Block", policy.Read, func(ctx context.Context, _ json.RawMessage) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	})
}

func TestPendingAcrossLaunchEndAndWake(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	childGate, rootGate := make(chan struct{}), make(chan struct{})
	a.child.SetResponses([]ai.FauxResponseStep{gated(childGate, "done")})
	a.faux.SetResponses([]ai.FauxResponseStep{gated(rootGate, "woken")})
	ends := turnEnds(a.c)

	q := a.c.FollowWork()
	defer q.Close()
	w, live, _ := q.Next()
	assert.Nil(t, w)
	assert.False(t, live)

	a.launch(t, "explorer", "find it", "go")
	w, live, changed := q.Next()
	assert.Nil(t, w)
	assert.True(t, live)

	close(childGate)
	for live {
		select {
		case <-changed:
		case <-time.After(waitLimit):
			t.Fatal("timed out waiting for the child to end")
		}
		w, live, changed = q.Next()
	}
	require.NotNil(t, w, "no running child is never seen without the turn its notice woke")

	close(rootGate)
	wait(t, w.Done())
	receiveEnd(t, ends)
	w, live, _ = q.Next()
	assert.Nil(t, w)
	assert.False(t, live)
}

func TestParallelAgentCallsInOneMessageLaunchAndNotifyEach(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	a := newAgentHarness(t, sb, Config{Tools: []tool.Tool{readTool(t, sb)}}, agentDef("explorer"))
	agentCall := func(id, description string) pigruntimetest.Call {
		return pigruntimetest.Call{Name: "Agent", ID: id, Args: map[string]any{"description": description, "prompt": "go", "subagent_type": "explorer"}}
	}
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("the result"), pigruntimetest.Text("the result")})
	rootRequests := make(chan pigruntimetest.Request, 4)
	a.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(agentCall("a1", "one"), agentCall("a2", "two"), pigruntimetest.Call{Name: "Read", ID: "r1", Args: map[string]any{"file_path": "missing.txt"}}),
		pigruntimetest.Capture(t, rootRequests, "launched"),
		pigruntimetest.Capture(t, rootRequests, "ack"),
		pigruntimetest.Capture(t, rootRequests, "ack"),
	})

	w, err := a.c.Submit(t.Context(), Main, "delegate")
	require.NoError(t, err)
	wait(t, w.Done())
	a.untilStatus(t, "t1", tool.TaskCompleted)
	a.untilStatus(t, "t2", tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })

	assert.Len(t, a.tasks.List(), 2)
	var seen strings.Builder
	for !strings.Contains(seen.String(), "completed: one\nthe result") || !strings.Contains(seen.String(), "completed: two\nthe result") {
		seen.WriteString(strings.Join(receive(t, rootRequests).UserTexts, "\n"))
	}
	assert.Contains(t, seen.String(), "completed: one\nthe result")
	assert.Contains(t, seen.String(), "completed: two\nthe result")
}

func TestLoginIsRefusedWhileAChildRunsAndSubagentsCannotStartDuringOne(t *testing.T) {
	started := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	pigruntimetest.RegisterLoginProvider(t, a.c.rt, loginProvider)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1")), pigruntimetest.Text("done")})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	_, err := a.c.Submit(t.Context(), Main, "/login "+loginProvider)
	require.ErrorIs(t, err, ErrWorkStillRunning)

	_, _, err = a.tasks.Stop(id)
	require.NoError(t, err)
	a.until(t, func() bool { return a.live() == 0 })
	_, err = a.c.Submit(t.Context(), Main, "/login "+loginProvider)
	require.NoError(t, err, "a login works again once no child runs")

	_, err = a.c.launch(t.Context(), "explorer", "more", "go")
	assert.ErrorIs(t, err, ErrLoggingIn)
	_, err = a.c.message(t.Context(), id, "again")
	assert.ErrorIs(t, err, ErrLoggingIn)
	assert.Zero(t, a.live())
}

func TestEndNoticeIsNotQueuedIntoTheNextSession(t *testing.T) {
	started := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	ch := a.childOf(id)
	require.NotNil(t, ch)
	require.NoError(t, a.c.NewSession(t.Context()))

	// What the role's end does when End reported before the switch forgot the task.
	for _, status := range []tool.TaskStatus{tool.TaskCompleted, tool.TaskFailed, tool.TaskStopped} {
		a.c.queue.Lock()
		ch.role.(*subagentRole).reportEnd(tool.TaskInfo{ID: id, Agent: "explorer", Command: "find it", Status: status, Result: "late"}, true, nil)
		a.c.queue.Unlock()
	}

	assert.Empty(t, a.queuedNotices())
	a.c.queue.Lock()
	assert.Zero(t, ch.unread, "a notice for another session leaves the child accepting messages")
	a.c.queue.Unlock()
	assert.True(t, a.idle(), "nothing woke the new session")
}

func TestMessageToACancelledRunIsNotLost(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Capture(t, requests, "again done")})
	a.rootAcks(2)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	ch := a.childOf(id)
	running := a.workOf(ch)
	a.c.queue.Lock()
	ch.stop(running, ch.emit)
	a.c.queue.Unlock()

	// The run is stopping, so the messages wait for the next run, which they start together.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	outcome, err := a.c.message(cancelled, id, "lost?")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
	outcome, err = a.c.message(t.Context(), id, "more work")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
	close(release)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Contains(t, receive(t, requests).UserTexts, "lost?\n\nmore work")
}

func TestSubagentPromptWaitingBehindAStoppedRunStartsDuringALogin(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Capture(t, requests, "again done")})
	a.rootAcks(2)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	ch := a.childOf(id)
	running := a.workOf(ch)
	a.c.queue.Lock()
	ch.stop(running, ch.emit)
	a.c.queue.Unlock()
	_, err := a.c.Submit(t.Context(), id, "after the stop")
	require.NoError(t, err)

	a.c.mu.Lock()
	a.c.login = &loginRun{}
	a.c.mu.Unlock()
	close(release)
	texts := receive(t, requests).UserTexts
	a.c.mu.Lock()
	a.c.login = nil
	a.c.mu.Unlock()

	assert.Contains(t, texts, "after the stop")
	a.untilStatus(t, id, tool.TaskCompleted)
}

func TestMessageToARunBeingStoppedStartsTheNextRunWithIt(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Capture(t, requests, "second done")})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	ch := a.childOf(id)
	first := a.workOf(ch)
	a.c.queue.Lock()
	ch.stop(first, ch.emit)
	a.c.queue.Unlock()

	outcome, err := a.c.message(t.Context(), id, "instead, check b")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome, "the message starts the next run once this one has ended")
	close(release)
	wait(t, first.Done())
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Contains(t, receive(t, requests).UserTexts, "instead, check b")
	assert.Contains(t, a.info(t, id).Output, "› instead, check b\nsecond done")
	assert.NotSame(t, first, a.workOf(ch))
}

func TestInterruptBeforeLaunchPromptIsSent(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("unreached")})
	evs := recordEvents(a.c)
	const prompt = "go find it"
	var stoppedID string
	var work *Work
	a.c.Subscribe(func(ev event.Event) {
		s, ok := ev.(event.Session)
		if !ok || s.ID == Main {
			return
		}
		start, ok := s.Event.(event.TurnStart)
		if !ok || start.Prompt != prompt {
			return
		}
		// Launch holds queue here, before starting the send goroutine.
		stoppedID = s.ID
		work = a.c.interruptByHumanLocked(a.c.children[s.ID])
	})

	id := a.launch(t, "explorer", "find it", prompt)

	require.Equal(t, id, stoppedID)
	require.NotNil(t, work)
	wait(t, work.Done())
	assert.Zero(t, a.child.CallCount(), "the launch prompt never reached the provider")
	assert.Equal(t, tool.TaskStopped, a.info(t, id).Status)
	own := sessionOf(untilSessionEnd(t, evs, id), id)
	end, ok := own[len(own)-1].(event.TurnEnd)
	require.True(t, ok)
	assert.Equal(t, event.Interrupted, end.Outcome.Status)
	assert.Empty(t, end.Unsent, "an agent's launch prompt is not human input")
	queued := a.queuedNotices()
	require.Len(t, queued, 1)
	assert.True(t, strings.HasPrefix(queued[0].Text, fmt.Sprintf("Agent %s (explorer) stopped by the user: find it", id)), queued[0].Text)
	assert.True(t, strings.HasSuffix(queued[0].Text, "\nUndelivered messages:\n"+prompt), queued[0].Text)
}

func TestRunStoppedByTheHumanListsAnAgentMessageItNeverReadAsUndelivered(t *testing.T) {
	a, _ := askingChildren(t, Config{})
	approvals := subscribeTo[event.ApprovalRequested](a.c)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(probeCall("p1", 1)), pigruntimetest.Text("unreached")})
	id := a.launch(t, "worker", "probe it", "go")
	req := receiveEvent(t, approvals)
	outcome, err := a.c.message(t.Context(), id, "also check b")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageQueued, outcome)

	assert.True(t, a.c.Answer(req.Token, policy.Decision{Answer: policy.Reject}))
	a.untilStatus(t, id, tool.TaskStopped)
	a.until(t, func() bool { return a.live() == 0 })

	queued := a.queuedNotices()
	require.Len(t, queued, 1)
	assert.True(t, strings.HasPrefix(queued[0].Text, fmt.Sprintf("Agent %s (worker) stopped by the user: probe it", id)), queued[0].Text)
	assert.True(t, strings.HasSuffix(queued[0].Text, "\nUndelivered messages:\nalso check b"), queued[0].Text)
}

func TestStopTaskOnAChildQueuesOneNoticeListingItsUnreadMessages(t *testing.T) {
	started := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{Wake: true, AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	outcome, err := a.c.message(t.Context(), id, "also check b")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageQueued, outcome)

	require.NoError(t, a.c.StopTask(id))
	a.until(t, func() bool { return a.live() == 0 })

	queued := a.queuedNotices()
	require.Len(t, queued, 1)
	assert.True(t, strings.HasPrefix(queued[0].Text, fmt.Sprintf("Agent %s (explorer) stopped by the user: find it", id)), queued[0].Text)
	assert.True(t, strings.HasSuffix(queued[0].Text, "\nUndelivered messages:\nalso check b"), queued[0].Text)
	assert.True(t, a.idle(), "a human stop does not wake the model")
	assert.Zero(t, a.faux.CallCount())
}

func TestStopTaskOnAChildReturnsOnlyOnceItHasStopped(t *testing.T) {
	started := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	require.NoError(t, a.c.StopTask(id))

	assert.Equal(t, tool.TaskStopped, a.info(t, id).Status)
	assert.Zero(t, a.live())
}

func TestUnpinnedChildFollowsTheHumansModeMidRun(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	var ran atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	rules, err := policy.NewRules(sb.Workspace, sb.Home, map[string]policy.ToolSpec{"Exec": {}}, policy.Source{Name: "test", Allow: []string{"Exec"}})
	require.NoError(t, err)
	a := newAgentHarness(t, sb, Config{AgentTools: []tool.Tool{releaseTool(started, release), execTool(&ran)}, Rules: rules}, agentDef("worker"))
	a.c.enterExecute()
	requests := make(chan pigruntimetest.Request, 2)
	a.rootAcks(2)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "h1")), pigruntimetest.ToolCalls(call("Exec", "e1")), pigruntimetest.Capture(t, requests, "done")})
	id := a.launch(t, "worker", "work", "go")
	wait(t, started)

	a.c.enterPlan()
	close(release)
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Zero(t, ran.Load())
	assert.Contains(t, receive(t, requests).ToolResults[1], "needs execute mode")

	a.c.enterExecute()
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Exec", "e2")), pigruntimetest.Capture(t, requests, "done")})
	id = a.launch(t, "worker", "work again", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Equal(t, int32(1), ran.Load())
}

func TestRootEditsGrantCoversAnUnpinnedChildButNotAPlanPinnedOne(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(sb.Workspace, name), []byte("alpha\n"), 0o600))
	}
	ws, err := tool.NewWorkspace(sb.Workspace, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	edits := []tool.Tool{tool.NewEdit(ws), tool.NewWrite(ws)}
	planner, worker := agentDef("planner"), agentDef("worker")
	planner.Plan = true
	a := newAgentHarness(t, sb, Config{Tools: edits, AgentTools: edits}, planner, worker)
	a.c.enterExecute()
	approvals := subscribeTo[event.ApprovalRequested](a.c)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(editCall("r1", "a.txt")), pigruntimetest.Text("granted"), pigruntimetest.Text("ack"), pigruntimetest.Text("ack")})
	w, err := a.c.Submit(t.Context(), Main, "edit a")
	require.NoError(t, err)
	req := receiveEvent(t, approvals)
	require.True(t, a.c.Answer(req.Token, policy.Decision{Answer: policy.AllowEdits}))
	wait(t, w.Done())

	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(editCall("p1", "b.txt")), pigruntimetest.Capture(t, requests, "done")})
	id := a.launch(t, "planner", "plan", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	results := receive(t, requests).ToolResults
	require.Len(t, results, 1)
	assert.Contains(t, results[0], "needs execute mode")
	assert.Equal(t, "alpha\n", fileText(t, sb, "b.txt"))

	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(editCall("w1", "c.txt")), pigruntimetest.Text("done")})
	id = a.launch(t, "worker", "work", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Equal(t, "beta\n", fileText(t, sb, "c.txt"))
	assert.Len(t, ofType[event.ApprovalRequested](a.rec.all()), 1, "no second ask for the unpinned child")
}

func TestDelayedChildStopDoesNotCancelReplacement(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	firstGate, secondGate := make(chan struct{}), make(chan struct{})
	requests := make(chan childRequest, 2)
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, firstGate, "first"), captureChild(requests, secondGate, "second")})
	a.rootAcks(2)
	id := a.launch(t, "explorer", "find it", "go")
	receiveChild(t, requests)
	ch := a.childOf(id)
	selectedStop := ch.stopper(a.workOf(ch))
	close(firstGate)
	a.until(t, func() bool { return a.live() == 0 })
	a.untilRead(t, id)
	outcome, err := a.c.message(t.Context(), id, "again")
	require.NoError(t, err)
	require.Equal(t, tool.MessageResumed, outcome)
	receiveChild(t, requests)
	selectedStop()
	second := a.workOf(ch)
	a.c.queue.Lock()
	assert.False(t, second.stopped, "a delayed stop belongs to the old run")
	assert.NoError(t, second.sendCtx.Err())
	a.c.queue.Unlock()
	close(secondGate)
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Equal(t, "second", a.info(t, id).Result)
}

// recordEvents delivers every event, untimed, to a channel with room for a
// test's worth.
func recordEvents(c *Controller) <-chan event.Event {
	evs := make(chan event.Event, 512)
	c.Subscribe(func(ev event.Event) { evs <- ev })
	return evs
}

// untilSessionEnd returns the events received up to and including the TurnEnd
// of session id.
func untilSessionEnd(t *testing.T, evs <-chan event.Event, id string) []event.Event {
	t.Helper()
	var got []event.Event
	for {
		select {
		case ev := <-evs:
			got = append(got, ev)
			if s, ok := ev.(event.Session); ok && s.ID == id {
				if _, ok := s.Event.(event.TurnEnd); ok {
					return got
				}
			}
		case <-time.After(waitLimit):
			t.Fatalf("timed out waiting for the end of session %s", id)
		}
	}
}

// sessionOf returns the events wrapped for id, unwrapped, in order.
func sessionOf(evs []event.Event, id string) []event.Event {
	var out []event.Event
	for _, ev := range evs {
		if s, ok := ev.(event.Session); ok && s.ID == id {
			out = append(out, s.Event)
		}
	}
	return out
}

func TestChildEventsArriveWrappedWithItsIDAndApprovalsBareAndLabelled(t *testing.T) {
	a, _ := askingChildren(t, Config{})
	evs := recordEvents(a.c)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(probeCall("p1", 1)), pigruntimetest.Text("the answer")})

	id := a.launch(t, "worker", "probe it", "go")
	var got []event.Event
	for ended := false; !ended; {
		select {
		case ev := <-evs:
			got = append(got, ev)
			switch e := ev.(type) {
			case event.ApprovalRequested:
				assert.True(t, a.c.Answer(e.Token, policy.Decision{Answer: policy.Allow}))
			case event.Session:
				_, ended = e.Event.(event.TurnEnd)
			}
		case <-time.After(waitLimit):
			t.Fatal("timed out waiting for the child's TurnEnd")
		}
	}

	own := sessionOf(got, id)
	require.NotEmpty(t, own)
	assert.Equal(t, event.TurnStart{WorkID: own[0].(event.TurnStart).WorkID, Prompt: "go"}, own[0])
	var titles []string
	for _, ev := range own {
		if start, ok := ev.(event.ToolStart); ok {
			titles = append(titles, start.Title)
		}
	}
	assert.Equal(t, []string{"Call Probe"}, titles)
	end, ok := own[len(own)-1].(event.TurnEnd)
	require.True(t, ok)
	assert.Equal(t, event.Completed, end.Outcome.Status)

	var approvals int
	for _, ev := range got {
		switch e := ev.(type) {
		case event.ApprovalRequested:
			approvals++
			assert.Equal(t, "worker", e.Agent)
			assert.Equal(t, id, e.TaskID)
		case event.ToolStart, event.ToolEnd, event.UserMessage, event.QueueChanged, event.ThinkingDelta:
			t.Errorf("a subagent's %T arrived bare", e)
		case event.TurnStart:
			assert.Empty(t, e.Prompt, "only the root's wake turn starts bare")
		case event.TextDelta:
			assert.Equal(t, "ack", e.Text, "only the root's wake turn speaks bare")
		case event.Session:
			assert.Equal(t, id, e.ID)
			switch e.Event.(type) {
			case event.ApprovalRequested, event.ApprovalEnded:
				t.Errorf("an approval arrived wrapped: %T", e.Event)
			}
		}
	}
	assert.Equal(t, 1, approvals)
}

func TestChildWaitArrivesWrappedWithItsIDNeverBare(t *testing.T) {
	a, _ := askingChildren(t, Config{})
	evs := recordEvents(a.c)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(probeCall("p1", 1)), pigruntimetest.Text("the answer")})

	id := a.launch(t, "worker", "probe it", "go")
	var got []event.Event
	for ended := false; !ended; {
		select {
		case ev := <-evs:
			got = append(got, ev)
			switch e := ev.(type) {
			case event.ApprovalRequested:
				assert.True(t, a.c.Answer(e.Token, policy.Decision{Answer: policy.Allow}))
			case event.Session:
				_, ended = e.Event.(event.TurnEnd)
			}
		case <-time.After(waitLimit):
			t.Fatal("timed out waiting for the child's TurnEnd")
		}
	}

	assert.Empty(t, ofType[event.ToolWaiting](got), "a child's wait arrived bare")
	var on []policy.Wait
	for _, w := range ofType[event.ToolWaiting](sessionOf(got, id)) {
		assert.Equal(t, "p1", w.CallID)
		on = append(on, w.On)
	}
	assert.Equal(t, []policy.Wait{policy.WaitApproval, policy.NotWaiting}, on)
}

func TestNoEventOfAnOldSessionsChildIsDeliveredAfterASwitch(t *testing.T) {
	started := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
	evs := recordEvents(a.c)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	running := a.workOf(a.childOf(id))
	require.NoError(t, a.c.NewSession(t.Context()))
	wait(t, running.Done())

	var afterSwitch bool
	for len(evs) > 0 {
		switch ev := (<-evs).(type) {
		case event.SessionChanged:
			afterSwitch = true
		case event.Session:
			assert.False(t, afterSwitch, "%T of the old session's child was delivered after the switch", ev.Event)
		}
	}
	assert.True(t, afterSwitch)
}

func TestSubmitToARunningChildQueuesAndItReadsTheInput(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Capture(t, requests, "done")})
	a.rootAcks(1)
	evs := recordEvents(a.c)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	w, err := a.c.Submit(t.Context(), id, "also check b")
	require.NoError(t, err)
	assert.Nil(t, w)
	close(release)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Equal(t, []string{"go", "also check b"}, receive(t, requests).UserTexts)
	own := sessionOf(untilSessionEnd(t, evs, id), id)
	assert.Contains(t, own, event.QueueChanged{Pending: []event.Queued{{Text: "also check b"}}})
	assert.Contains(t, own, event.UserMessage{Text: "also check b"})
}

func TestSubmitToAnEndedChildStartsItsNextRunAndReportsItsEnd(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	childRequests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Capture(t, childRequests, "second")})
	rootRequests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, rootRequests, "ack"), pigruntimetest.Capture(t, rootRequests, "ack")})
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	receive(t, rootRequests)
	a.until(t, func() bool { return a.workOf(a.childOf(id)) == nil })

	w, err := a.c.Submit(t.Context(), id, "again")
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, w.Done())

	assert.Equal(t, []string{"go", "again"}, receive(t, childRequests).UserTexts)
	assert.Contains(t, receive(t, rootRequests).UserTexts, fmt.Sprintf("Agent %s (explorer) completed: find it\nsecond", id))
	assert.Equal(t, "second", a.info(t, id).Result)
}

func TestImageSubmittedToAnEndedChildReachesItsProvider(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	childRequests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Capture(t, childRequests, "a square")})
	rootRequests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, rootRequests, "ack"), pigruntimetest.Capture(t, rootRequests, "ack")})
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	receive(t, rootRequests)
	a.until(t, func() bool { return a.workOf(a.childOf(id)) == nil })
	path := pngFile(t)
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	w, err := a.c.Submit(t.Context(), id, "what is [image #1]", path)
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, w.Done())

	req := receive(t, childRequests)
	assert.Equal(t, []string{"go", "what is [image #1]"}, req.UserTexts)
	assert.Contains(t, req.Raw, base64.StdEncoding.EncodeToString(data))
}

func TestStoppedChildNoticeExcludesDeliveredHumanInputButKeepsUnreadAgentMessages(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	blocked := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{
		Wake:       true,
		AgentTools: []tool.Tool{releaseTool(started, release), blockingTool(blocked)},
	}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.Text("first"),
		pigruntimetest.ToolCalls(call("Hold", "h1")),
		pigruntimetest.ToolCalls(call("Block", "b1")),
	})
	a.rootAcks(1)
	ends := turnEnds(a.c)
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	receiveEnd(t, ends)
	a.until(t, func() bool { return a.workOf(a.childOf(id)) == nil })

	const restart = "private human restart input"
	const followup = "private human boundary follow-up"
	const unread = "private unread human input"
	evs := recordEvents(a.c)
	w, err := a.c.Submit(t.Context(), id, restart)
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, started)
	queuedWork, err := a.c.Submit(t.Context(), id, followup)
	require.NoError(t, err)
	assert.Nil(t, queuedWork)
	close(release)
	wait(t, blocked)

	_, err = a.c.Submit(t.Context(), id, unread)
	require.NoError(t, err)
	outcome, err := a.c.message(t.Context(), id, "unread agent message")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageQueued, outcome)
	require.NoError(t, a.c.StopTask(id))
	wait(t, w.Done())

	info := a.info(t, id)
	assert.Equal(t, tool.TaskStopped, info.Status)
	assert.Contains(t, info.Output, "› "+restart+"\n")
	assert.Contains(t, info.Output, "› "+followup+"\n")
	own := sessionOf(untilSessionEnd(t, evs, id), id)
	assert.Contains(t, own, event.UserMessage{Text: followup}, "the queued input was consumed at the boundary")
	end, ok := own[len(own)-1].(event.TurnEnd)
	require.True(t, ok)
	assert.Equal(t, []event.Input{{Text: unread}}, end.Unsent)

	notices := a.queuedNotices()
	require.Len(t, notices, 1)
	assert.Equal(t, fmt.Sprintf("Agent %s (explorer) stopped by the user: find it\nUndelivered messages:\nunread agent message", id), notices[0].Text)
	for _, input := range []string{restart, followup, unread} {
		assert.NotContains(t, notices[0].Text, input)
	}
	assert.Equal(t, taskEnded(info), notices[0].Shown)
	assert.True(t, a.idle(), "the stopped notice does not wake the root")
	assert.Equal(t, 1, a.faux.CallCount(), "only the initial completion woke the root")
}

func TestSendNowToARunningChildContinuesItWithTheQueuedInput(t *testing.T) {
	started := make(chan struct{}, 2)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1")), pigruntimetest.Capture(t, requests, "done")})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	require.NoError(t, a.c.SendNow(t.Context(), id, "instead, check b"))
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Contains(t, receive(t, requests).UserTexts, "instead, check b")
	assert.Len(t, a.tasks.List(), 1, "the same run continued")
}

func TestSendNowWhoseInputIsTakenBackReportsTheHumansStop(t *testing.T) {
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	slow := testTool("Slow", policy.Read, func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release
		return "", ctx.Err()
	})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{Wake: true, AgentTools: []tool.Tool{slow}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Slow", "s1"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)

	require.NoError(t, a.c.SendNow(t.Context(), id, "instead, check b"))
	wait(t, cancelled)
	assert.Equal(t, []event.Input{{Text: "instead, check b"}}, a.c.TakeQueued(id))
	close(release)
	a.until(t, func() bool { return a.live() == 0 })

	assert.Equal(t, tool.TaskStopped, a.info(t, id).Status)
	queued := a.queuedNotices()
	require.Len(t, queued, 1)
	assert.Equal(t, fmt.Sprintf("Agent %s (explorer) stopped by the user: find it", id), queued[0].Text)
	assert.True(t, a.idle())
	assert.Zero(t, a.faux.CallCount(), "a stop wakes nobody")
}

func TestSendNowToAChildWithAPendingApprovalMakesItStale(t *testing.T) {
	a, ran := askingChildren(t, Config{})
	approvals := subscribeTo[event.ApprovalRequested](a.c)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(probeCall("p1", 1)), pigruntimetest.ToolCalls(probeCall("p2", 2)), pigruntimetest.Text("done")})
	id := a.launch(t, "worker", "probe it", "go")
	first := receiveEvent(t, approvals)

	require.NoError(t, a.c.SendNow(t.Context(), id, "probe again"))
	assert.False(t, a.c.Answer(first.Token, policy.Decision{Answer: policy.Allow}))

	second := receiveEvent(t, approvals)
	assert.Equal(t, "p2", second.CallID)
	assert.Greater(t, second.Token, first.Token)
	require.True(t, a.c.Answer(second.Token, policy.Decision{Answer: policy.Allow}))
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Equal(t, int32(1), ran.Load())
}

func TestTakeQueuedFromAChildLeavesAnAgentMessage(t *testing.T) {
	started := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	_, err := a.c.Submit(t.Context(), id, "mine")
	require.NoError(t, err)
	_, err = a.c.message(t.Context(), id, "from the agent")
	require.NoError(t, err)

	assert.Equal(t, []event.Input{{Text: "mine"}}, a.c.TakeQueued(id))

	ch := a.childOf(id)
	a.c.queue.Lock()
	assert.Equal(t, []pigruntime.Prompt{{Text: "from the agent", FromAgent: true}}, ch.waiting())
	a.c.queue.Unlock()
	assert.Empty(t, a.c.TakeQueued(Main))
}

func TestInterruptOfAChildStopsOnlyItAndHandsBackItsInput(t *testing.T) {
	rootStarted, childStarted := make(chan struct{}), make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{Tools: []tool.Tool{blockTool(rootStarted)}, AgentTools: []tool.Tool{blockingTool(childStarted)}}, agentDef("explorer"))
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "r1"))})
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
	evs := recordEvents(a.c)
	rootWork, err := a.c.Submit(t.Context(), Main, "go")
	require.NoError(t, err)
	wait(t, rootStarted)
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, childStarted)
	_, err = a.c.Submit(t.Context(), id, "unread")
	require.NoError(t, err)
	childWork := a.workOf(a.childOf(id))

	require.True(t, a.c.Interrupt(id))
	wait(t, childWork.Done())
	a.untilStatus(t, id, tool.TaskStopped)

	assert.False(t, a.idle(), "the root's turn keeps running")
	queued := a.queuedNotices()
	require.Len(t, queued, 1)
	assert.True(t, strings.HasPrefix(queued[0].Text, fmt.Sprintf("Agent %s (explorer) stopped by the user: find it", id)), queued[0].Text)
	var end event.TurnEnd
	for _, ev := range sessionOf(untilSessionEnd(t, evs, id), id) {
		if e, ok := ev.(event.TurnEnd); ok {
			end = e
		}
	}
	assert.Equal(t, event.Interrupted, end.Outcome.Status)
	assert.Equal(t, []event.Input{{Text: "unread"}}, end.Unsent)

	assert.False(t, a.c.Interrupt(id), "nothing is running")
	require.True(t, a.c.Interrupt(Main))
	wait(t, rootWork.Done())
	assert.Equal(t, 1, a.faux.CallCount(), "the stop woke nobody")
}

func TestSlashCommandSubmittedToAChildActsOnTheMainSession(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done")})
	a.rootAcks(1)
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	changed := subscribeTo[event.SessionChanged](a.c)

	_, err := a.c.Submit(t.Context(), id, "/tasks")
	assert.ErrorIs(t, err, ErrShowTasks)
	_, err = a.c.Submit(t.Context(), id, "/new")
	require.NoError(t, err)
	assert.NotEmpty(t, receiveEvent(t, changed).SessionID)
}

func TestSkillCommandSubmittedToAChildReachesItAndAnUnknownOneIsRefused(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), skillConfig("skill", "a"), agentDef("explorer"))
	childRequests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Capture(t, childRequests, "second")})
	rootRequests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Capture(t, rootRequests, "ack"), pigruntimetest.Capture(t, rootRequests, "ack")})
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	receive(t, rootRequests)
	a.until(t, func() bool { return a.workOf(a.childOf(id)) == nil })

	_, err := a.c.Submit(t.Context(), id, "/nope")
	assert.ErrorIs(t, err, ErrUnknownCommand)
	w, err := a.c.Submit(t.Context(), id, "/skill:a do it")
	require.NoError(t, err)
	require.NotNil(t, w)
	wait(t, w.Done())

	assert.Contains(t, receive(t, childRequests).UserTexts, skillText("a"))
	assert.NotContains(t, receive(t, rootRequests).UserTexts, "/skill:a do it", "main gets only the end notice")
}

func TestControlsIgnoreUnknownAndStaleSessionTargets(t *testing.T) {
	for _, now := range []bool{false, true} {
		for _, stale := range []bool{false, true} {
			t.Run(fmt.Sprintf("now=%t/stale=%t", now, stale), func(t *testing.T) {
				started := make(chan struct{}, 1)
				cfg := skillConfig("skill", "a")
				cfg.AgentTools = []tool.Tool{blockingTool(started)}
				a := newAgentHarness(t, pigruntimetest.NewSandbox(t), cfg, agentDef("explorer"))
				id := "t99"
				if stale {
					a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1"))})
					id = a.launch(t, "explorer", "find it", "go")
					wait(t, started)
					require.NoError(t, a.c.NewSession(t.Context()))
					require.Nil(t, a.childOf(id))
				}
				submit := func(text string) error {
					if now {
						return a.c.SendNow(t.Context(), id, text)
					}
					w, err := a.c.Submit(t.Context(), id, text)
					assert.Nil(t, w)
					return err
				}

				for _, text := range []string{"hello", "//quit", "/skill:a", "/nope"} {
					assert.ErrorIs(t, submit(text), tool.ErrUnknownTask, text)
				}
				assert.ErrorIs(t, submit("/quit"), ErrQuit)
				assert.ErrorIs(t, submit("/tasks"), ErrShowTasks)
				require.NoError(t, submit("/execute"))
				assert.Equal(t, policy.Execute, a.c.Status().Mode)
				a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("saved")})
				a.turn(t, "save this session")
				savedID := a.c.Status().SessionID
				changed := subscribeTo[event.SessionChanged](a.c)
				require.NoError(t, submit("/new"))
				assert.NotEqual(t, savedID, receiveEvent(t, changed).SessionID)
				assertSwitchDone(t, a.harness)
				require.NoError(t, submit("/resume "+savedID))
				assert.Equal(t, savedID, receiveEvent(t, changed).SessionID)
				assertSwitchDone(t, a.harness)
				assert.Equal(t, 1, a.faux.CallCount())
			})
		}
	}
}

func TestUnknownSessionIsRefused(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))

	_, err := a.c.Submit(t.Context(), "t99", "hello")
	assert.ErrorIs(t, err, tool.ErrUnknownTask)
	assert.ErrorIs(t, a.c.SendNow(t.Context(), "t99", "hello"), tool.ErrUnknownTask)
	assert.Nil(t, a.c.TakeQueued("t99"))
	assert.False(t, a.c.Interrupt("t99"))
}

func TestAgentsListsMainThenEverySubagentInTaskOrder(t *testing.T) {
	started := make(chan struct{}, 1)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"), agentDef("worker"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("done"), pigruntimetest.ToolCalls(call("Block", "c1"))})
	a.rootAcks(1)
	ends := turnEnds(a.c)
	first := a.launch(t, "explorer", "first job", "go")
	a.untilStatus(t, first, tool.TaskCompleted)
	receiveEnd(t, ends)
	a.until(t, func() bool { return a.workOf(a.childOf(first)) == nil })
	second := a.launch(t, "worker", "second job", "go")
	wait(t, started)

	got := a.c.Agents()

	require.Len(t, got, 3)
	model := childProvider + "/faux-1"
	assert.NotZero(t, got[2].ToolCalls, "the second subagent's tool call counts for it")
	assert.NotEqual(t, got[0].ToolCalls, got[2].ToolCalls, "usage is per session")
	for i, want := range []AgentStatus{
		{ID: Main, Model: a.c.Model()},
		{ID: first, Agent: "explorer", Description: "first job", Model: model, State: tool.TaskCompleted},
		{ID: second, Agent: "worker", Description: "second job", Model: model, State: tool.TaskRunning},
	} {
		got[i].ContextTokens, got[i].ContextWindow, got[i].CompactAt = 0, 0, 0
		got[i].Effort, got[i].ToolCalls, got[i].Cost = "", 0, 0
		assert.Equal(t, want, got[i])
	}
}

// holdNotices keeps the main model from being woken by a notice, so a child's
// end stays unread until a prompt is submitted.
func (a *agentHarness) holdNotices() {
	a.c.queue.Lock()
	defer a.c.queue.Unlock()
	a.c.main.hold = true
}

func TestMessageToAnEndedChildWhoseNoticeIsUnreadStartsNoRunUntilTheModelReadsIt(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	childRequests := make(chan pigruntimetest.Request, 2)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Capture(t, childRequests, "second")})
	a.rootAcks(1)
	a.holdNotices()
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })

	outcome, err := a.c.message(t.Context(), id, "driver ran the tests")
	require.NoError(t, err)

	assert.Equal(t, tool.MessageEnded, outcome)
	assert.Equal(t, 1, a.child.CallCount(), "the ended child did not run")
	assert.Zero(t, a.live())
	assert.Equal(t, tool.TaskCompleted, a.info(t, id).Status)
	assert.Len(t, a.queuedNotices(), 1, "nothing was queued for the child and its notice still waits")

	w, err := a.c.Submit(t.Context(), Main, "continue")
	require.NoError(t, err)
	wait(t, w.Done())
	a.untilRead(t, id)
	outcome, err = a.c.message(t.Context(), id, "again")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
	assert.Equal(t, []string{"go", "again"}, receive(t, childRequests).UserTexts)
}

func TestMessageToAFailedChildWhoseNoticeIsUnreadStartsNoRunUntilTheModelReadsIt(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	childRequests := make(chan pigruntimetest.Request, 2)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ProviderError("boom"), pigruntimetest.Capture(t, childRequests, "second")})
	a.rootAcks(1)
	a.holdNotices()
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskFailed)
	a.until(t, func() bool { return a.live() == 0 })
	require.True(t, a.unread(id))
	calls := a.child.CallCount()

	outcome, err := a.c.message(t.Context(), id, "driver ran the tests")
	require.NoError(t, err)

	assert.Equal(t, tool.MessageEnded, outcome)
	assert.Equal(t, calls, a.child.CallCount(), "the failed child did not run")
	assert.Len(t, a.queuedNotices(), 1, "nothing was queued for the child and its notice still waits")

	w, err := a.c.Submit(t.Context(), Main, "continue")
	require.NoError(t, err)
	wait(t, w.Done())
	a.untilRead(t, id)
	outcome, err = a.c.message(t.Context(), id, "again")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
}

func TestReadingAnEarlierRunsNoticeLeavesALaterRunsUnread(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.Text("second"), pigruntimetest.Text("third")})
	a.rootAcks(1)
	a.holdNotices()
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })
	w, err := a.c.Submit(t.Context(), id, "again")
	require.NoError(t, err)
	wait(t, w.Done())
	a.until(t, func() bool { return a.live() == 0 && len(a.queuedNotices()) == 2 })
	notices := a.queuedNotices()
	first, second := notices[0].Shown.(event.TaskEnded), notices[1].Shown.(event.TaskEnded)
	require.NotEqual(t, first, second)
	a.c.mu.Lock()
	sess := a.c.main.sess
	a.c.mu.Unlock()
	read := a.c.main.reading(sess, func(event.Event) {})

	read(first)

	outcome, err := a.c.message(t.Context(), id, "too early")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageEnded, outcome, "the second run's report is still unread")

	read(second)

	outcome, err = a.c.message(t.Context(), id, "now")
	require.NoError(t, err)
	assert.Equal(t, tool.MessageResumed, outcome)
}

func TestMessageToAChildTheModelStoppedResumesAtOnce(t *testing.T) {
	started := make(chan struct{}, 2)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1")), pigruntimetest.ToolCalls(call("Block", "c2"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	_, _, err := a.tasks.Stop(id)
	require.NoError(t, err)
	a.until(t, func() bool { return a.live() == 0 })

	outcome, err := a.c.message(t.Context(), id, "again")
	require.NoError(t, err)

	assert.Equal(t, tool.MessageResumed, outcome)
	wait(t, started)
}

func TestAChildWhoseNoticeWasDroppedDoesNotRefuseMessages(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first")})
	a.rootAcks(1)
	a.holdNotices()
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })
	require.True(t, a.unread(id))

	require.NoError(t, a.c.NewSession(t.Context()))

	_, err := a.c.message(t.Context(), id, "again")
	assert.ErrorIs(t, err, tool.ErrUnknownTask, "the child went with its session, not stuck refusing")
}

func TestMessageToAChildTheHumanStoppedResumesWhileItsNoticeWaits(t *testing.T) {
	started := make(chan struct{}, 2)
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{blockingTool(started)}}, agentDef("explorer"))
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Block", "c1")), pigruntimetest.ToolCalls(call("Block", "c2"))})
	id := a.launch(t, "explorer", "find it", "go")
	wait(t, started)
	require.NoError(t, a.c.StopTask(id))
	a.until(t, func() bool { return a.live() == 0 })
	require.Len(t, a.queuedNotices(), 1, "the notice waits and never wakes")

	outcome, err := a.c.message(t.Context(), id, "again")
	require.NoError(t, err)

	assert.Equal(t, tool.MessageResumed, outcome)
	wait(t, started)
}

func TestMessageToAChildTheHumanRestartedQueuesWhileItsNoticeWasUnread(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release)}}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("first"), pigruntimetest.ToolCalls(call("Hold", "c1")), pigruntimetest.Capture(t, requests, "second")})
	a.rootAcks(2)
	a.holdNotices()
	id := a.launch(t, "explorer", "find it", "go")
	a.untilStatus(t, id, tool.TaskCompleted)
	a.until(t, func() bool { return a.live() == 0 })
	require.True(t, a.unread(id))

	_, err := a.c.Submit(t.Context(), id, "again")
	require.NoError(t, err)
	wait(t, started)
	outcome, err := a.c.message(t.Context(), id, "note")
	require.NoError(t, err)
	close(release)

	assert.Equal(t, tool.MessageQueued, outcome)
	assert.Contains(t, receive(t, requests).UserTexts, "note")
}

func TestSubagentIsToldTheAddedDirectoriesWithItsFirstPromptAndItsNextMessage(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	cfg, _, _ := dirConfig(t, sb, Config{})
	a := newAgentHarness(t, sb, cfg, agentDef("explorer"))
	first, second := otherDir(t), otherDir(t)
	for _, dir := range []string{first, second} {
		decide(t, a.c, dir, trust.Untrusted)
	}
	require.NoError(t, a.c.addDir(first))
	firstText := inJSON(t, "The workspace also includes "+first+". Give a path there as an absolute path; relative paths and Bash still start from "+sb.Workspace+".")
	secondText := inJSON(t, "The workspace also includes "+second+". Give a path there as an absolute path; relative paths and Bash still start from "+sb.Workspace+".")
	one, two, gate := make(chan childRequest, 1), make(chan childRequest, 1), make(chan struct{})
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(one, gate, "first"), captureChild(two, nil, "second")})
	a.rootAcks(1)

	id := a.launch(t, "explorer", "look", "go")
	req := receiveChild(t, one)
	assert.Equal(t, 1, strings.Count(req.raw, firstText), "the first prompt carries it")
	assert.NotContains(t, req.raw, secondText)

	require.NoError(t, a.c.addDir(second))
	_, err := a.c.message(t.Context(), id, "more")
	require.NoError(t, err)
	close(gate)
	req = receiveChild(t, two)

	assert.Equal(t, 1, strings.Count(req.raw, firstText), "it is not told again")
	assert.Equal(t, 1, strings.Count(req.raw, secondText), "the next message carries what is new")
	a.untilStatus(t, id, tool.TaskCompleted)
}

func TestSubagentIsToldADirectoryWasRemovedWithItsNextMessage(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	cfg, _, _ := dirConfig(t, sb, Config{})
	a := newAgentHarness(t, sb, cfg, agentDef("explorer"))
	first := otherDir(t)
	decide(t, a.c, first, trust.Untrusted)
	require.NoError(t, a.c.addDir(first))
	removedText := inJSON(t, "The workspace no longer includes "+first+".")
	one, two, gate := make(chan childRequest, 1), make(chan childRequest, 1), make(chan struct{})
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(one, gate, "first"), captureChild(two, nil, "second")})
	a.rootAcks(1)

	id := a.launch(t, "explorer", "look", "go")
	req := receiveChild(t, one)
	assert.NotContains(t, req.raw, removedText)

	require.NoError(t, a.c.removeDir(first))
	_, err := a.c.message(t.Context(), id, "more")
	require.NoError(t, err)
	close(gate)
	req = receiveChild(t, two)

	assert.Equal(t, 1, strings.Count(req.raw, removedText), "the next message carries the removal")
	a.untilStatus(t, id, tool.TaskCompleted)
}

func TestSubagentWithoutInstructionsIsToldTheAddedDirectoryButNotItsFiles(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	cfg, _, _ := dirConfig(t, sb, Config{})
	def := agentDef("explorer")
	def.Instructions = false
	a := newAgentHarness(t, sb, cfg, def)
	dir := otherDir(t)
	decide(t, a.c, dir, trust.Trusted)
	require.NoError(t, a.c.addDir(dir))
	requests := make(chan childRequest, 1)
	a.child.SetResponses([]ai.FauxResponseStep{captureChild(requests, nil, "done")})
	a.rootAcks(1)

	id := a.launch(t, "explorer", "look", "go")
	req := receiveChild(t, requests)
	a.untilStatus(t, id, tool.TaskCompleted)

	assert.Contains(t, req.raw, inJSON(t, "The workspace also includes "+dir+"."))
	assert.NotContains(t, req.raw, "use tabs")
}

type recallTasks struct {
	Tasks
	infos []tool.TaskInfo
}

func (r recallTasks) List() []tool.TaskInfo { return slices.Concat(r.Tasks.List(), r.infos) }

func TestCompactionRecallsASubagentsAddedDirectoriesAndTasks(t *testing.T) {
	for _, tc := range []struct {
		name         string
		instructions bool
		add          bool
		ownJob       bool
		noList       bool
	}{
		{name: "with their files", instructions: true, add: true},
		{name: "without instruction files", add: true},
		{name: "no added directory or owned task", instructions: true},
		{name: "with owned work and TaskList", instructions: true, add: true, ownJob: true},
		{name: "with owned work but no TaskList", instructions: true, add: true, ownJob: true, noList: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb := pigruntimetest.NewSandbox(t)
			cfg, _, _ := dirConfig(t, sb, Config{})
			def := agentDef("explorer")
			def.Instructions = tc.instructions
			if tc.noList {
				def.Tools = []string{"TaskWait"}
			}
			a := newAgentHarness(t, sb, cfg, def)
			infos := []tool.TaskInfo{
				{ID: "t8", Owner: "t1", Command: "finished job", Status: tool.TaskCompleted},
				{ID: "t9", Owner: "t2", Command: "unrelated job", Status: tool.TaskRunning},
			}
			if tc.ownJob {
				infos = append(infos, tool.TaskInfo{ID: "t10", Owner: "t1", Command: "my work", Status: tool.TaskRunning, OutputFile: "/out/t10.txt"})
			}
			a.c.cfg.Tasks = recallTasks{Tasks: a.c.cfg.Tasks, infos: infos}
			dir := otherDir(t)
			decide(t, a.c, dir, trust.Trusted)
			if tc.add {
				require.NoError(t, a.c.addDir(dir))
			}
			// As for the main session, the second prompt leaves the first, and the
			// directories told with it, to the summary.
			old, kept := strings.Repeat("a", 240_000), strings.Repeat("b", 240_000)
			requests := make(chan childRequest, 1)
			a.child.SetResponses([]ai.FauxResponseStep{
				pigruntimetest.Text("first"), pigruntimetest.Text("second"), pigruntimetest.Text("the summary"), captureChild(requests, nil, "third"),
			})
			a.rootAcks(3)

			id := a.launch(t, "explorer", "look", old)
			a.untilStatus(t, id, tool.TaskCompleted)
			for _, prompt := range []string{kept, "next"} {
				w, err := a.c.Submit(t.Context(), id, prompt)
				require.NoError(t, err)
				wait(t, w.Done())
			}

			req := receiveChild(t, requests)
			assert.Contains(t, req.raw, "the summary")
			assert.NotContains(t, req.raw, "unrelated job")
			assert.NotContains(t, req.raw, "finished job")
			const taskMarker = "Background tasks were running at compaction."
			if tc.ownJob && tc.noList {
				assert.NotContains(t, req.tools, "TaskList")
				assert.NotContains(t, req.raw, taskMarker)
				assert.Contains(t, req.raw, inJSON(t, "t10 Command: my work [owner: t1] [output: /out/t10.txt]"))
			} else {
				assert.NotContains(t, req.raw, "my work")
				assert.Equal(t, tc.ownJob, strings.Contains(req.raw, taskMarker))
			}
			if !tc.add {
				assert.NotContains(t, req.raw, "The workspace")
				return
			}
			want := told(sb.Workspace, dir)
			if !tc.instructions {
				want, _, _ = strings.Cut(want, "\n")
				assert.NotContains(t, req.raw, "use tabs")
			}
			assert.Equal(t, 1, strings.Count(req.raw, inJSON(t, want)), "recalled once")
		})
	}
}

func TestChildReviewUsesDeliveredPromptAuthorship(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	reviews := make(chan string, 2)
	var ran atomic.Int32
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{AgentTools: []tool.Tool{releaseTool(started, release), probeTool(&ran)}, Classifier: reviewing(replyAllow, reviews)}, agentDef("explorer"))
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("ok"), pigruntimetest.Text("ack")})
	w, err := a.c.Submit(t.Context(), Main, "human task")
	require.NoError(t, err)
	wait(t, w.Done())
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(call("Hold", "h")), pigruntimetest.ToolCalls(probeCall("p", 1)), pigruntimetest.Text("done")})
	id := a.launch(t, "explorer", "find", "agent assignment")
	wait(t, started)
	_, err = a.c.Submit(t.Context(), id, "withdrawn")
	require.NoError(t, err)
	assert.Len(t, a.c.TakeQueued(id), 1)
	_, err = a.c.Submit(t.Context(), id, "human correction")
	require.NoError(t, err)
	_, err = a.c.message(t.Context(), id, "agent followup")
	require.NoError(t, err)
	close(release)
	var review struct{ Task, Assigned string }
	require.NoError(t, json.Unmarshal([]byte(<-reviews), &review))
	assert.Equal(t, "human task\n\nhuman correction", review.Task)
	assert.Equal(t, "agent assignment\n\nagent followup", review.Assigned)
	a.untilStatus(t, id, tool.TaskCompleted)
	assert.Equal(t, "human task", a.c.main.rec.Conversation("").Task)
}

func TestSubagentsAreSentNestedInstructionsEachWithItsOwnSet(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	cfg, _, _ := dirConfig(t, sb, Config{Trusted: true})
	cfg.AgentTools = slices.Clone(cfg.Tools)
	blind := agentDef("blind")
	blind.Instructions = false
	a := newAgentHarness(t, sb, cfg, agentDef("explorer"), blind)
	start, err := trust.Canonical(sb.Workspace)
	require.NoError(t, err)
	_, file := writeNested(t, start, "pkg")
	require.NoError(t, os.WriteFile(file, []byte("package pkg\n"), 0o600))
	read := pigruntimetest.ToolCalls(pigruntimetest.Call{Name: "Read", ID: "r", Args: map[string]any{"file_path": file}})
	rule := inJSON(t, "\n\nInstructions from "+filepath.Join(start, "pkg", "AGENTS.md")+":\nnested rule")

	for _, tc := range []struct {
		agent string
		want  int
	}{{"explorer", 1}, {"blind", 0}, {"explorer", 1}} {
		requests := make(chan childRequest, 1)
		a.child.SetResponses([]ai.FauxResponseStep{read, captureChild(requests, nil, "done")})
		a.rootAcks(1)

		id := a.launch(t, tc.agent, "look", "go")
		req := receiveChild(t, requests)
		a.untilStatus(t, id, tool.TaskCompleted)

		assert.Equal(t, tc.want, strings.Count(req.raw, rule), tc.agent)
	}
}

func taskWaitCall() ai.FauxResponseStep {
	return pigruntimetest.ToolCalls(call("TaskWait", "w1"))
}

func launchCall(description string) pigruntimetest.Call {
	return pigruntimetest.Call{Name: "Agent", ID: "a1", Args: map[string]any{"description": description, "prompt": "go", "subagent_type": "explorer"}}
}

// endsAgent lets the gated child id end and waits until its end notice is
// queued. It may run off the test goroutine.
func (a *agentHarness) endsAgent(t *testing.T, gate chan struct{}, id string) {
	close(gate)
	for !a.unread(id) {
		select {
		case <-a.changed:
		case <-time.After(waitLimit):
			t.Error("timed out waiting for the end notice to be queued")
			return
		}
	}
}

func TestTaskWaitEndsTheTurnAndTheAgentsEndStartsTheNext(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	gate := make(chan struct{})
	a.child.SetResponses([]ai.FauxResponseStep{gated(gate, "found it")})
	requests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(launchCall("find it")),
		taskWaitCall(),
		pigruntimetest.Capture(t, requests, "done"),
	})
	ends := turnEnds(a.c)

	a.turn(t, "delegate")
	assert.Equal(t, event.Completed, receiveEnd(t, ends).Outcome.Status)

	assert.Equal(t, 2, a.faux.CallCount(), "the turn ends at TaskWait")
	assert.Empty(t, requests)
	close(gate)
	req := receive(t, requests)
	assert.Equal(t, []string{"delegate", "Agent t1 (explorer) completed: find it\nfound it"}, req.UserTexts)
	assert.Equal(t, []string{"Agent t1 started. Its end is reported to you; TaskWait waits for it.", "Waiting."}, req.ToolResults)
	assert.Equal(t, event.Completed, receiveEnd(t, ends).Outcome.Status)
}

func TestTaskWaitWakesForAnAgentThatEndedJustBefore(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	gate := make(chan struct{})
	a.child.SetResponses([]ai.FauxResponseStep{gated(gate, "found it")})
	requests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(launchCall("find it")),
		// The agent ends, and its notice is queued, before the model calls TaskWait.
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			a.endsAgent(t, gate, "t1")
			return ai.FauxAssistantMessage(
				ai.FauxContentBlocks{ai.FauxToolCall("TaskWait", map[string]any{}, &ai.FauxToolCallOptions{ID: "w1"})},
				ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
			), nil
		}),
		pigruntimetest.Capture(t, requests, "done"),
	})

	a.turn(t, "delegate")

	req := receive(t, requests)
	assert.Equal(t, []string{"delegate", "Agent t1 (explorer) completed: find it\nfound it"}, req.UserTexts)
	assert.Equal(t, "Waiting.", req.ToolResults[len(req.ToolResults)-1])
}

// endingTasks ends the agent its List finds running once it has reported it
// running, so the end lands after TaskWait has decided to wait.
type endingTasks struct {
	Tasks
	end func()
}

func (e endingTasks) List() []tool.TaskInfo {
	infos := e.Tasks.List()
	e.end()
	return infos
}

func TestTaskWaitWakesForAnAgentThatEndsBeforeTheTurnDoes(t *testing.T) {
	a := newAgentHarness(t, pigruntimetest.NewSandbox(t), Config{}, agentDef("explorer"))
	gate := make(chan struct{})
	a.child.SetResponses([]ai.FauxResponseStep{gated(gate, "found it")})
	var armed atomic.Bool
	end := sync.OnceFunc(func() { a.endsAgent(t, gate, "t1") })
	a.c.cfg.Tasks = endingTasks{Tasks: a.c.cfg.Tasks, end: func() {
		if armed.Load() {
			end()
		}
	}}
	requests := make(chan pigruntimetest.Request, 2)
	a.faux.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(launchCall("find it")),
		ai.FauxFactoryStep(func(ai.TranscriptContext, ai.StreamOptions, *ai.FauxProviderState, *ai.Model) (ai.AssistantMessage, error) {
			armed.Store(true)
			return ai.FauxAssistantMessage(
				ai.FauxContentBlocks{ai.FauxToolCall("TaskWait", map[string]any{}, &ai.FauxToolCallOptions{ID: "w1"})},
				ai.FauxAssistantMessageOptions{StopReason: string(ai.StopReasonToolUse)},
			), nil
		}),
		pigruntimetest.Capture(t, requests, "done"),
	})

	a.turn(t, "delegate")

	req := receive(t, requests)
	assert.Equal(t, []string{"delegate", "Agent t1 (explorer) completed: find it\nfound it"}, req.UserTexts)
	assert.Equal(t, 3, a.faux.CallCount())
}

func TestTaskWaitContinuesTheTurnUnlessARunningTaskWakesTheModel(t *testing.T) {
	command := tool.TaskInfo{ID: "t1", Command: "make", Status: tool.TaskRunning}
	agent := tool.TaskInfo{ID: "t1", Command: "look", Agent: "explorer", Status: tool.TaskRunning}
	ended := tool.TaskInfo{ID: "t1", Command: "make", Status: tool.TaskCompleted}
	for _, tc := range []struct {
		name     string
		wake     bool
		infos    []tool.TaskInfo
		waitsFor bool
	}{
		{"no task", true, nil, false},
		{"a command that does not wake", false, []tool.TaskInfo{command}, false},
		{"a task that ended", true, []tool.TaskInfo{ended}, false},
		{"a command that wakes", true, []tool.TaskInfo{command}, true},
		{"a worker command does not wake the driver", true, []tool.TaskInfo{{ID: "t2", Owner: "t1", Status: tool.TaskRunning}}, false},
		{"an agent without wake", false, []tool.TaskInfo{agent}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := openHarness(t, Config{Wake: tc.wake})
			h.tasks.infos = tc.infos
			requests := make(chan pigruntimetest.Request, 1)
			h.faux.SetResponses([]ai.FauxResponseStep{taskWaitCall(), pigruntimetest.Capture(t, requests, "carried on")})

			h.turn(t, "wait")

			if tc.waitsFor {
				assert.Equal(t, 1, h.faux.CallCount())
				assert.Empty(t, requests)
				return
			}
			assert.Equal(t, []string{"No running task would resume you."}, receive(t, requests).ToolResults)
		})
	}
}

func TestTaskWaitIsNotOfferedAfterABareDeny(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.RuleSpecs(nil), policy.Source{Name: "test", Deny: []string{"TaskWait"}})
	require.NoError(t, err)
	a := newAgentHarness(t, sb, Config{Rules: rules}, agentDef("explorer"))
	requests := make(chan pigruntimetest.Request, 2)
	a.child.SetResponses([]ai.FauxResponseStep{pigruntimetest.Text("found it")})
	a.faux.SetResponses([]ai.FauxResponseStep{pigruntimetest.ToolCalls(launchCall("find it")), pigruntimetest.Capture(t, requests, "launched"), pigruntimetest.Capture(t, requests, "ack")})

	a.turn(t, "delegate")

	req := receive(t, requests)
	assert.NotContains(t, req.ToolNames, "TaskWait")
	assert.Equal(t, []string{"Agent t1 started. Its end is reported to you."}, req.ToolResults)
}

func TestWorkerTaskToolsFollowDefinitionAndDenyRules(t *testing.T) {
	sb := pigruntimetest.NewSandbox(t)
	rules, err := policy.NewRules(sb.Workspace, sb.Home, tool.RuleSpecs([]tool.Tool{tool.NewTaskStop(nil)}), policy.Source{Name: "test", Deny: []string{"TaskStop"}})
	require.NoError(t, err)
	worker := agentDef("worker")
	worker.Tools = []string{"TaskList", "TaskStop"}
	worker.Plan = true
	a := newAgentHarness(t, sb, Config{Rules: rules, Mode: policy.Execute}, worker)
	requests := make(chan pigruntimetest.Request, 1)
	a.child.SetResponses([]ai.FauxResponseStep{
		pigruntimetest.ToolCalls(call("TaskList", "list")), pigruntimetest.Capture(t, requests, "final"),
	})
	a.rootAcks(1)
	a.launch(t, "worker", "inspect", "go")

	req := receive(t, requests)
	assert.Equal(t, []string{"TaskList"}, req.ToolNames)
	assert.Equal(t, []string{"No running tasks."}, req.ToolResults)
	require.Len(t, a.c.offer.Load().workflowSpecs, 2)
	assert.Empty(t, a.c.offer.Load().workflowSpecs[1].tools, "task tools do not reach workflows")
}
