package memorystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Phase 2 jobs don't have transcript inputs. Keep the scan checkpoint on the
// successful job, separate from last_success_watermark (the summary identity).
// A failed or interrupted run must not advance the checkpoint.
type ConsolidationProgress struct {
	Scanned  int    `json:"scanned"`
	Promoted int    `json:"promoted"`
	After    string `json:"after,omitempty"`
	ID       string `json:"id,omitempty"`
}

func (s *Store) consolidationCursor(ctx context.Context, db *sql.DB) (ConsolidationProgress, error) {
	var cursor ConsolidationProgress
	var raw string
	err := db.QueryRowContext(ctx, `SELECT COALESCE(input_watermark,'') FROM memory_jobs
WHERE tenant_id=? AND project_key=? AND kind='phase2_consolidate' AND status='succeeded'
ORDER BY finished_at DESC,id DESC LIMIT 1`, s.tenantID(), s.cfg.ProjectKey).Scan(&raw)
	if err == sql.ErrNoRows || err == nil && !strings.HasPrefix(raw, "scan:v1:") {
		return cursor, nil
	}
	if err != nil {
		return cursor, err
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(raw, "scan:v1:")), &cursor); err != nil {
		return ConsolidationProgress{}, err
	}
	cursor.Scanned, cursor.Promoted = 0, 0
	return cursor, nil
}

func (s *Store) CompleteConsolidation(ctx context.Context, job MemoryJob, watermark string, progress ConsolidationProgress) error {
	if job.Kind != "phase2_consolidate" || job.Attempt <= 0 {
		return fmt.Errorf("memorystore: invalid consolidation claim")
	}
	data, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	return s.completeJobForWorker(ctx, job.ID, job.WorkerID, watermark, job.Attempt, "scan:v1:"+string(data))
}

// Scope grants can broaden a caller's read set, but a project-wide summary
// must not publish records from a session, user or task scope.
func (s *Store) consolidationPredicate(ctx context.Context, now time.Time) (string, []any, error) {
	visible, args, err := s.memoryScopeVisibility(ctx, "m", ScopePermissionRead, now)
	if err != nil {
		return "", nil, err
	}
	source, params := s.projectSummarySource(now)
	return visible + ` AND ` + source + ` AND COALESCE(m.deleted_at,'')='' AND m.freshness_status='fresh'
 AND LOWER(TRIM(m.sensitivity))<>'private'`, append(args, params...), nil
}

// A purge fence or suppression can change independently of the source
// revision. Enforce the same project boundary at selection, commit and read.
func (s *Store) projectSummarySource(now time.Time) (string, []any) {
	return `m.tenant_id=? AND m.project_key=? AND m.scope='project' AND m.scope_kind='project' AND m.scope_key=?
 AND m.archived=0 AND NOT EXISTS (
   SELECT 1 FROM memory_session_purges p WHERE p.tenant_id=m.tenant_id AND p.project_key=m.project_key
     AND p.session_id=m.source_session_id AND (LOWER(TRIM(p.state))='fenced'
       OR COALESCE(m.source_session_generation,0)<=COALESCE(p.fenced_session_generation,p.generation)))
 AND NOT EXISTS (
   SELECT 1 FROM memory_suppressions x WHERE x.scope='project' AND x.project_key=m.project_key
     AND x.tenant_id=m.tenant_id AND x.content_hash=m.content_hash
     AND (x.expires_at IS NULL OR x.expires_at='' OR x.expires_at>?))`,
		[]any{s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey, now.UTC().Format(time.RFC3339Nano)}
}

// ConsolidationCandidates is a descending keyset walk. Promotion removes rows
// from this set, so OFFSET (including the public list cursor) is not safe.
func (s *Store) ConsolidationCandidates(ctx context.Context, now time.Time, cursor ConsolidationProgress, limit int) ([]Record, error) {
	db, err := s.ensureV2()
	if err != nil {
		return nil, err
	}
	where, args, err := s.consolidationPredicate(ctx, now)
	if err != nil {
		return nil, err
	}
	if cursor.ID != "" {
		where += ` AND (m.updated_at,m.id)<(?,?)`
		args = append(args, cursor.After, cursor.ID)
	}
	rows, err := db.QueryContext(ctx, `SELECT `+recordVersionSelectColumns+` FROM memory_entries m
WHERE `+where+` AND status='candidate' ORDER BY updated_at DESC,id DESC LIMIT ?`, append(args, min(max(limit, 1), 201))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []Record
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, record)
	}
	return items, rows.Err()
}

