package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type cliSpawnWire struct {
	Header http.Header       `json:"-"`
	Key    string            `json:"prompt_cache_key"`
	Client map[string]string `json:"client_metadata"`
	Input  json.RawMessage   `json:"input"`
	Stream bool              `json:"stream"`
}

func cliSpawnServer(t *testing.T) (*httptest.Server, <-chan cliSpawnWire) {
	t.Helper()
	got := make(chan cliSpawnWire, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := cliSpawnWire{Header: r.Header.Clone()}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		got <- request
		w.Header().Set("X-Codex-Turn-State", "previous-state")
		const response = `{"id":"resp_cli","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
		if request.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", response)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	return server, got
}

func TestCodexIdentityCLIBatchWire(t *testing.T) {
	server, got := cliSpawnServer(t)
	provider, err := llm.NewProvider(&llm.ProviderConfig{Name: "mock", Type: "codex", BaseURL: server.URL,
		DefaultModel: "mock-model", Codex: agentconfig.CodexConfig{IdentityMode: "full"}})
	require.NoError(t, err)
	host, scheduler := newCLIBatchWorkerHost(t, provider)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	root := host.BaseSession.RuntimeSession.ID
	parent := llm.SessionForTurn(root, "root-turn", nil, llm.SessionContext{})
	for i, id := range []string{"outer", "inner"} {
		results, err := scheduler.RunChildren(ctx, agent.SubagentRunOptions{
			ParentSessionID: parent.ThreadID, ParentTurnID: parent.TurnID, ParentIdentity: parent,
			Depth: i + 1, BatchID: "batch-" + id,
		}, []agent.SubagentTask{{ID: id, Role: "worker", Goal: "execute-" + id}})
		require.NoError(t, err)
		require.Len(t, results, 1)
		require.True(t, results[0].Success, "%+v", results[0])
		child := results[0].SessionID
		require.NotEmpty(t, child)
		require.NotEqual(t, parent.ThreadID, child)
		_, ok := host.SessionHub.Get(child)
		require.True(t, ok)
		require.Len(t, got, 1)
		v := <-got
		require.Contains(t, string(v.Input), "execute-"+id)
		require.Equal(t, child, v.Key)
		for _, name := range []string{"Session-Id", "Thread-Id", "X-Client-Request-Id"} {
			require.Equal(t, child, v.Header.Get(name))
		}
		require.Empty(t, v.Header.Get("X-Codex-Turn-State"))
		require.Equal(t, parent.ThreadID, v.Header.Get("X-Codex-Parent-Thread-Id"))
		require.Equal(t, "collab_spawn", v.Header.Get("X-OpenAI-Subagent"))
		require.JSONEq(t, v.Header.Get("X-Codex-Turn-Metadata"), v.Client["x-codex-turn-metadata"])
		var turn map[string]any
		require.NoError(t, json.Unmarshal([]byte(v.Client["x-codex-turn-metadata"]), &turn))
		require.Equal(t, "thread_spawn", turn["subagent_kind"])
		require.Equal(t, parent.ThreadID, turn["parent_thread_id"])
		for key, want := range map[string]string{
			"thread_id": child, "session_id": root, "turn_id": "turn_child_" + id,
			"parent_turn_id": parent.TurnID, "root_turn_id": "root-turn",
		} {
			require.Equal(t, want, v.Client[key], key)
			require.Equal(t, want, turn[key], key)
		}
		parent = llm.DelegatedSession(child, v.Client["turn_id"], parent.ThreadID, parent.TurnID, parent)
	}
}

func TestCodexIdentityCLIOrdinarySpawnWire(t *testing.T) {
	server, got := cliSpawnServer(t)
	provider, err := llm.NewProvider(&llm.ProviderConfig{Name: "direct-close-test", Type: "codex", BaseURL: server.URL,
		DefaultModel: "direct-close-model", Codex: agentconfig.CodexConfig{IdentityMode: "full"}})
	require.NoError(t, err)
	registry, _, _ := newCLIDirectCloseFixture(t, provider)
	ctx, cancel := context.WithTimeout(cliDirectCloseContext("cli-root-turn"), 15*time.Second)
	defer cancel()
	store := registry.Host.SessionStore
	root, err := store.Load(ctx, "cli-direct-close-parent")
	require.NoError(t, err)
	root.SetContext(agent.PromptCacheEpochSessionContextKey, 4)
	root.AddMessage(*types.NewUserMessage("root-prefix"))
	root.AddMessage(*types.NewAssistantMessage("previous answer"))
	require.NoError(t, store.Update(ctx, root))
	check := func(child, prompt string) cliSpawnWire {
		t.Helper()
		var request cliSpawnWire
		select {
		case request = <-got:
		case <-ctx.Done():
			t.Fatalf("no HTTP request for %s", child)
		}
		require.Contains(t, string(request.Input), prompt)
		require.Equal(t, child, request.Key)
		require.Equal(t, child, request.Header.Get("Session-Id"))
		require.Equal(t, child, request.Header.Get("Thread-Id"))
		require.Equal(t, child, request.Header.Get("X-Client-Request-Id"))
		require.Equal(t, child, request.Client["thread_id"])
		require.Equal(t, root.ID, request.Client["session_id"])
		require.Equal(t, root.ID, request.Header.Get("X-Codex-Parent-Thread-Id"))
		require.Equal(t, child+":0", request.Client["x-codex-window-id"])
		require.Equal(t, "collab_spawn", request.Header.Get("X-OpenAI-Subagent"))
		require.Empty(t, request.Header.Get("X-Codex-Turn-State"))
		var turn map[string]any
		require.NoError(t, json.Unmarshal([]byte(request.Header.Get("X-Codex-Turn-Metadata")), &turn))
		require.JSONEq(t, request.Client["x-codex-turn-metadata"], request.Header.Get("X-Codex-Turn-Metadata"))
		require.Equal(t, "thread_spawn", turn["subagent_kind"])
		require.NotEmpty(t, request.Client["turn_id"])
		return request
	}
	for _, mode := range []string{"none", "all"} {
		child := "cli-child-" + mode
		result, err := registry.Spawn(ctx, root.ID, toolbroker.SpawnAgentArgs{
			ID: child, Message: "prompt-" + child, AgentType: "worker", ForkTurns: mode,
		})
		require.NoError(t, err)
		require.True(t, result.Queued)
		first := check(child, "prompt-"+child)
		require.Equal(t, "cli-root-turn", first.Client["parent_turn_id"])
		require.Equal(t, "cli-root-turn", first.Client["root_turn_id"])
		require.NotEqual(t, "cli-root-turn", first.Client["turn_id"])
		actor, ok := registry.Host.SessionHub.Get(child)
		require.True(t, ok)
		require.Eventually(t, func() bool { return actor.StateForInspection().Status == chat.SessionIdle }, 5*time.Second, 10*time.Millisecond)
		if mode == "none" {
			require.NotContains(t, string(first.Input), "root-prefix")
			continue
		}
		require.Contains(t, string(first.Input), "root-prefix")
		root.ApplyCompactHistory([]types.Message{*types.NewUserMessage("new-root-only")})
		require.NoError(t, store.Update(ctx, root))
		require.Equal(t, 5, chat.RequestSession(ctx, root).Epoch)
		reply, err := actor.SubmitPrompt(t.Context(), "independent question", nil)
		require.NoError(t, err)
		require.True(t, reply.Success)
		follow := check(child, "independent question")
		require.Contains(t, string(follow.Input), "root-prefix")
		require.NotContains(t, string(follow.Input), "new-root-only")
		require.NotEqual(t, first.Client["turn_id"], follow.Client["turn_id"])
		require.NotContains(t, follow.Client, "parent_turn_id")
		require.NotContains(t, follow.Client, "root_turn_id")
	}
	require.Empty(t, got)
}

func TestSharedChatCodexIdentityFrozenRoute(t *testing.T) {
	type wire struct {
		Model  string            `json:"model"`
		Client map[string]string `json:"client_metadata"`
		Header http.Header
	}
	captured := make(chan wire, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := wire{Header: r.Header.Clone()}
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		captured <- v
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp_test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer server.Close()
	s := &ChatSession{ProviderName: "p", Model: "m", Adapter: &adapter.CodexAdapter{}, BaseURL: server.URL, HTTPClient: server.Client(), RuntimeSession: chat.NewSession("u"), Provider: agentconfig.Provider{Protocol: "codex", Codex: agentconfig.CodexConfig{IdentityMode: "full"}, Headers: map[string]string{"Thread-Id": "{provider}-{model}-{session_id}"}}}
	s.RuntimeSession.ID = "root"
	ctx := agent.WithTurnID(context.Background(), "turn-one")
	first := &aicliProviderTurnExecutor{session: s, route: freezeChatRoute(s)}
	req := chatcore.ProviderTurnRequest{Session: sharedRequestSession(ctx, s), Messages: []types.Message{{Role: "user", Content: "hi"}}}
	s.Model = "next"
	s.ProviderName = "other"
	s.Provider.Headers["Thread-Id"] = "new-route"
	for i := 0; i < 2; i++ {
		if i == 1 {
			advanceSharedChatPromptCacheEpoch(s)
		}
		_, err := first.Complete(ctx, req)
		require.NoError(t, err)
		v := <-captured
		require.Equal(t, "m", v.Model)
		require.Equal(t, "p-m-root", v.Header.Get("Thread-Id"))
		require.Equal(t, "turn-one", v.Client["turn_id"])
		require.Equal(t, sharedChatPromptCacheKeyForEpoch("root", i), v.Header.Get("Session-Id"))
		require.Equal(t, []string{"root:0", "root:1"}[i], v.Client["x-codex-window-id"])
	}
	next := &aicliProviderTurnExecutor{session: s}
	ctx = agent.WithTurnID(context.Background(), "turn-two")
	req.Session = sharedRequestSession(ctx, s)
	_, err := next.Complete(ctx, req)
	require.NoError(t, err)
	v := <-captured
	require.Equal(t, "next", v.Model)
	require.Equal(t, "new-route", v.Header.Get("Thread-Id"))
	require.Equal(t, "turn-two", v.Client["turn_id"])
	require.Equal(t, "root:1", v.Client["x-codex-window-id"])
}

type sharedCompactStore struct {
	*chat.SQLiteSessionStorage
	fail     bool
	rejected int
}

func (s *sharedCompactStore) Update(ctx context.Context, candidate *chat.Session) error {
	if s.fail && candidate.HistoryReplaced {
		s.rejected++
		return errors.New("injected shared compaction write failure")
	}
	return s.SQLiteSessionStorage.Update(ctx, candidate)
}

func TestSharedChatCodexCompactWire(t *testing.T) {
	type wire struct {
		Header http.Header       `json:"-"`
		Path   string            `json:"-"`
		Key    string            `json:"prompt_cache_key"`
		Client map[string]string `json:"client_metadata"`
		Input  json.RawMessage   `json:"input"`
	}
	for _, scenario := range []string{
		"auto", "auto_pending", "auto_pending_persist_failure", "persist_failure", "cancel",
		"preflight", "preflight_persist_failure", "preflight_oversize",
	} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(agent.WithTurnID(t.Context(), "turn-compact"), 15*time.Second)
			defer cancel()
			got := make(chan wire, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				v := wire{Header: r.Header.Clone(), Path: r.URL.Path}
				if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
					t.Error(err)
					return
				}
				got <- v
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(v.Path, "/compact") {
					if scenario == "cancel" {
						cancel()
						return
					}
					io.WriteString(w, `{"output":[{"type":"compaction","encrypted_content":"shared-checkpoint"}]}`)
					return
				}
				io.WriteString(w, `{"id":"resp_final","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
			}))
			defer server.Close()
			db, err := chat.NewSQLiteSessionStorage(chat.DefaultPersistentSessionStorageConfig(t.TempDir()))
			require.NoError(t, err)
			store := &sharedCompactStore{SQLiteSessionStorage: db, fail: strings.HasSuffix(scenario, "persist_failure")}
			manager := chat.NewSessionManager(store, nil)
			defer manager.Stop()
			current := chat.NewSession("user")
			current.SetContext(agent.PromptCacheEpochSessionContextKey, 4)
			current.SetContext(historyguard.RequestProgressKey, current.RequestProgress().Record("p", "m"))
			current.AddMessage(*types.NewUserMessage("prefix-before-compact"))
			current.AddMessage(*types.NewAssistantMessage("old answer"))
			var pendingID string
			if strings.HasPrefix(scenario, "auto_pending") {
				// The interactive shared executor admits the input before pre-turn compaction.
				msg := types.NewUserMessage("continue")
				types.EnsureMessageIdentity(msg, "")
				current.AddMessage(*msg)
				current.SetContext(historyguard.RequestProgressKey, current.RequestProgress().AdmitInputs(*msg))
				pendingID = types.MessageID(*msg)
				ctx = context.WithValue(ctx, prewrittenChatInputKey{}, pendingID)
			}
			require.NoError(t, store.Save(ctx, current))
			capability := agentconfig.ModelCapabilitySpec{SupportsRemoteCompact: new(true), AutoCompactTokenLimit: 4000}
			observed := 4500
			preflight := strings.HasPrefix(scenario, "preflight")
			if preflight {
				observed = 50
				capability.AutoCompactRoundMode, capability.AutoCompactRoundLimit = "request", 1
			}
			if scenario == "preflight_oversize" {
				// Skip the pre-turn gate, then reject the replacement at
				// the send gate. Its successful commit must not be repeated.
				observed, capability.AutoCompactTokenLimit = 1, 1
			}
			session := &ChatSession{
				ProviderName: "p", Model: "m", HTTPClient: server.Client(), Adapter: &adapter.CodexAdapter{}, BaseURL: server.URL,
				Provider: agentconfig.Provider{Protocol: "codex", BaseURL: server.URL, DefaultModel: "m", Codex: agentconfig.CodexConfig{IdentityMode: "full"},
					ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": capability}},
				DisableTools: true, SessionManager: manager, RuntimeSession: current, Messages: current.GetMessages(), ContextTokenCount: observed,
			}
			bridge := newChatRuntimeEventBridge(session)
			bridge.eventLogPathOverride = filepath.Join(t.TempDir(), "runtime-events.jsonl")
			session.RuntimeEventBridge = bridge
			session.Interaction = newTestChatInteractionCoordinator(t, session)
			session.Interaction.SetWriter(io.Discard)
			_, err = newAICLISharedChatExecutor().Execute(ctx, session, "continue")
			stopped := scenario == "cancel" || (preflight && store.fail) || scenario == "preflight_oversize"
			if stopped {
				require.Error(t, err)
				switch scenario {
				case "cancel":
					require.ErrorIs(t, err, context.Canceled)
				case "preflight_persist_failure":
					require.ErrorContains(t, err, "injected shared compaction write failure")
				case "preflight_oversize":
					require.Error(t, err)
					require.NotContains(t, err.Error(), "当前会话已自动保存压缩后的上下文")
				}
				require.Len(t, got, 1)
			} else {
				require.NoError(t, err)
				require.Len(t, got, 2)
			}
			compact := <-got
			require.True(t, strings.HasSuffix(compact.Path, "/compact"))
			require.Equal(t, current.ID+"#prompt-cache-epoch-4", compact.Key)
			require.Equal(t, compact.Key, compact.Header.Get("Session-Id"))
			require.Equal(t, current.ID+":4", compact.Client["x-codex-window-id"])
			require.Equal(t, "turn-compact", compact.Client["turn_id"])
			metadata := compact.Client["x-codex-turn-metadata"]
			require.JSONEq(t, metadata, compact.Header.Get("X-Codex-Turn-Metadata"))
			require.Contains(t, metadata, `"request_kind":"compaction"`)
			if preflight {
				require.Contains(t, metadata, `"reason":"request_round_limit"`)
			} else {
				require.Contains(t, metadata, `"reason":"context_limit"`)
			}
			require.Contains(t, string(compact.Input), "prefix-before-compact")
			require.NotContains(t, string(compact.Input), `"continue"`)

			epoch := 5
			if store.fail || scenario == "cancel" || scenario == "preflight_oversize" {
				epoch = 4
			}
			checkTurn := func(turn string) {
				t.Helper()
				require.Len(t, got, 1)
				v := <-got
				require.False(t, strings.HasSuffix(v.Path, "/compact"))
				require.Equal(t, turn, v.Client["turn_id"])
				require.Equal(t, current.ID, v.Header.Get("Thread-Id"))
				require.Equal(t, fmt.Sprintf("%s:%d", current.ID, epoch), v.Client["x-codex-window-id"])
				require.Equal(t, v.Client["x-codex-window-id"], v.Header.Get("X-Codex-Window-Id"))
				require.Equal(t, current.ID+"#prompt-cache-epoch-4", v.Key)
				require.Equal(t, v.Key, v.Header.Get("Session-Id"))
				require.Equal(t, epoch == 5, strings.Contains(string(v.Input), "shared-checkpoint"))
				require.Equal(t, 1, strings.Count(string(v.Input), "prefix-before-compact"))
				if turn == "turn-compact" || pendingID != "" {
					require.Equal(t, 1, strings.Count(string(v.Input), `"continue"`))
				}
			}
			if !stopped {
				checkTurn("turn-compact")
			}
			if store.fail {
				require.Equal(t, 1, store.rejected)
			}
			require.False(t, session.RuntimeSession.HistoryReplaced)
			require.Equal(t, epoch, chatSessionPromptCacheEpoch(session))
			persisted, err := store.Load(t.Context(), current.ID)
			require.NoError(t, err)
			require.Equal(t, epoch, chat.RequestSession(t.Context(), persisted).Epoch)
			require.Equal(t, epoch-4, persisted.RequestProgress().Get("p", "m").Generation)
			if pendingID != "" {
				progress := persisted.RequestProgress()
				require.True(t, progress.Inputs[pendingID])
				require.Equal(t, 1, progress.Get("p", "m").UserRequests)
				page, err := store.GetCanonicalMessagePage(t.Context(), current.ID, 0, 10)
				require.NoError(t, err)
				require.Len(t, page.Messages, 4) // original pair, prewritten input, reply
				require.Equal(t, pendingID, types.MessageID(page.Messages[2]))
				require.Equal(t, "assistant", page.Messages[3].Role)
			}
			var wantEcho []string
			if scenario == "auto_pending" || scenario == "preflight" {
				wantEcho = []string{"continue"}
			}
			require.Equal(t, wantEcho, compactEchoUsers(t, bridge))
			// Resume from SQLite without another automatic checkpoint.
			session.RuntimeSession = persisted
			session.setPromptMessages(persisted.GetMessages())
			session.ContextTokenCount = 50
			capability.AutoCompactRoundLimit, capability.AutoCompactTokenLimit = 0, 4000
			session.Provider.ModelCapabilities["m"] = capability
			_, err = newAICLISharedChatExecutor().Execute(agent.WithTurnID(t.Context(), "turn-next"), session, "next question")
			require.NoError(t, err)
			checkTurn("turn-next")
			require.Equal(t, wantEcho, compactEchoUsers(t, bridge))
		})
	}
}
