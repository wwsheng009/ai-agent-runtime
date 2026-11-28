package memorystore

import (
	"context"
	"errors"
	"fmt"
)

// DeadLetterDigestConvergence is a bounded result for historical rows that
// predate atomic job+digest dead-letter convergence.
type DeadLetterDigestConvergence struct {
	Examined int
	Closed   int
	Skipped  int
}

// ConvergeDeadLetterDigests closes receipt-backed digests whose process job is
// already terminal dead_letter. It is safe for periodic maintenance: each row
// uses the same identity checks, output-receipt guard, and operator audit as an
// explicit close. Inconsistent rows are skipped rather than blocking the rest.
func (s *Store) ConvergeDeadLetterDigests(
	ctx context.Context, limit int,
) (DeadLetterDigestConvergence, error) {
	result := DeadLetterDigestConvergence{}
	if s == nil {
		return result, fmt.Errorf("memorystore: store is nil")
	}
	db, err := s.ensureV2()
	if err != nil {
		return result, err
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := db.QueryContext(ctx, `
SELECT d.id
FROM memory_turn_digests d
JOIN memory_jobs j
  ON j.tenant_id = d.tenant_id AND j.project_key = d.project_key
 AND j.id = d.process_job_id
WHERE d.tenant_id = ? AND d.project_key = ?
  AND COALESCE(d.capture_receipt_id, '') != ''
  AND d.status IN ('pending', 'processing', 'failed', 'deferred')
  AND j.status = 'dead_letter'
  AND NOT EXISTS (
    SELECT 1 FROM memory_turn_output_receipts o
    WHERE o.tenant_id = d.tenant_id AND o.project_key = d.project_key
      AND o.capture_receipt_id = d.capture_receipt_id
  )
ORDER BY d.digest_seq ASC, d.id ASC
LIMIT ?
`, s.tenantID(), s.cfg.ProjectKey, limit)
	if err != nil {
		return result, fmt.Errorf("memorystore: list dead-letter digest convergence: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return result, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	result.Examined = len(ids)
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		closed, closeErr := s.CloseDeadLetterDigest(ctx, id, "automatic dead-letter digest convergence")
		if closeErr != nil {
			if errors.Is(closeErr, ErrDigestReplayIneligible) ||
				errors.Is(closeErr, ErrDigestNotFound) {
				result.Skipped++
				continue
			}
			return result, closeErr
		}
		if closed {
			result.Closed++
		} else {
			result.Skipped++
		}
	}
	return result, nil
}
