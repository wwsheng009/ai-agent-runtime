package memoryruntime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
)

func TestRecoverySourceTwoSQLiteSessionStores(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := memorystore.New(memorystore.Config{
		ProjectRoot: root, Root: filepath.Join(root, "memory"), Mode: "on",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	open := func(name string) (*Runtime, *chat.SQLiteSessionStorage) {
		dir := filepath.Join(root, name)
		cfg := chat.DefaultPersistentSessionStorageConfig(dir)
		cfg.Path = filepath.Join(dir, "sessions.sqlite")
		cfg.ImportLegacyJSON = false
		db, err := chat.NewSQLiteSessionStorage(cfg)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.CloseStorage()) })
		manager := chat.NewSessionManager(db, nil)
		t.Cleanup(manager.Stop)
		rt := New(store, &ChatSessionSource{Manager: manager, UserID: "user"}, &e2eTranscriptExtractor{}, store, Config{
			Mode: "on", Workspace: root, ProjectKey: store.ProjectKey(),
			TurnDigestEnabled: true, TurnDigestRecoveryOnStartup: true, TurnDigestStoreText: true,
			TurnDigestWindowSummaryEnabled: true, TurnDigestWindowTurns: 1,
		})
		rt.WindowSummarizer = &e2eWindowSummarizer{}
		return rt, db
	}
	global, db := open("global")
	solo, other := open("solo")
	session := chat.NewSession("user")
	session.SetContext(sessionmeta.WorkspacePath, root)
	appendE2ECrashTurn(session, "turn", "belongs to the global session store")
	session.State = chat.StateClosed
	receipt, err := db.SaveWithTurnCapture(ctx, session, chat.TurnCaptureReceipt{
		SessionID: session.ID, TurnID: "turn", Outcome: "success",
	})
	require.NoError(t, err)
	n, err := global.MaterializeTurnCaptureReceipts(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, err = store.EnsureJob(ctx, memorystore.MemoryJob{Kind: "phase1_extract", JobKey: "session:" + session.ID + ":legacy"})
	require.NoError(t, err)
	before, err := store.ListJobs(ctx, 10)
	require.NoError(t, err)
	require.Len(t, before, 2)

	checkMiss := func(run RunResult, err error) {
		t.Helper()
		require.NoError(t, err)
		require.Empty(t, run.Errors)
		require.Zero(t, run.Failed+run.RollupFailed+run.Processed+run.RolledUp)
		require.Equal(t, 1, run.Skipped)
		require.NotEmpty(t, run.Ignored)
	}
	checkMiss(solo.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1))
	checkMiss(solo.RecoverPendingPhase1(ctx, TriggerStartup))
	solo.Config.GenerationTrigger = string(TriggerTurnThreshold)
	solo.Config.TurnDigestExtractEveryNTurns = 1
	checkMiss(solo.RunTurnThreshold(ctx, 1))
	report, err := solo.PreviewJobBacklog(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, &LocalRecoveryCooldown{CaptureJobs: 1, LegacyJobs: 1, ThresholdSessions: 1}, report.LocalCooldown)
	ownerReport, err := global.PreviewJobBacklog(ctx, 10)
	require.NoError(t, err)
	require.Nil(t, ownerReport.LocalCooldown)
	require.Equal(t, report.ByStatus, ownerReport.ByStatus)
	t.Run("restart with lazy storage and release one local check", func(t *testing.T) {
		cfg := chat.DefaultPersistentSessionStorageConfig(filepath.Dir(other.Path()))
		cfg.Path = other.Path()
		lazy, err := chat.OpenPersistentSessionStorage(cfg)
		require.NoError(t, err)
		manager := chat.NewSessionManager(lazy, nil)
		defer manager.Stop()
		reopened, err := memorystore.New(memorystore.Config{
			ProjectRoot: root, Root: filepath.Join(root, "memory"), Mode: "on",
		})
		require.NoError(t, err)
		defer reopened.Close()
		source := &ChatSessionSource{Manager: manager, UserID: "user"}
		restart := New(reopened, source, &e2eTranscriptExtractor{}, reopened, solo.Config)
		require.NotEmpty(t, restart.recoverySourceKey())
		require.Equal(t, solo.recoverySourceKey(), restart.recoverySourceKey())
		again, err := restart.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1)
		require.NoError(t, err)
		require.Zero(t, again.Skipped, "already excluded before lookup")
		require.False(t, lazy.(interface{ Opened() bool }).Opened())
		limited, err := restart.PreviewJobBacklog(ctx, 1)
		require.NoError(t, err)
		require.True(t, limited.ReviewAvailable)
		require.Len(t, limited.LocalReviews, 1)
		require.Equal(t, report.LocalCooldown, limited.LocalCooldown)
		raw, err := json.Marshal(report.LocalReviews)
		require.NoError(t, err)
		require.NotContains(t, string(raw), session.ID)
		require.NotContains(t, string(raw), receipt.ID)
		var id string
		for _, item := range report.LocalReviews {
			if item.Queue == captureQueue {
				id = item.ID
			}
		}
		require.NotEmpty(t, id)
		opts := BacklogRecoveryOptions{Mode: BacklogRecoveryRelease, ReviewID: id}
		preview, err := restart.RecoverJobBacklog(ctx, opts)
		require.NoError(t, err)
		require.Equal(t, 1, preview.Eligible)
		require.Zero(t, preview.Applied)
		opts.Apply = true
		for _, foreign := range []*Runtime{global, New(reopened, &ChatSessionSource{
			Manager: manager, UserID: "other",
		}, nil, reopened, solo.Config)} {
			got, err := foreign.RecoverJobBacklog(ctx, opts)
			require.NoError(t, err)
			require.Zero(t, got.Eligible+got.Applied)
		}
		got, err := restart.RecoverJobBacklog(ctx, opts)
		require.NoError(t, err)
		require.Equal(t, 1, got.Applied)
		// A new sweep starts strictly after the release, unlike an in-flight miss.
		solo.Clock = func() time.Time { return time.Now().Add(time.Second) }
		checkMiss(solo.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1))
		got, err = restart.RecoverJobBacklog(ctx, opts)
		require.NoError(t, err)
		require.Zero(t, got.Applied, "stale approval")
		reportAfter, err := restart.PreviewJobBacklog(ctx, 10)
		require.NoError(t, err)
		require.Equal(t, report.LocalCooldown, reportAfter.LocalCooldown)
	})
	after, err := store.ListJobs(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, before, after, "no foreign retry, cancellation or lease")
	run, err := global.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1)
	require.NoError(t, err)
	require.Equal(t, 1, run.Processed, "%+v", run)
	checkMiss(solo.RecoverPendingRollups(ctx, TriggerStartup))
	// Even matching user, workspace, session ID and generation don't prove
	// ownership of a receipt-backed window in a different session database.
	require.NoError(t, other.Save(ctx, session))
	solo.Clock = func() time.Time { return time.Now().Add(time.Hour) }
	checkMiss(solo.RecoverPendingPhase1(ctx, TriggerStartup))
	pending, err := store.PendingLegacyExtractionJobs(ctx, nil)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	run, err = global.RecoverPendingPhase1(ctx, TriggerStartup)
	require.NoError(t, err)
	require.Equal(t, 1, run.Skipped)
	pending, err = store.PendingLegacyExtractionJobs(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, pending)
	checkMiss(solo.RecoverPendingRollups(ctx, TriggerStartup))
	// Session-end rollup bypasses the recovery queue and its local cooldown.
	rolled, err := solo.RollupTurnDigests(ctx, session.ID, true)
	require.NoError(t, err)
	require.Zero(t, rolled.RolledUp+rolled.Failed)
	require.Equal(t, 1, rolled.Skipped)
	solo.Config.TurnDigestWindowSummaryEnabled = false
	solo.Clock = func() time.Time { return time.Now().Add(2 * time.Hour) }
	checkMiss(solo.RecoverPendingRollups(ctx, TriggerStartup))
	digest, err := store.GetTurnDigestByCaptureReceipt(ctx, receipt.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestRollupPending, digest.RollupStatus)
	run, err = global.RecoverPendingRollups(ctx, TriggerStartup)
	require.NoError(t, err)
	require.Equal(t, 1, run.RolledUp, "%+v", run)
	require.Zero(t, solo.Extractor.(*e2eTranscriptExtractor).calls)
	require.Zero(t, solo.WindowSummarizer.(*e2eWindowSummarizer).calls)

	t.Run("legacy rollup only", func(t *testing.T) {
		// A crash after extraction leaves no pending extraction to trigger
		// a direct rollup. Older readers do not set a capture user.
		legacy := chat.NewSession("user")
		legacy.SetContext(sessionmeta.WorkspacePath, root)
		appendE2ECrashTurn(legacy, "old", "pre-receipt session")
		legacy.State = chat.StateClosed
		require.NoError(t, db.Save(ctx, legacy))
		reader := New(store, &ChatSessionSource{Manager: global.Source.(*ChatSessionSource).Manager}, nil, store, global.Config)
		reader.WindowSummarizer = &e2eWindowSummarizer{}
		ref, err := reader.findSession(ctx, legacy.ID)
		require.NoError(t, err)
		d, err := store.RecordTurnDigest(ctx, memorystore.TurnDigest{
			SessionID: ref.ID, SessionGeneration: ref.SessionGeneration, TurnID: "old", MessageSeqEnd: 2,
			Outcome: "success", AssistantText: "legacy result",
		})
		require.NoError(t, err)
		miss, err := solo.RunPendingTurnDigests(ctx, TriggerStartup)
		require.NoError(t, err)
		require.Empty(t, miss.Errors)
		require.Equal(t, []string{"session_not_in_local_scope"}, miss.Ignored)
		again, err := solo.RunPendingTurnDigests(ctx, TriggerStartup)
		require.NoError(t, err)
		require.Zero(t, again.Sessions)
		visible, err := reader.pendingDigestSessions(ctx, "", 1, reader.recoveryBatch(digestQueue, &reader.digestMisses))
		require.NoError(t, err)
		require.Len(t, visible, 1)
		require.Equal(t, ref.ID, visible[0].SessionID)
		n, err := store.MarkTurnDigestsProcessedForGeneration(ctx, ref.ID, ref.SessionGeneration, d.DigestSeq, "")
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
		got, err := reader.RecoverPendingRollups(ctx, TriggerStartup)
		require.NoError(t, err)
		require.Equal(t, 1, got.RolledUp, "%+v", got)
	})
}

