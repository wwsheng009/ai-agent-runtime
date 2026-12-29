package memoryruntime

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

type staleWALExtractor struct {
	result  ExtractionResult
	prepare func() error
	once    sync.Once
	calls   int
	err     error
}

func (e *staleWALExtractor) Extract(
	_ context.Context, _ SessionRef, _ Transcript,
) (ExtractionResult, error) {
	e.calls++
	e.once.Do(func() { e.err = e.prepare() })
	if e.err != nil {
		return ExtractionResult{}, e.err
	}
	return e.result, nil
}

// The provider is simulated; the only injected fault is an external WAL
// truncation between extraction and the durable commit. This is the smallest
// cross-session-shaped reproduction of the stale-handle SQLITE_IOERR.
func TestRunPendingTurnCaptureRecoversFromStaleWALIOErr(t *testing.T) {
	if !sqliteutil.FileJournalUsesWAL() {
		t.Skip("WAL stale-handle recovery is not applicable to rollback journaling")
	}
	ctx := context.Background()
	runtime, store, _, extractor, capture := newMaterializedCaptureRuntime(t, 0, true)
	runtime.Extractor = &staleWALExtractor{
		result: extractor.result,
		prepare: func() error {
			return prepareStaleMemoryWAL(ctx, store)
		},
	}

	result, err := runtime.RunPendingTurnCaptureReceipts(ctx, TriggerStartup)
	require.NoError(t, err)
	require.Equal(t, 1, result.Processed)
	require.Equal(t, 1, result.Candidates)
	require.Equal(t, 1, runtime.Extractor.(*staleWALExtractor).calls)

	status, err := store.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, status.Jobs[string(memorystore.JobStatusSucceeded)])
	digest, err := store.GetTurnDigestByCaptureReceipt(ctx, capture.ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.TurnDigestDone, digest.Status)
}

func prepareStaleMemoryWAL(ctx context.Context, store *memorystore.Store) error {
	checkpoint, err := sql.Open("sqlite3", store.DBPath())
	if err != nil {
		return err
	}
	defer checkpoint.Close()
	checkpoint.SetMaxOpenConns(1)
	checkpoint.SetMaxIdleConns(1)
	if _, err := checkpoint.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
		return err
	}
	if _, err := checkpoint.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return err
	}
	for i := 0; i < 120; i++ {
		if _, err := store.InsertCandidate(ctx, memorystore.Candidate{
			ProjectKey: store.ProjectKey(), SessionID: "throwaway-session",
			Kind: "fact", Text: "throwaway memory candidate " + string(rune('a'+i%26)),
			SourceHash: "throwaway-hash-" + string(rune('a'+i%26)), SourceRevision: 1,
		}); err != nil {
			return err
		}
	}
	return os.Truncate(filepath.Join(store.Root(), "memory.db-wal"), 0)
}
