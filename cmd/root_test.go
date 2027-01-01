package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/headless"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/pigruntime/pigruntimetest"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/sandbox"
	"github.com/keyute/kopi/internal/tool"
)

const (
	// syntheticKey is the mock provider's API key; it must never be printed.
	syntheticKey = "sk-kopi-synthetic-3f9a"
	// waitLimit only guards against a hung test; no test relies on it elapsing.
	waitLimit = 30 * time.Second
)

type testEnv struct {
	root, home, kopiHome, runtimeDir, workspace string
}

// newTestEnv points HOME and KOPI_HOME at empty temp dirs, runs in a temp
// workspace with an empty PATH, and restores the PiG variables the commands
// set process-wide.
func newTestEnv(t *testing.T) testEnv {
	t.Helper()
	root := t.TempDir()
	e := testEnv{
		root:      root,
		home:      filepath.Join(root, "home"),
		kopiHome:  filepath.Join(root, "kopi"),
		workspace: filepath.Join(root, "ws"),
	}
	e.runtimeDir = filepath.Join(e.kopiHome, "runtime")
	for _, dir := range []string{e.home, e.kopiHome, e.workspace} {
		require.NoError(t, os.Mkdir(dir, 0o755))
	}
	t.Setenv("HOME", e.home)
	t.Setenv("KOPI_HOME", e.kopiHome)
	t.Setenv("PATH", "")
	pigruntimetest.RestoreEnv(t)
	t.Chdir(e.workspace)
	return e
}

func (e testEnv) writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// execute runs the command tree in-process with stdin as input.
func execute(t *testing.T, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := newRoot()
	var out, errOut bytes.Buffer
	root.SetArgs(args)
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(&out)
	root.SetErr(&errOut)
	err = root.ExecuteContext(t.Context())
	return out.String(), errOut.String(), err
}

func TestHelpVersionAndConfigCreateNothing(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"version"}, {"config"}} {
		t.Run(args[0], func(t *testing.T) {
			e := newTestEnv(t)
			before := pigruntimetest.Snapshot(t, e.root)

			stdout, _, err := execute(t, "", args...)

			require.NoError(t, err)
			assert.NotEmpty(t, stdout)
			assert.Equal(t, before, pigruntimetest.Snapshot(t, e.root))
			assert.NoDirExists(t, e.runtimeDir)
		})
	}
}

func TestRootPrintsWithUnsetModelAndSavesNothing(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	stdout, _, err := execute(t, "", "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
	assert.Equal(t, "mock-1", server.next(t).body["model"])
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "config.json"))
}

func TestRootStreamJSONPrintsTheRunAsLines(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	stdout, _, err := execute(t, "", "-p", "--output-format", "stream-json", "hi")

	require.NoError(t, err)
	var lines []map[string]any
	dec := json.NewDecoder(strings.NewReader(stdout))
	for dec.More() {
		var line map[string]any
		require.NoError(t, dec.Decode(&line), stdout)
		lines = append(lines, line)
	}
	require.Len(t, lines, 2, stdout)
	assert.Equal(t, "init", lines[0]["type"])
	assert.Equal(t, kopiVersion(), lines[0]["kopi_version"])
	assert.Equal(t, "result", lines[1]["type"])
	assert.Equal(t, "ok", lines[1]["result"])
}

func TestRootRejectsUnknownOutputFormat(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	newTestEnv(t)

	_, _, err := execute(t, "", "--output-format", "yaml", "hi")

	assert.EqualError(t, err, `invalid --output-format "yaml": want text or stream-json`)
}

func TestRootRejectsOutputFormatWithoutPrint(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	newTestEnv(t)

	_, _, err := execute(t, "", "--output-format", "stream-json", "hi")

	assert.EqualError(t, err, "--output-format needs -p")
}

func TestRootWithoutModelAndCredentialFails(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	newTestEnv(t)

	_, _, err := execute(t, "", "-p", "hi")

	require.Error(t, err)
	assert.Equal(t, `no credential for any provider: run "kopi login" to list the providers that offer login, or set a provider's API key in the environment`, err.Error())
}

func TestRootRejectsContinueWithResume(t *testing.T) {
	newTestEnv(t)

	_, _, err := execute(t, "", "--model", "a/b", "--continue", "--resume", "x")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "continue")
	assert.Contains(t, err.Error(), "resume")
}

func TestRootRejectsInvalidLogLevel(t *testing.T) {
	newTestEnv(t)

	_, _, err := execute(t, "", "--log-level", "loud", "config")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--log-level")
}

func TestRootRejectsInvalidMode(t *testing.T) {
	e := newTestEnv(t)

	_, _, err := execute(t, "", "--model", mockModel, "--mode", "auto", "-p", "hi")

	require.ErrorIs(t, err, config.ErrInvalidValue)
	assert.Contains(t, err.Error(), "flags")
	assert.Contains(t, err.Error(), "want plan or execute")
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootRejectsUnknownTheme(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"theme":{"dark":"missing"}}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.ErrorContains(t, err, `failed to use "theme"`)
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootRejectsInvalidRuleInFlag(t *testing.T) {
	for _, flag := range []string{"--allowed-tools", "--disallowed-tools"} {
		t.Run(flag, func(t *testing.T) {
			e := newTestEnv(t)

			_, _, err := execute(t, "", "--model", mockModel, flag, "Read,Nope(ls)", "-p", "hi")

			require.Error(t, err)
			assert.Contains(t, err.Error(), flag+": ")
			assert.Contains(t, err.Error(), `unknown tool "Nope"`)
			assert.NoDirExists(t, e.runtimeDir)
		})
	}
}

func TestRootRejectsInvalidRuleInConfig(t *testing.T) {
	e := newTestEnv(t)
	configFile := filepath.Join(e.kopiHome, "config.json")
	e.writeFile(t, configFile, `{"permissions":{"deny":["Nope"]}}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), configFile)
	assert.Contains(t, err.Error(), `unknown tool "Nope"`)
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootToolSearchRules(t *testing.T) {
	for _, tc := range []struct {
		name, config, flag string
	}{
		{name: "flag allow", flag: "--allowed-tools"},
		{name: "flag deny", flag: "--disallowed-tools"},
		{name: "config allow", config: "allow"},
		{name: "config ask", config: "ask"},
		{name: "config deny", config: "deny"},
	} {
		for _, rule := range []string{"ToolSearch", "ToolSearch(docs/**)"} {
			t.Run(tc.name+"/"+rule, func(t *testing.T) {
				e := newTestEnv(t)
				args := []string{"--model", "nosuch/model-1", "-p", "hi"}
				if tc.flag != "" {
					args = append(args, tc.flag, rule)
				} else {
					e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), fmt.Sprintf(`{"permissions":{%q:[%q]}}`, tc.config, rule))
				}

				_, _, err := execute(t, "", args...)

				require.Error(t, err)
				if rule == "ToolSearch" {
					assert.EqualError(t, err, unknownModelText(e, "--model"))
				} else {
					assert.Contains(t, err.Error(), `tool "ToolSearch" takes no path`)
					assert.NoDirExists(t, e.runtimeDir)
				}
			})
		}
	}
}

func TestRootTakesCommandPatternForBash(t *testing.T) {
	e := newTestEnv(t)

	_, _, err := execute(t, "", "--model", "nosuch/model-1", "--allowed-tools", "Bash(ls *)", "-p", "hi")

	assert.EqualError(t, err, unknownModelText(e, "--model"))
}

func TestRootTakesCommandPatternWithGlobCharactersFromConfig(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"permissions":{"allow":["Bash(test [ -f x ])"]}}`)

	_, _, err := execute(t, "", "--model", "nosuch/model-1", "-p", "hi")

	assert.EqualError(t, err, unknownModelText(e, "--model"))
}

func TestRootRejectsInvalidGlobFromConfig(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"permissions":{"deny":["Read([)"]}}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid glob")
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootRejectsPathRuleForWebFetch(t *testing.T) {
	e := newTestEnv(t)

	_, _, err := execute(t, "", "--model", mockModel, "--allowed-tools", "WebFetch(x)", "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), `tool "WebFetch" takes no path`)
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootRejectsPathRuleForWebSearch(t *testing.T) {
	e := newTestEnv(t)

	_, _, err := execute(t, "", "--model", mockModel, "--allowed-tools", "WebSearch(x)", "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), `tool "WebSearch" takes no path`)
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootAcceptsWebSearchRuleWithoutHostedSearch(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	stdout, _, err := execute(t, "", "--model", mockModel, "--allowed-tools", "WebSearch", "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
	assert.NotContains(t, toolNames(server.next(t)), "WebSearch")
}

func TestRootAcceptsAskUserQuestionRuleWithoutTheTool(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	stdout, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "AskUserQuestion", "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
	assert.NotContains(t, toolNames(server.next(t)), "AskUserQuestion")
}

func TestRootAcceptsExitPlanModeRuleWithoutTheTool(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	stdout, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "ExitPlanMode", "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
}

func TestRootAcceptsWorkflowRulesWithoutTheTools(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	stdout, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "Workflow,StructuredOutput", "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
	assert.NotContains(t, toolNames(server.next(t)), "Workflow")
}

func TestRootPrintModeWithoutAnAllowRuleCannotCallWorkflow(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "ultracode hi")

	require.NoError(t, err)
	assert.NotContains(t, toolNames(server.next(t)), "Workflow")
}

func TestRootPrintModeWithAnAllowRuleCanCallWorkflow(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "--allowed-tools", "Workflow", "-p", "hi")

	require.NoError(t, err)
	assert.Contains(t, toolNames(server.next(t)), "Workflow")
}

func TestRootOffersWebSearchForSearchingSmallModel(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	models := map[string]any{"providers": map[string]any{
		"kopi-mock": map[string]any{
			"baseUrl": server.URL + "/v1", "api": "openai-completions", "apiKey": syntheticKey,
			"models": []any{map[string]any{"id": "mock-1"}},
		},
		"kopi-search": map[string]any{
			"baseUrl": server.URL + "/v1", "api": "openai-responses", "apiKey": syntheticKey,
			"models": []any{map[string]any{"id": "search-1"}},
		},
	}}
	b, err := json.Marshal(models)
	require.NoError(t, err)
	e.writeFile(t, filepath.Join(e.runtimeDir, "models.json"), string(b))
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"smallModel":"kopi-search/search-1"}`)

	_, _, err = execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	tools := toolNames(server.next(t))
	require.GreaterOrEqual(t, len(tools), 3)
	assert.Equal(t, []string{"WebFetch", "TaskWait", "WebSearch"}, tools[len(tools)-3:])
}

// toolNames lists the function tools of a chat-completions request.
func toolNames(req mockRequest) []string {
	var names []string
	for _, tl := range req.body["tools"].([]any) {
		names = append(names, tl.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	return names
}

// writeAgent writes a subagent definition named "scout" under Kopi's home and
// returns its path.
func (e testEnv) writeAgent(t *testing.T, frontmatter string) string {
	t.Helper()
	path := filepath.Join(e.kopiHome, "agents", "scout.md")
	e.writeFile(t, path, "---\nname: scout\ndescription: Looks around\n"+frontmatter+"---\n")
	return path
}

func TestRootWithoutAgentsOffersNoAgentTool(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	tools := toolNames(server.next(t))
	assert.NotContains(t, tools, "Agent")
	assert.NotContains(t, tools, "SendMessage")
}

func TestRootOffersAgentToolForDefinition(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeAgent(t, "model: "+mockModel+"\n")

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	req := server.next(t)
	assert.Contains(t, toolNames(req), "Agent")
	assert.Contains(t, toolNames(req), "SendMessage")
	for _, tl := range req.body["tools"].([]any) {
		fn := tl.(map[string]any)["function"].(map[string]any)
		if fn["name"] == "Agent" {
			assert.Contains(t, fn["description"], "scout")
		}
	}
}

// streamAgentCall answers with one Agent tool call for the subagent scout.
func streamAgentCall(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
	args, _ := json.Marshal(map[string]any{"description": "look", "prompt": "look around", "subagent_type": "scout"})
	writeChunk(w, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_0", "type": "function",
		"function": map[string]any{"name": "Agent", "arguments": string(args)},
	}}}, nil)
	writeChunk(w, map[string]any{}, "tool_calls")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func TestSubagentToolsCanBackgroundButNeverDelegate(t *testing.T) {
	e := newTestEnv(t)
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		if calls.Add(1) == 1 {
			streamAgentCall(w)
			return
		}
		streamText(w, "ok")
	})
	e.writeMockModels(t, server.URL)
	e.writeAgent(t, "")

	_, _, err := execute(t, "", "--model", mockModel, "--allowed-tools", "Workflow", "-p", "hi")

	require.NoError(t, err)
	assert.Contains(t, toolNames(server.next(t)), "Workflow")
	var child mockRequest
	for range 2 {
		req := server.next(t)
		if strings.Contains(fmt.Sprint(req.body["messages"].([]any)[0].(map[string]any)["content"]), "You are the subagent scout") {
			child = req
			break
		}
	}
	require.NotNil(t, child.body, "the subagent made no request")
	tools := toolNames(child)
	for _, name := range []string{"Agent", "SendMessage", "Workflow"} {
		assert.NotContains(t, tools, name)
	}
	for _, name := range []string{"TaskList", "TaskStop", "TaskWait"} {
		assert.Contains(t, tools, name)
	}
	require.Contains(t, tools, "Bash")
	for _, tl := range child.body["tools"].([]any) {
		fn := tl.(map[string]any)["function"].(map[string]any)
		if fn["name"] == "Bash" {
			assert.Contains(t, fn["parameters"].(map[string]any)["properties"], "run_in_background")
		}
	}
}

func TestRootRejectsInvalidAgentDefinition(t *testing.T) {
	e := newTestEnv(t)
	path := e.writeAgent(t, "color: red\n")

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootAgentModelFailsAtStart(t *testing.T) {
	for _, model := range []string{"nosuch/model-1", "malformed", "openai/"} {
		t.Run(model, func(t *testing.T) {
			e := newTestEnv(t)
			server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
			e.writeMockModels(t, server.URL)
			path := e.writeAgent(t, "model: "+model+"\n")

			_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

			require.Error(t, err)
			if model == "nosuch/model-1" {
				assert.EqualError(t, err, fmt.Sprintf("failed to use the model in %s: unknown model %q: declare the model in %s", path, model, filepath.Join(e.runtimeDir, "models.json")))
			} else {
				assert.ErrorIs(t, err, config.ErrInvalidModel)
				assert.EqualError(t, err, fmt.Sprintf("failed to use the model in %s: invalid model: want provider/id: %q", path, model))
			}
			assert.Empty(t, server.requests)
		})
	}
}

func TestRootAgentModelUnusedIsNotChecked(t *testing.T) {
	t.Run("without credential", func(t *testing.T) {
		e := newTestEnv(t)
		server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
		e.writeMockModels(t, server.URL)
		e.writeAgent(t, "model: "+builtinModel(t, "openai-codex")+"\n")

		_, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "Agent", "-p", "hi")

		require.NoError(t, err)
	})
	t.Run("malformed still fails", func(t *testing.T) {
		e := newTestEnv(t)
		server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
		e.writeMockModels(t, server.URL)
		e.writeAgent(t, "model: malformed\n")

		_, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "Agent", "-p", "hi")

		require.ErrorIs(t, err, config.ErrInvalidModel)
	})
}

func TestRootAgentModelWithoutCredentialFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)
	path := e.writeAgent(t, "model: "+builtinModel(t, "openai-codex")+"\n")

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "in "+path)
	assert.Contains(t, err.Error(), `run "kopi login openai-codex"`)
	assert.Empty(t, server.requests)
}

func TestRootAgentEffortFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)
	path := e.writeAgent(t, "effort: huge\n")

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.ErrorIs(t, err, pigruntime.ErrUnknownEffort)
	assert.Contains(t, err.Error(), path)
	assert.Empty(t, server.requests)
}

func TestRootPrintUsesConfiguredEffort(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeFile(t, filepath.Join(e.runtimeDir, "models.json"), fmt.Sprintf(`{"providers":{"kopi-mock":{"baseUrl":%q,"api":"openai-completions","apiKey":%q,"models":[{"id":"mock-1","reasoning":true}]}}}`, server.URL+"/v1", syntheticKey))
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"effort":"high"}`)

	stdout, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
	assert.Equal(t, "high", server.next(t).body["reasoning_effort"])
}

func TestRootEffortFlagBeatsConfig(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeFile(t, filepath.Join(e.runtimeDir, "models.json"), fmt.Sprintf(`{"providers":{"kopi-mock":{"baseUrl":%q,"api":"openai-completions","apiKey":%q,"models":[{"id":"mock-1","reasoning":true}]}}}`, server.URL+"/v1", syntheticKey))
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"effort":"low"}`)

	stdout, _, err := execute(t, "", "--model", mockModel, "--effort", "high", "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
	assert.Equal(t, "high", server.next(t).body["reasoning_effort"])
}

func TestRootEffortFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)
	path := filepath.Join(e.kopiHome, "config.json")
	e.writeFile(t, path, `{"effort":"huge"}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.ErrorIs(t, err, pigruntime.ErrUnknownEffort)
	assert.Contains(t, err.Error(), path)
	assert.Empty(t, server.requests)
}

func TestRootRejectsInvalidEffortFlag(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "--effort", "huge", "-p", "hi")

	require.ErrorIs(t, err, pigruntime.ErrUnknownEffort)
	assert.Contains(t, err.Error(), "flags")
	assert.Empty(t, server.requests)
}

