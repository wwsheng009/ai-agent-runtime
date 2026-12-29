package chat

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func compactLedgerCandidate(t *testing.T, manager *contextmgr.Manager, s *Session) *compactruntime.Result {
	t.Helper()
	s.AddMessage(*types.NewUserMessage("decision: keep the ledger declarative"))
	s.AddMessage(*types.NewUserMessage("you must not hand-edit generated files"))
	s.AddMessage(*types.NewAssistantMessage("done"))
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{})
	r, status, err := compactruntime.New(rt, manager).MaybeCompact(t.Context(), compactruntime.Request{
		SessionID: s.ID, History: s.GetMessages(), Session: RequestSession(t.Context(), s),
		Mode: compactruntime.ModeDeterministic, Force: true, KeepRecentMessages: 1,
	})
	require.NoError(t, err)
	require.NotNil(t, r, status.Reason)
	require.Nil(t, r.RefreshIntent)
	require.NotNil(t, r.LedgerIntent)
	require.Len(t, r.LedgerIntent.Facts, 2)
	require.NotNil(t, r.LedgerIntent.Checkpoint)
	return r
}

func TestCompactLedgerRecoversProcessExit(t *testing.T) {
	ctx := t.Context()
	const env = "AICLI_TEST_COMPACT_LEDGER_DIR"
	const id = "compact-restart"
	root := os.Getenv(env)
	child := root != ""
	if !child {
		root = t.TempDir()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCompactLedgerRecoversProcessExit$")
		cmd.Env = append(os.Environ(), env+"="+root)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
	cfg := DefaultPersistentSessionStorageConfig(root)
	cfg.ImportLegacyJSON = false
	db, err := NewSQLiteSessionStorage(cfg)
	require.NoError(t, err)
	store, err := artifact.NewStore(&artifact.StoreConfig{Path: filepath.Join(root, "artifacts.sqlite")})
	require.NoError(t, err)
	manager := contextmgr.NewManager(contextmgr.DefaultBudget(), store)
	if child {
		s := NewSession("owner")
		s.ID = id
		r := compactLedgerCandidate(t, manager, s)
		s.ApplyCompactResult(r.ReplacementHistory, r)
		require.NoError(t, db.Save(ctx, s))
		require.NotNil(t, r.LedgerIntent.Dispatch)
		return // process exits after COMMIT; no PublishCommitted or Close
	}
	defer db.CloseStorage()
	defer store.Close()
	s, err := db.Load(ctx, id)
	require.NoError(t, err)
	require.Equal(t, 1, s.RequestProgress().WindowID)
	count := func(want int) {
		var n int
		require.NoError(t, db.db.QueryRow(`SELECT COUNT(*) FROM session_compact_ledger_outbox`).Scan(&n))
		require.Equal(t, want, n)
	}
	other, err := artifact.NewStore(&artifact.StoreConfig{Path: filepath.Join(root, "other.sqlite")})
	require.NoError(t, err)
	defer other.Close()
	RecoverCompactLedger(ctx, db, s, contextmgr.NewManager(contextmgr.DefaultBudget(), other))
	require.False(t, other.Opened())
	wrong := s.Clone()
	wrong.UserID = "other"
	RecoverCompactLedger(ctx, db, wrong, manager)
	wrong.UserID = s.UserID
	wrong.SessionGeneration++
	RecoverCompactLedger(ctx, db, wrong, manager)
	count(1)
	require.False(t, store.Opened())

	// Lose the acknowledgement after both writes. Retry must accept only
	// an exact checkpoint duplicate, then converge to one copy of each fact.
	_, err = db.db.Exec(`CREATE TRIGGER lost_ack BEFORE DELETE ON session_compact_ledger_outbox
		BEGIN SELECT RAISE(ABORT, 'lost ack'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, db.recoverCompactLedger(ctx, id, s.UserID, s.SessionGeneration, manager), "lost ack")
	count(1)
	_, err = db.db.Exec(`DROP TRIGGER lost_ack`)
	require.NoError(t, err)
	RecoverCompactLedger(ctx, db, s, manager)
	RecoverCompactLedger(ctx, db, s, manager)
	count(0)
	checkpoints, err := store.ListCheckpoints(ctx, id, 10, 0)
	require.NoError(t, err)
	require.Len(t, checkpoints, 1)
	require.Equal(t, s.History[0].Metadata["checkpoint_id"], checkpoints[0].ID)
	facts, err := store.LoadMemoryEntries(ctx, id, []string{"structured_fact"}, 10)
	require.NoError(t, err)
	require.Len(t, facts, 2)
	conflict := checkpoints[0]
	conflict.Metadata["summary_text"] = "conflicting payload"
	require.Error(t, store.SaveCheckpointOnce(ctx, conflict))
}

func TestCompactLedgerRollbackAndPartialDelivery(t *testing.T) {
	ctx := t.Context()
	db := newTestSQLiteSessionStorage(t, nil)
	store, err := artifact.NewStore(&artifact.StoreConfig{Path: filepath.Join(t.TempDir(), "artifacts.sqlite")})
	require.NoError(t, err)
	defer store.Close()
	manager := contextmgr.NewManager(contextmgr.DefaultBudget(), store)
	s := NewSession("owner")
	r := compactLedgerCandidate(t, manager, s)
	require.NoError(t, db.Save(ctx, s))
	cp := s.CompactionSnapshot(agent.CompactionCheckpoint{
		Before: s.GetMessages(), History: r.ReplacementHistory, Epoch: 1,
		Progress: s.RequestProgress().Replaced(r.ReplacementHistory), LedgerIntent: r.LedgerIntent,
	})
	_, err = db.db.Exec(`CREATE TRIGGER fail_intent BEFORE INSERT ON session_compact_ledger_outbox
		BEGIN SELECT RAISE(ABORT, 'intent rejected'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, db.Update(ctx, cp), "intent rejected")
	require.Nil(t, r.LedgerIntent.Dispatch)
	fresh, err := db.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Zero(t, fresh.RequestProgress().WindowID)
	require.Len(t, fresh.History, 3)
	require.False(t, store.Opened())
	_, err = db.db.Exec(`DROP TRIGGER fail_intent`)
	require.NoError(t, err)
	require.NoError(t, db.Update(ctx, cp))
	require.NotNil(t, r.LedgerIntent.Dispatch)
	// Simulate the first consumer stopping after the checkpoint and one fact.
	require.NoError(t, store.SaveCheckpointOnce(ctx, *r.LedgerIntent.Checkpoint))
	_, err = manager.Facts.Append(ctx, r.LedgerIntent.Facts[0])
	require.NoError(t, err)
	r.PublishCommitted()
	r.PublishCommitted()
	facts, err := store.LoadMemoryEntries(ctx, s.ID, []string{"structured_fact"}, 10)
	require.NoError(t, err)
	require.Len(t, facts, 2)
	var n int
	require.NoError(t, db.db.QueryRow(`SELECT COUNT(*) FROM session_compact_ledger_outbox`).Scan(&n))
	require.Zero(t, n)

	// A clear before the delayed publisher runs must not revive the old intent.
	next := compactLedgerCandidate(t, manager, cp)
	cp.ApplyCompactResult(next.ReplacementHistory, next)
	require.NoError(t, db.Update(ctx, cp))
	require.NoError(t, db.ClearMessages(ctx, s.ID))
	next.PublishCommitted()
	checkpoints, err := store.ListCheckpoints(ctx, s.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, checkpoints, 1)
}
