package runtimeserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	"github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type identityReloadResources struct {
	config     atomic.Pointer[agentconfig.Config]
	selections []string
	statuses   []int
}

func (resources *identityReloadResources) SelectResource(info llm.RetryInfo) (*llm.SelectedResource, error) {
	name := "alpha"
	if info.Attempt == 2 && len(info.TriedProviders) == 1 && info.TriedProviders[0] == "alpha" {
		name = "beta"
	} else if info.Attempt != 1 {
		return nil, fmt.Errorf("unexpected attempt %d", info.Attempt)
	}
	provider := resources.config.Load().Providers.Items[name]
	resources.selections = append(resources.selections, name+":"+provider.Codex.IdentityMode)
	resource := &llm.ProviderResource{Name: name, Type: provider.Protocol, BaseURL: provider.BaseURL, Config: &provider}
	if name == "beta" {
		resource.Config = provider
	}
	return &llm.SelectedResource{Provider: resource, Model: info.RequestedModel}, nil
}

func (resources *identityReloadResources) RecordResult(_ *llm.SelectedResource, _ bool, _ error, status int, _ int64) {
	resources.statuses = append(resources.statuses, status)
}

func TestCodexIdentityGatewayHotReloadWire(t *testing.T) {
	type wire struct {
		header http.Header
		route  string
		Key    string            `json:"prompt_cache_key"`
		Client map[string]string `json:"client_metadata"`
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	got := make(chan wire, 12)
	blocked := make(chan struct{})
	resume := make(chan struct{})
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		captured := wire{header: request.Header.Clone(), route: strings.Split(request.URL.Path, "/")[1]}
		if err := json.NewDecoder(request.Body).Decode(&captured); err != nil {
			t.Error(err)
			http.Error(writer, "invalid JSON", http.StatusBadRequest)
			return
		}
		got <- captured
		attempt := count.Add(1)
		if attempt == 2 {
			close(blocked)
			select {
			case <-resume:
			case <-ctx.Done():
				return
			}
		}
		writer.Header().Set("Content-Type", "application/json")
		if attempt == 2 || attempt == 5 {
			writer.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(writer, `{"error":{"message":"temporarily unavailable"}}`)
			return
		}
		writer.Header().Set("X-Codex-Turn-State", captured.route+"-state")
		io.WriteString(writer, `{"id":"resp_reload","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer server.Close()
	defer cancel()
	config := func(primary, fallback string) string {
		return fmt.Sprintf(`providers:
  default_provider: alpha
  items:
    alpha:
      protocol: codex
      enabled: true
      base_url: %s/alpha
      default_model: shared
      codex:
        identity_mode: %s
    beta:
      protocol: codex
      enabled: true
      base_url: %s/beta
      default_model: shared
      codex:
        identity_mode: %s
`, server.URL, primary, server.URL, fallback)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config("legacy", "legacy")), 0600))
	resources := &identityReloadResources{}
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	manager, err := bootstrap.NewManager(&bootstrap.Options{Config: cfg, ResourceManager: resources})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })
	service := NewLocalConfigDocumentService(path)
	reloader := NewRuntimeConfigHotReloader(nil, nil, manager)
	reloader.SetPostApplyCallback(resources.config.Store)
	service.SetHotReloader(reloader)
	save := func(primary, fallback string) {
		t.Helper()
		raw := config(primary, fallback)
		doc, err := service.SaveDocument(runtimeapi.ConfigDocumentSaveRequest{Mode: "raw", Raw: &raw})
		if fallback == "invalid" {
			require.Error(t, err)
			return
		}
		require.NoError(t, err)
		require.NotNil(t, doc.RuntimeImpact)
		require.Contains(t, doc.RuntimeImpact.AppliedPaths, "providers.items.alpha.codex.identity_mode")
		require.NotNil(t, resources.config.Load())
	}
	save("headers", "legacy")
	runtime := manager.LLMRuntime()
	provider, err := runtime.GetProvider("gateway")
	require.NoError(t, err)
	gateway := provider.(*llm.GatewayClient)
	gateway.SetMaxRetries(2)
	gateway.SetRetryTuning(llm.RetryTuning{BaseDelay: time.Millisecond})
	const original = "child#prompt-cache-epoch-4"
	var turn llm.CodexTurnState
	turnCtx := turn.WithContext(ctx)
	request := &llm.LLMRequest{Provider: "gateway", Model: "shared",
		Session:  llm.SessionContext{ThreadID: "child", RootID: "root", TurnID: "active", Epoch: 4},
		Messages: []types.Message{*types.NewUserMessage("reload")}, Metadata: map[string]any{"prompt_cache_key": original}}
	call := func() error {
		_, err := runtime.Call(turnCtx, request)
		return err
	}
	require.NoError(t, call())
	finished := make(chan error, 1)
	go func() { finished <- call() }()
	select {
	case <-blocked:
	case err := <-finished:
		t.Fatalf("gateway ended before reload: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	save("legacy", "full")
	close(resume)
	require.NoError(t, <-finished)
	save("headers", "invalid")
	require.NoError(t, call())
	save("full", "headers")
	require.NoError(t, call())
	save("legacy", "legacy")
	turnCtx = new(llm.CodexTurnState).WithContext(ctx)
	request.Session.TurnID = "next"
	require.NoError(t, call())
	require.Equal(t, original, request.Metadata["prompt_cache_key"])
	require.Equal(t, []int{200, 503, 200, 200, 503, 200, 200}, resources.statuses)
	want := []string{"alpha:headers", "alpha:headers", "beta:full", "alpha:legacy", "alpha:full", "beta:headers", "alpha:legacy"}
	require.Equal(t, want, resources.selections)
	require.Len(t, got, len(want))
	keys := map[string]string{}
	for index, selection := range want {
		name, mode, _ := strings.Cut(selection, ":")
		wire := <-got
		require.Equal(t, name, wire.route)
		require.True(t, strings.HasPrefix(wire.Key, "gw_"))
		require.Equal(t, wire.Key, wire.header.Get("Session-Id"))
		if previous := keys[name]; previous != "" {
			require.Equal(t, previous, wire.Key)
		}
		keys[name] = wire.Key
		state := []string{"", "alpha-state", "", "alpha-state", "alpha-state", "beta-state", ""}[index]
		require.Equal(t, state, wire.header.Get("X-Codex-Turn-State"))
		thread := "child"
		if mode == "legacy" {
			thread = ""
		}
		require.Equal(t, thread, wire.header.Get("Thread-Id"))
		require.Equal(t, thread, wire.header.Get("X-Client-Request-Id"))
		if mode == "full" {
			require.Equal(t, "root", wire.Client["session_id"])
			require.Equal(t, "active", wire.Client["turn_id"])
			require.Equal(t, "child:4", wire.header.Get("X-Codex-Window-Id"))
			require.JSONEq(t, wire.header.Get("X-Codex-Turn-Metadata"), wire.Client["x-codex-turn-metadata"])
		} else {
			require.Empty(t, wire.Client)
			require.Empty(t, wire.header.Get("X-Codex-Window-Id"))
			require.Empty(t, wire.header.Get("X-Codex-Turn-Metadata"))
		}
	}
	require.NotEqual(t, keys["alpha"], keys["beta"])
}

// Exercise the document service and live provider registry, not a provider
// rebuilt from the test's expected config after each save.
func TestCodexIdentityHotReloadWire(t *testing.T) {
	type wire struct {
		Header http.Header       `json:"-"`
		Type   string            `json:"type"`
		Key    string            `json:"prompt_cache_key"`
		Client map[string]string `json:"client_metadata"`
	}
	const result = `{"id":"resp_test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
	got := make(chan wire, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := wire{Header: r.Header.Clone()}
		if websocket.IsWebSocketUpgrade(r) {
			u := websocket.Upgrader{}
			conn, err := u.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			if err := conn.ReadJSON(&v); err != nil {
				t.Error(err)
				return
			}
			got <- v
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":`+result+`}`))
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		got <- v
		w.Header().Set("Content-Type", "application/json")
		if v.Client != nil {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"unsupported client_metadata","type":"invalid_request_error"}}`)
			return
		}
		io.WriteString(w, result)
	}))
	defer server.Close()

	config := func(mode string) []byte {
		return []byte(fmt.Sprintf(`providers:
  default_provider: p
  items:
    p:
      protocol: codex
      enabled: true
      base_url: %s
      default_model: m
      model_capabilities:
        m:
          prefer_websockets: true
      codex:
        identity_mode: %s
        # Exercise one handshake per identity and the single-use turn headers.
        websocket:
          reuse: false
`, server.URL, mode))
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, config("legacy"), 0600))
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.HotReload.Enabled = false
	manager, err := bootstrap.NewManager(&bootstrap.Options{Config: cfg})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop() })
	service := NewLocalConfigDocumentService(path)
	current := &agentconfig.Config{}
	reloader := NewRuntimeConfigHotReloader(nil, current, manager)
	service.SetHotReloader(reloader)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const key = "child#prompt-cache-epoch-2"
	for _, mode := range []string{"headers", "full", "invalid", "conflict", "legacy"} {
		raw := string(config(mode))
		if mode == "conflict" {
			raw = string(config("full")) + "      headers:\n        Originator: conflicting-client\n"
		}
		before, err := os.ReadFile(path)
		require.NoError(t, err)
		doc, err := service.SaveDocument(runtimeapi.ConfigDocumentSaveRequest{Mode: "raw", Raw: &raw})
		if mode == "invalid" || mode == "conflict" {
			require.Error(t, err)
			if mode == "conflict" {
				require.ErrorContains(t, err, "originator")
				// An external edit bypasses SaveDocument. Use the same decoder
				// as LoadRuntimeAgentConfigWithOptions on the changed content.
				signature := "before"
				external := NewConfigExternalReloader(reloader, func() (*agentconfig.Config, error) {
					return decodeConfigDocumentAgentConfig([]byte(raw), "yaml")
				}, func() string { return signature }, 0)
				external.PollOnce()
				signature = "after"
				applied, result := external.PollOnce()
				require.False(t, applied)
				require.Empty(t, result.AppliedPaths)
				require.Contains(t, fmt.Sprint(result.Warnings), "originator")
				require.Empty(t, current.Providers.Items["p"].Headers)
				require.Equal(t, "full", current.Providers.Items["p"].Codex.IdentityMode)
			}
			after, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			require.Equal(t, before, after)
			mode = "full" // Last good registry must still be active.
		} else {
			require.NoError(t, err)
			require.NotNil(t, doc.RuntimeImpact)
			require.Contains(t, doc.RuntimeImpact.AppliedPaths, "providers.items.p.codex.identity_mode")
		}
		for _, ws := range []bool{false, true} {
			req := &llm.LLMRequest{
				Model: "m", Provider: "p", Stream: ws,
				Session:  llm.SessionContext{ThreadID: "child", RootID: "root", TurnID: "t", Epoch: 2},
				Messages: []types.Message{{Role: "user", Content: "hello"}},
				Metadata: map[string]any{"prompt_cache_key": key},
			}
			_, err := manager.LLMRuntime().Call(ctx, req)
			if !ws && mode == "full" {
				require.ErrorContains(t, err, "unsupported client_metadata")
			} else {
				require.NoError(t, err)
			}
			require.Len(t, got, 1, "no implicit retries or mode fallback")
			v := <-got
			require.Equal(t, ws, v.Type == "response.create")
			require.Equal(t, key, v.Key)
			require.Equal(t, key, v.Header.Get("Session-Id"))
			thread := "child"
			if mode == "legacy" {
				thread = ""
			}
			require.Equal(t, thread, v.Header.Get("Thread-Id"))
			require.Equal(t, thread, v.Header.Get("X-Client-Request-Id"))
			if mode == "full" {
				require.Equal(t, "root", v.Client["session_id"])
				require.Equal(t, "t", v.Client["turn_id"])
				require.Equal(t, "child:2", v.Header.Get("X-Codex-Window-Id"))
				require.JSONEq(t, v.Header.Get("X-Codex-Turn-Metadata"), v.Client["x-codex-turn-metadata"])
			} else {
				require.Empty(t, v.Client)
				require.Empty(t, v.Header.Get("X-Codex-Turn-Metadata"))
				require.Empty(t, v.Header.Get("X-Codex-Window-Id"))
			}
		}
	}
}
