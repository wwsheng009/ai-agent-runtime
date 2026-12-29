package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type lineageFields map[string]any

func (f lineageFields) GetContext(k string) (any, bool) { v, ok := f[k]; return v, ok }

func TestSessionIdentityLineage(t *testing.T) {
	root := SessionForTurn("root", "r", nil, SessionContext{})
	child := SessionForTurn("child", "c", nil, DelegatedSession("child", "c", "root", "r", root))
	delegation := DelegatedSession("grand", "g", "child", "c", child)
	f := lineageFields{agentcontrol.SessionContextParentSessionID: "child", agentcontrol.SessionContextRootSessionID: "root", agentcontrol.SessionContextAgentID: "grand", agentcontrol.SessionContextParentTurnID: "c"}
	require.Equal(t, SessionContext{RootID: "root", ThreadID: "grand", ParentThreadID: "child", TurnID: "g", RootTurnID: "r", ParentTurnID: "c", SubagentKind: "thread_spawn"}, SessionForTurn("grand", "g", f, delegation))
	resumed := SessionForTurn("grand", "later", f, delegation)
	require.Equal(t, "root", resumed.RootID)
	require.Empty(t, resumed.ParentTurnID)
	require.Empty(t, resumed.RootTurnID)
	f[agentcontrol.SessionContextRootSessionID] = "other"
	require.Empty(t, SessionForTurn("grand", "g", f, delegation).RootID)
	delete(f, agentcontrol.SessionContextRootSessionID)
	require.Empty(t, SessionForTurn("grand", "g", f, SessionContext{}).RootID)
	f[agentcontrol.SessionContextParentSessionID] = "grand"
	require.Empty(t, SessionForTurn("grand", "g", f, delegation).RootID)
	require.Empty(t, SessionForTurn("", "t", nil, SessionContext{}))
}

const identityResult = `{"id":"resp_test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`

type identityWire struct {
	Header http.Header
	Key    string            `json:"prompt_cache_key"`
	Stream bool              `json:"stream"`
	Client map[string]string `json:"client_metadata"`
}

func TestCodexIdentityWire(t *testing.T) {
	for _, gateway := range []bool{false, true} {
		for _, mode := range []string{"", "legacy", "headers", "full"} {
			t.Run(fmt.Sprintf("gateway_%t_%s", gateway, mode), func(t *testing.T) {
				got := make(chan identityWire, 6)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					wire := identityWire{Header: r.Header.Clone()}
					if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
						t.Error(err)
					}
					got <- wire
					if strings.HasSuffix(r.URL.Path, "/compact") {
						io.WriteString(w, `{"output":[{"type":"compaction","encrypted_content":"compact"}]}`)
						return
					}
					if wire.Stream {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", identityResult)
					} else {
						io.WriteString(w, identityResult)
					}
				}))
				defer server.Close()
				policy := agentconfig.CodexConfig{IdentityMode: mode}
				p, err := NewProvider(&ProviderConfig{Name: "p", Type: "codex", BaseURL: server.URL, Codex: policy})
				require.NoError(t, err)
				call, stream, compact := p.Call, p.Stream, p.(RemoteCompactionProvider).RemoteCompact
				if gateway {
					sel := &SelectedResource{Model: "m", Provider: &ProviderResource{Name: "p", Type: "codex", BaseURL: server.URL, Config: &agentconfig.Provider{Codex: policy}}}
					g := NewGatewayClient(staticGatewayResourceManager{sel}, "m")
					call, stream, compact = g.Call, g.Stream, g.RemoteCompact
				}
				ctx := context.Background()
				raw := "child#prompt-cache-epoch-2"
				s := SessionContext{ThreadID: "child", RootID: "root", ParentThreadID: "parent", SubagentKind: "thread_spawn", Epoch: 2, TurnID: "turn"}
				req := &LLMRequest{Session: s, Model: "m", Messages: []types.Message{{Role: "user", Content: "hello"}}, Metadata: map[string]any{"session_id": "child", "prompt_cache_key": raw}}
				_, err = call(ctx, req)
				require.NoError(t, err)
				req.Stream = true
				_, err = call(ctx, req)
				require.NoError(t, err)
				ch, err := stream(ctx, req)
				require.NoError(t, err)
				for range ch {
				}
				s.Compaction = CompactionContext{Trigger: "automatic", Implementation: "native", Phase: "mid_turn"}
				_, err = compact(ctx, RemoteCompactRequest{Model: "m", SessionID: "child", Session: s, History: remoteCompactTestHistory()})
				require.NoError(t, err)
				req.Session = SessionContext{} // free metadata alone is never a trusted identity
				_, err = call(ctx, req)
				require.NoError(t, err)
				require.Equal(t, raw, req.Metadata["prompt_cache_key"])
				require.Len(t, got, 5)
				for i := 0; i < 5; i++ {
					w := <-got
					require.Equal(t, w.Key, w.Header.Get("Session-Id"))
					require.Equal(t, gateway, strings.HasPrefix(w.Key, "gw_"))
					if mode == "" || mode == "legacy" || i == 4 {
						require.Empty(t, w.Header.Get("Thread-Id"))
						require.Nil(t, w.Client)
						continue
					}
					require.Equal(t, "child", w.Header.Get("Thread-Id"))
					require.Equal(t, "child", w.Header.Get("X-Client-Request-Id"))
					if mode == "headers" {
						require.Nil(t, w.Client)
						require.Empty(t, w.Header.Get("x-codex-window-id"))
						continue
					}
					require.Equal(t, "root", w.Client["session_id"])
					require.Equal(t, "child:2", w.Header.Get("x-codex-window-id"))
					require.Equal(t, "collab_spawn", w.Header.Get("x-openai-subagent"))
					require.JSONEq(t, w.Header.Get("x-codex-turn-metadata"), w.Client["x-codex-turn-metadata"])
					kind := "turn"
					if i == 3 {
						kind = "compaction"
					}
					require.Contains(t, w.Client["x-codex-turn-metadata"], `"request_kind":"`+kind+`"`)
				}
			})
		}
	}
}

