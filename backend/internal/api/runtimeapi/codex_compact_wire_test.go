package runtimeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type compactWireStore struct {
	*chat.SQLiteSessionStorage
	failReplacement bool
	rejected        *chat.Session
}

func (store *compactWireStore) Update(ctx context.Context, session *chat.Session) error {
	if store.failReplacement && session.HistoryReplaced {
		store.rejected = session
		return errors.New("injected compact persistence failure")
	}
	return store.SQLiteSessionStorage.Update(ctx, session)
}

type compactWireFixture struct {
	handler *Handler
	router  http.Handler
	store   *compactWireStore
	session *chat.Session
	wire    <-chan apiIdentityWire
}

func newCompactWireFixture(t *testing.T, limit int, intercept func(http.ResponseWriter, apiIdentityWire) bool) compactWireFixture {
	t.Helper()
	wire := make(chan apiIdentityWire, 12)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		request := apiIdentityWire{Header: req.Header.Clone(), Path: req.URL.Path}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		wire <- request
		writer.Header().Set("Content-Type", "application/json")
		if intercept != nil && intercept(writer, request) {
			return
		}
		if strings.HasSuffix(request.Path, "/compact") {
			io.WriteString(writer, `{"output":[
				{"type":"message","role":"user","content":"recent question"},
				{"type":"compaction","encrypted_content":"wire-checkpoint"},
				{"type":"message","role":"assistant","content":"recent answer"}
			]}`)
			return
		}
		const output = `{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"wire answer"}]}]}`
		if request.Stream {
			writer.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(writer, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", output)
			return
		}
		io.WriteString(writer, output)
	}))
	t.Cleanup(server.Close)
	db, err := chat.NewSQLiteSessionStorage(chat.DefaultPersistentSessionStorageConfig(t.TempDir()))
	require.NoError(t, err)
	store := &compactWireStore{SQLiteSessionStorage: db}
	handler, _, router := newSessionRoutingTestHandlerWithStorage(t, store)
	t.Cleanup(handler.CloseRuntimeEventPersistence)
	t.Cleanup(handler.CloseSessionHub)
	handler.runtimeConfig = runtimecfg.DefaultRuntimeConfig()
	handler.runtimeConfig.Agent.DefaultProvider, handler.runtimeConfig.Agent.DefaultModel = "chosen", "shared"
	handler.runtimeConfig.Context.KeepRecentMessages = 1
	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	handler.sessionRuntimeStore, handler.sessionEventStore = runtimeStore, runtimeStore
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "chosen", DefaultModel: "shared"})
	provider, err := llm.NewProvider(&llm.ProviderConfig{Name: "chosen", Type: "codex", BaseURL: server.URL + "/chosen",
		DefaultModel: "shared", SupportedModels: []string{"shared"}, Codex: agentconfig.CodexConfig{IdentityMode: "full"},
		// The empty-history case submits its first prompt after compact. Keep
		// this fixture's exact request counts scoped to compact and chat.
		SessionTitle:      agentconfig.SessionTitleConfig{Enabled: new(false)},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"shared": {SupportsRemoteCompact: new(true), AutoCompactTokenLimit: limit}},
	})
	require.NoError(t, err)
	require.NoError(t, runtime.RegisterProvider("chosen", provider))
	handler.SetLLMRuntime(runtime)
	session := chat.NewSession("compact-user")
	session.SetContext(agent.PromptCacheEpochSessionContextKey, 4)
	session.ReplaceHistory([]types.Message{
		*types.NewUserMessage(strings.Repeat("prior context ", 800)), *types.NewAssistantMessage("old answer"),
		*types.NewUserMessage("recent question"), *types.NewAssistantMessage("recent answer"),
	})
	require.NoError(t, store.Save(t.Context(), session))
	return compactWireFixture{handler, router, store, session, wire}
}