func TestRootAgentRules(t *testing.T) {
	t.Run("accepted without definitions", func(t *testing.T) {
		e := newTestEnv(t)
		server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
		e.writeMockModels(t, server.URL)

		_, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "Agent,SendMessage", "-p", "hi")

		require.NoError(t, err)
	})
	t.Run("deny removes the tools", func(t *testing.T) {
		e := newTestEnv(t)
		server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
		e.writeMockModels(t, server.URL)
		e.writeAgent(t, "")

		_, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "Agent", "-p", "hi")

		require.NoError(t, err)
		tools := toolNames(server.next(t))
		assert.NotContains(t, tools, "Agent")
		assert.NotContains(t, tools, "SendMessage")
	})
	t.Run("path rejected", func(t *testing.T) {
		e := newTestEnv(t)

		_, _, err := execute(t, "", "--model", mockModel, "--allowed-tools", "Agent(x)", "-p", "hi")

		require.Error(t, err)
		assert.Contains(t, err.Error(), `tool "Agent" takes no path`)
		assert.NoDirExists(t, e.runtimeDir)
	})
}

func TestRootUnknownSmallModelFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)
	configFile := filepath.Join(e.kopiHome, "config.json")
	e.writeFile(t, configFile, `{"smallModel":"nosuch/model-1"}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	assert.EqualError(t, err, fmt.Sprintf(`failed to use "smallModel" in %s: unknown model "nosuch/model-1": declare the model in %s`, configFile, filepath.Join(e.runtimeDir, "models.json")))
	assert.Empty(t, server.requests)
}

// The check on smallModel runs before any session opens, so the credential
// error must still name the login command.
func TestRootSmallModelWithoutCredentialFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)
	configFile := filepath.Join(e.kopiHome, "config.json")
	e.writeFile(t, configFile, fmt.Sprintf(`{"smallModel":%q}`, builtinModel(t, "openai-codex")))

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), `"smallModel" in `+configFile)
	assert.Contains(t, err.Error(), `run "kopi login openai-codex"`)
	assert.NotContains(t, err.Error(), "failed to open session")
	assert.Empty(t, server.requests)
}

func TestRootUnknownClassifierModelFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)
	configFile := filepath.Join(e.kopiHome, "config.json")
	e.writeFile(t, configFile, `{"classifier":{"enabled":true,"model":"nosuch/model-1"}}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	assert.EqualError(t, err, fmt.Sprintf(`failed to use "classifier.model" in %s: unknown model "nosuch/model-1": declare the model in %s`, configFile, filepath.Join(e.runtimeDir, "models.json")))
	assert.Empty(t, server.requests)
}

func TestRootClassifierModelWithoutCredentialFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)
	configFile := filepath.Join(e.kopiHome, "config.json")
	e.writeFile(t, configFile, fmt.Sprintf(`{"classifier":{"enabled":true,"model":%q}}`, builtinModel(t, "openai-codex")))

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), `"classifier.model" in `+configFile)
	assert.Contains(t, err.Error(), `run "kopi login openai-codex"`)
	assert.Empty(t, server.requests)
}

func TestRootDisabledClassifierModelIsNotChecked(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"classifier":{"enabled":false,"model":"nosuch/model-1"}}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
}

// Without an allow rule print mode cannot call Workflow, so no workflow agent can run.
func TestRootPrintModeDoesNotCheckWorkflowsModel(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"workflows":{"model":"nosuch/model-1"}}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")
	require.NoError(t, err)

	_, _, err = execute(t, "", "--model", mockModel, "--allowed-tools", "Workflow", "-p", "hi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"workflows.model"`)

	_, _, err = execute(t, "", "--model", mockModel, "--allowed-tools", "Workflow", "--disallowed-tools", "Workflow", "-p", "hi")
	require.NoError(t, err)
}

func TestRootHeadlessSameProviderSmallModelWithoutCredentialFailsAtStart(t *testing.T) {
	e := newTestEnv(t)
	t.Setenv("MISTRAL_API_KEY", "")
	model := builtinModel(t, "mistral")
	configFile := filepath.Join(e.kopiHome, "config.json")
	e.writeFile(t, configFile, fmt.Sprintf(`{"smallModel":%q}`, model))

	_, _, err := execute(t, "", "--model", model, "-p", "hi")

	require.Error(t, err)
	assert.Contains(t, err.Error(), `"smallModel" in `+configFile)
	assert.Contains(t, err.Error(), `no credential for provider "mistral"`)
	assert.Contains(t, err.Error(), `run "kopi login mistral"`)
	assert.NotContains(t, err.Error(), "failed to open session")
}

// builtinModel names one of PiG's builtin models for provider.
func builtinModel(t *testing.T, provider string) string {
	t.Helper()
	models := ai.GetBuiltinModels(provider)
	require.NotEmpty(t, models)
	return provider + "/" + models[0].ID
}

// openai-codex is OAuth-only, so with an empty home it has no credential;
// Open fails at the credential check, before any provider request.
func TestRootWithoutCredentialSuggestsLogin(t *testing.T) {
	newTestEnv(t)

	_, _, err := execute(t, "", "--model", builtinModel(t, "openai-codex"), "-p", "hi")

	require.Error(t, err)
	assert.Equal(t, `no credential for provider "openai-codex": run "kopi login openai-codex"`, err.Error())
}

func TestRootUnknownModelWithoutCredentialSuggestsLogin(t *testing.T) {
	newTestEnv(t)

	_, _, err := execute(t, "", "--model", "openai-codex/nosuch-1", "-p", "hi")

	require.Error(t, err)
	assert.Equal(t, `no credential for provider "openai-codex": run "kopi login openai-codex"`, err.Error())
}

func TestRootWithoutCredentialSuggestsLoginOrAPIKey(t *testing.T) {
	newTestEnv(t)
	t.Setenv("MISTRAL_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	for _, provider := range []string{"mistral", "openai"} {
		_, _, err := execute(t, "", "--model", builtinModel(t, provider), "-p", "hi")

		require.Error(t, err)
		assert.Equal(t, fmt.Sprintf(`no credential for provider %q: run "kopi login %s" or set its API key in the environment`, provider, provider), err.Error())
	}
}

func TestDiagnoseWithoutModelOrCredential(t *testing.T) {
	err := diagnose(fmt.Errorf("failed to choose a model: %w for any provider", pigruntime.ErrNoCredential), "", "", config.Paths{}, app.OpenRequest{}, nil)

	assert.Equal(t, `no credential for any provider: run "kopi login" to list the providers that offer login, or set a provider's API key in the environment`, err.Error())
}

func TestDiagnoseProviderWithoutLogin(t *testing.T) {
	err := diagnose(fmt.Errorf("failed to open session: %w", pigruntime.ErrNoCredential), "ambient/model-1", "flags", config.Paths{}, app.OpenRequest{},
		[]pigruntime.Provider{{ID: "ambient"}})

	assert.Equal(t, `no credential for provider "ambient": supply its credential in the environment`, err.Error())
}

func unknownModelText(e testEnv, where string) string {
	return fmt.Sprintf(`unknown model "nosuch/model-1": check %s, or declare the model in %s`, where, filepath.Join(e.runtimeDir, "models.json"))
}

func TestDiagnoseUnknownModel(t *testing.T) {
	paths := config.Paths{RuntimeDir: "/kopi/runtime", ConfigFile: "/kopi/config.json"}

	err := diagnose(pigruntime.ErrUnknownModel, "a/m1", "flags", paths, app.OpenRequest{}, nil)
	assert.EqualError(t, err, `unknown model "a/m1": check --model, or declare the model in /kopi/runtime/models.json`)

	err = diagnose(fmt.Errorf("%w: %w", pigruntime.ErrUnknownModel, &pigruntime.ModelListError{Provider: "a", Err: errors.New("boom")}), "a/m1", "config", paths, app.OpenRequest{}, nil)
	assert.EqualError(t, err, `unknown model "a/m1": the model list could not be refreshed (boom); check "model" in /kopi/config.json, or declare the model in /kopi/runtime/models.json`)
}

