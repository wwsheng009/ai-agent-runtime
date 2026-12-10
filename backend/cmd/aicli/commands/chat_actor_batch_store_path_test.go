package commands

import (
	"path/filepath"
	"testing"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
)

// TestResolveLocalChatSubagentBatchStorePathIgnoresSessionID pins the single
// store layout. The path used to embed the runtime session id captured when the
// host was built, so an in-process /resume bound the host to the previous
// session's file: new batches were written there while the parked turn's
// obligation join read the other file, saw "batch missing", and never resumed —
// and the stale-batch sweep never saw the zombie running batch either.
func TestResolveLocalChatSubagentBatchStorePathIgnoresSessionID(t *testing.T) {
	sessionDir := t.TempDir()
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Sessions.Dir = sessionDir
	want := filepath.Join(sessionDir, "runtime", "subagent_batches", "default.sqlite")

	first := &ChatSession{SessionDir: sessionDir, RuntimeSession: &runtimechat.Session{ID: "session_A"}}
	second := &ChatSession{SessionDir: sessionDir, RuntimeSession: &runtimechat.Session{ID: "session_B"}}

	if got := resolveLocalChatSubagentBatchStorePath(first, cfg); got != want {
		t.Fatalf("session A batch store = %q, want %q", got, want)
	}
	if got := resolveLocalChatSubagentBatchStorePath(second, cfg); got != want {
		t.Fatalf("session B batch store = %q, want %q", got, want)
	}
	if got := resolveLocalChatSubagentBatchStorePath(&ChatSession{SessionDir: sessionDir}, cfg); got != want {
		t.Fatalf("session-less batch store = %q, want %q", got, want)
	}
	if got := resolveLocalChatSubagentBatchStorePath(&ChatSession{Ephemeral: true, SessionDir: sessionDir}, cfg); got != "" {
		t.Fatalf("ephemeral session must keep its in-memory store, got %q", got)
	}
}
