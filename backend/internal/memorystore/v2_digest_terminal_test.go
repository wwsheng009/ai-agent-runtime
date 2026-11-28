package memorystore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDeadLetterJobClosesLinkedDigestAtomically(t *testing.T) {
	tenantA, tenantB := newG2TenantStores(t, "dead-letter-digest-project")
	ctx := context.Background()

	capture := TurnCapture{
		ID: "receipt-dead-letter", ProjectKey: "dead-letter-digest-project",
		SessionID: "session-dead-letter", SessionGeneration: 1, TurnID: "turn-dead-letter",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "range-hash",
	}
	materialized, err := tenantA.MaterializeTurnCapture(ctx, capture)
	require.NoError(t, err)

	closed, err := tenantA.CloseDeadLetterDigest(ctx, materialized.DigestID, "not dead-letter yet")
	require.Error(t, err)
	require.False(t, closed)

	require.NoError(t, tenantA.DeadLetterJob(ctx, materialized.JobID, "deterministic json parse failure"))
	closed, err = tenantA.CloseDeadLetterDigest(ctx, materialized.DigestID, "g0-5 json parse terminal")
	require.NoError(t, err)
	require.False(t, closed, "the operator dead-letter transition already closed the digest")

	var status, rollupStatus, lastError, processedAt, jobStatus, jobReason string
	require.NoError(t, tenantA.db.QueryRowContext(ctx, `
SELECT status, rollup_status, COALESCE(last_error, ''), COALESCE(processed_at, '')
FROM memory_turn_digests WHERE id = ?
`, materialized.DigestID).Scan(&status, &rollupStatus, &lastError, &processedAt))
	require.Equal(t, string(TurnDigestInvalidated), status)
	require.Equal(t, string(TurnDigestRollupSkipped), rollupStatus)
	require.Equal(t, "deterministic json parse failure", lastError)
	require.NotEmpty(t, processedAt)
	require.NoError(t, tenantA.db.QueryRowContext(ctx, `
SELECT status, COALESCE(dead_letter_reason, '') FROM memory_jobs WHERE id = ?
`, materialized.JobID).Scan(&jobStatus, &jobReason))
	require.Equal(t, string(JobStatusDeadLetter), jobStatus)
	require.Equal(t, "deterministic json parse failure", jobReason)

	var digestAudits, jobAudits int
	require.NoError(t, tenantA.db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM memory_job_operator_audit
WHERE job_id = ? AND action = 'close_digest' AND new_status = 'invalidated'
`, materialized.JobID).Scan(&digestAudits))
	require.Equal(t, 1, digestAudits)
	require.NoError(t, tenantA.db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM memory_job_operator_audit
WHERE job_id = ? AND action = 'dead_letter' AND new_status = 'dead_letter'
`, materialized.JobID).Scan(&jobAudits))
	require.Equal(t, 1, jobAudits)

	closed, err = tenantA.CloseDeadLetterDigest(ctx, materialized.DigestID, "repeat")
	require.NoError(t, err)
	require.False(t, closed)

	closed, err = tenantB.CloseDeadLetterDigest(ctx, materialized.DigestID, "cross tenant")
	require.Error(t, err)
	require.False(t, closed)

	require.NoError(t, tenantA.RequeueJob(ctx, materialized.JobID, "operator retry"))
	var retriedJobStatus, retriedDigestStatus, retriedRollup, retriedError string
	require.NoError(t, tenantA.db.QueryRowContext(ctx, `
SELECT status FROM memory_jobs WHERE id = ?
`, materialized.JobID).Scan(&retriedJobStatus))
	require.Equal(t, string(JobStatusPending), retriedJobStatus)
	require.NoError(t, tenantA.db.QueryRowContext(ctx, `
SELECT status, rollup_status, COALESCE(last_error, '')
FROM memory_turn_digests WHERE id = ?
`, materialized.DigestID).Scan(&retriedDigestStatus, &retriedRollup, &retriedError))
	require.Equal(t, string(TurnDigestPending), retriedDigestStatus)
	require.Equal(t, string(TurnDigestRollupPending), retriedRollup)
	require.Empty(t, retriedError)
	var reopenAudits int
	require.NoError(t, tenantA.db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM memory_job_operator_audit
WHERE job_id = ? AND action = 'reopen_digest' AND new_status = 'pending'
`, materialized.JobID).Scan(&reopenAudits))
	require.Equal(t, 1, reopenAudits)
}

func TestCloseDeadLetterDigestHandlesManuallyDeadLetteredJob(t *testing.T) {
	store, err := New(Config{Root: t.TempDir(), ProjectKey: "manual-dead-letter-project", Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()

	capture := TurnCapture{
		ID: "receipt-manual-dead-letter", ProjectKey: store.ProjectKey(),
		SessionID: "session-manual", SessionGeneration: 1, TurnID: "turn-manual",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 1, RangeHash: "manual-range",
	}
	materialized, err := store.MaterializeTurnCapture(ctx, capture)
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.db.ExecContext(ctx, `
UPDATE memory_jobs SET status = 'dead_letter', dead_letter_at = ?, dead_letter_reason = ?
WHERE id = ?
`, now, "legacy imported dead-letter job", materialized.JobID)
	require.NoError(t, err)

	closed, err := store.CloseDeadLetterDigest(ctx, materialized.DigestID, "manual convergence")
	require.NoError(t, err)
	require.True(t, closed)
	var status, rollupStatus, lastError string
	require.NoError(t, store.db.QueryRowContext(ctx, `
SELECT status, rollup_status, COALESCE(last_error, '') FROM memory_turn_digests WHERE id = ?
`, materialized.DigestID).Scan(&status, &rollupStatus, &lastError))
	require.Equal(t, string(TurnDigestInvalidated), status)
	require.Equal(t, string(TurnDigestRollupSkipped), rollupStatus)
	require.Equal(t, "manual convergence", lastError)

	closed, err = store.CloseDeadLetterDigest(ctx, materialized.DigestID, "repeat")
	require.NoError(t, err)
	require.False(t, closed)
}
