//go:build monitor_browser

package commands

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/api/runtimeapi"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

func TestSessionMonitorBrowser(t *testing.T) {
	// The Runtime API owns a process-wide analytics connection. Let the parent
	// remove its temporary DB after the child releases the handle on Windows.
	const dirKey = "AICLI_MONITOR_TEST_DIR"
	dir := os.Getenv(dirKey)
	if dir == "" {
		exe, err := os.Executable()
		require.NoError(t, err)
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestSessionMonitorBrowser$", "-test.v")
		cmd.Env = append(os.Environ(), dirKey+"="+t.TempDir())
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		require.NoError(t, cmd.Run())
		return
	}
	// Chrome needs the Windows profile environment to resolve system paths.
	// The browser still uses a disposable user-data directory.
	browserEnv := os.Environ()
	runMonitorFixture(t, func(session *ChatSession, b historyguard.BudgetRequest) {
		store := session.SessionManager.GetStorage()
		id := session.RuntimeSession.ID
		// Second session: split one turn and its retry across the 10-row boundary.
		paged := chat.NewSession("u")
		require.NoError(t, store.Save(t.Context(), paged))
		b.Thread = paged.ID
		owner := chat.WithBudgetOwner(t.Context(), store, paged.ID)
		var first int64
		for i := range 11 {
			send := historyguard.Send{Transport: "http", Bytes: 100}
			if i == 1 {
				send.Retry, send.RetryOf = true, first
			}
			a, err := b.Reserve(owner, send)
			require.NoError(t, err)
			if i == 0 {
				first = a.ID()
				a.NoteIssue("http", 429)
			}
			require.NoError(t, a.Finish(t.Context(), historyguard.Outcome{Success: i != 0, NoOutput: i == 0}))
		}

		path := filepath.Join(dir, "usage.sqlite")
		bus := events.NewBus()
		svc, err := usageanalytics.Attach(bus, usageanalytics.Options{
			Config: usageanalytics.Config{Path: path}, Lookup: &localSessionMetaLookup{store: store},
		})
		require.NoError(t, err)
		for _, sid := range []string{id, paged.ID} {
			bus.Publish(events.Event{Type: usageanalytics.EventSessionStart, SessionID: sid})
			bus.Publish(events.Event{Type: usageanalytics.EventSessionEnd, SessionID: sid})
		}
		svc.Close() // Drain the real archive writer before opening the read paths.

		h := &runtimeapi.Handler{}
		h.SetUsageAnalyticsDBPath(path)
		h.SetSessionManager(session.SessionManager)
		defer h.CloseRuntimeEventPersistence()
		r := mux.NewRouter()
		const usage = "/api/runtime/analytics/sessions/{id}"
		r.HandleFunc(usage, h.GetAnalyticsSessionUsage).Methods("GET")
		r.HandleFunc(usage+"/monitor-history", h.GetAnalyticsMonitorHistory).Methods("GET")
		r.HandleFunc("/web/api/analysis/status", HandleChatWebAPIAnalysis).Methods("GET")
		r.PathPrefix("/web/").HandlerFunc(HandleChatWebPage).Methods("GET")
		server := httptest.NewServer(r)
		defer server.Close()

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "node", "scripts/verify-session-monitor.mjs", server.URL, id, paged.ID)
		cmd.Env = browserEnv
		cmd.Dir = "../../../../frontend"
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		require.NoError(t, cmd.Run())
	})
}
