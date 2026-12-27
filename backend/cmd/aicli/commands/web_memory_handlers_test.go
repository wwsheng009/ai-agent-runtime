package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestLocalWebMemoryAndCLIExposeSameDeferredReceipt(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	configPath := filepath.Join(root, "runtime.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("memory:\n  mode: on\n"), 0o600))
	store, err := memorystore.New(memorystore.Config{ProjectRoot: root, Mode: "on"})
	require.NoError(t, err)
	defer store.Close()
	storage := runtimechat.NewInMemoryStorage()
	manager := runtimechat.NewSessionManager(storage, nil)
	defer manager.Stop()
	s := runtimechat.NewSession("owner")
	s.SetContext(sessionmeta.WorkspacePath, root)
	msg := types.NewUserMessage("not for diagnostics")
	msg.Metadata.Set(types.MetadataKeyTurnID, "turn")
	s.AddMessage(*msg)
	receipt, err := storage.SaveWithTurnCapture(ctx, s, runtimechat.TurnCaptureReceipt{SessionID: s.ID, TurnID: "turn"})
	require.NoError(t, err)
	require.NoError(t, storage.DeferTurnCaptureReceipt(ctx, receipt.ID, "capture_workspace_mismatch", time.Now().Add(time.Hour)))
	before, err := storage.GetTurnCaptureReceipt(ctx, receipt.ID)
	require.NoError(t, err)
	rt := memoryruntime.New(store, &memoryruntime.ChatSessionSource{Manager: manager, UserID: s.UserID}, nil, store,
		memoryruntime.Config{Mode: "on", ProjectKey: store.ProjectKey(), Workspace: root})
	session := &ChatSession{RuntimeSession: s, WorkspaceAnchor: root, RuntimeConfigPath: configPath,
		LocalRuntimeHost: &localChatRuntimeHost{MemoryRuntime: rt}}
	previous := chatDebugDisplaySessionProvider
	RegisterChatDebugDisplayProvider(func() *ChatSession { return session })
	t.Cleanup(func() { chatDebugDisplaySessionProvider = previous })
	preview := func(path string) memoryruntime.MemoryBacklogReport {
		t.Helper()
		rec := httptest.NewRecorder()
		HandleChatWebAPIMemory(rec, httptest.NewRequest(http.MethodGet, ChatWebAPIMemoryPath+path, nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var payload struct {
			Backlog memoryruntime.MemoryBacklogReport
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		require.NotNil(t, payload.Backlog.Receipts)
		return payload.Backlog
	}
	commands := []string{"/memory status", "/memory jobs backlog"}
	render := func(cmd string) string {
		t.Helper()
		result, handled, err := tryExecuteStructuredChatCommand(session, cmd)
		require.NoError(t, err)
		require.True(t, handled)
		text := ui.RenderDocumentPlain(result.Document())
		require.Contains(t, text, "capture_workspace_mismatch:1")
		require.NotContains(t, text, "not for diagnostics")
		return text
	}
	// The project database is absent. Only session-side counters are known.
	partial := preview("")
	require.False(t, partial.JobsAvailable)
	require.False(t, partial.Receipts.OutcomesAvailable)
	require.Equal(t, 1, partial.Receipts.ByState["deferred"])
	for _, cmd := range commands {
		text := render(cmd)
		require.Contains(t, text, "回执与项目任务关联不可用")
		require.Contains(t, text, "Job 数据不可用")
		require.NotContains(t, text, "no_job=")
	}
	require.NoFileExists(t, store.DBPath())
	_, err = store.SchemaVersion()
	require.NoError(t, err)
	for _, path := range []string{"", "/backlog"} {
		report := preview(path)
		require.True(t, report.JobsAvailable)
		require.Equal(t, 1, report.Receipts.DeferredNoJob)
		require.Zero(t, report.Scanned)
	}
	for _, cmd := range commands {
		require.Contains(t, render(cmd), "deferred_no_job=1")
	}
	after, err := storage.GetTurnCaptureReceipt(ctx, receipt.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestLocalWebMemoryStatusAndRecallTrace(t *testing.T) {
	ctx := context.Background()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", InjectionMode: "notes",
		RecallTraceEnabled: true, RecallTraceSampleRate: 1,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	record, err := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "session-web-memory", Kind: "decision", Text: "Web memory status is read-only.",
		Confidence: 0.9, SourceHash: "web-memory-hash", SourceRevision: 1,
	})
	require.NoError(t, err)
	_, err = store.PromoteCandidate(ctx, record.ID)
	require.NoError(t, err)
	_, err = store.SelectForInjectV2(memorystore.InjectOptions{
		SessionID: "session-web-memory", Query: "web memory", Limit: 5, TokenBudget: 900,
	})
	require.NoError(t, err)

	session := &ChatSession{
		RuntimeSession: &runtimechat.Session{ID: "session-web-memory"},
		LocalRuntimeHost: &localChatRuntimeHost{
			MemoryRuntime: &memoryruntime.Runtime{
				Store:  store,
				Config: memoryruntime.Config{Mode: "on", ProjectKey: store.ProjectKey()},
			},
		},
	}
	previous := chatDebugDisplaySessionProvider
	RegisterChatDebugDisplayProvider(func() *ChatSession { return session })
	t.Cleanup(func() { chatDebugDisplaySessionProvider = previous })

	request := httptest.NewRequest(http.MethodGet, ChatWebAPIMemoryPath, nil)
	response := httptest.NewRecorder()
	HandleChatWebAPIMemory(response, request)
	require.Equal(t, http.StatusOK, response.Code)

	var payload map[string]interface{}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.Equal(t, true, payload["available"])
	require.Equal(t, "on", payload["mode"])
	backlog := payload["backlog"].(map[string]interface{})
	require.Nil(t, backlog["receipts"])
	require.Equal(t, true, backlog["jobs_available"])
	require.Equal(t, float64(1), backlog["promoted"])
	require.Contains(t, memoryCaptureLines(memoryruntime.MemoryBacklogReport{}), "回执数据不可用（需绑定本工作区会话库）")
	status, ok := payload["status"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, float64(1), status["total"])
	recall, ok := payload["recall_traces"].([]interface{})
	require.True(t, ok)
	require.Len(t, recall, 1)
	require.Equal(t, true, recall[0].(map[string]interface{})["injected"])
}

func TestLocalWebMemoryModeOffDoesNotExposeStore(t *testing.T) {
	previous := chatDebugDisplaySessionProvider
	RegisterChatDebugDisplayProvider(func() *ChatSession { return nil })
	t.Cleanup(func() { chatDebugDisplaySessionProvider = previous })

	request := httptest.NewRequest(http.MethodGet, ChatWebAPIMemoryPath, nil)
	response := httptest.NewRecorder()
	HandleChatWebAPIMemory(response, request)
	require.Equal(t, http.StatusOK, response.Code)

	var payload map[string]interface{}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.Equal(t, false, payload["available"])
	require.Equal(t, "off", payload["mode"])
	require.Equal(t, "mode_off", payload["reason"])
	records, ok := payload["records"].([]interface{})
	require.True(t, ok)
	require.Empty(t, records)
	_, ok = payload["config"]
	require.True(t, ok)
}

func TestLocalWebMemoryRecordsEndpointListsAndFilters(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	memoryRoot := memorystore.ResolveRoot(root, "")
	store, err := memorystore.New(memorystore.Config{
		Root: memoryRoot, Mode: "on", InjectionMode: "notes",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	active, err := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "session-records", Kind: "decision",
		Text: "Use SQLite for durable project memory.", Confidence: 0.9,
		SourceHash: "records-active", SourceRevision: 1,
	})
	require.NoError(t, err)
	_, err = store.PromoteCandidate(ctx, active.ID)
	require.NoError(t, err)
	candidate, err := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "session-records", Kind: "fact",
		Text: "The web client runs on loopback only.", Confidence: 0.8,
		SourceHash: "records-candidate", SourceRevision: 1,
	})
	require.NoError(t, err)

	session := &ChatSession{
		WorkspaceAnchor: root,
		RuntimeSession:  &runtimechat.Session{ID: "session-records"},
		LocalRuntimeHost: &localChatRuntimeHost{
			MemoryRuntime: &memoryruntime.Runtime{
				Store:  store,
				Config: memoryruntime.Config{Mode: "on", ProjectKey: store.ProjectKey()},
			},
		},
	}
	previous := chatDebugDisplaySessionProvider
	RegisterChatDebugDisplayProvider(func() *ChatSession { return session })
	t.Cleanup(func() { chatDebugDisplaySessionProvider = previous })

	get := func(path string) (int, map[string]interface{}) {
		response := httptest.NewRecorder()
		HandleChatWebAPIMemory(response, httptest.NewRequest(http.MethodGet, path, nil))
		var payload map[string]interface{}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
		return response.Code, payload
	}

	code, payload := get(ChatWebAPIMemoryPath + "/records")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, true, payload["available"])
	require.Equal(t, store.ProjectKey(), payload["project_key"])
	items, ok := payload["items"].([]interface{})
	require.True(t, ok)
	require.Len(t, items, 1)
	require.Equal(t, active.ID, items[0].(map[string]interface{})["id"])

	code, payload = get(ChatWebAPIMemoryPath + "/records?status=candidate")
	require.Equal(t, http.StatusOK, code)
	items, ok = payload["items"].([]interface{})
	require.True(t, ok)
	require.Len(t, items, 1)
	require.Equal(t, candidate.ID, items[0].(map[string]interface{})["id"])

	code, payload = get(ChatWebAPIMemoryPath + "/records?status=active,candidate&q=loopback")
	require.Equal(t, http.StatusOK, code)
	items, ok = payload["items"].([]interface{})
	require.True(t, ok)
	require.Len(t, items, 1)
	require.Equal(t, candidate.ID, items[0].(map[string]interface{})["id"])

	code, payload = get(ChatWebAPIMemoryPath + "/records?status=active&kind=decision")
	require.Equal(t, http.StatusOK, code)
	items, ok = payload["items"].([]interface{})
	require.True(t, ok)
	require.Len(t, items, 1)
	require.Equal(t, active.ID, items[0].(map[string]interface{})["id"])

	code, payload = get(ChatWebAPIMemoryPath + "/records?status=bogus")
	require.Equal(t, http.StatusBadRequest, code)
	errBody, ok := payload["error"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "memory_invalid_filter", errBody["code"])
}

func TestLocalWebMemoryRecordsPaginationAndProjectPayload(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	memoryRoot := memorystore.ResolveRoot(root, "")
	store, err := memorystore.New(memorystore.Config{
		Root: memoryRoot, Mode: "on", InjectionMode: "notes",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	for _, text := range []string{"Memory one", "Memory two", "Memory three"} {
		record, err := store.InsertCandidate(ctx, memorystore.Candidate{
			SessionID: "session-pages", Kind: "fact", Text: text,
			Confidence: 0.7, SourceHash: "records-page-" + text,
			SourceRevision: 1,
		})
		require.NoError(t, err)
		_, err = store.PromoteCandidate(ctx, record.ID)
		require.NoError(t, err)
	}

	session := &ChatSession{
		WorkspaceAnchor: root,
		RuntimeSession:  &runtimechat.Session{ID: "session-pages"},
		LocalRuntimeHost: &localChatRuntimeHost{
			MemoryRuntime: &memoryruntime.Runtime{
				Store:  store,
				Config: memoryruntime.Config{Mode: "on", ProjectKey: store.ProjectKey()},
			},
		},
	}
	previous := chatDebugDisplaySessionProvider
	RegisterChatDebugDisplayProvider(func() *ChatSession { return session })
	t.Cleanup(func() { chatDebugDisplaySessionProvider = previous })

	response := httptest.NewRecorder()
	HandleChatWebAPIMemory(response, httptest.NewRequest(
		http.MethodGet, ChatWebAPIMemoryPath+"/records?limit=2", nil))
	require.Equal(t, http.StatusOK, response.Code)
	var page map[string]interface{}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
	items, ok := page["items"].([]interface{})
	require.True(t, ok)
	require.Len(t, items, 2)
	nextCursor, ok := page["next_cursor"].(string)
	require.True(t, ok)
	require.NotEmpty(t, nextCursor)

	response = httptest.NewRecorder()
	HandleChatWebAPIMemory(response, httptest.NewRequest(
		http.MethodGet, ChatWebAPIMemoryPath+"/records?limit=2&cursor="+nextCursor, nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
	items, ok = page["items"].([]interface{})
	require.True(t, ok)
	require.Len(t, items, 1)

	response = httptest.NewRecorder()
	HandleChatWebAPIMemory(response, httptest.NewRequest(
		http.MethodGet, ChatWebAPIMemoryPath+"?q=Memory&limit=2", nil))
	require.Equal(t, http.StatusOK, response.Code)
	var payload map[string]interface{}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	records, ok := payload["records"].([]interface{})
	require.True(t, ok)
	require.Len(t, records, 2)
	require.Equal(t, memoryRoot, payload["workspace_path"])
	require.Equal(t, store.ProjectKey(), payload["project_key"])
	config, ok := payload["config"].(map[string]interface{})
	require.True(t, ok)
	require.Contains(t, config, "generation")
	pageInfo, ok := payload["records_page"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, float64(2), pageInfo["limit"])
}

// TestLocalWebMemoryReportsConfigVsRuntimeMode 锁定配置与运行态分离：
// 当前进程的 memory runtime 可以是 off（启动时初始化），但合并后的
// runtime.yaml 已经是 on；页面必须同时看到两个值，不能误报“没有配置”。
func TestLocalWebMemoryReportsConfigVsRuntimeMode(t *testing.T) {
	root := t.TempDir()
	runtimePath := filepath.Join(root, ".aicli", "runtime.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(runtimePath), 0o755))
	require.NoError(t, os.WriteFile(runtimePath, []byte(`memory:
  mode: on
  generation:
    provider: merged-provider
    model: merged-model
`), 0o644))

	session := &ChatSession{
		WorkspaceAnchor:   root,
		RuntimeConfigPath: runtimePath,
		RuntimeSession:    &runtimechat.Session{ID: "session-mode-mismatch"},
		LocalRuntimeHost: &localChatRuntimeHost{
			MemoryRuntime: &memoryruntime.Runtime{
				Config: memoryruntime.Config{Mode: "off"},
			},
		},
	}
	previous := chatDebugDisplaySessionProvider
	RegisterChatDebugDisplayProvider(func() *ChatSession { return session })
	t.Cleanup(func() { chatDebugDisplaySessionProvider = previous })

	response := httptest.NewRecorder()
	HandleChatWebAPIMemory(response, httptest.NewRequest(http.MethodGet, ChatWebAPIMemoryPath, nil))
	require.Equal(t, http.StatusOK, response.Code)
	var payload map[string]interface{}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.Equal(t, false, payload["available"])
	require.Equal(t, "off", payload["mode"])
	require.Equal(t, "on", payload["config_mode"])
	config, ok := payload["config"].(map[string]interface{})
	require.True(t, ok)
	generation, ok := config["generation"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "merged-provider", generation["provider"])
	require.Equal(t, "merged-model", generation["model"])
}

// TestLocalWebMemoryConfigUsesSessionRuntimeLayers 复现网页现象：配置页通过
// session.Config 读取到用户/项目层合并后的 mode=on；记忆页也必须走同一份
// 合并配置，而不能因为传 nil 配置或使用 host.RuntimeConfig 旧快照而显示 off。
func TestLocalWebMemoryConfigUsesSessionRuntimeLayers(t *testing.T) {
	resetChatRuntimeConfigCacheForTest()
	t.Cleanup(resetChatRuntimeConfigCacheForTest)
	_ = isolateWebHome(t)

	workspace := t.TempDir()
	t.Chdir(workspace)
	runtimePath := filepath.Join(workspace, ".aicli", "runtime.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(runtimePath), 0o755))
	require.NoError(t, os.WriteFile(runtimePath, []byte(`memory:
  mode: on
  generation:
    provider: project-provider
    model: project-model
`), 0o644))

	session := &ChatSession{
		WorkspaceAnchor: workspace,
		RuntimeSession:  &runtimechat.Session{ID: "session-layer-config"},
		Config:          &agentconfig.Config{},
		LocalRuntimeHost: &localChatRuntimeHost{
			RuntimeConfig: runtimecfg.DefaultRuntimeConfig(),
			MemoryRuntime: &memoryruntime.Runtime{
				Config: memoryruntime.Config{Mode: "off"},
			},
		},
	}
	previous := chatDebugDisplaySessionProvider
	RegisterChatDebugDisplayProvider(func() *ChatSession { return session })
	t.Cleanup(func() { chatDebugDisplaySessionProvider = previous })

	response := httptest.NewRecorder()
	HandleChatWebAPIMemory(response, httptest.NewRequest(http.MethodGet, ChatWebAPIMemoryPath, nil))
	require.Equal(t, http.StatusOK, response.Code)
	var payload map[string]interface{}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	require.Equal(t, "off", payload["mode"], "runtime snapshot stays off")
	require.Equal(t, "on", payload["config_mode"], "merged config must still be on")
	config, ok := payload["config"].(map[string]interface{})
	require.True(t, ok)
	generation, ok := config["generation"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "project-provider", generation["provider"])
	require.Equal(t, "project-model", generation["model"])
}
