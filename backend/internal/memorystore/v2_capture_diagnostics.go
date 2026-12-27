package memorystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// NewDiagnostics never initializes the project database. A missing database
// must not fall through to ensureV2's normal create/migrate/import path.
func NewDiagnostics(ctx context.Context, cfg Config) (*Store, error) {
	s, err := newStore(cfg, true)
	if err != nil || !s.v2Configured() {
		return s, err
	}
	s.db, err = sqliteutil.OpenReadOnly(ctx, s.v2Path)
	if err != nil {
		s.v2Err = fmt.Errorf("%w: diagnostics unavailable", errV2Unavailable)
		return s, nil
	}
	var present int
	s.ftsEnabled = s.db.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE name='memory_entries_fts'`).Scan(&present) == nil
	return s, nil
}

// DiagnosticView returns a separately owned handle even for a lazy runtime.
func (s *Store) DiagnosticView(ctx context.Context) (*Store, error) {
	return NewDiagnostics(ctx, s.cfg)
}

type CaptureDiagnosticKey struct {
	ID, Session string
	Generation  int64
}

type CaptureOutcome struct {
	Status         string
	CandidateCount sql.NullInt64
	Mode           SessionMode
}

// CaptureOutcomes matches the session incarnation as well as the receipt ID.
// One result per receipt, even across an acknowledgement retry. A succeeded
// job without a matching output is unknown, never a zero-candidate extraction.
func (s *Store) CaptureOutcomes(ctx context.Context, keys []CaptureDiagnosticKey) (map[string]CaptureOutcome, error) {
	db, err := s.ensureV2()
	if err != nil {
		return nil, err
	}
	out := make(map[string]CaptureOutcome, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	data, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
WITH wanted AS (
 SELECT json_extract(value,'$.ID') id, json_extract(value,'$.Session') session_id,
        json_extract(value,'$.Generation') generation FROM json_each(?)
)
SELECT w.id,COALESCE(j.status,''),o.candidate_count,COALESCE(m.mode,'enabled')
FROM wanted w
LEFT JOIN memory_jobs j ON j.tenant_id=? AND j.project_key=? AND j.kind='phase1_extract/v2'
 AND j.session_id=w.session_id AND j.session_generation=w.generation AND j.capture_receipt_id=w.id
LEFT JOIN memory_turn_output_receipts o ON o.tenant_id=j.tenant_id AND o.project_key=j.project_key
 AND o.session_id=j.session_id AND o.capture_receipt_id=j.capture_receipt_id AND o.job_id=j.id
 AND o.source_revision=j.source_revision AND o.range_hash=j.source_hash
LEFT JOIN memory_session_modes m ON m.project_key=? AND m.session_id=w.session_id
ORDER BY j.updated_at,j.id`, string(data), s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var item CaptureOutcome
		if err := rows.Scan(&id, &item.Status, &item.CandidateCount, &item.Mode); err != nil {
			return nil, err
		}
		if !out[id].CandidateCount.Valid {
			out[id] = item
		}
	}
	return out, rows.Err()
}

func (s *Store) ProjectPromotionCount(ctx context.Context) (int, error) {
	db, err := s.ensureV2()
	if err != nil {
		return 0, err
	}
	var n int
	// Legacy event writers leave scope_key empty until the next schema
	// backfill. Bind promotions to retained entries, never to an empty scope.
	err = db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT e.memory_id) FROM memory_events e
JOIN memory_entries m ON m.id=e.memory_id AND m.project_key=e.project_key
WHERE m.tenant_id=? AND m.project_key=? AND m.scope_kind='project' AND m.scope_key=? AND e.event_type='promoted'`,
		s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey).Scan(&n)
	return n, err
}