func (s *Store) ConsolidationEligible(record Record, now time.Time) bool {
	return canPromoteTrustedRecord(record) && !s.RevalidationDue(record.RevalidateAfter, now) &&
		(record.ValidUntil.IsZero() || record.ValidUntil.After(now)) && !record.ValidFrom.After(now)
}

// ConsolidationInputs takes bounded top sets in one SQLite statement. UNION
// deduplicates IDs before reading wide rows. Existing project, kind, session
// and usage indexes serve the separate lanes; public ListRecords is unchanged.
func (s *Store) ConsolidationInputs(ctx context.Context, now, cutoff time.Time, focus string, limit int) ([]Record, error) {
	db, err := s.ensureV2()
	if err != nil {
		return nil, err
	}
	where, base, err := s.consolidationPredicate(ctx, now)
	if err != nil {
		return nil, err
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	where += ` AND ` + excludeHandoffSQL + ` AND status='active' AND (valid_from IS NULL OR valid_from='' OR valid_from<=?)
 AND (valid_until IS NULL OR valid_until='' OR valid_until>?)`
	base = append(base, stamp, stamp)
	if !s.cfg.FreshnessDisabled {
		where += ` AND (revalidate_after IS NULL OR revalidate_after='' OR revalidate_after>?)`
		base = append(base, stamp)
	}
	// Age is a relevance heuristic, not an expiry date. Explicit preferences,
	// corrections and reused decisions still obey all validity gates above.
	where += ` AND (pinned=1 OR LOWER(source_kind)='manual' OR kind IN ('preference','correction')
 OR (kind='decision' AND (use_count>0 OR trust_level IN ('user_confirmed','user_explicit')))
 OR COALESCE(NULLIF(last_used_at,''),updated_at)>=?)`
	base = append(base, cutoff.UTC().Format(time.RFC3339Nano))
	var lanes []string
	var args []any
	lane := func(index, condition, order string, n int, extra ...any) {
		lanes = append(lanes, `SELECT id FROM (SELECT m.id FROM memory_entries m INDEXED BY idx_memory_entries_`+index+
			` WHERE `+where+` AND `+condition+` ORDER BY `+order+` LIMIT ?)`)
		args = append(args, base...)
		args = append(args, extra...)
		args = append(args, n)
	}
	const recent = `updated_at DESC,id DESC`
	const derived = `pinned=0 AND LOWER(source_kind)<>'manual'`
	limit = min(max(limit, 1), 2048)
	reserve := min(max(limit/4, 8), 128)
	// Manual/pinned rows are conflict anchors only, never summary bullets.
	lane("scope_pinned", "pinned=1", recent, reserve)
	lane("scope_source_kind", "LOWER(source_kind)='manual'", recent, reserve)
	// Don't sort a whole kind by a computed score. Seed each kind from the
	// insertion end of its index; trust, reuse and edits have independent
	// lanes. Rowid is only a local index tiebreaker, never a durable cursor.
	for _, kind := range []string{"preference", "correction", "decision"} {
		lane("kind", derived+" AND kind=?", "m.rowid DESC", reserve, kind)
	}
	for _, trust := range []TrustLevel{TrustUserConfirmed, TrustUserExplicit} {
		lane("trust", derived+" AND trust_level=? AND kind IN ('preference','correction','decision')",
			"updated_at DESC,m.rowid ASC", reserve, trust)
	}
	lane("usage", derived+" AND use_count>0", "use_count DESC,last_used_at DESC,m.rowid ASC", reserve)
	if focus = strings.TrimSpace(focus); focus != "" {
		lane("tenant_session", derived+" AND source_session_id=?", recent, reserve, focus)
	}
	lane("scope_recent", derived, recent, limit)
	rows, err := db.QueryContext(ctx, `SELECT `+recordVersionSelectColumns+` FROM memory_entries WHERE id IN (`+strings.Join(lanes, " UNION ")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []Record
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		if s.ConsolidationEligible(record, now) {
			items = append(items, record)
		}
	}
	return items, rows.Err()
}