func TestCodexIdentityDebugCacheSurface(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, identityResult)
	}))
	defer server.Close()
	p, err := NewProvider(&ProviderConfig{Name: "p", Type: "codex", BaseURL: server.URL,
		Codex: agentconfig.CodexConfig{IdentityMode: "full"}})
	require.NoError(t, err)
	diagnostics := func(thread, root, key string) map[string]any {
		t.Helper()
		var events []map[string]any
		ctx := WithHTTPDebugReporter(t.Context(), func(e HTTPDebugEvent) {
			if e.Phase == "request" {
				events = append(events, HTTPDebugRequestDiagnostics(e.RequestMetadata))
			}
		})
		_, err := p.Call(ctx, &LLMRequest{
			Model: "m", Messages: []types.Message{{Role: "user", Content: "same prefix"}},
			Session:  SessionContext{ThreadID: thread, RootID: root, TurnID: "turn"},
			Metadata: map[string]any{"session_id": "not-a-logical-id", "prompt_cache_key": key},
		})
		require.NoError(t, err)
		require.Len(t, events, 1)
		d := events[0]
		require.Equal(t, key, d["prompt_cache_key"])
		require.NotEmpty(t, d["cache_surface_sha256"])
		require.NotEmpty(t, d["request_sha256"])
		if thread == "" {
			require.NotContains(t, d, "codex_thread_id")
			require.NotContains(t, d, "codex_logical_session_id")
		} else {
			require.Equal(t, thread, d["codex_thread_id"])
			require.Equal(t, root, d["codex_logical_session_id"])
		}
		return d
	}
	base := diagnostics("child", "root", "wire")
	for _, other := range []map[string]any{
		diagnostics("sibling", "root", "wire"),
		diagnostics("child", "other-root", "wire"),
		diagnostics("", "", "wire"),
	} {
		require.Equal(t, base["cache_surface_sha256"], other["cache_surface_sha256"])
		require.NotEqual(t, base["request_sha256"], other["request_sha256"])
	}
	next := diagnostics("child", "root", "next-wire")
	require.NotEqual(t, base["cache_surface_sha256"], next["cache_surface_sha256"])
}

func TestCodexIdentityWS(t *testing.T) {
	got := make(chan identityWire, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := websocket.Upgrader{}
		c, err := u.Upgrade(w, r, http.Header{codexTurnHeader: {"token"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		wire := identityWire{Header: r.Header.Clone()}
		if err := c.ReadJSON(&wire); err != nil {
			t.Error(err)
			return
		}
		got <- wire
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":`+identityResult+`}`))
	}))
	defer server.Close()
	prefer := true
	policy := agentconfig.CodexConfig{IdentityMode: "full"}
	caps := map[string]agentconfig.ModelCapabilitySpec{"m": {PreferWebsockets: &prefer}}
	p, err := NewProvider(&ProviderConfig{Type: "codex", BaseURL: server.URL, Codex: policy, ModelCapabilities: caps})
	require.NoError(t, err)
	sel := &SelectedResource{Model: "m", Provider: &ProviderResource{
		Name: "p", Type: "codex", BaseURL: server.URL, Codex: policy, ModelCapabilities: caps,
	}}
	g := NewGatewayClient(staticGatewayResourceManager{sel}, "m")
	for _, gateway := range []bool{false, true} {
		call := p.Call
		if gateway {
			call = g.Call
		}
		var a, b CodexTurnState
		for i, state := range []*CodexTurnState{&a, &a, &b} {
			turn := "first"
			if i == 2 {
				turn = "next"
			}
			req := &LLMRequest{Stream: true, Session: SessionForTurn("thread", turn, nil, SessionContext{}), Model: "m", Messages: []types.Message{{Role: "user", Content: "hi"}}, Metadata: map[string]any{"session_id": "thread", "extra_body": map[string]any{"client_metadata": map[string]string{"keep": "yes"}}}}
			_, err := call(state.WithContext(context.Background()), req)
			require.NoError(t, err)
			require.Len(t, got, 1)
			wire := <-got
			require.Equal(t, "responses_websockets=2026-02-06", wire.Header.Get("OpenAI-Beta"))
			require.Equal(t, gateway, strings.HasPrefix(wire.Key, "gw_"))
			require.Equal(t, wire.Key, wire.Header.Get("Session-Id"))
			require.Equal(t, "thread", wire.Header.Get("Thread-Id"))
			require.Equal(t, turn, wire.Client["turn_id"])
			require.Equal(t, "token", wire.Client["x-codex-turn-state"])
			require.Equal(t, "yes", wire.Client["keep"])
			require.JSONEq(t, wire.Header.Get("x-codex-turn-metadata"), wire.Client["x-codex-turn-metadata"])
			require.Equal(t, i == 1, wire.Header.Get(codexTurnHeader) == "token")
		}
	}
}
