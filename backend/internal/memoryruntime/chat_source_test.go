package memoryruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestChatSessionSourceListsAndReadsCanonicalTranscript(t *testing.T) {
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer manager.Stop()
	ctx := context.Background()
	session, err := manager.Create(ctx, "user-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	session.Metadata.Context[sessionmeta.WorkspacePath] = "/workspace/demo"
	session.AddMessage(*types.NewUserMessage("remember this project decision"))
	session.AddMessage(*types.NewToolMessage("call-1", strings.Repeat("x", 2000)))
	if err := manager.Update(ctx, session); err != nil {
		t.Fatalf("Update: %v", err)
	}
	source := &ChatSessionSource{Manager: manager, UserID: "user-1", MaxToolOutputRunes: 100}
	sessions, err := source.ListSessions(ctx, "/workspace/demo", 10)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions = %d, %v", len(sessions), err)
	}
	if sessions[0].WorkspacePath != "/workspace/demo" || sessions[0].IsSubagent {
		t.Fatalf("unexpected session ref: %+v", sessions[0])
	}
	transcript, err := source.ReadTranscript(ctx, sessions[0], 10)
	if err != nil {
		t.Fatalf("ReadTranscript: %v", err)
	}
	if len(transcript.Messages) != 2 || transcript.Hash == "" || transcript.Revision < 2 {
		t.Fatalf("unexpected transcript: %+v", transcript)
	}
	if !transcript.Messages[1].Truncated {
		t.Fatal("large tool output must be truncated")
	}
	if len([]rune(transcript.Messages[1].Content)) > 140 {
		t.Fatalf("tool output not bounded: %d runes", len([]rune(transcript.Messages[1].Content)))
	}
}

func TestChatSessionSourceMarksSubagent(t *testing.T) {
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer manager.Stop()
	ctx := context.Background()
	session, err := manager.Create(ctx, "user-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	session.Metadata.Context[sessionmeta.WorkspacePath] = "/workspace/demo"
	session.Metadata.Context[agentcontrol.SessionContextParentSessionID] = "parent"
	session.Metadata.Context[agentcontrol.SessionContextAgentType] = "worker"
	if err := manager.Update(ctx, session); err != nil {
		t.Fatalf("Update: %v", err)
	}
	source := &ChatSessionSource{Manager: manager, UserID: "user-1"}
	sessions, err := source.ListSessions(ctx, "/workspace/demo", 10)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions = %d, %v", len(sessions), err)
	}
	if !sessions[0].IsSubagent {
		t.Fatalf("expected subagent ref: %+v", sessions[0])
	}
}

