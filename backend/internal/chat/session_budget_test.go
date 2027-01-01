package chat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func openBudgetStorage(t *testing.T, dir, kind string) SessionStorage {
	t.Helper()
	if kind == "file" {
		s, err := NewFileStorage(dir)
		require.NoError(t, err)
		return s
	}
	s, err := NewSQLiteSessionStorage(PersistentSessionStorageConfig{Path: filepath.Join(dir, "test.sqlite")})
	require.NoError(t, err)
	return s
}

func closeBudgetStorage(s SessionStorage) {
	if db, ok := s.(*SQLiteSessionStorage); ok {
		db.CloseStorage()
	}
}

func TestSessionBudgetSurvivesReopen(t *testing.T) {
	for _, kind := range []string{"file", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			s := openBudgetStorage(t, dir, kind)
			session := NewSession("test")
			ctx := context.Background()
			require.NoError(t, s.Save(ctx, session))
			b := historyguard.BudgetRequest{Provider: "p", Thread: session.ID, Policy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(1)}}
			_, err := b.Reserve(WithBudgetOwner(ctx, s, session.ID), historyguard.Send{Bytes: 77})
			require.NoError(t, err)
			require.NoError(t, s.Save(ctx, session))
			closeBudgetStorage(s)
			s = openBudgetStorage(t, dir, kind)
			defer closeBudgetStorage(s)
			snap, err := SessionMonitor(ctx, s, session.ID)
			require.NoError(t, err)
			require.NotNil(t, snap)
			require.Equal(t, 1, snap.Current.Pending)
			_, err = b.Reserve(WithBudgetOwner(ctx, s, session.ID), historyguard.Send{})
			require.True(t, errors.Is(err, historyguard.ErrBudgetBlocked))
		})
	}
}

func TestSessionBudgetSurvivesProcessExit(t *testing.T) {
	const env = "AICLI_TEST_PENDING_BUDGET_DIR"
	const id = "budget-interrupted"
	const interrupted = 23
	for _, kind := range []string{"file", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			dir := os.Getenv(env)
			child := dir != ""
			if !child {
				dir = t.TempDir()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSessionBudgetSurvivesProcessExit$/^"+kind+"$")
				cmd.Env = append(os.Environ(), env+"="+dir)
				output, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit, "%s", output)
				require.Equal(t, interrupted, exit.ExitCode(), "%s", output)
			}

			store := openBudgetStorage(t, dir, kind)
			defer closeBudgetStorage(store)
			if child {
				s := NewSession("test")
				s.ID = id
				require.NoError(t, store.Save(ctx, s))
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n, err := io.Copy(io.Discard, r.Body)
				if child && r.Method == http.MethodPost && err == nil && n > 0 {
					// The peer received the input. Exit without a response,
					// settlement, transcript save, or deferred storage close.
					os.Exit(interrupted)
				}
				t.Error("unexpected model send", r.Method, n, err)
				w.WriteHeader(http.StatusBadRequest)
			}))
			defer server.Close()
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
			defer rt.Responses.Close()
			p, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "p", Type: "codex", DefaultModel: "m", BaseURL: server.URL,
				Codex: agentconfig.CodexConfig{SupportsWebsockets: new(false)},
			})
			require.NoError(t, err)
			require.NoError(t, rt.RegisterProvider("p", p))
			policy := agentconfig.SessionPolicy{AutoCompactCallLimit: new(1), AutoCompactAssistantTurnLimit: new(1)}
			b := llm.BudgetFor(historyguard.RequestProgress{SessionID: id}, "p", policy, nil)
			ctx = historyguard.WithBudgetRequest(WithBudgetOwner(ctx, store, id), b)
			_, err = rt.Call(ctx, &llm.LLMRequest{
				Provider: "p", Model: "m", Session: llm.SessionContext{RootID: id, ThreadID: id, TurnID: "turn"},
				Messages: []types.Message{*types.NewUserMessage("hello")},
			})
			require.False(t, child, "model did not reach loopback server: %v", err)
			require.ErrorIs(t, err, historyguard.ErrBudgetBlocked)
			m, err := SessionMonitor(ctx, store, id)
			require.NoError(t, err)
			require.NotNil(t, m)
			require.Equal(t, 1, m.Current.Pending)
			require.Equal(t, 1, m.Current.AssistantTurns)
			require.Equal(t, 1, m.Current.ModelAttempts)
			require.Zero(t, m.Current.Successes)
			require.Len(t, m.Requests, 1)
			require.Equal(t, "pending", m.Requests[0].Status)
			require.Equal(t, "http", m.Requests[0].Transport)
			require.Positive(t, m.Requests[0].Bytes)
			require.EqualValues(t, m.Requests[0].Bytes, m.Local.PayloadBytes)
		})
	}
}
