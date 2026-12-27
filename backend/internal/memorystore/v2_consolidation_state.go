package memorystore

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"fmt"
)

// ConsolidationState is the durable input watermark for project-summary
// consolidation. It intentionally contains only aggregate state: callers use
// it for idempotency and diagnostics, never as an authorization decision.
type ConsolidationState struct {
	Cursor                ConsolidationProgress
	CandidateCount        int
	CandidateMaxUpdatedAt string
	ActiveCount           int
	ActiveMaxUpdatedAt    string
	SummaryRevision       int64
	SummaryInputWatermark string
	SummaryFreshness      string
}

// Fingerprint returns a bounded, deterministic value suitable for a memory
// job key. Candidate count plus the latest mutation detects new candidates;
// active/summary state detects edits and revisions that need a rebuild.
func (s ConsolidationState) Fingerprint() string {
	raw := fmt.Sprintf("c:%d:%s:a:%d:%s:s:%d:%s:%s",
		s.CandidateCount, s.CandidateMaxUpdatedAt,
		s.ActiveCount, s.ActiveMaxUpdatedAt,
		s.SummaryRevision, s.SummaryInputWatermark, s.SummaryFreshness,
	)
	if s.Cursor.ID != "" {
		raw += ":after:" + s.Cursor.After + ":" + s.Cursor.ID
	}
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

// ConsolidationState reads the project-scoped candidate/active aggregates and
// the active summary revision. It is deliberately a read-only snapshot; the
// consolidation worker still re-reads records inside its own transaction.
func (s *Store) ConsolidationState(ctx context.Context) (ConsolidationState, error) {
	var state ConsolidationState
	db, err := s.ensureV2()
	if err != nil {
		return state, err
	}
	err = db.QueryRowContext(ctx, `
SELECT
  COALESCE(SUM(CASE WHEN status = 'candidate' THEN 1 ELSE 0 END), 0),
  COALESCE(MAX(CASE WHEN status = 'candidate' THEN updated_at END), ''),
  COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0),
  COALESCE(MAX(CASE WHEN status = 'active' THEN updated_at END), '')
FROM memory_entries
WHERE tenant_id = ? AND project_key = ? AND scope_kind='project' AND scope_key=?
`, s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey).Scan(
		&state.CandidateCount, &state.CandidateMaxUpdatedAt,
		&state.ActiveCount, &state.ActiveMaxUpdatedAt,
	)
	if err != nil {
		return state, fmt.Errorf("memorystore: read consolidation state: %w", err)
	}
	if state.CandidateCount > 0 {
		state.Cursor, err = s.consolidationCursor(ctx, db)
		if err != nil {
			return state, err
		}
	}
	summary, err := s.ActiveSummary(ctx)
	if err != nil {
		return state, err
	}
	if summary != nil {
		state.SummaryRevision = summary.Revision
		state.SummaryInputWatermark = summary.InputWatermark
		state.SummaryFreshness = string(summary.Freshness)
	}
	return state, nil
}

// ActiveSummaryRevision reports the current project-summary revision without
// loading the full summary text. It is used as a compaction-checkpoint fence:
// a checkpoint created under an older revision must not suppress the newer
// stable memory block.
func (s *Store) ActiveSummaryRevision(ctx context.Context) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("memorystore: store is nil")
	}
	db, err := s.ensureV2()
	if err != nil {
		return 0, err
	}
	var revision int64
	err = db.QueryRowContext(ctx, `
SELECT revision FROM memory_summaries
WHERE tenant_id = ? AND project_key = ? AND scope_kind = 'project' AND scope_key = ?
  AND summary_kind = 'long_term' AND status = 'active'
ORDER BY revision DESC LIMIT 1
`, s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey).Scan(&revision)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("memorystore: read active summary revision: %w", err)
	}
	return revision, nil
}