func TestChatSessionSourceReadsTranscriptWindow(t *testing.T) {
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer manager.Stop()
	ctx := context.Background()
	session, err := manager.Create(ctx, "user-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	session.Metadata.Context[sessionmeta.WorkspacePath] = "/workspace/demo"
	session.AddMessage(*types.NewUserMessage("first question"))
	session.AddMessage(*types.NewAssistantMessage("first answer"))
	session.AddMessage(*types.NewUserMessage("second question"))
	session.AddMessage(*types.NewAssistantMessage("second answer"))
	if err := manager.Update(ctx, session); err != nil {
		t.Fatalf("Update: %v", err)
	}
	source := &ChatSessionSource{Manager: manager, UserID: "user-1"}
	transcript, err := source.ReadTranscriptWindow(ctx, SessionRef{
		ID: session.ID, WorkspacePath: "/workspace/demo",
	}, 3, 4, 10)
	if err != nil {
		t.Fatalf("ReadTranscriptWindow: %v", err)
	}
	if transcript.Revision != 4 {
		t.Fatalf("revision = %d, want 4", transcript.Revision)
	}
	if len(transcript.Messages) != 2 {
		t.Fatalf("window messages = %d, want 2: %+v", len(transcript.Messages), transcript.Messages)
	}
	if transcript.Messages[0].Role != "user" || transcript.Messages[0].Content != "second question" {
		t.Fatalf("unexpected first window message: %+v", transcript.Messages[0])
	}
	if transcript.Messages[1].Role != "assistant" || transcript.Messages[1].Content != "second answer" {
		t.Fatalf("unexpected second window message: %+v", transcript.Messages[1])
	}
	if transcript.Hash == "" {
		t.Fatal("window transcript hash is empty")
	}
}

func TestChatSessionSourceReadsCanonicalWindowWithLegacyDuplicateRows(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sessionDir := filepath.Join(root, "sessions")
	sessionCfg := chat.DefaultPersistentSessionStorageConfig(sessionDir)
	sessionCfg.Path = filepath.Join(sessionDir, "sessions.sqlite")
	sessionCfg.ImportLegacyJSON = false
	storage, err := chat.NewSQLiteSessionStorage(sessionCfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = storage.CloseStorage() })

	session := chat.NewSession("canonical-window-user")
	session.SetContext(sessionmeta.WorkspacePath, root)
	session.AddMessage(*types.NewUserMessage("investigate duplicate canonical rows"))
	assistant := *types.NewAssistantMessage("duplicate answer")
	session.AddMessage(assistant)
	require.NoError(t, storage.Save(ctx, session))

	// Reproduce a pre-fix append: the same assistant identity is stored again at
	// the next canonical seq. Render paths collapse it, but turn capture receipts
	// hash the full canonical ledger, so extraction must still see every row.
	payload, err := json.Marshal(assistant)
	require.NoError(t, err)
	sum := sha256.Sum256(payload)
	db, err := sqliteutil.OpenFile(sessionCfg.Path, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.ExecContext(ctx, `
INSERT INTO session_messages(
    session_id, seq, payload_json, artifact_path, preview_json, role, turn_id,
    tool_call_count, tool_result, content_part_count, byte_count, sha256, identity_hash, created_at
) VALUES (?, 3, ?, NULL, NULL, 'assistant', '', -1, -1, -1, ?, ?, NULL, ?)
`, session.ID, payload, len(payload), hex.EncodeToString(sum[:]), time.Now().UTC().Format(time.RFC3339Nano))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE sessions SET message_count = 3 WHERE id = ?`, session.ID)
	require.NoError(t, err)

	manager := chat.NewSessionManager(storage, nil)
	t.Cleanup(manager.Stop)
	source := &ChatSessionSource{Manager: manager}
	transcript, err := readTranscriptRange(ctx, source, SessionRef{ID: session.ID}, 1, 3, 10)
	require.NoError(t, err)
	require.Len(t, transcript.Messages, 3, "canonical window must keep every stored row")
	require.Equal(t, []int{1, 2, 3}, []int{
		transcript.Messages[0].Seq, transcript.Messages[1].Seq, transcript.Messages[2].Seq,
	})
	require.Equal(t, "duplicate answer", transcript.Messages[2].Content)
	require.NoError(t, verifyTranscriptCoverage(transcript, 1, 3))

	legacy, err := source.ReadTranscript(ctx, SessionRef{ID: session.ID}, 10)
	require.NoError(t, err)
	require.Len(t, legacy.Messages, 3, "legacy canonical reads must keep every stored row")
	require.Equal(t, []int{1, 2, 3}, []int{
		legacy.Messages[0].Seq, legacy.Messages[1].Seq, legacy.Messages[2].Seq,
	})
}

func TestChatSessionSourceScopesPendingCaptureReceiptsToRuntimeUser(t *testing.T) {
	ctx := context.Background()
	storage := chat.NewInMemoryStorage()
	manager := chat.NewSessionManager(storage, nil)
	defer manager.Stop()

	commitReceipt := func(userID, turnID string) *chat.Session {
		t.Helper()
		session, err := manager.Create(ctx, userID)
		if err != nil {
			t.Fatalf("Create(%s): %v", userID, err)
		}
		message := types.NewUserMessage("capture for " + turnID)
		message.Metadata.Set(types.MetadataKeyTurnID, turnID)
		session.History = append(session.History, *message)
		if _, err := storage.UpdateWithTurnCapture(ctx, session, chat.TurnCaptureReceipt{
			SessionID: session.ID, TurnID: turnID,
		}); err != nil {
			t.Fatalf("UpdateWithTurnCapture(%s): %v", userID, err)
		}
		return session
	}

	userA := commitReceipt("user-a", "turn-a")
	commitReceipt("user-b", "turn-b")

	source := &ChatSessionSource{Manager: manager, UserID: "user-a"}
	receipts, err := source.ListTurnCaptureReceipts(ctx, 10)
	if err != nil {
		t.Fatalf("ListTurnCaptureReceipts: %v", err)
	}
	if len(receipts) != 1 || receipts[0].SessionID != userA.ID || receipts[0].TurnID != "turn-a" {
		t.Fatalf("user-scoped receipts = %+v, want only user-a/turn-a", receipts)
	}

	globalSource := &ChatSessionSource{Manager: manager}
	globalReceipts, err := globalSource.ListTurnCaptureReceipts(ctx, 10)
	if err != nil {
		t.Fatalf("global ListTurnCaptureReceipts: %v", err)
	}
	if len(globalReceipts) != 2 {
		t.Fatalf("global receipts = %d, want 2", len(globalReceipts))
	}
}
