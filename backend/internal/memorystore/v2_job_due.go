package memorystore

import (
	"context"
	"fmt"
	"time"
)

// ListDueCaptureExtractionJobs selects executable receipt-backed extraction
// jobs without letting terminal history consume the scan window. The previous
// newest-first ListJobs page could be filled entirely by succeeded jobs, which
// permanently hid older pending work. This query mirrors the claim-path
// identity and backoff guards and keeps running rows only while their lease is
// absent or expired.
func (s *Store) ListDueCaptureExtractionJobs(
	ctx context.Context, now time.Time, limit int,
) ([]MemoryJob, error) {
	return s.ListDueCaptureExtractionJobsExcluding(ctx, now, limit, nil)
}

// ListDueCaptureExtractionJobsExcluding applies local source misses before
// LIMIT so a full page of foreign work cannot repeatedly hide owned work.
func (s *Store) ListDueCaptureExtractionJobsExcluding(
	ctx context.Context, now time.Time, limit int, filter *RecoveryFilter,
) ([]MemoryJob, error) {
	if s == nil {
		return nil, fmt.Errorf("memorystore: store is nil")
	}
	db, err := s.ensureV2()
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	nowText := now.UTC().Format(time.RFC3339Nano)
	args := []any{s.tenantID(), s.cfg.ProjectKey, nowText, nowText, nowText, nowText}
	predicate := filter.predicate("memory_jobs", "id", &args)
	rows, err := db.QueryContext(ctx, `
SELECT id, kind, job_key, scope, project_key, status, priority,
       COALESCE(worker_id, ''), COALESCE(lease_until, ''), attempt, max_attempts,
       COALESCE(retry_at, ''), COALESCE(started_at, ''), COALESCE(finished_at, ''),
       COALESCE(last_error, ''), COALESCE(input_watermark, ''),
       COALESCE(last_success_watermark, ''), created_at, updated_at,
       COALESCE(session_id, ''), session_generation, COALESCE(capture_receipt_id, ''),
       source_start_seq, source_end_seq, source_revision, COALESCE(source_hash, ''),
       COALESCE(available_at, ''), COALESCE(deadline_at, ''), COALESCE(heartbeat_at, ''),
       COALESCE(deferred_until, ''), COALESCE(dead_letter_at, ''),
       COALESCE(dead_letter_reason, ''), repair_only
FROM memory_jobs
WHERE tenant_id = ? AND project_key = ? AND kind = 'phase1_extract/v2'
  AND status IN ('pending', 'running') AND repair_only = 0
  AND COALESCE(capture_receipt_id, '') != ''
  AND COALESCE(session_id, '') != ''
  AND source_start_seq > 0 AND source_end_seq >= source_start_seq
  AND source_revision > 0 AND COALESCE(source_hash, '') != ''
  AND (status = 'pending' OR COALESCE(lease_until, '') = '' OR lease_until <= ?)
  AND (COALESCE(available_at, '') = '' OR available_at <= ?)
  AND (COALESCE(retry_at, '') = '' OR retry_at <= ?)
  AND (COALESCE(deferred_until, '') = '' OR deferred_until <= ?)
  AND `+predicate+`
ORDER BY priority DESC, created_at DESC, id ASC
LIMIT ?
`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("memorystore: list due capture extraction jobs: %w", err)
	}
	defer rows.Close()
	jobs := make([]MemoryJob, 0, limit)
	for rows.Next() {
		job, err := scanMemoryJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}
