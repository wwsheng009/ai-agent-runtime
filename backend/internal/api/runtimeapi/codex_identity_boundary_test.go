package runtimeapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func identityBoundaryRuntime(t *testing.T, outputs ...string) (*llm.LLMRuntime, <-chan apiIdentityWire) {
	t.Helper()
	server, got := apiIdentityServer(t, 0, outputs...)
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "local", DefaultModel: "shared", DefaultTimeout: 5 * time.Second})
	registerAPIIdentityProvider(t, runtime, server.URL, "local", "full")
	return runtime, got
}

func requireNoBusinessIdentity(t *testing.T, request apiIdentityWire) {
	t.Helper()
	require.Empty(t, request.Client)
	for _, header := range []string{"Thread-Id", "X-Client-Request-Id", "X-Codex-Window-Id", "X-Codex-Turn-Metadata", "X-Codex-Parent-Thread-Id", "X-OpenAI-Subagent", "X-Codex-Turn-State"} {
		require.Empty(t, request.Header.Get(header), header)
	}
}

func TestCodexIdentityInternalWire(t *testing.T) {
	text := func(value string) string {
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		return `{"type":"message","role":"assistant","content":[{"type":"output_text","text":` + string(encoded) + `}]}`
	}
	runtime, got := identityBoundaryRuntime(t, "",
		text(`{"goal":"echo","steps":[{"id":"step","description":"echo","tool":"echo_tool"}]}`),
		text(`{"records":[],"ignored":[]}`))
	owner := llm.SessionForTurn("business", "active", nil, llm.SessionContext{})
	var state llm.CodexTurnState
	ctx := state.WithContext(llm.WithBusinessSession(t.Context(), owner))
	control := func(expected string) {
		t.Helper()
		_, err := runtime.Call(ctx, &llm.LLMRequest{Session: owner, Model: "shared", Messages: []types.Message{*types.NewUserMessage("control")}})
		require.NoError(t, err)
		require.Len(t, got, 1)
		request := <-got
		require.Equal(t, owner.TurnID, request.Client["turn_id"])
		require.Equal(t, expected, request.Header.Get("X-Codex-Turn-State"))
	}
	check := func(name string, err error) {
		t.Helper()
		require.NoError(t, err, name)
		require.Len(t, got, 1, name)
		wire := <-got
		t.Run(name, func(t *testing.T) {
			requireNoBusinessIdentity(t, wire)
		})
	}
	control("")
	_, err := agent.NewPlannerWithLLM(nil, runtime).CreatePlanWithLLM(ctx, "echo", (&testMCPManager{}).ListTools())
	check("planner", err)
	config := memoryruntime.Config{ExtractionModel: "shared", ConsolidationModel: "shared", DreamingModel: "shared", MaxSourceBytes: 4096}
	session := memoryruntime.SessionRef{ID: owner.ThreadID}
	_, err = (&memoryruntime.LLMExtractor{Runtime: runtime, Config: config}).Extract(ctx, session, memoryruntime.Transcript{
		Messages: []memoryruntime.TranscriptMessage{{ID: "message", Seq: 1, Role: "user", Content: "remember this"}},
	})
	check("extraction", err)
	_, err = (&memoryruntime.LLMWindowSummarizer{Runtime: runtime, Config: config}).SummarizeWindow(ctx, memoryruntime.WindowSummaryInput{
		Session: session, WindowID: "window", Digests: []memorystore.TurnDigest{{DigestSeq: 1, UserText: "remember this"}},
	})
	check("window", err)
	_, err = (&memoryruntime.LLMProjectSummarizer{Runtime: runtime, Config: config}).SummarizeProject(ctx, memoryruntime.ProjectSummaryInput{
		ProjectKey: "project", TokenBudget: 400, Records: []memorystore.Record{{ID: "record", Kind: "decision", Text: "remember this"}},
	})
	check("project", err)
	_, err = (&memoryruntime.LLMDreamAnalyzer{Runtime: runtime, Config: config}).AnalyzeDream(ctx, []memorystore.Episode{{ID: "first"}, {ID: "second"}})
	check("dream", err)
	_, err = runtimehost.NewLLMLeadPlanSession(runtime).Generate(ctx, team.LeadPlanSessionRequest{
		Adapter: team.LeadPlanAdapterLLM, RequestID: "plan", Prompt: "plan", Provider: "local", Model: "shared",
		Boundary:   team.LeadPlanSessionBoundary{PermissionMode: team.LeadPlanSessionPermissionModeNone},
		Provenance: team.LeadPlanProvenance{RequestID: "plan", Adapter: team.LeadPlanAdapterLLM, Provider: "local", Model: "shared", BaseRunVersion: 2, BaseSnapshotChecksum: "snapshot"},
	})
	check("lead-plan", err)
	_, err = runtimehost.NewLLMComposerSession(runtime).Generate(ctx, team.ComposerSessionRequest{
		Adapter: runtimehost.ComposerAdapterLLM, RequestID: "compose", LeadSessionID: owner.ThreadID, Prompt: "compose", Provider: "local", Model: "shared", ReasoningEffort: "medium",
		Boundary: team.ComposerSessionBoundary{PermissionMode: team.ComposerSessionPermissionModeNone},
	})
	check("composer", err)
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	t.Cleanup(handler.CloseRuntimeEventPersistence)
	t.Cleanup(handler.CloseSessionHub)
	handler.SetLLMRuntime(runtime)
	_, _, err = handler.summarizeApproval(ctx, owner.ThreadID, &chat.ApprovalRequest{ToolName: "echo_tool"})
	check("approval", err)
	control("first-state")
}

