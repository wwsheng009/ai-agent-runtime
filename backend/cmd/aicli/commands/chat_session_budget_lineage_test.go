package commands

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

func TestSessionBudgetParentChildHandoff(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	store, err := chat.NewSQLiteSessionStorage(chat.PersistentSessionStorageConfig{Path: filepath.Join(dir, "sessions.sqlite")})
	require.NoError(t, err)
	t.Cleanup(func() { store.CloseStorage() })
	bus := events.NewBus()
	lookup := &localSessionMetaLookup{store: store}
	opts := usageanalytics.Options{
		Config: usageanalytics.Config{Path: filepath.Join(dir, "usage.sqlite")},
		Lookup: lookup, Lineage: lookup,
	}
	attach := func() *usageanalytics.Service {
		s, err := usageanalytics.Attach(bus, opts)
		require.NoError(t, err)
		t.Cleanup(s.Close)
		return s
	}
	service := attach()
	db, err := sql.Open("sqlite3", opts.Path)
	require.NoError(t, err)
	defer db.Close()
	// Fail the secondary archive, not the budget ledger or the cost rollup.
	_, err = db.Exec(`CREATE TRIGGER reject_archive BEFORE INSERT ON usage_monitor_attempts
		BEGIN SELECT RAISE(ABORT, 'archive unavailable'); END`)
	require.NoError(t, err)

	server := llmtest.NewResponses(t, nil)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	t.Cleanup(func() { rt.Responses.Close() })
	p, err := llm.NewProvider(&llm.ProviderConfig{
		Name: "p", Type: "codex", DefaultModel: "m", BaseURL: server.URL,
		SessionTitle: agentconfig.SessionTitleConfig{Enabled: new(false)},
		Codex: agentconfig.CodexConfig{IdentityMode: "full", SupportsWebsockets: new(true),
			Websocket: agentconfig.CodexWebSocketConfig{Startup: "off", Reuse: new(true)}},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {
			PreferWebsockets: new(true), MaxContextTokens: 128000,
			AutoCompactMode: "deterministic", CompactSessionStrategy: agentconfig.CompactSessionNew,
			SessionPolicy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(2), AutoCompactCallReserve: new(1),
				SessionRequirements: &agentconfig.SessionRequirements{MinUserInteractions: new(2)}},
		}},
	})
	require.NoError(t, err)
	require.NoError(t, rt.RegisterProvider("p", p))
	states := chat.NewInMemoryRuntimeStore(256)
	start := func(s *chat.Session) *chat.SessionActor {
		require.NoError(t, store.Save(ctx, s))
		worker := agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "p", Model: "m",
			MaxSteps: 3, Options: map[string]any{"stream": true}}, nil, rt)
		t.Cleanup(func() { worker.Close() })
		worker.SetEventBus(bus)
		actor, err := chat.NewSessionActor(s.ID, chat.SessionActorConfig{
			Agent: worker, LLMRuntime: rt, EventBus: bus, SessionStore: store,
			StateStore: states, EventStore: states, CheckpointInterval: -1,
		})
		require.NoError(t, err)
		t.Cleanup(actor.Stop)
		return actor
	}
	parent, child := chat.NewSession("owner"), chat.NewSession("owner")
	child.SetContext(agentcontrol.SessionContextParentSessionID, parent.ID)
	child.SetContext(agentcontrol.SessionContextRootSessionID, parent.ID)
	child.SetContext(agentcontrol.SessionContextAgentID, "child-task")
	root, sub := start(parent), start(child)
	submit := func(actor *chat.SessionActor, text string) {
		t.Helper()
		result, err := actor.SubmitPrompt(ctx, text, nil)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
	}
	monitor := func(id string) *historyguard.SessionMonitor {
		t.Helper()
		m, err := lookup.ReadUsageMonitor(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, m)
		return m
	}
	submit(root, "parent task "+strings.Repeat("detail ", 150))
	submit(sub, "child task")
	service.Close() // Drain the failed writes before removing the fault.
	_, err = db.Exec(`DROP TRIGGER reject_archive`)
	require.NoError(t, err)
	service = attach()
	archive := func(id string, m *historyguard.SessionMonitor, generation int) usageanalytics.MonitorHistory {
		t.Helper()
		h, err := service.MonitorHistory(ctx, id, m, usageanalytics.MonitorQuery{Provider: "p", Generation: generation})
		require.NoError(t, err)
		require.Equal(t, 1, h.Expected)
		return h
	}
	checkThread := func(thread historyguard.UpstreamSessionProgress) {
		t.Helper()
		require.Equal(t, 1, thread.ModelAttempts)
		require.Equal(t, 1, thread.AssistantTurns)
		require.Equal(t, 1, thread.UserInteractions)
		require.Equal(t, "unmet", thread.Requirements.Status)
		require.Equal(t, 0, thread.Calls.UntilHandoff)
	}
	first, other := monitor(parent.ID), monitor(child.ID)
	require.NotEqual(t, first.ArchiveID, other.ArchiveID)
	for id, m := range map[string]*historyguard.SessionMonitor{parent.ID: first, child.ID: other} {
		checkThread(m.Current)
		require.Equal(t, 1, m.Local.UserInteractions)
		require.Equal(t, 1, m.Current.Generation)
		require.Contains(t, archive(id, m, 1).PartialReasons, "attempt_gap")
	}

	submit(root, "pending-once")
	service.Close()
	service = attach()
	frames := server.Frames()
	require.Equal(t, 3, len(frames))
	require.Equal(t, parent.ID, frames[0].Header.Get("Session-Id"))
	require.Equal(t, child.ID, frames[1].Header.Get("Session-Id"))
	require.Equal(t, parent.ID, frames[1].Header.Get("X-Codex-Parent-Thread-Id"))
	next := frames[2].Header.Get("Session-Id")
	require.NotEmpty(t, next)
	require.NotEqual(t, parent.ID, next)
	require.NotEqual(t, child.ID, next)
	_, linked := frames[2].Body["previous_response_id"]
	require.False(t, linked)
	input, err := json.Marshal(frames[2].Body["input"])
	require.NoError(t, err)
	require.Contains(t, string(input), "parent task")
	require.NotContains(t, string(input), "child task")
	require.Equal(t, 1, strings.Count(string(input), "pending-once"))

	current := monitor(parent.ID)
	require.Equal(t, first.ArchiveID, current.ArchiveID)
	require.Equal(t, 2, current.Local.ModelAttempts)
	require.Equal(t, 2, current.Local.UserInteractions)
	require.Equal(t, 2, current.Current.Generation)
	require.Len(t, current.Rotations, 1)
	checkThread(current.Rotations[0])
	checkThread(current.Current)
	require.Equal(t, other, monitor(child.ID))
	// Only the parent emitted another event: its missing attempt is recovered
	// from the ledger, while the child's archive must still show a gap.
	for _, generation := range []int{1, 2} {
		h := archive(parent.ID, current, generation)
		require.Empty(t, h.PartialReasons)
		require.Equal(t, 1, h.Archived)
	}
	require.Contains(t, archive(child.ID, other, 1).PartialReasons, "attempt_gap")
	rollup, err := service.Store().SessionUsage(parent.ID)
	require.NoError(t, err)
	rollup.Session.AttachMonitor(current)
	require.Equal(t, 3, rollup.Session.LLMRequests)
	require.Equal(t, 9, rollup.Session.TotalTokens)
	require.Equal(t, 1, rollup.Session.Budget.Calls.Used)
	require.Equal(t, "unmet", rollup.Session.Budget.Requirements)
	childUsage, err := service.Store().SessionUsage(child.ID)
	require.NoError(t, err)
	require.Equal(t, 1, childUsage.Session.LLMRequests)
	require.Equal(t, 3, childUsage.Session.TotalTokens)
}
