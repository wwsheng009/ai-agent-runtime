package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/providerops"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCodexIdentityCLIDiagnosticsWire(t *testing.T) {
	type wire struct {
		Client   json.RawMessage `json:"client_metadata"`
		probe    string
		identity []string
	}
	got := make(chan wire, 12)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captured := wire{probe: request.Header.Get("X-Probe-Session")}
		for _, header := range []string{"Session-Id", "Thread-Id", "X-Client-Request-Id", "X-Codex-Window-Id", "X-Codex-Turn-Metadata", "X-Codex-Parent-Thread-Id", "X-OpenAI-Subagent", "X-Codex-Turn-State"} {
			if request.Header.Get(header) != "" {
				captured.identity = append(captured.identity, header)
			}
		}
		writer.Header().Set("Content-Type", "application/json")
		if request.Method == http.MethodGet {
			got <- captured
			io.WriteString(writer, `{"data":[{"id":"local-model"}]}`)
			return
		}
		if err := json.NewDecoder(request.Body).Decode(&captured); err != nil {
			t.Error(err)
		}
		got <- captured
		writer.Header().Set("X-Codex-Turn-State", "outer-state")
		io.WriteString(writer, `{"id":"resp_diag","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	t.Cleanup(server.Close)
	check := func(source string) string {
		t.Helper()
		require.Len(t, got, 1, source)
		captured := <-got
		require.Empty(t, captured.Client, source)
		require.Empty(t, captured.identity, source)
		return captured.probe
	}
	provider := agentconfig.Provider{Enabled: true, BaseURL: server.URL, Protocol: "codex", APIKey: "local-test-only", DefaultModel: "local-model", Codex: agentconfig.CodexConfig{IdentityMode: "full"}}
	config := &agentconfig.Config{}
	config.Providers.DefaultProvider = "local"
	config.Providers.Items = map[string]agentconfig.Provider{"local": provider}
	pipe, _, err := runPipeCommand(config, pipeCommandOptions{Prompt: "pipe", MaxTokens: 16})
	require.NoError(t, err)
	_, err = sendPipeRequest(pipe, "pipe", false)
	require.NoError(t, err)
	check("pipe")
	_, _, err = runTestCommand(config, "local", "", testCommandOptions{Message: "test", TimeoutSec: 5})
	require.NoError(t, err)
	check("test")
	for _, outputOnly := range []bool{false, true} {
		report, _, err := runContextCommand(config, "local", "", contextCommandOptions{Start: 16, End: 16, Step: 16, TimeoutSec: 5, MaxOutputOnly: outputOnly}, false)
		require.NoError(t, err)
		require.Empty(t, report.Error)
		check("context")
	}
	owner := llm.SessionForTurn(localApprovalExplainTestSessionID, "outer", nil, llm.SessionContext{})
	var turn llm.CodexTurnState
	ctx := turn.WithContext(llm.WithBusinessSession(t.Context(), owner))
	session, _ := newLocalApprovalExplainTestSession(t, server.URL, "approval")
	session.Provider = provider
	session.Model = provider.DefaultModel
	runtime, err := buildSharedChatAutoCompactRuntime(session)
	require.NoError(t, err)
	_, err = runtime.Call(ctx, &llm.LLMRequest{Model: session.Model, Session: owner, Messages: []types.Message{*types.NewUserMessage("control")}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Contains(t, (<-got).identity, "Thread-Id")
	_, err = explainApprovalLocally(ctx, session, "approval")
	require.NoError(t, err)
	check("approval")
	models, err := providerops.FetchModels(ctx, providerops.FetchModelsRequest{
		Config: config, Provider: provider, ProviderName: "local", LoginProtocol: "codex", ModelsPath: "/models", Timeout: 5 * time.Second,
	})
	require.NoError(t, err)
	require.Len(t, models.Models, 1)
	check("models")
	provider.Headers = map[string]string{"X-Probe-Session": "{session_id}"}
	previous := ""
	for _, model := range []string{"local-model", "other-model"} {
		matrix := providerops.ProbeMatrix(providerops.ProbeMatrixRequest{
			Context: ctx, Config: config, Provider: provider, Models: []string{model}, Protocols: []string{"codex"}, Timeout: 5 * time.Second,
		})
		require.Len(t, matrix, 1)
		require.Len(t, matrix[0].Probes, 1)
		require.Equal(t, http.StatusOK, matrix[0].Probes[0].HTTPStatus)
		probe := check("probe")
		require.True(t, strings.HasPrefix(probe, "aicli-probe-"))
		require.NotEqual(t, previous, probe)
		previous = probe
	}
}
