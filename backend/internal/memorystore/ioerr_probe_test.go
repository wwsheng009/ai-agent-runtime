package memorystore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// This probe reproduces the stale in-process WAL-index shape that can surface
// as "disk I/O error" after another process truncates a live WAL.
func TestProbeMemoryStoreIOErrAfterExternalWALTruncate(t *testing.T) {
	if !sqliteutil.FileJournalUsesWAL() {
		t.Skip("WAL stale-handle reproduction is not applicable to rollback journaling")
	}
	ctx := context.Background()
	store, err := New(Config{Root: t.TempDir(), Mode: "on", ProjectKey: "ioerr-probe"})
	require.NoError(t, err)
	defer store.Close()

	for i := 0; i < 120; i++ {
		_, err := store.InsertCandidate(ctx, Candidate{
			ProjectKey: store.ProjectKey(), SessionID: "probe-session",
			Kind: "fact", Text: "probe memory candidate " + string(rune('a'+i%26)),
			SourceHash: "probe-hash-" + string(rune('a'+i%26)), SourceRevision: 1,
		})
		require.NoError(t, err)
	}

	walPath := filepath.Join(store.Root(), "memory.db-wal")
	info, err := os.Stat(walPath)
	require.NoError(t, err)
	require.Greater(t, info.Size(), int64(32))
	require.NoError(t, os.Truncate(walPath, 0))

	db, err := store.ensureV2()
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "PRAGMA cache_size = 10")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "PRAGMA shrink_memory")
	require.NoError(t, err)

	_, err = store.InsertCandidate(ctx, Candidate{
		ProjectKey: store.ProjectKey(), SessionID: "probe-session",
		Kind: "fact", Text: "probe after truncate", SourceHash: "probe-after", SourceRevision: 1,
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "disk i/o error") {
		t.Skipf("driver did not reproduce stale WAL I/O error: %v", err)
	}
	var primary sqlite3.ErrorCode
	var extended sqlite3.ExtendedErrorCode
	asPrimary := errors.As(err, &primary)
	asExtended := errors.As(err, &extended)
	t.Logf("reproduced: %v primary=%v(%d) extended=%v(%d) asPrimary=%v asExtended=%v",
		err, primary, primary, extended, extended, asPrimary, asExtended)
}

func TestCommitTurnCaptureExtractionReopensAfterWALIOErr(t *testing.T) {
	if !sqliteutil.FileJournalUsesWAL() {
		t.Skip("WAL stale-handle recovery is not applicable to rollback journaling")
	}
	ctx := context.Background()
	store, err := New(Config{Root: t.TempDir(), Mode: "on", ProjectKey: "ioerr-recovery"})
	require.NoError(t, err)
	defer store.Close()

	capture := TurnCapture{
		ID: "ioerr-capture", ProjectKey: store.ProjectKey(), SessionID: "ioerr-session",
		SessionGeneration: 1, TurnID: "ioerr-turn", MessageSeqStart: 1,
		MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "ioerr-range",
	}
	materialized, err := store.MaterializeTurnCapture(ctx, capture)
	require.NoError(t, err)
	claimed, err := store.ClaimJobs(ctx, ClaimJobOptions{
		WorkerID: "ioerr-worker", Kind: "phase1_extract/v2",
		ProjectKey: store.ProjectKey(), Limit: 1,
	})
	require.NoError(t, err)
	require.Len(t, claimed, 1)

	db, err := store.ensureV2()
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	require.NoError(t, err)
	for i := 0; i < 120; i++ {
		_, err := store.InsertCandidate(ctx, Candidate{
			ProjectKey: store.ProjectKey(), SessionID: "throwaway-session",
			Kind: "fact", Text: "throwaway memory candidate " + string(rune('a'+i%26)),
			SourceHash: "throwaway-hash-" + string(rune('a'+i%26)), SourceRevision: 1,
		})
		require.NoError(t, err)
	}
	walPath := filepath.Join(store.Root(), "memory.db-wal")
	info, err := os.Stat(walPath)
	require.NoError(t, err)
	require.Greater(t, info.Size(), int64(32))
	require.NoError(t, os.Truncate(walPath, 0))
	_, err = db.ExecContext(ctx, "PRAGMA cache_size = 10")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "PRAGMA shrink_memory")
	require.NoError(t, err)

	inserted, err := store.CommitTurnCaptureExtraction(
		ctx, claimed[0].ID, claimed[0].WorkerID, claimed[0].Attempt, capture,
		materialized.DigestID, "ioerr-output",
		[]Candidate{{
			ProjectKey: store.ProjectKey(), SessionID: capture.SessionID,
			SessionGeneration: capture.SessionGeneration, TurnID: capture.TurnID,
			Kind: "decision", Text: "recover the stale SQLite handle",
			Confidence: 0.9, SourceHash: capture.RangeHash, SourceRevision: capture.CanonicalRevision,
		}},
	)
	require.NoError(t, err)
	require.Equal(t, 1, inserted)
	status, err := store.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, status.Jobs[string(JobStatusSucceeded)])
}