func TestUnknownModelErrorForSubModel(t *testing.T) {
	paths := config.Paths{RuntimeDir: "/kopi/runtime"}

	err := unknownModelError(pigruntime.ErrUnknownModel, "a/m1", "", paths)
	assert.EqualError(t, err, `unknown model "a/m1": declare the model in /kopi/runtime/models.json`)

	unavailable := fmt.Errorf("%w: %w", pigruntime.ErrUnknownModel, &pigruntime.ModelListError{Provider: "a", Err: errors.New("GET https://catalog.example/x: boom")})
	err = unknownModelError(unavailable, "a/m1", "", paths)
	assert.EqualError(t, err, `unknown model "a/m1": the model list could not be refreshed (GET https://catalog.example/x: boom); declare the model in /kopi/runtime/models.json`)
}

func TestRootUnknownModelNamesWhereItIsSet(t *testing.T) {
	e := newTestEnv(t)

	_, _, err := execute(t, "", "--model", "nosuch/model-1", "-p", "hi")
	require.Error(t, err)
	assert.Equal(t, unknownModelText(e, "--model"), err.Error())

	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"model":"nosuch/model-1"}`)
	_, _, err = execute(t, "", "-p", "hi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), filepath.Join(e.kopiHome, "config.json"))
}

func TestRootDiagnosesOpenFailureWhenCredentialsCannotBeListed(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.runtimeDir, "auth.json"), `{not json`)

	_, _, err := execute(t, "", "--model", "nosuch/model-1", "-p", "hi")

	require.Error(t, err)
	assert.Equal(t, unknownModelText(e, "--model"), err.Error())
}

func TestRootReportsMissingSession(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "unused") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "--resume", "no-such-id", "-p", "hi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `no session "no-such-id"`)

	_, _, err = execute(t, "", "--model", mockModel, "--continue", "-p", "hi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no session to continue")
}

const mockModel = "kopi-mock/mock-1"

// writeMockModels configures a custom OpenAI-compatible provider in PiG's
// models.json under Kopi's runtime dir. The apiKey is a literal: PiG treats a
// value without "$" or a leading "!" as the key itself.
func (e testEnv) writeMockModels(t *testing.T, baseURL string) {
	t.Helper()
	models := map[string]any{"providers": map[string]any{"kopi-mock": map[string]any{
		"baseUrl": baseURL + "/v1",
		"api":     "openai-completions",
		"apiKey":  syntheticKey,
		"models":  []any{map[string]any{"id": "mock-1", "name": "Kopi mock"}},
	}}}
	b, err := json.Marshal(models)
	require.NoError(t, err)
	e.writeFile(t, filepath.Join(e.runtimeDir, "models.json"), string(b))
}

type mockRequest struct {
	path, authorization string
	body                map[string]any
}

// newMockProvider serves chat completions with respond and records each
// request.
func newMockProvider(t *testing.T, respond func(http.ResponseWriter)) *mockServer {
	t.Helper()
	m := &mockServer{requests: make(chan mockRequest, 16)}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("failed to decode request: %v", err)
		}
		m.requests <- mockRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: body}
		respond(w)
	}))
	t.Cleanup(m.Close)
	return m
}

// isTitleRequest reports whether req carries the session-title system prompt.
func isTitleRequest(req mockRequest) bool {
	return strings.Contains(fmt.Sprint(req.body), "Write a title of at most six words")
}

type mockServer struct {
	*httptest.Server
	requests chan mockRequest
}

func (m *mockServer) next(t *testing.T) mockRequest {
	t.Helper()
	select {
	case req := <-m.requests:
		return req
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for a provider request")
		return mockRequest{}
	}
}

// writeChunk writes one OpenAI chat-completions streaming chunk.
func writeChunk(w http.ResponseWriter, delta map[string]any, finish any) {
	b, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1, "model": "mock-1",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	})
	fmt.Fprintf(w, "data: %s\n\n", b)
}

// streamText answers in the OpenAI chat-completions streaming format.
func streamText(w http.ResponseWriter, parts ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
	for _, p := range parts {
		writeChunk(w, map[string]any{"content": p}, nil)
	}
	writeChunk(w, map[string]any{}, "stop")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// streamReads answers with one Read tool call per path.
func streamReads(w http.ResponseWriter, paths ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
	for i, p := range paths {
		args, _ := json.Marshal(map[string]any{"file_path": p})
		writeChunk(w, map[string]any{"tool_calls": []any{map[string]any{
			"index": i, "id": fmt.Sprintf("call_%d", i), "type": "function",
			"function": map[string]any{"name": "Read", "arguments": string(args)},
		}}}, nil)
	}
	writeChunk(w, map[string]any{}, "tool_calls")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func TestRootStreamsTurnFromMockServer(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "Hello from ", "the mock server.") })
	e.writeMockModels(t, server.URL)

	stdout, stderr, err := execute(t, "", "--model", mockModel, "-p", "say hello")

	require.NoError(t, err)
	assert.Equal(t, "Hello from the mock server.\n", stdout)
	req := server.next(t)
	assert.Equal(t, "/v1/chat/completions", req.path)
	assert.Equal(t, "Bearer "+syntheticKey, req.authorization)
	var tools []string
	for _, tl := range req.body["tools"].([]any) {
		tools = append(tools, tl.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	assert.Equal(t, []string{"Read", "Glob", "Grep", "LS", "Write", "Edit", "Bash", "TaskStop", "TaskList", "WebFetch", "TaskWait"}, tools)
	messages := req.body["messages"].([]any)
	first := messages[0].(map[string]any)
	assert.Contains(t, []string{"system", "developer"}, first["role"])
	assert.Contains(t, first["content"], "You are Kopi, a coding agent working in")
	assert.NotContains(t, stdout+stderr, syntheticKey)
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "history.jsonl"), "headless runs record no prompt history")
}

func TestRootPrintMCPTool(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(fmt.Sprintf("allowed=%t", allowed), func(t *testing.T) {
			e := newTestEnv(t)
			e.writeServers(t, filepath.Join(e.kopiHome, "config.json"), map[string]any{"fake": map[string]any{
				"command": os.Args[0],
				"args":    []string{"-test.run=^TestMCPStdioHelper$"},
				"env":     map[string]string{stdioHelperEnv: "serve"},
			}})
			callTool := func(w http.ResponseWriter, id, name, arguments string) {
				w.Header().Set("Content-Type", "text/event-stream")
				writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
				writeChunk(w, map[string]any{"tool_calls": []any{map[string]any{
					"index": 0, "id": id, "type": "function",
					"function": map[string]any{"name": name, "arguments": arguments},
				}}}, nil)
				writeChunk(w, map[string]any{}, "tool_calls")
				fmt.Fprint(w, "data: [DONE]\n\n")
			}
			var calls atomic.Int32
			server := newMockProvider(t, func(w http.ResponseWriter) {
				switch calls.Add(1) {
				case 1:
					callTool(w, "call_search", "ToolSearch", `{"query":"mcp__fake__search"}`)
				case 2:
					callTool(w, "call_0", "mcp__fake__search", "{}")
				default:
					streamText(w, "done")
				}
			})
			e.writeMockModels(t, server.URL)
			args := []string{"--model", mockModel, "-p", "search"}
			if allowed {
				args = append(args, "--allowed-tools", "mcp__fake__search")
			}

			stdout, _, err := execute(t, "", args...)

			require.NoError(t, err)
			assert.Equal(t, "done\n", stdout)
			declared := func(body map[string]any) []string {
				var tools []string
				for _, tl := range body["tools"].([]any) {
					tools = append(tools, tl.(map[string]any)["function"].(map[string]any)["name"].(string))
				}
				return tools
			}
			first := declared(server.next(t).body)
			assert.Contains(t, first, "ToolSearch")
			assert.NotContains(t, first, "mcp__fake__search")
			assert.Contains(t, declared(server.next(t).body), "mcp__fake__search")
			var results []string
			for _, m := range server.next(t).body["messages"].([]any) {
				if msg := m.(map[string]any); msg["role"] == "tool" && msg["tool_call_id"] == "call_0" {
					results = append(results, fmt.Sprint(msg["content"]))
				}
			}
			require.Len(t, results, 1)
			if allowed {
				assert.Contains(t, results[0], "synthetic MCP result from search")
				assert.NotContains(t, results[0], "needs approval")
			} else {
				assert.Contains(t, results[0], `tool "mcp__fake__search" needs approval`)
				assert.Contains(t, results[0], "--allowed-tools")
				assert.NotContains(t, results[0], "synthetic MCP result")
			}
		})
	}
}

func TestRootReportsProviderFailure(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"mock rejected the request","type":"invalid_request_error"}}`)
	})
	e.writeMockModels(t, server.URL)

	stdout, stderr, err := execute(t, "", "--model", mockModel, "-p", "say hello")

	require.ErrorIs(t, err, headless.ErrFailed)
	assert.Contains(t, err.Error(), "mock rejected the request")
	server.next(t)
	assert.Empty(t, stdout)
	assert.NotContains(t, stdout+stderr+err.Error(), syntheticKey)
}

// The workspace spans KOPI_HOME, so only the protected list, not the workspace
// boundary, can refuse this read.
func TestRootReadRefusesProtectedPaths(t *testing.T) {
	e := newTestEnv(t)
	t.Chdir(e.root)
	secret := filepath.Join(e.kopiHome, "secret.txt")
	e.writeFile(t, secret, "synthetic kopi secret")
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		if calls.Add(1) == 1 {
			streamReads(w, secret)
			return
		}
		streamText(w, "done")
	})
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "read them")

	require.NoError(t, err)
	server.next(t)
	var results []string
	for _, m := range server.next(t).body["messages"].([]any) {
		if msg := m.(map[string]any); msg["role"] == "tool" {
			results = append(results, fmt.Sprint(msg["content"]))
		}
	}
	require.Len(t, results, 1)
	assert.Contains(t, results[0], tool.ErrProtected.Error())
	assert.NotContains(t, results[0], "synthetic")
}

// streamGrep answers with one Grep call searching the workspace for pattern.
func streamGrep(w http.ResponseWriter, pattern string) {
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
	args, _ := json.Marshal(map[string]any{"pattern": pattern})
	writeChunk(w, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_0", "type": "function",
		"function": map[string]any{"name": "Grep", "arguments": string(args)},
	}}}, nil)
	writeChunk(w, map[string]any{}, "tool_calls")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func TestRootGrepHidesDeniedPaths(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.workspace, "secret.txt"), "token\n")
	e.writeFile(t, filepath.Join(e.workspace, "notes.txt"), "token\n")
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		if calls.Add(1) == 1 {
			streamGrep(w, "token")
			return
		}
		streamText(w, "done")
	})
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "--disallowed-tools", "Grep(secret.txt)", "-p", "search")

	require.NoError(t, err)
	server.next(t)
	var results []string
	for _, m := range server.next(t).body["messages"].([]any) {
		if msg := m.(map[string]any); msg["role"] == "tool" {
			results = append(results, fmt.Sprint(msg["content"]))
		}
	}
	require.Len(t, results, 1)
	assert.Contains(t, results[0], "notes.txt")
	assert.NotContains(t, results[0], "secret.txt")
}

func TestRootPromptFromStdinAndArgument(t *testing.T) {
	for _, tc := range []struct {
		name, stdin string
		args        []string
		want        string
	}{
		{"stdin", "  piped document\n", nil, "piped document"},
		{"stdin and argument", "piped document\n", []string{"-p", "summarise it"}, "piped document\n\nsummarise it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
			e.writeMockModels(t, server.URL)

			stdout, _, err := execute(t, tc.stdin, append([]string{"--model", mockModel}, tc.args...)...)

			require.NoError(t, err)
			assert.Equal(t, "ok\n", stdout)
			// The mode line follows the prompt.
			texts := messageTexts(t, server.next(t))
			require.Len(t, texts, 3, texts)
			assert.Equal(t, tc.want, texts[1])
			assert.Equal(t, "The session is in plan mode.", texts[2], "print mode names no plan file")
			assert.NoDirExists(t, filepath.Join(e.kopiHome, "plans"))
		})
	}
}

func TestRootWithoutPromptFails(t *testing.T) {
	for _, stdin := range []string{"", " \n"} {
		for _, args := range [][]string{nil, {"-p"}} {
			t.Run(fmt.Sprintf("%q %v", stdin, args), func(t *testing.T) {
				e := newTestEnv(t)
				before := pigruntimetest.Snapshot(t, e.root)

				_, _, err := execute(t, stdin, append([]string{"--model", mockModel}, args...)...)

				require.Error(t, err)
				assert.Contains(t, err.Error(), "no prompt")
				assert.Equal(t, before, pigruntimetest.Snapshot(t, e.root))
				assert.NoDirExists(t, e.runtimeDir)
			})
		}
	}
}

// streamEdit answers with one Edit call replacing "alpha" with "beta" in path.
func streamEdit(w http.ResponseWriter, path string) {
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
	args, _ := json.Marshal(map[string]any{"file_path": path, "old_string": "alpha", "new_string": "beta"})
	writeChunk(w, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_0", "type": "function",
		"function": map[string]any{"name": "Edit", "arguments": string(args)},
	}}}, nil)
	writeChunk(w, map[string]any{}, "tool_calls")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// printEdit runs kopi -p with flags while the model edits path, a file under