func (fixture compactWireFixture) checkRequest(t *testing.T, epoch int, turn, implementation, key string) apiIdentityWire {
	t.Helper()
	require.NotEmpty(t, fixture.wire)
	request := <-fixture.wire
	id := fixture.session.ID
	window := fmt.Sprintf("%s:%d", id, epoch)
	require.Equal(t, key, request.Key)
	require.Equal(t, key, request.Header.Get("Session-Id"))
	require.Equal(t, id, request.Header.Get("Thread-Id"))
	require.Equal(t, id, request.Client["thread_id"])
	require.Equal(t, id, request.Client["session_id"])
	require.Equal(t, window, request.Header.Get("X-Codex-Window-Id"))
	require.Equal(t, window, request.Client["x-codex-window-id"])
	metadata := request.Client["x-codex-turn-metadata"]
	require.JSONEq(t, metadata, request.Header.Get("X-Codex-Turn-Metadata"))
	var detail map[string]any
	require.NoError(t, json.Unmarshal([]byte(metadata), &detail))
	require.Equal(t, window, detail["window_id"])
	require.Equal(t, float64(epoch), detail["window_number"])
	if turn == "" {
		for _, field := range []string{"turn_id", "parent_turn_id", "root_turn_id"} {
			require.NotContains(t, detail, field)
			require.NotContains(t, request.Client, field)
		}
	} else {
		require.Equal(t, turn, request.Client["turn_id"])
		require.Equal(t, turn, detail["turn_id"])
	}
	path := "/chosen/v1/responses"
	if implementation == "native" {
		path += "/compact"
	}
	require.Equal(t, path, request.Path)
	if implementation == "" {
		require.Equal(t, "turn", detail["request_kind"])
		require.NotContains(t, detail, "compaction")
	} else {
		trigger, reason := "automatic", "context_limit"
		if turn == "" {
			trigger, reason = "manual", "manual"
		}
		require.Equal(t, "compaction", detail["request_kind"])
		require.Equal(t, map[string]any{"trigger": trigger, "reason": reason, "implementation": implementation, "phase": "pre_turn"}, detail["compaction"])
	}
	return request
}

func (fixture compactWireFixture) checkCompactOutcome(t *testing.T, ctx context.Context, actor *chat.SessionActor, before *chat.Session, epoch int, source string) {
	t.Helper()
	stored, err := fixture.store.Load(ctx, before.ID)
	require.NoError(t, err)
	require.Equal(t, epoch, chat.RequestSession(ctx, stored).Epoch)
	if epoch == 4 {
		require.Equal(t, before.GetMessages(), stored.GetMessages())
	} else if source != "" {
		var sources []any
		for _, message := range stored.GetMessages() {
			if message.Metadata["context_stage"] == "compaction" {
				sources = append(sources, message.Metadata["summary_source"])
			}
		}
		require.Contains(t, sources, source)
	}
	var turn string
	result, err := actor.SubmitPrompt(ctx, "after compact", nil, chat.SubmitPromptOption{
		TurnIDSelected: func(id string) { turn = id },
	})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.NotEmpty(t, turn)
	require.Len(t, fixture.wire, 1)
	next := fixture.checkRequest(t, epoch, turn, "", before.ID+"#prompt-cache-epoch-4")
	require.Contains(t, string(next.Input), "after compact")
	if epoch == 4 {
		if len(before.GetMessages()) != 0 {
			require.Contains(t, string(next.Input), "prior context")
		}
		require.NotContains(t, string(next.Input), "wire-checkpoint")
	} else if source == "" {
		require.Contains(t, string(next.Input), "wire-checkpoint")
		require.Equal(t, 1, strings.Count(string(next.Input), "recent question"))
		require.NotContains(t, string(next.Input), "recent answer", "native compact echoed a consumed assistant row")
	} else {
		var input []struct {
			Role    string
			Content json.RawMessage
		}
		require.NoError(t, json.Unmarshal(next.Input, &input))
		var users []string
		for _, item := range input {
			if item.Role == "user" {
				users = append(users, string(item.Content))
			}
		}
		require.GreaterOrEqual(t, len(users), 4)
		require.Contains(t, users[len(users)-4], "environment_context")
		require.Equal(t, 1, strings.Count(string(next.Input), users[len(users)-4]))
		require.Contains(t, users[len(users)-3], "recent question")
		require.Contains(t, users[len(users)-2], "Compacted context")
		require.Contains(t, users[len(users)-1], "after compact")
	}
}

