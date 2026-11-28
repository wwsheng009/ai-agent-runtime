package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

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
}