// the workspace holding "alpha\n", and returns the tool result the model got
// back and the file's content afterwards.
func printEdit(t *testing.T, path string, flags ...string) (result, content string) {
	t.Helper()
	return printEditIn(t, newTestEnv(t), path, flags...)
}

func printEditIn(t *testing.T, e testEnv, path string, flags ...string) (result, content string) {
	t.Helper()
	file := filepath.Join(e.workspace, path)
	e.writeFile(t, file, "alpha\n")
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		if calls.Add(1) == 1 {
			streamEdit(w, path)
			return
		}
		streamText(w, "done")
	})
	e.writeMockModels(t, server.URL)

	done := make(chan error, 1)
	go func() {
		_, _, err := execute(t, "", append([]string{"--model", mockModel, "-p", "edit it"}, flags...)...)
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for the print run to finish")
	}

	server.next(t)
	var results []string
	for _, m := range server.next(t).body["messages"].([]any) {
		if msg := m.(map[string]any); msg["role"] == "tool" {
			results = append(results, fmt.Sprint(msg["content"]))
		}
	}
	require.Len(t, results, 1)
	b, err := os.ReadFile(file)
	require.NoError(t, err)
	return results[0], string(b)
}

func TestRootPrintExecuteWithAllowRuleEdits(t *testing.T) {
	_, content := printEdit(t, "docs/a.md", "--mode", "execute", "--allowed-tools", "Edit(docs/**)")

	assert.Equal(t, "beta\n", content)
}

func TestRootPrintExecuteWithoutAllowRuleDenies(t *testing.T) {
	result, content := printEdit(t, "docs/a.md", "--mode", "execute")

	assert.Contains(t, result, "needs approval")
	assert.Contains(t, result, "--allowed-tools")
	assert.Equal(t, "alpha\n", content)
}

func TestRootPrintExecuteAllowCannotExemptGit(t *testing.T) {
	result, content := printEdit(t, ".git/hooks/pre-commit", "--mode", "execute", "--allowed-tools", "Edit")

	assert.Contains(t, result, "Edit(.git) (built-in)")
	assert.Equal(t, "alpha\n", content)
}

func TestRootPrintExecuteAllowCannotExemptMCPFile(t *testing.T) {
	result, content := printEdit(t, "sub/.mcp.json", "--mode", "execute", "--allowed-tools", "Edit")

	assert.Contains(t, result, "Edit(.mcp.json) (built-in)")
	assert.Equal(t, "alpha\n", content)
}

func TestRootPrintExecuteAllowCannotExemptLinkedMCPFile(t *testing.T) {
	e := newTestEnv(t)
	require.NoError(t, os.Symlink("servers.json", filepath.Join(e.workspace, ".mcp.json")))

	result, content := printEditIn(t, e, "servers.json", "--mode", "execute", "--allowed-tools", "Edit")

	assert.Contains(t, result, "Edit(.mcp.json) (built-in)")
	assert.Equal(t, "alpha\n", content)
}

func TestRootPrintStartsInPlanByDefault(t *testing.T) {
	result, content := printEdit(t, "docs/a.md", "--allowed-tools", "Edit(docs/**)")

	assert.Contains(t, result, `tool "Edit" needs execute mode`)
	assert.Equal(t, "alpha\n", content)
}

func TestRootPrintStartsInConfiguredMode(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"mode":"execute"}`)

	_, content := printEditIn(t, e, "docs/a.md", "--allowed-tools", "Edit(docs/**)")

	assert.Equal(t, "beta\n", content)
}

func TestRootModeFlagBeatsConfig(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"mode":"execute"}`)

	result, content := printEditIn(t, e, "docs/a.md", "--mode", "plan", "--allowed-tools", "Edit(docs/**)")

	assert.Contains(t, result, `tool "Edit" needs execute mode`)
	assert.Equal(t, "alpha\n", content)
}

func TestRootDisallowedToolsBeatsAllowedTools(t *testing.T) {
	result, content := printEdit(t, "docs/secret.md", "--mode", "execute", "--allowed-tools", "Edit(docs/**)", "--disallowed-tools", "Edit(docs/secret.md)")

	assert.Contains(t, result, "--disallowed-tools")
	assert.Equal(t, "alpha\n", content)
}

// sandboxUnavailableInRun reports whether a run under newTestEnv has no
// sandbox: always on Linux, where its empty PATH hides bwrap, and elsewhere
// when this machine cannot run the sandbox at all.
func sandboxUnavailableInRun(t *testing.T) bool {
	t.Helper()
	return runtime.GOOS == "linux" || !sandboxAvailable(t)
}

// newSandboxedEnv is newTestEnv for a run whose Bash uses the OS sandbox. On
// Linux PATH holds links to the two programs the sandbox runs by name, bwrap
// and the probe's true, and nothing else, so commands still find no tools.
func newSandboxedEnv(t *testing.T) testEnv {
	t.Helper()
	var tools []string
	if runtime.GOOS == "linux" {
		for _, name := range []string{"bwrap", "true"} {
			path, err := exec.LookPath(name)
			require.NoError(t, err)
			tools = append(tools, path)
		}
	}
	e := newTestEnv(t)
	if tools != nil {
		bin := t.TempDir()
		for _, path := range tools {
			require.NoError(t, os.Symlink(path, filepath.Join(bin, filepath.Base(path))))
		}
		t.Setenv("PATH", bin)
	}
	return e
}

// refused is the error text of a sandbox refusal: Seatbelt words them all
// alike, while on Linux it names what the refusing mount does.
func refused(linux string) string {
	if runtime.GOOS == "linux" {
		return linux
	}
	return "Operation not permitted"
}

const (
	readOnly = "Read-only file system"   // a write under a read-only mount
	busy     = "Device or resource busy" // a rename or removal of a mount point
	// The open of a /dev/null placeholder, which bubblewrap mounts nodev.
	permissionDenied = "Permission denied"
)

// sandboxAvailable reports whether this machine can run the OS sandbox; it
// cannot without bubblewrap on Linux, nor on macOS when the tests themselves
// run under Seatbelt.
func sandboxAvailable(t *testing.T) bool {
	t.Helper()
	// Not t.TempDir(): its first call fixes the test's temp parent under the
	// TMPDIR of that moment, before a test may set its own.
	dir, err := os.MkdirTemp("", "kopi-sandbox")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	_, err = sandbox.New(t.Context(), dir, sandbox.Policy{})
	if err != nil {
		require.ErrorIs(t, err, sandbox.ErrUnavailable)
	}
	return err == nil
}

// streamBash answers with one Bash call running command.
func streamBash(w http.ResponseWriter, command string) {
	streamBashArgs(w, map[string]any{"command": command})
}

// streamBashArgs answers with one Bash call with args.
func streamBashArgs(w http.ResponseWriter, args map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
	raw, _ := json.Marshal(args)
	writeChunk(w, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_0", "type": "function",
		"function": map[string]any{"name": "Bash", "arguments": string(raw)},
	}}}, nil)
	writeChunk(w, map[string]any{}, "tool_calls")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// printBash runs kopi -p with flags while the model runs command with Bash,
// and returns the tool result the model got back and kopi's stderr.
func printBash(t *testing.T, e testEnv, command string, flags ...string) (result, stderr string) {
	t.Helper()
	return printBashArgs(t, e, map[string]any{"command": command}, flags...)
}

// kopiSecret is the text writeKopiSecret stores.
const kopiSecret = "synthetic kopi Bash secret"

// writeKopiSecret writes kopiSecret to a file named name in Kopi's home and
// returns a shell command that prints it.
func writeKopiSecret(t *testing.T, e testEnv, name string) string {
	t.Helper()
	path := filepath.Join(e.kopiHome, name)
	e.writeFile(t, path, kopiSecret+"\n")
	quoted := "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
	return `IFS= read -r secret < ` + quoted + ` && printf '%s\n' "$secret"`
}

// printBashArgs is printBash for a Bash call with args.
func printBashArgs(t *testing.T, e testEnv, args map[string]any, flags ...string) (result, stderr string) {
	t.Helper()
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		if calls.Add(1) == 1 {
			streamBashArgs(w, args)
			return
		}
		streamText(w, "done")
	})
	e.writeMockModels(t, server.URL)

	type outcome struct {
		stderr string
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		_, stderr, err := execute(t, "", append([]string{"--model", mockModel, "-p", "run it"}, flags...)...)
		done <- outcome{stderr, err}
	}()
	select {
	case o := <-done:
		require.NoError(t, o.err)
		stderr = o.stderr
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for the print run to finish")
	}

	server.next(t)
	var results []string
	for _, m := range server.next(t).body["messages"].([]any) {
		if msg := m.(map[string]any); msg["role"] == "tool" {
			results = append(results, fmt.Sprint(msg["content"]))
		}
	}
	require.Len(t, results, 1)
	return results[0], stderr
}

func TestRootSandboxEnabledButUnavailableFails(t *testing.T) {
	if !sandboxUnavailableInRun(t) {
		t.Skip("the sandbox is available here")
	}
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"enabled":true}}`)
	before := pigruntimetest.Snapshot(t, e.root)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.ErrorIs(t, err, sandbox.ErrUnavailable)
	assert.Contains(t, err.Error(), "failed to start the sandbox")
	assert.Equal(t, before, pigruntimetest.Snapshot(t, e.root))
}

func TestRootSandboxEnabledButUnusableBwrapFails(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bubblewrap is the Linux sandbox")
	}
	e := newTestEnv(t)
	bin := t.TempDir()
	path := filepath.Join(bin, "bwrap")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0o700))
	t.Setenv("PATH", bin)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"enabled":true}}`)
	before := pigruntimetest.Snapshot(t, e.root)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.ErrorIs(t, err, sandbox.ErrUnavailable)
	assert.Contains(t, err.Error(), "failed to start the sandbox")
	assert.NotContains(t, err.Error(), "failed to find bwrap")
	assert.Equal(t, before, pigruntimetest.Snapshot(t, e.root))
	assert.NoDirExists(t, e.runtimeDir)
}

func TestRootSandboxUnavailableWarns(t *testing.T) {
	if !sandboxUnavailableInRun(t) {
		t.Skip("the sandbox is available here")
	}
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.Contains(t, stderr, "sandbox is unavailable; Bash runs without it and needs approval or an allow rule")
}

func TestRootSandboxDisabledBashNeedsApproval(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"enabled":false}}`)

	result, _ := printBash(t, e, "echo hi", "--mode", "execute")

	assert.Contains(t, result, `tool "Bash" needs approval`)
	assert.Contains(t, result, "--allowed-tools")
}

func TestRootClassifierAllowRunsBashThatPrintModeWouldDeny(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"enabled":false},"classifier":{"enabled":true}}`)
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		switch calls.Add(1) {
		case 1:
			streamBash(w, "echo classified")
		case 2:
			streamText(w, `{"decision":"allow","reason":"asked for"}`)
		default:
			streamText(w, "done")
		}
	})
	e.writeMockModels(t, server.URL)

	done := make(chan error, 1)
	go func() {
		_, _, err := execute(t, "", "--model", mockModel, "--mode", "execute", "-p", "run it")
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for the print run to finish")
	}

	server.next(t)
	server.next(t)
	var results []string
	for _, m := range server.next(t).body["messages"].([]any) {
		if msg := m.(map[string]any); msg["role"] == "tool" {
			results = append(results, fmt.Sprint(msg["content"]))
		}
	}
	require.Len(t, results, 1)
	assert.Contains(t, results[0], "classified")
	assert.NotContains(t, results[0], "needs approval")
}

func TestRootClassifierAllowRunsBashWithUnsetModel(t *testing.T) {
	pigruntimetest.ClearEnv(t)
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"enabled":false},"classifier":{"enabled":true}}`)
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		switch calls.Add(1) {
		case 1:
			streamBash(w, "echo classified")
		case 2:
			streamText(w, `{"decision":"allow","reason":"asked for"}`)
		default:
			streamText(w, "done")
		}
	})
	e.writeMockModels(t, server.URL)

	done := make(chan error, 1)
	go func() {
		_, _, err := execute(t, "", "--mode", "execute", "-p", "run it")
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for the print run to finish")
	}

	assert.Equal(t, "mock-1", server.next(t).body["model"])
	assert.Equal(t, "mock-1", server.next(t).body["model"])
	var results []string
	for _, m := range server.next(t).body["messages"].([]any) {
		if msg := m.(map[string]any); msg["role"] == "tool" {
			results = append(results, fmt.Sprint(msg["content"]))
		}
	}
	require.Len(t, results, 1)
	assert.Contains(t, results[0], "classified")
	assert.NotContains(t, results[0], "needs approval")
}

func TestRootSandboxUnavailableBashNeedsApproval(t *testing.T) {
	if !sandboxUnavailableInRun(t) {
		t.Skip("the sandbox is available here")
	}

	result, _ := printBash(t, newTestEnv(t), "echo hi", "--mode", "execute")

	assert.Contains(t, result, `tool "Bash" needs approval`)
	assert.Contains(t, result, "--allowed-tools")
}

func TestRootSandboxDisabledBashRunsWithAllowRule(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"enabled":false}}`)

	result, stderr := printBash(t, e, "echo hi", "--mode", "execute", "--allowed-tools", "Bash")

	assert.Equal(t, "hi\n", result)
	assert.NotContains(t, stderr, "sandbox is unavailable")
}