func TestCodexIdentityManualCompact(t *testing.T) {
	for _, test := range []struct {
		name, mode, requests, source string
		status, epoch                int
	}{
		{"native", "native", "native", "", 200, 5},
		{"summary", "summary", "summary", "provider", 200, 5},
		{"local_only", "deterministic", "", "deterministic", 200, 5},
		{"fallback", "auto", "native summary", "provider", 200, 5},
		{"fallback_twice", "auto", "native summary", "deterministic_fallback", 200, 5},
		{"strict", "native", "native", "", 500, 4},
		{"empty", "native", "native", "", 500, 4},
		{"skipped", "auto", "", "", 200, 4},
		{"rejected", "auto", "native", "", 200, 4},
		{"cancel", "auto", "native", "", 500, 4},
		{"persist_failure", "native", "native", "", 500, 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
			defer stop()
			commandCtx, cancel := context.WithCancel(agent.WithTurnID(ctx, "stale-turn"))
			defer cancel()
			fixture := newCompactWireFixture(t, 0, func(writer http.ResponseWriter, request apiIdentityWire) bool {
				if !strings.HasSuffix(request.Path, "/compact") {
					if test.name == "fallback_twice" && strings.Contains(request.Client["x-codex-turn-metadata"], `"implementation":"summary"`) {
						http.Error(writer, `{"error":{"message":"summary unavailable"}}`, http.StatusBadRequest)
						return true
					}
					return false
				}
				switch test.name {
				case "strict", "fallback", "fallback_twice":
					http.Error(writer, `{"error":{"message":"endpoint missing"}}`, http.StatusNotFound)
				case "empty":
					io.WriteString(writer, `{"status":"completed","output":[]}`)
				case "rejected":
					http.Error(writer, `{"error":{"code":"invalid_vault_reference"}}`, http.StatusBadRequest)
				case "cancel":
					cancel()
				default:
					return false
				}
				return true
			})
			if test.name == "skipped" {
				fixture.session = chat.NewSession("compact-user")
				fixture.session.SetContext(agent.PromptCacheEpochSessionContextKey, 4)
				require.NoError(t, fixture.store.Save(ctx, fixture.session))
			}
			var live *chat.Session
			if test.name == "persist_failure" {
				fixture.store.failReplacement = true
				fixture.handler.sessionHub = chat.NewBoundedSessionHub(func(id string) (*chat.SessionActor, error) {
					deps := fixture.handler.SessionDeps(id)
					prepare := deps.PersistHook
					deps.PersistHook = func(ctx context.Context, session *chat.Session) (*chat.Session, error) {
						if session.HistoryReplaced {
							live = session
						}
						return prepare(ctx, session)
					}
					return runtimehost.BuildSessionActor(id, deps)
				})
			}
			id := fixture.session.ID
			before, err := fixture.store.Load(ctx, id)
			require.NoError(t, err)
			body := fmt.Sprintf(`{"type":"compact","mode":%q}`, test.mode)
			req := httptest.NewRequestWithContext(commandCtx, http.MethodPost, "/api/runtime/sessions/"+id+"/runtime/commands", strings.NewReader(body))
			addRuntimeAdminTestToken(req)
			response := httptest.NewRecorder()
			fixture.router.ServeHTTP(response, req)
			require.Equal(t, test.status, response.Code, response.Body.String())
			actor, err := fixture.handler.getSessionHub().GetOrCreate(id)
			require.NoError(t, err)
			if test.name == "cancel" {
				require.ErrorIs(t, commandCtx.Err(), context.Canceled)
				_, _, err = actor.Compact(ctx, "handoff")
				require.NoError(t, err)
			}
			if test.name == "rejected" {
				require.Contains(t, response.Body.String(), "upstream_history_reference_invalid")
			}
			if test.name == "skipped" {
				require.Contains(t, response.Body.String(), "history_empty")
			}
			if test.name == "persist_failure" {
				require.NotNil(t, fixture.store.rejected)
				require.Equal(t, 5, chat.RequestSession(ctx, fixture.store.rejected).Epoch)
				require.NotNil(t, live)
				require.False(t, live.HistoryReplaced)
				require.Equal(t, before.GetMessages(), live.GetMessages())
				require.Equal(t, 4, chat.RequestSession(ctx, live).Epoch)
			}
			requests := strings.Fields(test.requests)
			require.Len(t, fixture.wire, len(requests))
			for _, implementation := range requests {
				fixture.checkRequest(t, 4, "", implementation, id+"#prompt-cache-epoch-4")
			}
			fixture.checkCompactOutcome(t, ctx, actor, before, test.epoch, test.source)
		})
	}
}