type recoveryProbeSource struct {
	*materializedCaptureSource
	readErr error
	reads   int
}

func (s *recoveryProbeSource) GetTurnCaptureReceipt(ctx context.Context, id string) (chat.TurnCaptureReceipt, error) {
	s.reads++
	if s.readErr != nil {
		return chat.TurnCaptureReceipt{}, s.readErr
	}
	return s.materializedCaptureSource.GetTurnCaptureReceipt(ctx, id)
}

func TestRecoverySourceRechecksMissButNotIOFailure(t *testing.T) {
	ctx := context.Background()
	rt, store, source, extractor, _ := newMaterializedCaptureRuntime(t, 0, true)
	probe := &recoveryProbeSource{materializedCaptureSource: source, readErr: errors.New("storage unavailable")}
	rt.Source = probe
	now := time.Now().UTC()
	rt.Clock = func() time.Time { return now }
	run := func() RunResult {
		r, err := rt.RunDueCaptureJobsBounded(ctx, TriggerStartup, 1)
		require.NoError(t, err)
		return r
	}
	require.Equal(t, 1, run().Failed)
	require.Equal(t, 1, run().Failed)
	probe.readErr = sql.ErrNoRows
	miss := run()
	require.Zero(t, miss.Failed)
	require.Equal(t, 1, miss.Skipped)
	require.Equal(t, 3, probe.reads)
	probe.readErr = nil
	require.Zero(t, run().Processed)
	require.Equal(t, 3, probe.reads, "do not probe the same missing receipt every tick")
	jobs, err := store.ListDueCaptureExtractionJobs(ctx, now, 1)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Zero(t, jobs[0].Attempt)
	now = now.Add(15 * time.Minute)
	retry := run()
	require.Equal(t, 1, retry.Processed, "%+v", retry)
	require.Equal(t, 1, extractor.calls)
}