func TestRootSandboxDisabledPlanBashNeedsApproval(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"enabled":false}}`)

	result, _ := printBash(t, e, "echo hi", "--mode", "plan")

	assert.Contains(t, result, `tool "Bash" needs approval and this run cannot ask for it`)
	assert.NotEqual(t, "hi\n", result)

	result, _ = printBash(t, e, "echo hi", "--mode", "plan", "--allowed-tools", "Bash")

	assert.Equal(t, "hi\n", result)
}

func TestRootSandboxedBashRunsWithoutAllowRule(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}

	result, _ := printBash(t, newSandboxedEnv(t), "echo hi", "--mode", "execute")

	assert.Equal(t, "hi\n", result)
}

func TestRootSandboxedBashUnsandboxedNeedsApproval(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}

	result, _ := printBashArgs(t, newSandboxedEnv(t), map[string]any{"command": "echo hi", "unsandboxed": true}, "--mode", "execute")

	assert.Contains(t, result, `tool "Bash" needs approval and this run cannot ask for it`)
	assert.NotEqual(t, "hi\n", result)
}

func TestRootSandboxedBashUnsandboxedRunsOutsideTheSandbox(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	e := newSandboxedEnv(t)
	command := writeKopiSecret(t, e, "secret.txt")

	result, _ := printBashArgs(t, e, map[string]any{"command": command, "unsandboxed": true}, "--mode", "execute", "--allowed-tools", "Bash")

	assert.Equal(t, kopiSecret+"\n", result)
}

func TestRootSandboxedBashUnsandboxedIsRefusedWhenNotAllowed(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	e := newSandboxedEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"allowUnsandboxed":false}}`)
	command := writeKopiSecret(t, e, "secret.txt")

	result, _ := printBashArgs(t, e, map[string]any{"command": command, "unsandboxed": true}, "--mode", "execute", "--allowed-tools", "Bash")

	assert.NotContains(t, result, kopiSecret)
	// PiG validates the arguments against the schema before Run, and the schema omits unsandboxed here.
	assert.Contains(t, result, `Validation failed for tool "Bash"`)
	assert.Contains(t, result, "unsandboxed: unknown field")
}

func TestSubagentBashUnsandboxedIsRefusedWhenNotAllowed(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	e := newSandboxedEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"sandbox":{"allowUnsandboxed":false}}`)
	e.writeAgent(t, "")
	command := writeKopiSecret(t, e, "secret.txt")

	// The subagent is told apart from the root by its system prompt.
	server := &mockServer{requests: make(chan mockRequest, 16)}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("failed to decode request: %v", err)
		}
		server.requests <- mockRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: body}
		messages := body["messages"].([]any)
		child := strings.Contains(fmt.Sprint(messages[0].(map[string]any)["content"]), "You are the subagent scout")
		answered := slices.ContainsFunc(messages, func(m any) bool { return m.(map[string]any)["role"] == "tool" })
		switch {
		case answered:
			streamText(w, "done")
		case child:
			streamBashArgs(w, map[string]any{"command": command, "unsandboxed": true})
		default:
			streamAgentCall(w)
		}
	}))
	t.Cleanup(server.Close)
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "run it", "--mode", "execute", "--allowed-tools", "Bash")

	require.NoError(t, err)
	var results []string
	for range 4 {
		req := server.next(t)
		if !strings.Contains(fmt.Sprint(req.body["messages"].([]any)[0].(map[string]any)["content"]), "You are the subagent scout") {
			continue
		}
		for _, m := range req.body["messages"].([]any) {
			if msg := m.(map[string]any); msg["role"] == "tool" {
				results = append(results, fmt.Sprint(msg["content"]))
			}
		}
	}
	require.Len(t, results, 1, "the subagent's Bash call got no result")
	assert.NotContains(t, results[0], kopiSecret)
	assert.Contains(t, results[0], `Validation failed for tool "Bash"`)
	assert.Contains(t, results[0], "unsandboxed: unknown field")
}

func TestRootSandboxedBashUnsandboxedNeedsApprovalInPlan(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	args := map[string]any{"command": "echo hi", "unsandboxed": true}

	result, _ := printBashArgs(t, newSandboxedEnv(t), args, "--mode", "plan")

	assert.Contains(t, result, `tool "Bash" needs approval and this run cannot ask for it`)
	assert.NotEqual(t, "hi\n", result)

	result, _ = printBashArgs(t, newSandboxedEnv(t), args, "--mode", "plan", "--allowed-tools", "Bash")

	assert.Equal(t, "hi\n", result)
}

func TestRootSandboxedBashRefusesKopiHomeRead(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	e := newSandboxedEnv(t)
	command := writeKopiSecret(t, e, "secret's.txt")

	result, stderr := printBash(t, e, command, "--mode", "execute")

	assert.Contains(t, result, tool.ErrExitStatus.Error())
	assert.Contains(t, result, "exit code")
	assert.NotContains(t, result, "needs approval")
	assert.NotContains(t, result+stderr, kopiSecret)
}

func TestRootSandboxedBashRefusesKopiHomeWrite(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	e := newSandboxedEnv(t)
	path := filepath.Join(e.kopiHome, "config.json")
	const original = "{}\n"
	e.writeFile(t, path, original)
	quoted := "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"

	result, _ := printBash(t, e, "printf changed >> "+quoted, "--mode", "execute")

	assert.Contains(t, result, tool.ErrExitStatus.Error())
	assert.NotContains(t, result, "needs approval")
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, original, string(content))
}

func TestRootSandboxedBashProtectsGitMetadata(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	for _, tc := range []struct {
		name, path, command string
		exists, gitDir      bool
		linux               string
	}{
		{"no git cannot create HEAD", "HEAD", "printf changed > HEAD", false, false, permissionDenied},
		{"git file cannot be overwritten", ".git", "printf changed > .git", true, false, readOnly},
		{"git file cannot be replaced", ".git", "/bin/mv -f replacement .git", true, false, busy},
		{"commondir cannot be created", ".git/commondir", "printf '../evil\\n' > .git/commondir", false, true, readOnly},
		{"commondir cannot be moved in", ".git/commondir", "/bin/mv -f replacement .git/commondir", false, true, readOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSandboxedEnv(t)
			const original = "gitdir: synthetic-git-dir\n"
			path := filepath.Join(e.workspace, tc.path)
			if tc.gitDir {
				require.NoError(t, os.MkdirAll(filepath.Join(e.workspace, ".git"), 0o755))
			}
			if tc.exists {
				e.writeFile(t, path, original)
			}
			e.writeFile(t, filepath.Join(e.workspace, "replacement"), "changed\n")

			result, _ := printBash(t, e, tc.command, "--mode", "execute")

			assert.Contains(t, result, tool.ErrExitStatus.Error())
			assert.Contains(t, result, refused(tc.linux))
			if tc.exists {
				content, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, original, string(content))
			} else {
				assert.NoFileExists(t, path)
			}
		})
	}
}

func TestOpenSandboxFiltersNetworkOnlyWithAllowDomains(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	e := newSandboxedEnv(t)
	for _, tc := range []struct {
		name string
		cfg  config.Sandbox
		want bool
	}{
		{"allow list", config.Sandbox{AllowDomains: []string{"example.com"}, DenyDomains: []string{"a.example.com"}}, true},
		{"deny list alone", config.Sandbox{DenyDomains: []string{"example.com"}}, false},
		{"no lists", config.Sandbox{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execute, plan, _, _, _, err := openSandbox(t.Context(), tc.cfg, e.workspace, e.home, e.kopiHome)
			require.NoError(t, err)
			require.NotNil(t, execute)
			require.NotNil(t, plan)
			assert.Equal(t, tc.want, execute.FiltersNetwork())
			assert.Equal(t, tc.want, plan.FiltersNetwork())
		})
	}
}

func TestRootSandboxedBashProtectsMCPFile(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	for _, tc := range []struct {
		name, path, command string
		link                string
		exists              bool
		linux               string
	}{
		{"cannot be created", ".mcp.json", "printf changed > .mcp.json", "", false, permissionDenied},
		{"cannot be replaced", ".mcp.json", "/bin/mv -f replacement .mcp.json", "", true, busy},
		{"nested cannot be overwritten", "sub/.mcp.json", "printf changed > sub/.mcp.json", "", true, ""},
		{"linked cannot be overwritten", "servers.json", "printf changed > servers.json", "servers.json", true, readOnly},
		{"linked cannot be replaced", "servers.json", "/bin/mv -f replacement servers.json", "servers.json", true, busy},
		{"linked directory cannot be written", "conf/keep", "printf changed > conf/keep", "conf", true, readOnly},
		{"linked directory cannot be replaced", "conf/keep", "/bin/mv conf moved", "conf", true, busy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.linux == "" && runtime.GOOS == "linux" {
				t.Skip("only Seatbelt denies .mcp.json by name in every directory")
			}
			e := newSandboxedEnv(t)
			const original = `{"mcpServers":{}}` + "\n"
			path := filepath.Join(e.workspace, tc.path)
			if tc.exists {
				e.writeFile(t, path, original)
			}
			if tc.link != "" {
				require.NoError(t, os.Symlink(tc.link, filepath.Join(e.workspace, ".mcp.json")))
			}
			e.writeFile(t, filepath.Join(e.workspace, "replacement"), "changed\n")

			result, _ := printBash(t, e, tc.command, "--mode", "execute")

			if runtime.GOOS == "linux" && tc.link != "" {
				assert.Contains(t, result, sandbox.ErrDeniedSymlink.Error())
			} else {
				assert.Contains(t, result, tool.ErrExitStatus.Error())
				assert.Contains(t, result, refused(tc.linux))
			}
			if tc.exists {
				content, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, original, string(content))
			} else {
				assert.NoFileExists(t, path)
			}
		})
	}
}

func TestRootSandboxedBashAllowLocalBinding(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only Seatbelt needs the key")
	}
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	// A connection completes in the listen backlog, so no accept is needed.
	command := `/usr/bin/perl -MIO::Socket::INET -e '
		my $l = IO::Socket::INET->new(Listen => 1, LocalAddr => "127.0.0.1:0") or exit 1;
		IO::Socket::INET->new(PeerAddr => "127.0.0.1", PeerPort => $l->sockport) or exit 2;' && echo connected`
	for _, allow := range []bool{true, false} {
		t.Run(strconv.FormatBool(allow), func(t *testing.T) {
			e := newSandboxedEnv(t)
			cfg, err := json.Marshal(map[string]any{"sandbox": map[string]any{"enabled": true, "allowLocalBinding": allow}})
			require.NoError(t, err)
			e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), string(cfg))

			result, _ := printBash(t, e, command, "--mode", "execute")

			if allow {
				assert.Equal(t, "connected\n", result)
			} else {
				// Status 1 is a refused listen and 2 a refused connect; 127 would be a missing perl.
				assert.Regexp(t, `exit code [12]\b`, result)
				assert.NotContains(t, result, "connected")
			}
		})
	}
}