func TestCodexIdentityAPIAutoCompact(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("persist_failure=%t", fail), func(t *testing.T) {
			// The full frozen instruction prefix must fit *after* compact.
			// Only the old conversation should take this fixture over budget.
			fixture := newCompactWireFixture(t, 8192, nil)
			fixture.session.AddMessage(*types.NewUserMessage("review evidence"))
			fixture.session.AddMessage(*types.NewAssistantMessage(strings.Repeat("old evidence ", 6000)))
			require.NoError(t, fixture.store.Update(t.Context(), fixture.session))
			fixture.store.failReplacement = fail
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			id := fixture.session.ID
			body := fmt.Sprintf(`{"messages":[{"role":"user","content":"continue"}],"user_id":"compact-user","session_id":%q,"stream":true,"turn_id":"auto-turn","provider":"chosen","model":"shared"}`, id)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/agent/chat", strings.NewReader(body))
			addRuntimeAdminTestToken(req)
			response := httptest.NewRecorder()
			fixture.router.ServeHTTP(response, req)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), "event: result")
			require.Len(t, fixture.wire, 2)
			fixture.checkRequest(t, 4, "auto-turn", "native", id+"#prompt-cache-epoch-4")
			epoch := 5
			if fail {
				require.NotNil(t, fixture.store.rejected)
				require.False(t, fixture.store.rejected.HistoryReplaced)
				epoch = 4
			}
			next := fixture.checkRequest(t, epoch, "auto-turn", "", llm.PromptCacheKeyForEpoch(id, 4))
			require.Equal(t, !fail, strings.Contains(string(next.Input), "wire-checkpoint"))
			require.Equal(t, 1, strings.Count(string(next.Input), "recent question"))
			require.Equal(t, 1, strings.Count(string(next.Input), "review evidence"))
			require.Equal(t, fail, strings.Contains(string(next.Input), "recent answer"))
			require.Contains(t, string(next.Input), "continue")
			stored, err := fixture.store.Load(ctx, id)
			require.NoError(t, err)
			require.Equal(t, epoch, chat.RequestSession(ctx, stored).Epoch)
			p := stored.RequestProgress()
			require.Equal(t, epoch-4, p.WindowID)
			require.Equal(t, 1, p.Get("chosen", "shared").UserRequests)
			projection, err := json.Marshal(stored.GetMessages())
			require.NoError(t, err)
			require.Equal(t, fail, strings.Contains(string(projection), strings.Repeat("old evidence ", 100)))
			require.Equal(t, !fail, strings.Contains(string(projection), `"portable_checkpoint":true`))
			require.Equal(t, !fail, strings.Contains(string(projection), "wire-checkpoint"))
		})
	}
}
