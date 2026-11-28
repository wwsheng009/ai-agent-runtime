package memorystore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestConvergeDeadLetterDigestsClosesHistoricalRows(t *testing.T) {
	ctx := context.Background()
	store, err := New(Config{Root: t.TempDir(), ProjectKey: "dead-letter-convergence", Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	dead := TurnCapture{
		ID: "converge-dead-receipt", ProjectKey: store.ProjectKey(),
		SessionID: "converge-dead-session", SessionGeneration: 1, TurnID: "dead-turn",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "dead-range",
	}
	deadSecond := TurnCapture{
		ID: "converge-dead-second-receipt", ProjectKey: store.ProjectKey(),
		SessionID: "converge-dead-second-session", SessionGeneration: 1, TurnID: "dead-second-turn",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "dead-second-range",
	}
	live := TurnCapture{
		ID: "converge-live-receipt", ProjectKey: store.ProjectKey(),
		SessionID: "converge-live-session", SessionGeneration: 1, TurnID: "live-turn",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "live-range",
	}
	deadMaterialized, err := store.MaterializeTurnCapture(ctx, dead)
	require.NoError(t, err)
	deadSecondMaterialized, err := store.MaterializeTurnCapture(ctx, deadSecond)
	require.NoError(t, err)
	liveMaterialized, err := store.MaterializeTurnCapture(ctx, live)
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.db.ExecContext(ctx, `
UPDATE memory_jobs SET status = 'dead_letter', dead_letter_at = ?, dead_letter_reason = ?
WHERE id = ?
`, now, "historical dead-letter row", deadMaterialized.JobID)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
UPDATE memory_jobs SET status = 'dead_letter', dead_letter_at = ?, dead_letter_reason = ?
WHERE id = ?
`, now, "historical dead-letter row", deadSecondMaterialized.JobID)
	require.NoError(t, err)

	result, err := store.ConvergeDeadLetterDigests(ctx, 20)
	require.NoError(t, err)
	require.Equal(t, DeadLetterDigestConvergence{Examined: 2, Closed: 2}, result)

	var deadStatus, deadRollup, deadError string
	require.NoError(t, store.db.QueryRowContext(ctx, `
SELECT status, rollup_status, COALESCE(last_error, '')
FROM memory_turn_digests WHERE id = ?
`, deadMaterialized.DigestID).Scan(&deadStatus, &deadRollup, &deadError))
	require.Equal(t, string(TurnDigestInvalidated), deadStatus)
	require.Equal(t, string(TurnDigestRollupSkipped), deadRollup)
	require.Equal(t, "automatic dead-letter digest convergence", deadError)
	var deadSecondStatus string
	require.NoError(t, store.db.QueryRowContext(ctx, `
SELECT status FROM memory_turn_digests WHERE id = ?
`, deadSecondMaterialized.DigestID).Scan(&deadSecondStatus))
	require.Equal(t, string(TurnDigestInvalidated), deadSecondStatus)
	var liveStatus string
	require.NoError(t, store.db.QueryRowContext(ctx, `
SELECT status FROM memory_turn_digests WHERE id = ?
`, liveMaterialized.DigestID).Scan(&liveStatus))
	require.Equal(t, string(TurnDigestPending), liveStatus)
	var audits int
	require.NoError(t, store.db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM memory_job_operator_audit
WHERE job_id = ? AND action = 'close_digest'
`, deadMaterialized.JobID).Scan(&audits))
	require.Equal(t, 1, audits)

	result, err = store.ConvergeDeadLetterDigests(ctx, 20)
	require.NoError(t, err)
	require.Zero(t, result.Examined)
	require.Zero(t, result.Closed)
}
