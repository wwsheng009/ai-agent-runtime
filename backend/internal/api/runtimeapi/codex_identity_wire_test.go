package runtimeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type apiIdentityWire struct {
	Header http.Header       `json:"-"`
	Path   string            `json:"-"`
	Model  string            `json:"model"`
	Key    string            `json:"prompt_cache_key"`
	Stream bool              `json:"stream"`
	Client map[string]string `json:"client_metadata"`
	Input  json.RawMessage   `json:"input"`
}

func apiIdentityServer(t *testing.T, failAttempt int32, outputs ...string) (*httptest.Server, <-chan apiIdentityWire) {
	t.Helper()
	got := make(chan apiIdentityWire, 12)
	var seq atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := apiIdentityWire{Header: r.Header.Clone(), Path: r.URL.Path}
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		got <- v
		attempt := seq.Add(1)
		w.Header().Set("X-Codex-Turn-State", "first-state")
		if attempt == failAttempt && !v.Stream {
			http.Error(w, `{"error":{"message":"task failed"}}`, http.StatusBadRequest)
			return
		}
		output := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`
		if int(attempt) <= len(outputs) && outputs[attempt-1] != "" {
			output = outputs[attempt-1]
		}
		result := `{"id":"resp_test","status":"completed","output":[` + output + `]}`
		if !v.Stream {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, result)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if attempt == failAttempt {
			io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n")
			return // SSE ends before any text or completion; runtime must reopen it.
		}
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", result)
	}))
	t.Cleanup(server.Close)
	return server, got
}

func registerAPIIdentityProvider(t *testing.T, rt *llm.LLMRuntime, base, name, mode string) {
	t.Helper()
	p, err := llm.NewProvider(&llm.ProviderConfig{Name: name, Type: "codex", BaseURL: base + "/" + name,
		DefaultModel: "shared", SupportedModels: []string{"shared"}, Codex: agentconfig.CodexConfig{IdentityMode: mode}})
	require.NoError(t, err)
	require.NoError(t, rt.RegisterProvider(name, p))
}

func TestCodexIdentityAgentChatStreamReopen(t *testing.T) {
	testAgentChatStreamReopen(t, false)
}

func TestSessionTitleAgentChatStreamReopen(t *testing.T) {
	testAgentChatStreamReopen(t, true)
}

func testAgentChatStreamReopen(t *testing.T, useActor bool) {
	// The reopened stream succeeds on attempt two. Only then can the
	// separate, provider-local title request be issued.
	var outputs []string
	if useActor {
		outputs = []string{"", "", `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"title\":\"Greeting\"}"}]}`}
	}
	server, got := apiIdentityServer(t, 1, outputs...)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "fallback", DefaultModel: "shared", MaxRetries: 2,
		RetryTuning: llm.RetryTuning{BaseDelay: time.Millisecond}})
	registerAPIIdentityProvider(t, rt, server.URL, "fallback", "legacy")
	// The selected session model must win even when the provider defaults to Luna.
	chosen, err := llm.NewProvider(&llm.ProviderConfig{
		Name: "chosen", Type: "codex", BaseURL: server.URL + "/chosen",
		DefaultModel: "gpt-5.6-luna", SupportedModels: []string{"shared", "gpt-5.6-luna"},
		Codex: agentconfig.CodexConfig{IdentityMode: "full"},
	})
	require.NoError(t, err)
	require.NoError(t, rt.RegisterProvider("chosen", chosen))
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	h.SetLLMRuntime(rt)
	store := chat.NewInMemoryStorage()
	manager := chat.NewSessionManager(store, nil)
	t.Cleanup(manager.Stop)
	h.SetSessionManager(manager)
	t.Cleanup(h.CloseRuntimeEventPersistence)
	t.Cleanup(h.CloseSessionHub)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session := chat.NewSession("stream-user")
	session.SetContext(agent.PromptCacheEpochSessionContextKey, 3)
	require.NoError(t, store.Save(ctx, session))
	for i, turn := range []string{"turn-first", "turn-next"} {
		body := fmt.Sprintf(`{"messages":[{"role":"user","content":"hello"}],"user_id":"stream-user","session_id":%q,"stream":true,"turn_id":%q,"provider":"chosen","model":"shared","enable_react":%t}`, session.ID, turn, useActor)
		r := httptest.NewRequest(http.MethodPost, "/api/agent/chat", strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Accept", "text/event-stream")
		w := httptest.NewRecorder()
		h.AgentChat(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), "event: result")
		if useActor && i == 0 {
			require.Eventually(t, func() bool {
				s, err := store.Load(ctx, session.ID)
				return err == nil && s.Metadata.Title == "Greeting" && s.Metadata.TitleSource == "generated"
			}, 3*time.Second, 10*time.Millisecond, "requests including title: %d", len(got))
			require.Len(t, got, 3)
		} else {
			require.Len(t, got, 2-i)
		}
		if useActor {
			// The actor owns the durable turn ID, unlike the direct SSE path.
			stored, err := store.Load(ctx, session.ID)
			require.NoError(t, err)
			require.Len(t, stored.History, 2*(i+1))
			turn = types.TurnID(stored.History[2*i])
			require.NotEmpty(t, turn)
			require.Equal(t, "Greeting", stored.Metadata.Title)
		}
		for attempt := 0; attempt < 2-i; attempt++ {
			v := <-got
			require.Contains(t, v.Path, "/chosen/")
			require.Equal(t, "shared", v.Model)
			require.Equal(t, session.ID, v.Header.Get("Thread-Id"))
			require.Equal(t, session.ID, v.Client["session_id"])
			require.Equal(t, turn, v.Client["turn_id"])
			require.Equal(t, session.ID+":3", v.Client["x-codex-window-id"])
			require.Equal(t, v.Key, v.Header.Get("Session-Id"))
			require.Equal(t, []string{"", "first-state"}[attempt], v.Header.Get("X-Codex-Turn-State"))
		}
		if useActor && i == 0 {
			title := <-got
			require.Contains(t, title.Path, "/chosen/")
			require.Equal(t, "shared", title.Model)
			require.Contains(t, title.Client["x-codex-turn-metadata"], "thread_title")
			require.Empty(t, title.Header.Get("X-Codex-Turn-State"))
			require.NotEqual(t, session.ID, title.Client["session_id"])
			require.NotEqual(t, turn, title.Client["turn_id"])
		}
	}
}

func apiIdentityHost(t *testing.T, dir, base string, observe func(context.Context, string)) (*Handler, chat.SessionStorage, *agent.SubagentScheduler, func()) {
	t.Helper()
	store, err := chat.NewSQLiteSessionStorage(chat.DefaultPersistentSessionStorageConfig(dir))
	require.NoError(t, err)
	manager := chat.NewSessionManager(store, nil)
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	// SetRuntimeConfig would open Team stores and start unrelated supervisors.
	h.runtimeConfig = runtimecfg.DefaultRuntimeConfig()
	h.runtimeConfig.Agents.MaxDepth = 3
	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	h.sessionRuntimeStore, h.sessionEventStore = runtimeStore, runtimeStore
	if observe != nil {
		h.sessionHub = chat.NewBoundedSessionHub(func(id string) (*chat.SessionActor, error) {
			deps := h.SessionDeps(id)
			prepare := deps.OnRunPrepare
			deps.OnRunPrepare = func(ctx context.Context, session *chat.Session, resume bool) error {
				observe(ctx, id)
				return prepare(ctx, session, resume)
			}
			return runtimehost.BuildSessionActor(id, deps)
		})
	}
	h.SetSessionManager(manager)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "chosen", DefaultModel: "shared"})
	registerAPIIdentityProvider(t, rt, base, "chosen", "full")
	h.SetLLMRuntime(rt)
	a := agent.NewAgentWithLLM(&agent.Config{Name: "parent", Provider: "chosen", Model: "shared"}, nil, rt)
	scheduler := agent.NewSubagentScheduler(a, agent.SubagentSchedulerConfig{
		MaxConcurrent: 1, MaxDepth: 3, MaxAttemptsPerTask: 1,
		ChildSessionExecutor: &sessionAgentController{handler: h},
	})
	return h, store, scheduler, func() {
		h.CloseSessionHub()
		h.CloseRuntimeEventPersistence()
		manager.Stop()
		_ = a.Close()
	}
}

// Rebuild the entire host between attempts. Only the session DB and the
// scheduler's task IDs survive; no SessionActor or turn-state object does.
func TestCodexIdentityChildRestart(t *testing.T) {
	server, got := apiIdentityServer(t, 2)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const root = "tree-root"
	var parent, child string
	runPhase := func(phase string) {
		t.Helper()
		h, store, scheduler, closeHost := apiIdentityHost(t, dir, server.URL, nil)
		defer closeHost()
		if phase == "delegate" {
			s := chat.NewSession("user")
			s.ID = root
			require.NoError(t, store.Save(ctx, s))
			results, err := scheduler.RunChildren(ctx, agent.SubagentRunOptions{
				ParentSessionID: root, ParentTurnID: "root-turn", Depth: 1, BatchID: "outer",
			}, []agent.SubagentTask{{ID: "outer-task", Role: "worker", Goal: "first task"}})
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].Success)
			parent = results[0].SessionID
			require.Len(t, got, 1)
			v := <-got
			require.Equal(t, parent, v.Key)
			require.Equal(t, "turn_child_outer-task", v.Client["turn_id"])
			require.Equal(t, root, v.Client["x-codex-parent-thread-id"])
			require.Equal(t, "root-turn", v.Client["root_turn_id"])
		}
		var followTurn string
		if phase == "follow-up" {
			actor, err := h.getSessionHub().GetOrCreate(child)
			require.NoError(t, err)
			result, err := actor.SubmitPrompt(ctx, "independent question", nil, chat.SubmitPromptOption{
				TurnIDSelected: func(id string) { followTurn = id },
			})
			require.NoError(t, err)
			require.True(t, result.Success)
			require.NotEmpty(t, followTurn)
		} else {
			opts := agent.SubagentRunOptions{
				ParentSessionID: parent, Depth: 2, BatchID: "inner",
			}
			if phase == "delegate" {
				opts.ParentTurnID = "turn_child_outer-task"
				opts.ParentIdentity = llm.SessionContext{ThreadID: parent, RootID: root, TurnID: opts.ParentTurnID, RootTurnID: "root-turn"}
			}
			results, err := scheduler.RunChildren(ctx, opts, []agent.SubagentTask{
				{ID: "inner-task", ChildSessionID: child, Role: "worker", Goal: "nested task"},
			})
			require.Len(t, results, 1, "scheduler error: %v", err)
			if phase == "delegate" {
				require.False(t, results[0].Success)
				child = results[0].SessionID
				require.NotEmpty(t, child)
				require.NotEqual(t, parent, child)
			} else {
				require.NoError(t, err)
				require.True(t, results[0].Success)
				require.Equal(t, child, results[0].SessionID)
			}
		}
		require.Len(t, got, 1)
		v := <-got
		// rollbackLastUserPrompt advances the epoch *after* the failed send.
		// The retry and independent turn must see exactly one committed bump.
		persisted, err := store.Load(ctx, child)
		require.NoError(t, err)
		require.Equal(t, 1, chat.RequestSession(ctx, persisted).Epoch)
		wantKey, epoch := child, 0
		if phase != "delegate" {
			wantKey, epoch = child+"#prompt-cache-epoch-1", 1
		}
		require.Equal(t, wantKey, v.Key)
		require.Equal(t, wantKey, v.Header.Get("Session-Id"))
		require.Equal(t, fmt.Sprintf("%s:%d", child, epoch), v.Client["x-codex-window-id"])
		require.Equal(t, child, v.Header.Get("Thread-Id"))
		require.Equal(t, child, v.Client["thread_id"])
		require.Equal(t, root, v.Client["session_id"])
		require.Equal(t, parent, v.Client["x-codex-parent-thread-id"])
		require.Equal(t, "collab_spawn", v.Header.Get("X-OpenAI-Subagent"))
		require.Contains(t, v.Client["x-codex-turn-metadata"], `"subagent_kind":"thread_spawn"`)
		require.Empty(t, v.Header.Get("X-Codex-Turn-State"))
		if phase == "follow-up" {
			require.NotEqual(t, "turn_child_inner-task", followTurn)
			require.Equal(t, followTurn, v.Client["turn_id"])
			require.NotContains(t, v.Client, "parent_turn_id")
			require.NotContains(t, v.Client, "root_turn_id")
		} else {
			require.Equal(t, "turn_child_inner-task", v.Client["turn_id"])
			require.Equal(t, "turn_child_outer-task", v.Client["parent_turn_id"])
			require.Equal(t, "root-turn", v.Client["root_turn_id"])
		}
	}
	runPhase("delegate")
	runPhase("retry")
	runPhase("follow-up")
}

func TestCodexIdentityOrdinarySpawnAndFork(t *testing.T) {
	server, got := apiIdentityServer(t, 0)
	admitted := make(chan context.Context, 1)
	h, store, _, closeHost := apiIdentityHost(t, t.TempDir(), server.URL, func(ctx context.Context, id string) {
		if id == "fork-one" {
			admitted <- context.WithoutCancel(ctx)
		}
	})
	defer closeHost()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := chat.NewSession("user")
	root.SetContext(agent.PromptCacheEpochSessionContextKey, 4)
	root.AddMessage(*types.NewUserMessage("root-only-sentinel"))
	root.AddMessage(*types.NewAssistantMessage("root answer"))
	require.NoError(t, store.Save(ctx, root))
	controller := h.getAgentSessionController()
	spawn := func(runCtx context.Context, parent, child, mode string) apiIdentityWire {
		t.Helper()
		result, err := controller.Spawn(runCtx, parent, toolbroker.SpawnAgentArgs{
			ID: child, Message: "prompt-" + child, ForkTurns: mode,
			Provider: "chosen", Model: "shared", AgentType: "worker",
		})
		require.NoError(t, err)
		require.True(t, result.Queued)
		actor, ok := h.getSessionHub().Get(child)
		require.True(t, ok)
		var v apiIdentityWire
		select {
		case v = <-got:
		case <-ctx.Done():
			t.Fatalf("no HTTP request for %s: %s", child, actor.StateForInspection().Status)
		}
		require.Eventually(t, func() bool {
			return actor.StateForInspection().Status == chat.SessionIdle
		}, 5*time.Second, 10*time.Millisecond)
		require.Contains(t, string(v.Input), "prompt-"+child)
		require.Equal(t, child, v.Header.Get("Thread-Id"))
		require.Equal(t, child, v.Client["thread_id"])
		require.Equal(t, root.ID, v.Client["session_id"])
		require.Equal(t, parent, v.Client["x-codex-parent-thread-id"])
		require.Equal(t, "collab_spawn", v.Header.Get("X-OpenAI-Subagent"))
		require.Empty(t, v.Header.Get("X-Codex-Turn-State"))
		require.NotEmpty(t, v.Client["turn_id"])
		require.NotEqual(t, agent.TurnIDFromContext(runCtx), v.Client["turn_id"])
		require.Equal(t, agent.TurnIDFromContext(runCtx), v.Client["parent_turn_id"])
		require.JSONEq(t, v.Client["x-codex-turn-metadata"], v.Header.Get("X-Codex-Turn-Metadata"))
		require.Equal(t, v.Key, v.Header.Get("Session-Id"))
		return v
	}
	rootCtx := agent.WithTurnID(ctx, "root-turn")
	fresh := spawn(rootCtx, root.ID, "fresh", "none")
	require.NotContains(t, string(fresh.Input), "root-only-sentinel")
	require.Equal(t, "root-turn", fresh.Client["root_turn_id"])
	require.Equal(t, "fresh", fresh.Key)

	// A fork shares the prefix, never the parent's cache generation.
	first := spawn(rootCtx, root.ID, "fork-one", "all")
	require.Contains(t, string(first.Input), "root-only-sentinel")
	require.Equal(t, "root-turn", first.Client["root_turn_id"])
	require.Equal(t, "fork-one", first.Key)
	require.Equal(t, "fork-one:0", first.Client["x-codex-window-id"])

	// Use the first actor's actual admitted context, not a reconstructed
	// ParentIdentity. Its history has now been flushed for the last-N fork.
	require.Len(t, admitted, 1)
	parentCtx := <-admitted
	require.Equal(t, first.Client["turn_id"], agent.TurnIDFromContext(parentCtx))
	second := spawn(parentCtx, "fork-one", "fork-two", "2")
	require.Contains(t, string(second.Input), "prompt-fork-one")
	require.NotContains(t, string(second.Input), "root-only-sentinel")
	require.Equal(t, "root-turn", second.Client["root_turn_id"])
	require.Equal(t, "fork-two", second.Key)
	require.Equal(t, "fork-two:0", second.Client["x-codex-window-id"])
	actor, ok := h.getSessionHub().Get("fork-two")
	require.True(t, ok)
	reply, err := actor.SubmitPrompt(ctx, "independent question", nil)
	require.NoError(t, err)
	require.True(t, reply.Success)
	require.Len(t, got, 1)
	follow := <-got
	require.Equal(t, second.Key, follow.Key)
	require.Equal(t, root.ID, follow.Client["session_id"])
	require.Equal(t, "fork-one", follow.Client["x-codex-parent-thread-id"])
	require.NotEqual(t, second.Client["turn_id"], follow.Client["turn_id"])
	require.NotContains(t, follow.Client, "parent_turn_id")
	require.NotContains(t, follow.Client, "root_turn_id")
	require.Empty(t, follow.Header.Get("X-Codex-Turn-State"))
}

// Stop the writer process after the real SQLite transaction, before the
// coordinator can admit a worker. No task has had a chance to run yet.
type exitAfterBatchCommit struct{ subagentbatch.BatchStore }

func (s exitAfterBatchCommit) CreateBatch(ctx context.Context, b *subagentbatch.SubagentBatch, tasks []subagentbatch.SubagentTaskRecord) (bool, error) {
	created, err := s.BatchStore.CreateBatch(ctx, b, tasks)
	if created && err == nil {
		os.Exit(73)
	}
	return created, err
}

func TestCodexIdentityQueuedBatchProcessReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	phase := os.Getenv("AICLI_TEST_IDENTITY_PHASE")
	if phase == "" {
		dir := t.TempDir()
		server, got := apiIdentityServer(t, 0)
		for _, step := range []string{"commit", "replay"} {
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCodexIdentityQueuedBatchProcessReplay$")
			cmd.Env = append(os.Environ(), "AICLI_TEST_IDENTITY_PHASE="+step, "AICLI_TEST_IDENTITY_DIR="+dir, "AICLI_TEST_IDENTITY_URL="+server.URL)
			out, err := cmd.CombinedOutput()
			if step == "commit" {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit, "%s", out)
				require.Equal(t, 73, exit.ExitCode(), "%s", out)
				require.Len(t, got, 1, "only the outer task ran before exit")
			} else {
				require.NoError(t, err, "%s", out)
			}
		}
		require.Len(t, got, 2)
		outer, child := <-got, <-got
		require.Equal(t, "tree-root", child.Client["session_id"])
		require.Equal(t, outer.Client["thread_id"], child.Client["x-codex-parent-thread-id"])
		require.Equal(t, outer.Client["turn_id"], child.Client["parent_turn_id"])
		require.Equal(t, "durable-root-turn", child.Client["root_turn_id"])
		require.Equal(t, "turn_child_queued-task", child.Client["turn_id"])
		require.NotEmpty(t, child.Key)
		require.NotEqual(t, outer.Key, child.Key)
		require.Equal(t, child.Key, child.Header.Get("Thread-Id"))
		require.Equal(t, child.Key, child.Header.Get("Session-Id"))
		require.Equal(t, child.Key+":0", child.Client["x-codex-window-id"])
		require.Empty(t, child.Header.Get("X-Codex-Turn-State"))
		return
	}

	dir := os.Getenv("AICLI_TEST_IDENTITY_DIR")
	require.NotEmpty(t, dir)
	_, sessions, scheduler, closeHost := apiIdentityHost(t, dir, os.Getenv("AICLI_TEST_IDENTITY_URL"), nil)
	defer closeHost()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: filepath.Join(dir, "batch.db")})
	require.NoError(t, err)
	defer store.Close()
	if phase == "commit" {
		root := chat.NewSession("user")
		root.ID = "tree-root"
		require.NoError(t, sessions.Save(ctx, root))
		results, err := scheduler.RunChildren(ctx, agent.SubagentRunOptions{
			ParentSessionID: root.ID, ParentTurnID: "durable-root-turn", Depth: 1, BatchID: "outer",
		}, []agent.SubagentTask{{ID: "outer-task", Role: "worker", Goal: "outer"}})
		require.NoError(t, err)
		require.Len(t, results, 1)
		require.True(t, results[0].Success)
		parent := results[0].SessionID
		coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{Store: exitAfterBatchCommit{store}, Scheduler: scheduler})
		_, err = coordinator.StartBackground(ctx, agent.BatchStartOptions{
			ParentSessionID: parent, ParentTurnID: "turn_child_outer-task", Depth: 2, RootScopeID: "not-the-root", IdempotencyKey: "retry",
			ParentIdentity: llm.SessionContext{ThreadID: parent, TurnID: "turn_child_outer-task", RootID: root.ID, RootTurnID: "durable-root-turn"},
		}, []agent.SubagentTask{{ID: "queued-task", Role: "worker", Goal: "durable task"}})
		t.Fatalf("expected process exit after commit: %v", err)
	}

	// Production admission is triggered by an idempotent retry, not a startup
	// sweep. Only the parent session and key identify the original request.
	require.Equal(t, "replay", phase)
	batches, err := store.ListBatches(ctx, subagentbatch.BatchFilter{Status: []subagentbatch.BatchStatus{subagentbatch.BatchQueued}})
	require.NoError(t, err)
	require.Len(t, batches, 1)
	queued := batches[0]
	coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{Store: store, Scheduler: scheduler})
	defer coordinator.Shutdown(ctx, "test complete")
	batch, err := coordinator.StartBackground(ctx, agent.BatchStartOptions{
		ParentSessionID: queued.ParentSessionID, IdempotencyKey: queued.IdempotencyKey, Depth: 2,
	}, []agent.SubagentTask{{ID: "must-not-run", Role: "worker", Goal: "replacement"}})
	require.NoError(t, err)
	require.Equal(t, queued.BatchID, batch.BatchID)
	var settled *subagentbatch.SubagentBatch
	require.Eventually(t, func() bool {
		settled, err = store.GetBatch(ctx, queued.BatchID)
		return err == nil && settled != nil && settled.Status.Terminal()
	}, 15*time.Second, 20*time.Millisecond)
	require.Equal(t, subagentbatch.BatchCompleted, settled.Status)
	tasks, err := store.ListTasks(ctx, queued.BatchID)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Equal(t, "queued-task", tasks[0].TaskID)
	require.Equal(t, subagentbatch.TaskSucceeded, tasks[0].Status)
	require.NotEmpty(t, tasks[0].ChildSessionID)
}
