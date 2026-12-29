package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const lunaModelForTest = "gpt-5.6-luna"

func TestSessionTitleModel(t *testing.T) {
	var cfg agentconfig.SessionTitleConfig
	require.Empty(t, sessionTitleModel(cfg, ""))
	require.Equal(t, "main", sessionTitleModel(cfg, "main"))
	cfg.Model = "  "
	require.Equal(t, "main", sessionTitleModel(cfg, "main"))
	cfg.Model = lunaModelForTest
	require.Equal(t, lunaModelForTest, sessionTitleModel(cfg, "main"))
	cfg.Model = " mini "
	require.Equal(t, "mini", sessionTitleModel(cfg, "main"))
	cfg.Enabled = new(false)
	require.Empty(t, sessionTitleModel(cfg, "main"))
}

func TestSessionTitleLimits(t *testing.T) {
	req := newTitleRequest("openai", "mini", strings.Repeat("中", 2010))
	require.Equal(t, strings.Repeat("中", 2000), req.Messages[1].Content)
	require.Equal(t, true, req.Metadata[MetadataKeyDisableRetries])
	require.Equal(t, true, req.Metadata[MetadataKeyDisableTools])
	require.Equal(t, "第一行 第二行", parseSessionTitle(`{"title":" 第一行\n第二行 "}`))
	require.Equal(t, strings.Repeat("好", 36), parseSessionTitle(`{"title":"`+strings.Repeat("好", 37)+`"}`))
	for _, bad := range []string{`not JSON`, `{}`, `{"title":" "}`, `{"title":"x\u001b"}`, `{"title":42}`} {
		require.Empty(t, parseSessionTitle(bad))
	}
}

func TestSessionTitleFailureKeepsFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"provider unavailable", http.StatusServiceUnavailable, `{"error":{"message":"unavailable"}}`},
		{"invalid title", http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"not JSON"},"finish_reason":"stop"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			provider, err := NewProvider(&ProviderConfig{Name: "test", Type: "openai", BaseURL: server.URL, APIKey: "test", DefaultModel: "chat"})
			require.NoError(t, err)

			title := "first prompt"
			ctx := WithSessionTitle(t.Context(), "s", title, func(_ context.Context, generated string) { title = generated })
			main := &LLMRequest{Metadata: map[string]any{"session_id": "s"}}
			task := takeSessionTitle(ctx, main)
			require.NotNil(t, task)
			// Cancellation of the title context happens after any save callback.
			started := make(chan context.Context, 1)
			task.start("openai", "mini", func(ctx context.Context, req *LLMRequest) (*LLMResponse, error) {
				started <- ctx
				return provider.Call(ctx, req)
			})
			select {
			case titleCtx := <-started:
				select {
				case <-titleCtx.Done():
				case <-time.After(3 * time.Second):
					t.Fatal("title request did not finish")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("title request did not start")
			}
			require.Equal(t, "first prompt", title)
			require.EqualValues(t, 1, calls.Load())
			require.Nil(t, takeSessionTitle(ctx, main), "a later model step must not retry")
		})
	}
}

func TestSessionTitleCodexWire(t *testing.T) {
	for _, tc := range []struct {
		name, requested, selected, override, wantMain, wantTitle string
	}{
		{"direct follows alias", "chat", "", "", "gpt-chat", "gpt-chat"},
		{"direct provider default", "", "", "", lunaModelForTest, lunaModelForTest},
		{"direct explicit model", "chat", "", "mini", "gpt-chat", "gpt-mini"},
		{"gateway follows route", "chat", "gpt-routed", "", "gpt-routed", "gpt-routed"},
		{"gateway explicit model", "chat", "gpt-routed", "mini", "gpt-routed", "gpt-mini"},
		{"gateway only route supplies model", "", "gpt-routed", "", "gpt-routed", "gpt-routed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			bodies := make(chan map[string]any, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				text := "main answer"
				bodies <- body
				if calls.Add(1) > 1 {
					text = `{"title":"检查连接"}`
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, `data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}}`+"\n\n", text)
			}))
			defer server.Close()
			policy := privacy.Config{Enabled: true, Rules: []privacy.Rule{{Kind: "literal", Pattern: "PRIVATE", Replacement: "masked"}}}
			cfg := &ProviderConfig{
				Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: lunaModelForTest, Privacy: policy,
				SupportedModels: []string{lunaModelForTest, "gpt-chat", "gpt-mini", "gpt-routed"},
				ModelMappings:   map[string]string{"chat": "gpt-chat", "mini": "gpt-mini"},
				SessionTitle:    agentconfig.SessionTitleConfig{Model: tc.override},
			}
			provider, err := NewProvider(cfg)
			require.NoError(t, err)
			call := provider.Call
			if tc.selected != "" {
				selected := &SelectedResource{Model: tc.selected, KeyValue: "test", Provider: &ProviderResource{
					Name: cfg.Name, Type: cfg.Type, BaseURL: server.URL,
					Config: &agentconfig.Provider{
						DefaultModel: cfg.DefaultModel, SupportedModels: cfg.SupportedModels,
						ModelMappings: cfg.ModelMappings, SessionTitle: cfg.SessionTitle,
						Privacy: privacy.ProviderConfig{}, GlobalPrivacy: &policy,
					},
				}}
				call = NewGatewayClient(staticGatewayResourceManager{selected}, "").Call
			}
			saved := make(chan string, 1)
			ctx := WithSessionTitle(t.Context(), "s", "检查 PRIVATE", func(_ context.Context, title string) { saved <- title })
			resp, err := call(ctx, &LLMRequest{Model: tc.requested, Stream: true, Metadata: map[string]any{"session_id": "s"}, Messages: []types.Message{*types.NewUserMessage("main only")}})
			require.NoError(t, err)
			require.Equal(t, "main answer", resp.Content)
			select {
			case title := <-saved:
				require.Equal(t, "检查连接", title)
			case <-time.After(3 * time.Second):
				t.Fatalf("missing title, calls=%d", calls.Load())
			}
			require.EqualValues(t, 2, calls.Load())
			require.Equal(t, tc.wantMain, (<-bodies)["model"])
			body := <-bodies
			require.Equal(t, tc.wantTitle, body["model"])
			require.Empty(t, body["tools"])
			require.Empty(t, body["previous_response_id"])
			require.Equal(t, "none", body["tool_choice"])
			require.Contains(t, fmt.Sprint(body["client_metadata"]), "thread_title")
			require.Contains(t, fmt.Sprint(body["text"]), "json_schema")
			require.Contains(t, fmt.Sprint(body["input"]), "检查 masked")
			require.NotContains(t, fmt.Sprint(body), "PRIVATE")
			require.NotContains(t, fmt.Sprint(body), "main only")
		})
	}
}