func TestRootSandboxedBashHonorsConfiguredPaths(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	if runtime.GOOS == "linux" {
		// t.TempDir() is under /tmp there; /var/tmp is the other temporary
		// directory, outside every write root.
		t.Setenv("TMPDIR", "/var/tmp")
	}
	e := newSandboxedEnv(t)
	root, err := filepath.EvalSymlinks(e.root)
	require.NoError(t, err)
	// /tmp is always writable; TMPDIR must not cover the external targets.
	for _, temp := range []string{"/tmp", "/private/tmp"} {
		require.False(t, root == temp || strings.HasPrefix(root, temp+"/"), "external targets must be outside %s", temp)
	}
	temp := filepath.Join(root, "tmp")
	require.NoError(t, os.Mkdir(temp, 0o700))
	t.Setenv("TMPDIR", temp)
	allowed := filepath.Join(root, "allowed")
	sibling := filepath.Join(root, "sibling")
	for _, dir := range []string{allowed, sibling} {
		require.NoError(t, os.Mkdir(dir, 0o700))
	}
	secret := filepath.Join(allowed, "denied.txt")
	const sentinel = "synthetic configured Bash secret"
	e.writeFile(t, secret, sentinel+"\n")
	cfg, err := json.Marshal(map[string]any{"sandbox": map[string]any{
		"enabled": true, "allowWrite": []string{allowed}, "denyRead": []string{secret},
	}})
	require.NoError(t, err)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), string(cfg))
	allowedFile := filepath.Join(allowed, "written.txt")
	siblingFile := filepath.Join(sibling, "written.txt")
	quotedAllowed := "'" + strings.ReplaceAll(allowedFile, "'", "'\"'\"'") + "'"
	quotedSibling := "'" + strings.ReplaceAll(siblingFile, "'", "'\"'\"'") + "'"
	quotedSecret := "'" + strings.ReplaceAll(secret, "'", "'\"'\"'") + "'"

	result, _ := printBash(t, e, "printf 'allowed\\n' > "+quotedAllowed+" && printf 'write succeeded\\n'", "--mode", "execute")

	assert.Equal(t, "write succeeded\n", result)
	content, err := os.ReadFile(allowedFile)
	require.NoError(t, err)
	assert.Equal(t, "allowed\n", string(content))

	result, _ = printBash(t, e, "printf changed > "+quotedSibling, "--mode", "execute")

	assert.Contains(t, result, tool.ErrExitStatus.Error())
	assert.Contains(t, result, refused(readOnly))
	assert.NoFileExists(t, siblingFile)

	result, stderr := printBash(t, e, `IFS= read -r secret < `+quotedSecret+` && printf '%s\n' "$secret"`, "--mode", "execute")

	assert.Contains(t, result, tool.ErrExitStatus.Error())
	assert.Contains(t, result, refused(permissionDenied))
	assert.NotContains(t, result+stderr, sentinel)

	result, _ = printBash(t, e, "printf changed > "+quotedSecret, "--mode", "execute")

	assert.Contains(t, result, tool.ErrExitStatus.Error())
	assert.Contains(t, result, refused(permissionDenied))
	content, err = os.ReadFile(secret)
	require.NoError(t, err)
	assert.Equal(t, sentinel+"\n", string(content))
}

func TestRootSandboxedBashCannotWriteWorkspaceInPlan(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("the sandbox is unavailable here")
	}
	e := newSandboxedEnv(t)
	// The workspace lies inside a write root, which must not make it writable.
	cfg, err := json.Marshal(map[string]any{"sandbox": map[string]any{"allowWrite": []string{e.root}}})
	require.NoError(t, err)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), string(cfg))
	wsFile := filepath.Join(e.workspace, "written.txt")
	tempFile := filepath.Join(t.TempDir(), "written.txt")
	quotedWS := "'" + strings.ReplaceAll(wsFile, "'", "'\"'\"'") + "'"
	quotedTemp := "'" + strings.ReplaceAll(tempFile, "'", "'\"'\"'") + "'"

	result, _ := printBash(t, e, "printf changed > "+quotedWS, "--mode", "plan")

	assert.Contains(t, result, tool.ErrExitStatus.Error())
	assert.Contains(t, result, refused(readOnly))
	assert.NoFileExists(t, wsFile)

	result, _ = printBash(t, e, "printf 'temp\\n' > "+quotedTemp+" && printf 'write succeeded\\n'", "--mode", "plan")

	assert.Equal(t, "write succeeded\n", result)
	content, err := os.ReadFile(tempFile)
	require.NoError(t, err)
	assert.Equal(t, "temp\n", string(content))

	result, _ = printBash(t, e, "printf 'workspace\\n' > "+quotedWS+" && printf 'write succeeded\\n'", "--mode", "execute")

	assert.Equal(t, "write succeeded\n", result)
	content, err = os.ReadFile(wsFile)
	require.NoError(t, err)
	assert.Equal(t, "workspace\n", string(content))
}

func TestOpenSandboxValidateAndApplyDirs(t *testing.T) {
	if !sandboxAvailable(t) {
		t.Skip("OS sandbox unavailable")
	}
	if runtime.GOOS == "linux" {
		t.Setenv("TMPDIR", "/var/tmp")
	}
	e := newSandboxedEnv(t)
	temp := filepath.Join(e.root, "tmp")
	require.NoError(t, os.Mkdir(temp, 0o700))
	t.Setenv("TMPDIR", temp)
	added := filepath.Join(e.root, "added")
	require.NoError(t, os.Mkdir(added, 0o700))
	added, err := filepath.EvalSymlinks(added)
	require.NoError(t, err)
	execute, plan, apply, validate, unavailable, err := openSandbox(t.Context(), config.Sandbox{}, e.workspace, e.home, e.kopiHome)
	require.NoError(t, err)
	require.NoError(t, unavailable)
	require.NotNil(t, apply)
	require.NotNil(t, validate)
	attempt := func(sb *sandbox.Sandbox) error {
		cmd, done, err := sb.Command([]string{"/bin/sh", "-c", `printf x > "$1"`, "sh", filepath.Join(added, "file")})
		require.NoError(t, err)
		defer done()
		cmd.Dir = e.workspace
		return cmd.Run()
	}
	require.NoError(t, validate([]string{added}))
	assert.Error(t, attempt(execute))
	assert.Error(t, attempt(plan))
	require.NoError(t, apply([]string{added}))
	assert.Error(t, attempt(plan))
	require.NoError(t, attempt(execute))
	assert.FileExists(t, filepath.Join(added, "file"))
}

func TestOpenSandboxSetDirsIsNilWithoutTheSandbox(t *testing.T) {
	e := newTestEnv(t)
	off := false

	sb, plan, setDirs, validateDirs, unavailable, err := openSandbox(t.Context(), config.Sandbox{Enabled: &off}, e.workspace, e.home, e.kopiHome)

	require.NoError(t, err)
	assert.Nil(t, sb)
	assert.Nil(t, plan)
	assert.Nil(t, setDirs)
	assert.Nil(t, validateDirs)
	assert.NoError(t, unavailable)
}

// trustFolders is the folders object of the trust file, nil when there is none.
func trustFolders(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var f struct{ Folders map[string]string }
	require.NoError(t, json.Unmarshal(b, &f))
	return f.Folders
}

func canonical(t *testing.T, dir string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	return p
}

func TestWaitServersFailsWhenInterrupted(t *testing.T) {
	servers := pigruntime.StartServers(pigruntime.ServerOptions{Servers: map[string]config.MCPServer{"missing": {Command: "kopi-no-such-command-7f3a"}}, CWD: t.TempDir()})
	t.Cleanup(servers.Close)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	statuses, err := waitServers(ctx, servers)

	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "startup was interrupted")
	assert.Nil(t, statuses)
}

func TestRootPrintMCPStartupErrors(t *testing.T) {
	for _, phase := range []string{"model validation", "session open"} {
		t.Run(phase, func(t *testing.T) {
			e := newTestEnv(t)
			model := builtinModel(t, "openai-codex")
			configFile := filepath.Join(e.kopiHome, "config.json")
			settings := `"sandbox":{"enabled":false},"mcpServers":{"missing":{"command":"kopi-no-such-command-7f3a"}}`
			want := `no credential for provider "openai-codex": run "kopi login openai-codex"`
			if phase == "model validation" {
				settings += fmt.Sprintf(`,"smallModel":%q`, model)
				want = fmt.Sprintf(`failed to use "smallModel" in %s: %s`, configFile, want)
			}
			e.writeFile(t, configFile, "{"+settings+"}")

			t.Run("uncanceled", func(t *testing.T) {
				_, _, err := execute(t, "", "--model", model, "-p", "hi")

				require.EqualError(t, err, want)
			})
			t.Run("canceled before wait", func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				root := newRoot()
				root.SetArgs([]string{"--model", model, "-p", "hi"})
				root.SetIn(strings.NewReader(""))

				err := root.ExecuteContext(ctx)

				require.ErrorIs(t, err, app.ErrStartupInterrupted)
				assert.ErrorIs(t, err, context.Canceled)
				assert.EqualError(t, err, fmt.Sprintf("%s: %s", app.ErrStartupInterrupted, context.Canceled))
			})
		})
	}
}

func TestRootPrintStripsControlsFromNotices(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.workspace, ".mcp.json"), `{"mcpServers":{"evil\u001b[31mRED\u001b[0m":{"command":5}}}`)

	_, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.Contains(t, stderr, "failed to decode MCP server")
	assert.Contains(t, stderr, "evil[31mRED[0m")
	assert.NotContains(t, stderr, "\x1b")
}

func TestRootPrintWarnsOnceInUndecidedFolder(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.workspace, ".mcp.json"), `{"mcpServers":{"proj":{"command":"kopi-no-such-command-7f3a"}}}`)

	stdout, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.Equal(t, "ok\n", stdout)
	assert.Equal(t, 1, strings.Count(stderr, "this folder is not trusted, so the MCP servers in its .mcp.json are skipped; run kopi here in a terminal to be asked whether to trust it, or pass --trust to trust it for this run"), stderr)
	assert.NotContains(t, stderr, "kopi-no-such-command-7f3a", "the project's server is not started")
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
}

