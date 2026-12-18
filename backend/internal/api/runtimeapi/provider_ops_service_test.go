package runtimeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

// TestRuntimeProviderOpsFetchModelsUsesSharedCore 是 runtime server 入口与
// aicli micro web client 共用同一套后端核心逻辑的端到端证明：这里不注入 fake
// service，而是让默认实现真正走 internal/providerops 去拉取 /v1/models。
func TestRuntimeProviderOpsFetchModelsUsesSharedCore(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"}]}`))
	}))
	defer server.Close()

	service := newRuntimeProviderOpsService(func() *agentconfig.Config { return nil })
	result, err := service.FetchModels(context.Background(), RuntimeProviderModelsRequest{
		Name:     "smoke",
		BaseURL:  server.URL,
		APIKey:   "sk-smoke",
		Protocol: "openai",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.ModelIDs)
	require.Contains(t, result.ModelIDs, "gpt-4o")
	require.Equal(t, server.URL+"/v1/models", result.Endpoint)
}

func TestRuntimeProviderOpsFetchModelsUsesActualProbesAsPrimary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpthelp/gpt-6-astra"},{"id":"gpthelp/gpt-6.1-sol"}]}`))
		case "/v1/chat/completions":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model"] == "gpthelp/gpt-6.1-sol" {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}]}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"model is not supported for this format"}}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"object":"response","id":"resp_1","output":[]}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"model is not supported for this format"}}`))
		}
	}))
	defer server.Close()

	service := newRuntimeProviderOpsService(func() *agentconfig.Config { return nil })
	result, err := service.FetchModels(context.Background(), RuntimeProviderModelsRequest{
		Name:     "probe-first",
		BaseURL:  server.URL,
		APIKey:   "sk-probe",
		Protocol: "openai",
	})
	require.NoError(t, err)
	require.NotNil(t, result.Classification)
	// gpt-6-astra 的模型卡推荐 codex，但实测不支持 openai；不能通过扫描卡片混入。
	require.Equal(t, []string{"gpthelp/gpt-6.1-sol"}, result.ModelIDs)
	require.Equal(t, "openai", result.RuntimeProtocol)
	groups := map[string][]string{}
	for _, group := range result.Classification.Groups {
		groups[group.ProviderTemplate] = group.Models
	}
	require.Equal(t, []string{"gpthelp/gpt-6.1-sol"}, groups["openai.chat"])
	require.Equal(t, []string{"gpthelp/gpt-6-astra", "gpthelp/gpt-6.1-sol"}, groups["codex.responses"])
}

func TestRuntimeProviderOpsFetchModelsSkipProbeUsesCardFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("skip_model_probe must not send completion probes: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"gpthelp/gpt-6.1-sol"}]}`))
	}))
	defer server.Close()

	service := newRuntimeProviderOpsService(func() *agentconfig.Config { return nil })
	result, err := service.FetchModels(context.Background(), RuntimeProviderModelsRequest{
		Name:           "card-fallback",
		BaseURL:        server.URL,
		APIKey:         "sk-probe",
		Protocol:       "openai",
		SkipModelProbe: true,
	})
	require.NoError(t, err)
	require.Contains(t, result.ModelIDs, "gpthelp/gpt-6.1-sol")
	require.NotNil(t, result.Classification)
	require.True(t, strings.Contains(strings.Join(result.Classification.PrimaryModelIDs, ","), "gpthelp/gpt-6.1-sol"))
}
