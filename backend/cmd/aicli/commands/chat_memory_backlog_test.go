package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestMemoryBacklogReleaseLocal(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	configPath := filepath.Join(root, "runtime.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("memory:\n  mode: on\n"), 0o600))
	store, err := memorystore.New(memorystore.Config{ProjectRoot: root, Mode: "on"})
	require.NoError(t, err)
	defer store.Close()
	db, err := chat.OpenPersistentSessionStorage(chat.DefaultPersistentSessionStorageConfig(t.TempDir()))
	require.NoError(t, err)
	manager := chat.NewSessionManager(db, nil)
	defer manager.Stop()
	rt := memoryruntime.New(store, &memoryruntime.ChatSessionSource{Manager: manager, UserID: "owner"}, nil, store,
		memoryruntime.Config{Mode: "on", ProjectKey: store.ProjectKey(), Workspace: root, TurnDigestEnabled: true})
	session := &ChatSession{RuntimeSession: chat.NewSession("owner"), WorkspaceAnchor: root, RuntimeConfigPath: configPath,
		LocalRuntimeHost: &localChatRuntimeHost{MemoryRuntime: rt}}
	_, err = store.RecordTurnDigest(ctx, memorystore.TurnDigest{
		SessionID: "other-session", SessionGeneration: 1, TurnID: "old", MessageSeqEnd: 2,
		Outcome: "success", AssistantText: "private content",
	})
	require.NoError(t, err)
	_, err = rt.RunPendingTurnDigests(ctx, memoryruntime.TriggerStartup)
	require.NoError(t, err)
	report, err := rt.PreviewJobBacklog(ctx, 10)
	require.NoError(t, err)
	require.Len(t, report.LocalReviews, 1)
	id := report.LocalReviews[0].ID
	render := func(args string) string {
		t.Helper()
		result, handled, err := tryExecuteStructuredChatCommand(session, "/memory jobs backlog"+args)
		require.NoError(t, err)
		require.True(t, handled)
		text := ui.RenderDocumentPlain(result.Document())
		require.NotContains(t, text, "other-session")
		require.NotContains(t, text, "private content")
		return text
	}
	require.Contains(t, render(""), "review_id="+id)
	target := " --release-local " + id
	require.Contains(t, render(target+" --apply"), "用法")
	require.Contains(t, render(target), "eligible=1 applied=0")
	require.Contains(t, render(target+" --apply --yes"), "applied=1")
	require.Contains(t, render(target), "eligible=0 applied=0")
	require.NotContains(t, render(""), id)
}

func TestMemoryBacklogRemoteReleaseLocal(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	session := &ChatSession{WorkspaceAnchor: t.TempDir()}
	requests := make(chan map[string]any, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/runtime/memory/jobs/backlog-recover" ||
			r.URL.Query().Get("workspace_path") != session.WorkspaceAnchor {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- body
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	caller := &aicliRuntimeServerChatExecutor{serverURL: server.URL}
	args := []string{"backlog", "--release-local", id}
	executeRemoteMemoryJobsCommand(session, caller, args)
	executeRemoteMemoryJobsCommand(session, caller, append(args, "--apply", "--yes"))
	require.Len(t, requests, 2)
	for _, apply := range []bool{false, true} {
		require.Equal(t, map[string]any{"mode": "release_local", "review_id": id,
			"limit": float64(1), "apply": apply, "confirm": apply}, <-requests)
	}
}

func TestParseMemoryBacklogOptions(t *testing.T) {
	const target = "--release-local 0123456789abcdef0123456789abcdef"
	for _, invalid := range []string{
		"--release-local", "--release-local job_id", "50 " + target, target + " --limit 1",
		target + " --retry", "--dead-letter " + target, target + " --class ready",
		target + " --apply", target + " --reason --yes --apply", target + " --dry-run --apply --yes",
	} {
		_, ok := parseMemoryBacklogOptions(invalid)
		require.False(t, ok, invalid)
	}
	preview, valid := parseMemoryBacklogOptions("")
	require.True(t, valid)
	require.Equal(t, 100, preview.limit)
	require.Empty(t, preview.mode)

	recovery, valid := parseMemoryBacklogOptions(
		"50 --retry --class invalid_json --apply --yes --reason operator",
	)
	require.True(t, valid)
	require.Equal(t, 50, recovery.limit)
	require.Equal(t, memoryruntime.BacklogRecoveryRetry, recovery.mode)
	require.Equal(t, memoryruntime.BacklogClassInvalidJSON, recovery.class)
	require.True(t, recovery.apply)
	require.Equal(t, "operator", recovery.reason)

	route, valid := parseMemoryBacklogOptions("1 --retry --class provider_route --dry-run")
	require.True(t, valid)
	require.Equal(t, memoryruntime.BacklogClassProviderRoute, route.class)
	require.False(t, route.apply)
	_, valid = parseMemoryBacklogOptions("--retry --class unsupported")
	require.False(t, valid)

	_, valid = parseMemoryBacklogOptions("--class auth")
	require.False(t, valid, "class filtering requires a recovery mode")

	_, valid = parseMemoryBacklogOptions("--retry --dead-letter")
	require.False(t, valid)

	_, valid = parseMemoryBacklogOptions("--retry --apply --dry-run")
	require.False(t, valid)
}

func TestParseMemoryBackfillOptions(t *testing.T) {
	limit, apply, valid := parseMemoryBackfillOptions("")
	require.True(t, valid)
	require.Equal(t, 20, limit)
	require.False(t, apply)

	limit, apply, valid = parseMemoryBackfillOptions("50 --apply --yes")
	require.True(t, valid)
	require.Equal(t, 50, limit)
	require.True(t, apply)

	_, _, valid = parseMemoryBackfillOptions("--apply --dry-run")
	require.False(t, valid)
}