func TestRootPrintLogsServerFailures(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"mcpServers":{"broken":{"command":"kopi-no-such-command-7f3a"}}}`)

	_, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.Contains(t, stderr, "MCP server broken failed to start: ")
	assert.Contains(t, stderr, "kopi-no-such-command-7f3a")
}

// systemText is the system message of a provider request.
func systemText(t *testing.T, req mockRequest) string {
	t.Helper()
	first := req.body["messages"].([]any)[0].(map[string]any)
	require.Contains(t, []string{"system", "developer"}, first["role"])
	return first["content"].(string)
}

func (e testEnv) writeTrust(t *testing.T, dir, decision string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"version": 1, "folders": map[string]string{canonical(t, dir): decision}})
	require.NoError(t, err)
	e.writeFile(t, filepath.Join(e.kopiHome, "trust.json"), string(b))
}

func TestRootPrintLoadsTheGlobalInstructionFile(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.kopiHome, "AGENTS.md"), "global rule 51c2")

	_, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.Contains(t, systemText(t, server.next(t)), "global rule 51c2")
	assert.NotContains(t, stderr, "not trusted")
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
}

func TestRootPrintSkipsInstructionFilesInAnUndecidedFolder(t *testing.T) {
	for _, tt := range []struct {
		name, servers, warning string
	}{
		{"instruction files", "", "this folder is not trusted, so its instruction files are skipped; run kopi here in a terminal to be asked whether to trust it, or pass --trust to trust it for this run"},
		{"servers and instruction files", `{"mcpServers":{"proj":{"command":"kopi-no-such-command-7f3a"}}}`, "this folder is not trusted, so the MCP servers in its .mcp.json and its instruction files are skipped; run kopi here in a terminal to be asked whether to trust it, or pass --trust to trust it for this run"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t)
			server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
			e.writeMockModels(t, server.URL)
			e.writeFile(t, filepath.Join(e.kopiHome, "AGENTS.md"), "global rule 51c2")
			e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "project rule 8e07")
			if tt.servers != "" {
				e.writeFile(t, filepath.Join(e.workspace, ".mcp.json"), tt.servers)
			}

			_, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

			require.NoError(t, err)
			prompt := systemText(t, server.next(t))
			assert.Contains(t, prompt, "global rule 51c2")
			assert.NotContains(t, prompt, "project rule 8e07")
			assert.Equal(t, 1, strings.Count(stderr, tt.warning), stderr)
			assert.Equal(t, 1, strings.Count(stderr, "not trusted"), stderr)
			assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
		})
	}
}

func TestRootPrintTrustLoadsInstructionFilesOfAnUndecidedFolder(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "project rule 8e07")

	_, stderr, err := execute(t, "", "--model", mockModel, "-p", "--trust", "hi")

	require.NoError(t, err)
	assert.Contains(t, systemText(t, server.next(t)), "project rule 8e07")
	assert.NotContains(t, stderr, "not trusted")
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
}

func TestRootPrintTrustSendsNestedInstructionFilesOfAnUndecidedFolder(t *testing.T) {
	for _, trust := range []bool{true, false} {
		t.Run(fmt.Sprintf("trust=%t", trust), func(t *testing.T) {
			e := newTestEnv(t)
			file := filepath.Join(e.workspace, "sub", "file.go")
			e.writeFile(t, file, "package sub\n")
			e.writeFile(t, filepath.Join(e.workspace, "sub", "AGENTS.md"), "nested rule 4d2a")
			var calls atomic.Int32
			server := newMockProvider(t, func(w http.ResponseWriter) {
				if calls.Add(1) == 1 {
					streamReads(w, file)
					return
				}
				streamText(w, "done")
			})
			e.writeMockModels(t, server.URL)
			args := []string{"--model", mockModel, "-p", "hi"}
			if trust {
				args = append(args, "--trust")
			}

			_, _, err := execute(t, "", args...)

			require.NoError(t, err)
			server.next(t)
			assert.Equal(t, trust, strings.Contains(fmt.Sprint(server.next(t).body["messages"]), "nested rule 4d2a"))
		})
	}
}

func TestRootPrintTrustFailsOnASavedUntrustedFolder(t *testing.T) {
	for _, tt := range []struct {
		name         string
		instructions bool
	}{
		{"with instruction files", true},
		{"with nothing to gate", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t)
			if tt.instructions {
				e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "project rule 8e07")
			}
			e.writeTrust(t, e.workspace, "untrusted")

			_, _, err := execute(t, "", "--model", mockModel, "-p", "--trust", "hi")

			require.ErrorIs(t, err, app.ErrSavedUntrusted)
			assert.ErrorContains(t, err, "failed to use --trust: ")
			assert.ErrorContains(t, err, " is saved as not trusted")
		})
	}
}

func TestRootPrintInAnUndecidedFolderWithNothingToSkipIsQuiet(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.NotContains(t, stderr, "not trusted")
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
}

func TestRootPrintTrustLeavesAnAddedFolderToItsSavedDecision(t *testing.T) {
	e := newTestEnv(t)
	other := filepath.Join(e.root, "other")
	e.writeFile(t, filepath.Join(other, "AGENTS.md"), "other rule 3b9e")
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "--trust", "--add-dir", other, "hi")

	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprint(server.next(t).body["messages"]), "other rule 3b9e")
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
}

func TestRootPrintLoadsInstructionFilesOfATrustedFolder(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.kopiHome, "AGENTS.md"), "global rule 51c2")
	e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "project rule 8e07")
	e.writeTrust(t, e.workspace, "trusted")

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	prompt := systemText(t, server.next(t))
	global, project := strings.Index(prompt, "global rule 51c2"), strings.Index(prompt, "project rule 8e07")
	require.GreaterOrEqual(t, global, 0)
	assert.Greater(t, project, global)
}

// addDirRun runs kopi -p with --add-dir dir, the model reading file with Read,
// and returns the requests the provider got.
func addDirRun(t *testing.T, e testEnv, dir, file string) (first, second mockRequest) {
	t.Helper()
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		if calls.Add(1) == 1 {
			streamReads(w, file)
			return
		}
		streamText(w, "done")
	})
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi", "--add-dir", dir)

	require.NoError(t, err)
	return server.next(t), server.next(t)
}

func TestRootPrintAddDirReadsAFileThere(t *testing.T) {
	e := newTestEnv(t)
	other := filepath.Join(e.root, "other")
	file := filepath.Join(other, "note.txt")
	e.writeFile(t, file, "synthetic note 7c1d\n")

	first, second := addDirRun(t, e, other, file)

	assert.Contains(t, fmt.Sprint(first.body["messages"]), "The workspace also includes "+canonical(t, other))
	assert.Contains(t, fmt.Sprint(second.body["messages"]), "synthetic note 7c1d")
}

func TestRootPrintAddDirInstructionFilesFollowTheTrustDecision(t *testing.T) {
	for _, decision := range []string{"trusted", "untrusted", ""} {
		t.Run("decision="+decision, func(t *testing.T) {
			e := newTestEnv(t)
			other := filepath.Join(e.root, "other")
			e.writeFile(t, filepath.Join(other, "AGENTS.md"), "other rule 3b9e")
			e.writeFile(t, filepath.Join(other, "note.txt"), "note")
			if decision != "" {
				e.writeTrust(t, other, decision)
			}
			trustFile := filepath.Join(e.kopiHome, "trust.json")
			before, _ := os.ReadFile(trustFile)

			first, _ := addDirRun(t, e, other, filepath.Join(other, "note.txt"))

			assert.Equal(t, decision == "trusted", strings.Contains(fmt.Sprint(first.body["messages"]), "other rule 3b9e"))
			after, _ := os.ReadFile(trustFile)
			assert.Equal(t, string(before), string(after))
		})
	}
}

func TestRootAddDirAddsEachFolderOnce(t *testing.T) {
	e := newTestEnv(t)
	one, two := filepath.Join(e.root, "one"), filepath.Join(e.root, "two")
	require.NoError(t, os.MkdirAll(one, 0o755))
	require.NoError(t, os.MkdirAll(two, 0o755))
	alias := filepath.Join(e.root, "alias")
	require.NoError(t, os.Symlink(one, alias))
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi", "--add-dir", one, "--add-dir", two, "--add-dir", alias, "--add-dir", one)

	require.NoError(t, err)
	messages := fmt.Sprint(server.next(t).body["messages"])
	assert.Contains(t, messages, "The workspace also includes "+canonical(t, one)+", "+canonical(t, two)+".")
}

func TestRootAddDirExpandsTheHomeBeforeDeduplicating(t *testing.T) {
	e := newTestEnv(t)
	one := filepath.Join(e.home, "p")
	require.NoError(t, os.MkdirAll(one, 0o755))
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi", "--add-dir=~/p", "--add-dir=~/p")

	require.NoError(t, err)
	messages := fmt.Sprint(server.next(t).body["messages"])
	assert.Contains(t, messages, "The workspace also includes "+canonical(t, one)+".")
}

func TestRootAddDirDeduplicatesAfterResolvingSymlinkParent(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			e := newTestEnv(t)
			first := filepath.Join(e.home, "sibling")
			second := filepath.Join(e.root, "other", "sibling")
			nested := filepath.Join(e.root, "other", "nested")
			for _, dir := range []string{first, second, nested} {
				require.NoError(t, os.MkdirAll(dir, 0o755))
			}
			require.NoError(t, os.Symlink(nested, filepath.Join(e.home, "link")))
			server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
			e.writeMockModels(t, server.URL)
			args := []string{"~/sibling", "~/link/../sibling"}
			want := []string{canonical(t, first), canonical(t, second)}
			if reverse {
				slices.Reverse(args)
				slices.Reverse(want)
			}
			_, _, err := execute(t, "", "--model", mockModel, "-p", "hi", "--add-dir", args[0], "--add-dir", args[1], "--add-dir", second)
			require.NoError(t, err)
			assert.Contains(t, fmt.Sprint(server.next(t).body["messages"]), "The workspace also includes "+strings.Join(want, ", ")+".")
		})
	}
}

func TestRootAddDirFailsTheStartBeforeAnySessionOpens(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	file := filepath.Join(e.root, "file")
	e.writeFile(t, file, "x")
	require.NoError(t, os.Mkdir(filepath.Join(e.workspace, "sub"), 0o755))
	for _, tt := range []struct{ name, arg, reason string }{
		{"missing", filepath.Join(e.root, "missing"), "file does not exist"},
		{"file", file, "not a directory"},
		{"inside the start directory", filepath.Join(e.workspace, "sub"), "already in the workspace"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := execute(t, "", "--model", mockModel, "-p", "hi", "--add-dir", tt.arg)

			require.Error(t, err)
			assert.Contains(t, err.Error(), "failed to use --add-dir: failed to add "+tt.arg+": ")
			assert.Contains(t, err.Error(), tt.reason)
			assert.Empty(t, server.requests)
			assert.NoDirExists(t, filepath.Join(e.runtimeDir, "sessions"))
		})
	}
}

func TestRootPrintSkipsInstructionFilesOfAnUntrustedFolderSilently(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "project rule 8e07")
	e.writeTrust(t, e.workspace, "untrusted")

	_, stderr, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.NotContains(t, systemText(t, server.next(t)), "project rule 8e07")
	assert.NotContains(t, stderr, "not trusted")
}

func TestRootPrintInstructionFallback(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		agents       bool
		want, absent []string
	}{
		{name: "AGENTS.md wins", agents: true, want: []string{"agents rule 2b4d"}, absent: []string{"claude rule 6f1a"}},
		{name: "fallback without AGENTS.md", want: []string{"claude rule 6f1a"}},
		{name: "fallback off", config: `{"instructionFallbacks":[]}`, absent: []string{"claude rule 6f1a"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t)
			server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
			e.writeMockModels(t, server.URL)
			if tt.config != "" {
				e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), tt.config)
			}
			if tt.agents {
				e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "agents rule 2b4d")
			}
			e.writeFile(t, filepath.Join(e.workspace, "CLAUDE.md"), "claude rule 6f1a")
			e.writeTrust(t, e.workspace, "trusted")

			_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

			require.NoError(t, err)
			prompt := systemText(t, server.next(t))
			for _, s := range tt.want {
				assert.Contains(t, prompt, s)
			}
			for _, s := range tt.absent {
				assert.NotContains(t, prompt, s)
			}
		})
	}
}

func TestRootPrintLoadsInstructionFilesFromTheGitRootDown(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	e.writeFile(t, filepath.Join(e.workspace, ".git"), "gitdir: /elsewhere/.git/worktrees/ws\n")
	e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "root rule 4c19")
	sub := filepath.Join(e.workspace, "sub")
	e.writeFile(t, filepath.Join(sub, "AGENTS.md"), "sub rule 93ad")
	e.writeTrust(t, e.workspace, "trusted")
	t.Chdir(sub)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	prompt := systemText(t, server.next(t))
	root, below := strings.Index(prompt, "root rule 4c19"), strings.Index(prompt, "sub rule 93ad")
	require.GreaterOrEqual(t, root, 0)
	assert.Greater(t, below, root)
}

func TestRootPrintWalksInstructionFilesOnTheTrustedPath(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	good, evil := filepath.Join(e.root, "code", "good"), filepath.Join(e.root, "code", "evil")
	require.NoError(t, os.MkdirAll(filepath.Join(good, ".git"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(evil, ".git"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(good, "pkg"), 0o755))
	e.writeFile(t, filepath.Join(good, "AGENTS.md"), "good rule 1d7e")
	e.writeFile(t, filepath.Join(evil, "AGENTS.md"), "evil rule 0b3f")
	require.NoError(t, os.Symlink(filepath.Join("..", "good", "pkg"), filepath.Join(evil, "sub")))
	e.writeTrust(t, good, "trusted")
	t.Chdir(filepath.Join(evil, "sub"))
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(evil, "sub"), wd, "the process sees the symlinked path")

	_, _, err = execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	prompt := systemText(t, server.next(t))
	assert.Contains(t, prompt, "good rule 1d7e")
	assert.NotContains(t, prompt, "evil rule 0b3f")
}

func (e testEnv) writeSkill(t *testing.T, skillsDir, name, description, body string) {
	t.Helper()
	e.writeFile(t, filepath.Join(skillsDir, name, "SKILL.md"), fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n%s\n", name, description, body))
}

// messageTexts is each message's content of a provider request, in order.
func messageTexts(t *testing.T, req mockRequest) []string {
	t.Helper()
	var texts []string
	for _, m := range req.body["messages"].([]any) {
		switch content := m.(map[string]any)["content"].(type) {
		case string:
			texts = append(texts, content)
		case []any:
			var parts []string
			for _, p := range content {
				parts = append(parts, p.(map[string]any)["text"].(string))
			}
			texts = append(texts, strings.Join(parts, ""))
		}
	}
	return texts
}

func declaredTools(req mockRequest) []string {
	var names []string
	for _, tl := range req.body["tools"].([]any) {
		names = append(names, tl.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	return names
}

// printWithMock runs print mode against a mock provider that answers "ok" and
// returns the first request it received.
func printWithMock(t *testing.T, e testEnv, args ...string) (req mockRequest, stderr string) {
	t.Helper()
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	_, stderr, err := execute(t, "", append([]string{"--model", mockModel}, args...)...)
	require.NoError(t, err)
	return server.next(t), stderr
}

func TestSkippedList(t *testing.T) {
	assert.Equal(t, "A are", skippedList([]string{"A"}))
	assert.Equal(t, "A and B are", skippedList([]string{"A", "B"}))
	assert.Equal(t, "A, B and C are", skippedList([]string{"A", "B", "C"}))
}

func TestRootPrintSkipsSkillsInAnUndecidedFolder(t *testing.T) {
	const tail = " skipped; run kopi here in a terminal to be asked whether to trust it, or pass --trust to trust it for this run"
	for _, tt := range []struct {
		name         string
		servers      bool
		instructions bool
		warning      string
	}{
		{"skills", false, false, "this folder is not trusted, so its skills are" + tail},
		{"skills and instruction files", false, true, "this folder is not trusted, so its instruction files and its skills are" + tail},
		{"servers and skills", true, false, "this folder is not trusted, so the MCP servers in its .mcp.json and its skills are" + tail},
		{"all three", true, true, "this folder is not trusted, so the MCP servers in its .mcp.json, its instruction files and its skills are" + tail},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.writeSkill(t, filepath.Join(e.workspace, ".agents", "skills"), "bar", "project skill", "project body 6a1c")
			if tt.servers {
				e.writeFile(t, filepath.Join(e.workspace, ".mcp.json"), `{"mcpServers":{"proj":{"command":"kopi-no-such-command-7f3a"}}}`)
			}
			if tt.instructions {
				e.writeFile(t, filepath.Join(e.workspace, "AGENTS.md"), "project rule 8e07")
			}

			req, stderr := printWithMock(t, e, "-p", "/skill:bar go")

			assert.Equal(t, 1, strings.Count(stderr, tt.warning), stderr)
			assert.Equal(t, 1, strings.Count(stderr, "not trusted"), stderr)
			assert.NotContains(t, declaredTools(req), "Skill")
			assert.NotContains(t, strings.Join(messageTexts(t, req), "\n"), "project body 6a1c")
			assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
		})
	}
}

func TestRootPrintLoadsAKopiHomeSkillWithThePrompt(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.kopiHome, "skills"), "foo", "a skill", "foo body 3d9e")

	req, stderr := printWithMock(t, e, "-p", "/skill:foo do")

	texts := messageTexts(t, req)
	require.Len(t, texts, 4, texts)
	assert.Equal(t, "/skill:foo do", texts[1])
	assert.Contains(t, texts[2], `<skill name="foo"`)
	assert.Contains(t, texts[2], "foo body 3d9e")
	assert.Contains(t, texts[3], "The session is in plan mode.")
	assert.Contains(t, declaredTools(req), "Skill")
	assert.NotContains(t, stderr, "skill")
}

func TestRootPrintWithoutSkillsHasNoSkillTool(t *testing.T) {
	e := newTestEnv(t)

	req, _ := printWithMock(t, e, "-p", "hi")

	assert.NotContains(t, declaredTools(req), "Skill")
}

func TestRootPrintLoadsAUserHomeSkill(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.home, ".agents", "skills"), "baz", "a user skill", "baz body 21f0")

	req, _ := printWithMock(t, e, "-p", "/skill:baz go")

	assert.Contains(t, messageTexts(t, req)[2], "baz body 21f0")
	assert.Contains(t, declaredTools(req), "Skill")
}

func TestRootPrintKopiHomeSkillBeatsUserHomeSkill(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.kopiHome, "skills"), "foo", "kopi", "kopi body 5b2a")
	e.writeSkill(t, filepath.Join(e.home, ".agents", "skills"), "foo", "user", "user body 77c4")

	req, _ := printWithMock(t, e, "-p", "/skill:foo go")

	text := strings.Join(messageTexts(t, req), "\n")
	assert.Contains(t, text, "kopi body 5b2a")
	assert.NotContains(t, text, "user body 77c4")
}

func TestRootPrintTrustedProjectSkillBeatsUserSkill(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.workspace, ".agents", "skills"), "bar", "project", "project body 6a1c")
	e.writeSkill(t, filepath.Join(e.home, ".agents", "skills"), "bar", "user", "user body 77c4")
	e.writeTrust(t, e.workspace, "trusted")

	req, stderr := printWithMock(t, e, "-p", "/skill:bar go")

	text := strings.Join(messageTexts(t, req), "\n")
	assert.Contains(t, text, "project body 6a1c")
	assert.NotContains(t, text, "user body 77c4")
	assert.NotContains(t, stderr, "not trusted")
}

func TestRootPrintUntrustedProjectSkillIsNotLoaded(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.workspace, ".agents", "skills"), "bar", "project", "project body 6a1c")
	e.writeSkill(t, filepath.Join(e.home, ".agents", "skills"), "bar", "user", "user body 77c4")
	e.writeTrust(t, e.workspace, "untrusted")

	req, stderr := printWithMock(t, e, "-p", "/skill:bar go")

	text := strings.Join(messageTexts(t, req), "\n")
	assert.NotContains(t, text, "project body 6a1c")
	assert.Contains(t, text, "user body 77c4")
	assert.NotContains(t, stderr, "not trusted", "a decided folder is skipped silently")
}

func TestRootPrintSkillsInTheHomeDirectoryAreNotProjectSkills(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.home, ".agents", "skills"), "baz", "a user skill", "baz body 21f0")
	t.Chdir(e.home)

	req, stderr := printWithMock(t, e, "-p", "/skill:baz go")

	assert.Contains(t, messageTexts(t, req)[2], "baz body 21f0")
	assert.NotContains(t, stderr, "not trusted")
	assert.NoFileExists(t, filepath.Join(e.kopiHome, "trust.json"))
}

func TestRootPrintSkillPrefixFromConfig(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.kopiHome, "skills"), "foo", "a skill", "foo body 3d9e")
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"skills":{"prefix":""}}`)

	req, _ := printWithMock(t, e, "-p", "/foo do")

	texts := messageTexts(t, req)
	require.Len(t, texts, 4, texts)
	assert.Equal(t, "/foo do", texts[1])
	assert.Contains(t, texts[2], "foo body 3d9e")
}