func TestCodexIdentityBusinessWire(t *testing.T) {
	owner := llm.SessionContext{ThreadID: "child", RootID: "root", ParentThreadID: "parent", TurnID: "active", Epoch: 4}
	for _, test := range []struct {
		name     string
		snapshot llm.SessionContext
	}{
		{"explicit", owner},
		{"standalone", llm.SessionContext{}},
		{"missing-turn", llm.SessionContext{ThreadID: "child"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const toolCall = `{"type":"function_call","name":"echo_tool","call_id":"call_echo","arguments":"{}","status":"completed"}`
			runtime, got := identityBoundaryRuntime(t, "", toolCall)
			var outer llm.CodexTurnState
			ctx := outer.WithContext(agent.WithTurnID(t.Context(), "ambient"))
			_, err := runtime.Call(ctx, &llm.LLMRequest{Model: "shared", Messages: []types.Message{*types.NewUserMessage("outer")}})
			require.NoError(t, err)
			require.Len(t, got, 1)
			<-got
			if test.snapshot.ThreadID != "" {
				ctx = llm.WithBusinessSession(ctx, test.snapshot)
			}
			legacy := map[string]any{"session_id": "child", "turn_id": "untrusted"}
			manager := &testMCPManager{}
			executor := skill.NewExecutor(skill.NewRegistry(manager), manager, runtime)
			executor.SetDefaultModel("shared")
			request := types.NewRequest("echo")
			request.Context = legacy
			request.Options = map[string]any{"tool_loop": true}
			result, err := executor.Execute(ctx, &skill.Skill{Name: "echo", SystemPrompt: "Use echo_tool"}, request)
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.Len(t, result.Observations, 1)
			require.Len(t, got, 2)
			first, second := <-got, <-got
			require.Contains(t, string(second.Input), "tool:echo_tool")
			orchestrator := agent.NewAgentWithLLM(&agent.Config{Model: "shared"}, nil, runtime)
			answer, err := orchestrator.Orchestrate(ctx, &agent.OrchestrationRequest{Mode: agent.OrchestrationLLMOnly, Prompt: "answer", Context: legacy})
			require.NoError(t, err)
			require.Equal(t, "ok", answer.LLMResponse.Content)
			require.Len(t, got, 1)
			for index, wire := range []apiIdentityWire{first, second, <-got} {
				if test.snapshot.TurnID == "" {
					requireNoBusinessIdentity(t, wire)
					continue
				}
				require.Equal(t, "child", wire.Header.Get("Thread-Id"))
				require.Equal(t, "root", wire.Client["session_id"])
				require.Equal(t, "active", wire.Client["turn_id"])
				require.Equal(t, "child:4", wire.Header.Get("X-Codex-Window-Id"))
				require.JSONEq(t, wire.Header.Get("X-Codex-Turn-Metadata"), wire.Client["x-codex-turn-metadata"])
				require.Equal(t, []string{"", "first-state", ""}[index], wire.Header.Get("X-Codex-Turn-State"))
			}
		})
	}
}
