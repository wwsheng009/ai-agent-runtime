package memorystore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// A missing local source is not an invalidation. Only close a job if the
// invalidated digest still identifies the exact capture that created it.
// Never revoke a live worker's lease or rewrite a terminal job.
func cancelInvalidatedCaptureJobsTx(ctx context.Context, tx *sql.Tx, tenant, project, now, filter string, args ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, `
UPDATE memory_jobs AS j
SET status = 'cancelled', last_error = 'capture_digest_invalidated',
    worker_id = NULL, lease_until = NULL, heartbeat_at = NULL,
    retry_at = NULL, deferred_until = NULL, finished_at = ?, updated_at = ?
WHERE j.tenant_id = ? AND j.project_key = ? AND j.kind = 'phase1_extract/v2'
  AND j.status IN ('pending', 'running') AND j.repair_only = 0
  AND (COALESCE(j.lease_until, '') = '' OR julianday(j.lease_until) <= julianday(?))
  AND j.capture_receipt_id <> '' AND j.session_id <> '' AND j.session_generation > 0
  AND j.source_start_seq > 0 AND j.source_end_seq >= j.source_start_seq
  AND j.source_revision > 0 AND j.source_hash <> ''
  AND NOT EXISTS (
    SELECT 1 FROM memory_session_purges AS p
    WHERE p.tenant_id = j.tenant_id AND p.project_key = j.project_key AND p.session_id = j.session_id
      AND (p.state = 'fenced' OR j.session_generation <= COALESCE(p.fenced_session_generation, p.generation))
  )
  AND EXISTS (
    SELECT 1 FROM memory_turn_digests AS d
    WHERE d.tenant_id = j.tenant_id AND d.project_key = j.project_key
      AND d.status = 'invalidated' AND d.process_job_id = j.id
      AND d.capture_receipt_id <> '' AND d.capture_receipt_id = j.capture_receipt_id
      AND d.session_id = j.session_id AND d.session_generation = j.session_generation
      AND d.message_seq_start = j.source_start_seq AND d.message_seq_end = j.source_end_seq
      AND d.source_revision = j.source_revision AND d.range_hash = j.source_hash
  ) AND `+filter, append([]any{now, now, tenant, project, now}, args...)...)
	if err != nil {
		return 0, fmt.Errorf("memorystore: cancel invalidated capture: %w", err)
	}
	return res.RowsAffected()
}

// CancelInvalidatedCaptureJob reconciles pre-fix jobs encountered by the
// capture worker. Recheck the digest in the same transaction as the update.
func (s *Store) CancelInvalidatedCaptureJob(ctx context.Context, jobID string) (bool, error) {
	if strings.TrimSpace(jobID) == "" {
		return false, fmt.Errorf("memorystore: missing capture job id")
	}
	db, err := s.ensureV2()
	if err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = validateMaintenanceLeaseTx(ctx, tx, s.cfg.ProjectKey); err != nil {
		return false, err
	}
	n, err := cancelInvalidatedCaptureJobsTx(ctx, tx, s.tenantID(), s.cfg.ProjectKey,
		time.Now().UTC().Format(time.RFC3339Nano), "j.id = ?", jobID)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}