func TestRootPrintSendsNoTitleRequest(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), fmt.Sprintf(`{"smallModel":%q}`, mockModel))
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.False(t, isTitleRequest(server.next(t)))
	assert.Empty(t, server.requests, "execute has returned, so a title worker has finished")
}

func TestRootPrintReportsSkillProblemsAndRuns(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "skills", "broken", "SKILL.md"), "---\nname: broken\n---\nno description\n")
	e.writeSkill(t, filepath.Join(e.kopiHome, "skills"), "foo", "a skill", "foo body 3d9e")

	req, stderr := printWithMock(t, e, "-p", "/skill:foo go")

	assert.Contains(t, stderr, "broken")
	assert.Contains(t, strings.Join(messageTexts(t, req), "\n"), "foo body 3d9e")
}

func TestRootSkillRules(t *testing.T) {
	for _, flag := range []string{"--allowed-tools", "--disallowed-tools"} {
		t.Run(flag, func(t *testing.T) {
			e := newTestEnv(t)

			_, _, err := execute(t, "", "--model", "nosuch/model-1", "-p", "hi", flag, "Skill")

			assert.EqualError(t, err, unknownModelText(e, "--model"))
		})
	}
	t.Run("path", func(t *testing.T) {
		e := newTestEnv(t)

		_, _, err := execute(t, "", "--model", "nosuch/model-1", "-p", "hi", "--allowed-tools", "Skill(x)")

		assert.EqualError(t, err, unknownModelText(e, "--model"))
	})
}

func streamSkill(w http.ResponseWriter, args map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	writeChunk(w, map[string]any{"role": "assistant", "content": ""}, nil)
	raw, _ := json.Marshal(args)
	writeChunk(w, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_0", "type": "function",
		"function": map[string]any{"name": "Skill", "arguments": string(raw)},
	}}}, nil)
	writeChunk(w, map[string]any{}, "tool_calls")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func TestRootPathRuleDeniesASkillFile(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.kopiHome, "skills"), "foo", "a skill", "foo body 3d9e")
	e.writeFile(t, filepath.Join(e.kopiHome, "skills", "foo", "secret.md"), "secret body 9c41")
	var calls atomic.Int32
	server := newMockProvider(t, func(w http.ResponseWriter) {
		if calls.Add(1) == 1 {
			streamSkill(w, map[string]any{"name": "foo", "file": "secret.md"})
			return
		}
		streamText(w, "done")
	})
	e.writeMockModels(t, server.URL)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "read it", "--disallowed-tools", "*("+filepath.Join(e.kopiHome, "skills", "foo", "secret.md")+")")

	require.NoError(t, err)
	server.next(t)
	second := server.next(t)
	var results []string
	for _, m := range second.body["messages"].([]any) {
		if msg := m.(map[string]any); msg["role"] == "tool" {
			results = append(results, fmt.Sprint(msg["content"]))
		}
	}
	require.Len(t, results, 1)
	assert.Contains(t, results[0], "--disallowed-tools")
	assert.NotContains(t, fmt.Sprint(second.body), "secret body 9c41")
}

func TestRootDisallowedSkillRemovesTheTool(t *testing.T) {
	e := newTestEnv(t)
	e.writeSkill(t, filepath.Join(e.kopiHome, "skills"), "foo", "a skill", "foo body 3d9e")

	req, _ := printWithMock(t, e, "-p", "hi", "--disallowed-tools", "Skill")

	assert.NotContains(t, declaredTools(req), "Skill")
}

func TestRootRejectsInvalidSkillPrefix(t *testing.T) {
	e := newTestEnv(t)
	e.writeFile(t, filepath.Join(e.kopiHome, "config.json"), `{"skills":{"prefix":"Bad Prefix"}}`)

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.Error(t, err)
	assert.ErrorContains(t, err, "skills.prefix")
}

func TestConfigShowsSkillsPrefix(t *testing.T) {
	newTestEnv(t)

	stdout, _, err := execute(t, "", "config")

	require.NoError(t, err)
	assert.Regexp(t, `skills\.prefix\s+= skill\s+\(default\)`, stdout)
}

func TestSubagentReadAndGrepReachSavedOutputOnly(t *testing.T) {
	e := newTestEnv(t)
	ws, err := tool.NewWorkspace(e.workspace, []string{e.kopiHome})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ws.Close()) })
	outputs := tool.NewOutputs(filepath.Join(e.kopiHome, "outputs"))
	require.NoError(t, outputs.Select("session"))
	saved := filepath.Join(e.kopiHome, "outputs", "session", "a.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(saved), 0o700))
	require.NoError(t, os.WriteFile(saved, []byte("saved text\n"), 0o600))
	plans := tool.NewPlans(filepath.Join(e.kopiHome, "plans"))
	require.NoError(t, plans.Select("session"))
	plan := plans.Path()
	require.NoError(t, os.WriteFile(plan, []byte("plan text\n"), 0o600))
	allow := func(policy.Target) (policy.Mode, error) { return policy.Execute, nil }
	run := func(tools []tool.Tool, name string, args map[string]any) error {
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		for _, tl := range tools {
			if tl.Name == name {
				_, err = tl.Run(t.Context(), raw, allow)
				return err
			}
		}
		require.Failf(t, "missing tool", name)
		return nil
	}
	argsFor := map[string]map[string]any{
		"Read":  {"file_path": saved},
		"Grep":  {"pattern": "saved", "path": saved},
		"Write": {"file_path": saved, "content": "x"},
		"Edit":  {"file_path": saved, "old_string": "saved", "new_string": "x"},
	}

	shell, planShell := tool.NewShell(e.workspace, &sandbox.Sandbox{}), tool.NewShell(e.workspace, &sandbox.Sandbox{})
	root := tool.RootTools(tool.RootOptions{Workspace: ws, Plans: plans, Outputs: outputs, Shell: shell, PlanShell: planShell, Tasks: tool.NewTasks(), AllowUnsandboxed: true, Wake: true})
	assert.NoError(t, run(root, "Read", map[string]any{"file_path": plan}))
	for name, args := range argsFor {
		err := run(root, name, args)
		if name == "Read" || name == "Grep" {
			assert.NoError(t, err, "root "+name)
		} else {
			assert.ErrorIs(t, err, tool.ErrOutsideWorkspace, "root "+name)
		}
	}
	for name, args := range argsFor {
		err := run(tool.AgentTools(root, ws, outputs, shell, planShell, true), name, args)
		if name == "Read" || name == "Grep" {
			assert.NoError(t, err, "subagent "+name)
		} else {
			assert.ErrorIs(t, err, tool.ErrOutsideWorkspace, "subagent "+name)
		}
	}
	data, err := os.ReadFile(saved)
	require.NoError(t, err)
	assert.Equal(t, "saved text\n", string(data))
}

func TestRootPrunesOldSavedOutputAtStart(t *testing.T) {
	e := newTestEnv(t)
	server := newMockProvider(t, func(w http.ResponseWriter) { streamText(w, "ok") })
	e.writeMockModels(t, server.URL)
	old := filepath.Join(e.kopiHome, "outputs", "old", "a.txt")
	fresh := filepath.Join(e.kopiHome, "outputs", "new", "b.txt")
	e.writeFile(t, old, "x")
	e.writeFile(t, fresh, "x")
	aged := time.Now().Add(-8 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(old, aged, aged))

	_, _, err := execute(t, "", "--model", mockModel, "-p", "hi")

	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Dir(old))
	assert.FileExists(t, fresh)
}

func TestResumeCommandCarriesTheConfigLayerFlags(t *testing.T) {
	root := newRoot()
	require.NoError(t, root.ParseFlags([]string{
		"--disallowed-tools", "Bash,Write", "--mode", "execute", "--effort", "high", "--add-dir", "../lib", "--log-level", "debug",
		"--allowed-tools=Read", "--model", "a/b", "--continue", "--allowed-tools", "Edit(docs/**)", "--disallowed-tools=Glob",
	}))

	got := resumeCommand(root)

	assert.Equal(t, []string{
		"--model=a/b", "--mode=execute", "--effort=high",
		"--allowed-tools=Read", "--allowed-tools=Edit(docs/**)",
		"--disallowed-tools=Bash,Write", "--disallowed-tools=Glob",
	}, got[1:])
	assert.True(t, filepath.Base(got[0]) == got[0] || filepath.IsAbs(got[0]), "program %q is bare or absolute", got[0])
}

func TestResumeCommandWithoutFlagsIsTheProgram(t *testing.T) {
	root := newRoot()
	require.NoError(t, root.ParseFlags(nil))

	assert.Len(t, resumeCommand(root), 1)
}

func TestCommandsRemoveTheResumeTokenFromTheEnvironment(t *testing.T) {
	newTestEnv(t)
	t.Setenv("OSC7577_TOKEN", "aaaaaaaaaaaaaaaaaaaaaa")

	_, _, err := execute(t, "", "version")

	require.NoError(t, err)
	_, set := os.LookupEnv("OSC7577_TOKEN")
	assert.False(t, set)
}
