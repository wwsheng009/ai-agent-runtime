package memorystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

type AuditEvent struct {
	ID        string                 `json:"id"`
	MemoryID  string                 `json:"memory_id"`
	EventType string                 `json:"event_type"`
	Actor     string                 `json:"actor"`
	SessionID string                 `json:"session_id,omitempty"`
	Revision  int64                  `json:"revision"`
	Payload   map[string]interface{} `json:"payload,omitempty"`
	CreatedAt time.Time              `json:"created_at"`
}

func (s *Store) RevalidateRecord(ctx context.Context, id string) (Record, error) {
	record, err := s.GetRecord(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if record.Status != StatusActive {
		return Record{}, fmt.Errorf("memorystore: only active records can be revalidated")
	}
	now := time.Now().UTC()
	db, err := s.ensureV2()
	if err != nil {
		return Record{}, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, record.ProjectKey); err != nil {
		return Record{}, err
	}
	if err := checkRecordSessionPurgeFenceTx(ctx, tx, record); err != nil {
		return Record{}, err
	}
	nextRevalidate := nullableTime(record.RevalidateAfter)
	if !record.RevalidateAfter.IsZero() && !record.RevalidateAfter.After(now) {
		// An explicit revalidation consumes a due one-shot deadline. The next
		// extraction/revalidation cycle may install a new source deadline;
		// avoid immediately marking the just-verified row stale again.
		nextRevalidate = nil
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionWrite, now)
	if err != nil {
		return Record{}, err
	}
	revalidateArgs := []interface{}{
		now.Format(time.RFC3339Nano), nextRevalidate, now.Format(time.RFC3339Nano), record.ID,
	}
	revalidateArgs = append(revalidateArgs, scopeArgs...)
	revalidateArgs = append(revalidateArgs, record.Revision)
	res, err := tx.ExecContext(ctx, `
UPDATE memory_entries
SET freshness_status = 'fresh', last_verified_at = ?, stale_reason = NULL,
    revalidate_after = ?, revision = revision + 1, updated_at = ?
WHERE id = ? AND `+scopePredicate+` AND revision = ? AND status = 'active'
`, revalidateArgs...)
	if err != nil {
		return Record{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return Record{}, fmt.Errorf("memorystore: record %s changed concurrently", record.ID)
	}
	eventID, err := insertEventIDTx(ctx, tx, record.ProjectKey, record.ID, "revalidated", "admin", record.SourceSessionID, record.Revision+1, map[string]interface{}{
		"reason": "explicit_revalidate",
	})
	if err != nil {
		return Record{}, err
	}
	if err := s.appendCurrentRecordVersionTx(ctx, tx, record.ID, record.ProjectKey,
		"admin", "explicit revalidation", "update", eventID); err != nil {
		return Record{}, err
	}
	if err := s.markSummariesStaleForRecordTx(ctx, tx, record.ID, "record_revalidated"); err != nil {
		return Record{}, err
	}
	if err := tx.Commit(); err != nil {
		return Record{}, err
	}
	return s.GetRecord(ctx, id)
}

func (s *Store) RestoreRecord(ctx context.Context, id string) (Record, error) {
	record, err := s.GetRecord(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if record.Status != StatusDeleted {
		return Record{}, fmt.Errorf("memorystore: only a deleted tombstone can be restored")
	}
	now := time.Now().UTC()
	db, err := s.ensureV2()
	if err != nil {
		return Record{}, err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, record.ProjectKey); err != nil {
		return Record{}, err
	}
	if err := checkRecordSessionPurgeFenceTx(ctx, tx, record); err != nil {
		return Record{}, err
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionWrite, now)
	if err != nil {
		return Record{}, err
	}
	restoreArgs := []interface{}{
		now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano),
		record.ID,
	}
	restoreArgs = append(restoreArgs, scopeArgs...)
	restoreArgs = append(restoreArgs, record.Revision)
	res, err := tx.ExecContext(ctx, `
	UPDATE memory_entries
	SET status = 'active', deleted_at = NULL, freshness_status = 'fresh',
	    last_verified_at = ?, revalidate_after = NULL, stale_reason = NULL,
	    valid_from = ?, valid_until = NULL,
	    revision = revision + 1, updated_at = ?
WHERE id = ? AND `+scopePredicate+` AND revision = ? AND status = 'deleted'
`, restoreArgs...)
	if err != nil {
		return Record{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return Record{}, fmt.Errorf("memorystore: deleted record %s changed concurrently", record.ID)
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM memory_suppressions
WHERE source_memory_id = ? AND tenant_id = ? AND project_key = ? AND reason = 'deleted'
`, record.ID, s.tenantID(), s.cfg.ProjectKey); err != nil {
		return Record{}, err
	}
	eventID, err := insertEventIDTx(ctx, tx, record.ProjectKey, record.ID, "restored", "admin", record.SourceSessionID, record.Revision+1, map[string]interface{}{
		"reason": "explicit_restore",
	})
	if err != nil {
		return Record{}, err
	}
	if err := s.appendCurrentRecordVersionTx(ctx, tx, record.ID, record.ProjectKey,
		"admin", "explicit restore", "restore", eventID); err != nil {
		return Record{}, err
	}
	if err := s.markSummariesStaleForRecordTx(ctx, tx, record.ID, "record_restored"); err != nil {
		return Record{}, err
	}
	if err := tx.Commit(); err != nil {
		return Record{}, err
	}
	return s.GetRecord(ctx, id)
}

func (s *Store) GetSummary(ctx context.Context, id string) (Summary, error) {
	db, err := s.ensureV2()
	if err != nil {
		return Summary{}, err
	}
	row := db.QueryRowContext(ctx, `
SELECT id, scope, project_key, summary_kind, revision, status, freshness_status,
       summary, summary_tokens, source_count, input_watermark, generated_at,
       model, content_hash, record_ids_json, metadata_json
FROM memory_summaries
WHERE id = ? AND tenant_id = ? AND project_key = ? AND scope_kind = 'project' AND scope_key = ?
`, id, s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey)
	return scanSummary(row)
}

func (s *Store) ActivateSummary(ctx context.Context, id string) (Summary, error) {
	summary, err := s.GetSummary(ctx, id)
	if err != nil {
		return Summary{}, err
	}
	db, err := s.ensureV2()
	if err != nil {
		return Summary{}, err
	}
	valid, err := s.validateSummaryGate(ctx, db, summary, time.Now().UTC())
	if err != nil {
		return Summary{}, err
	}
	if !valid {
		return Summary{}, fmt.Errorf("memorystore: summary gate rejected revision %d", summary.Revision)
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return Summary{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, summary.ProjectKey); err != nil {
		return Summary{}, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE memory_summaries SET status = 'superseded'
WHERE tenant_id = ? AND scope = ? AND project_key = ? AND scope_kind = 'project' AND scope_key = ?
  AND summary_kind = ? AND status = 'active'
`, s.tenantID(), string(summary.Scope), summary.ProjectKey, summary.ProjectKey, summary.SummaryKind); err != nil {
		return Summary{}, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE memory_summaries SET status = 'active', freshness_status = 'fresh'
WHERE id = ? AND tenant_id = ? AND project_key = ? AND scope_kind = 'project' AND scope_key = ?
`, summary.ID, s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey); err != nil {
		return Summary{}, err
	}
	if err := insertEventTx(ctx, tx, summary.ProjectKey, summary.ID, "summary_activated", "admin", "", summary.Revision, map[string]interface{}{
		"summary_kind": summary.SummaryKind,
	}); err != nil {
		return Summary{}, err
	}
	if err := tx.Commit(); err != nil {
		return Summary{}, err
	}
	summary.Status = "active"
	summary.Freshness = FreshnessFresh
	if err := s.writeSummaryArtifactsIfCurrent(ctx, summary); err != nil {
		return summary, err
	}
	return summary, nil
}

func (s *Store) SweepFreshness(ctx context.Context, now time.Time) (int, error) {
	return s.SweepFreshnessBatch(ctx, now, 0)
}

// SweepFreshnessBatch marks at most limit due records stale. A non-positive
// limit preserves the unbounded admin/API behavior.
func (s *Store) SweepFreshnessBatch(ctx context.Context, now time.Time, limit int) (int, error) {
	db, err := s.ensureV2()
	if err != nil {
		return 0, err
	}
	now = now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, s.cfg.ProjectKey); err != nil {
		return 0, err
	}
	query := `
	SELECT id, COALESCE(source_session_id, ''), revision
FROM memory_entries
WHERE tenant_id = ? AND project_key = ? AND status = 'active' AND freshness_status = 'fresh'
  AND revalidate_after IS NOT NULL AND revalidate_after != '' AND revalidate_after <= ?
ORDER BY revalidate_after ASC, id ASC
`
	args := []interface{}{s.tenantID(), s.cfg.ProjectKey, now.Format(time.RFC3339Nano)}
	if limit > 0 {
		query += "LIMIT ?"
		args = append(args, limit)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	type staleRecord struct {
		id, session string
		revision    int64
	}
	var stale []staleRecord
	for rows.Next() {
		var item staleRecord
		if err := rows.Scan(&item.id, &item.session, &item.revision); err != nil {
			_ = rows.Close()
			return 0, err
		}
		stale = append(stale, item)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, item := range stale {
		res, err := tx.ExecContext(ctx, `
UPDATE memory_entries
SET freshness_status = 'stale', stale_reason = 'revalidate_due',
    revision = revision + 1, updated_at = ?
WHERE id = ? AND tenant_id = ? AND project_key = ?
`, now.Format(time.RFC3339Nano), item.id, s.tenantID(), s.cfg.ProjectKey)
		if err != nil {
			return 0, err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			continue
		}
		eventID, err := insertEventIDTx(ctx, tx, s.cfg.ProjectKey, item.id, "stale_marked", "system", item.session, item.revision+1, map[string]interface{}{
			"reason": "revalidate_due",
		})
		if err != nil {
			return 0, err
		}
		if err := s.appendCurrentRecordVersionTx(ctx, tx, item.id, s.cfg.ProjectKey,
			"system:memory_freshness", "revalidate due", "update", eventID); err != nil {
			return 0, err
		}
		if err := s.markSummariesStaleForRecordTx(ctx, tx, item.id, "freshness_sweep"); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(stale), nil
}

func (s *Store) ListEvents(ctx context.Context, limit int) ([]AuditEvent, error) {
	db, err := s.ensureV2()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := db.QueryContext(ctx, `
SELECT id, memory_id, event_type, actor, COALESCE(session_id, ''),
       revision, payload_json, created_at
FROM memory_events
WHERE (
    (tenant_id = ? AND project_key = ?)
    OR (
        tenant_id = '' AND (
            memory_id IN (SELECT id FROM memory_entries WHERE tenant_id = ? AND project_key = ?)
            OR memory_id IN (SELECT id FROM memory_summaries WHERE tenant_id = ? AND project_key = ?)
        )
    )
)
ORDER BY created_at DESC LIMIT ?
`, s.tenantID(), s.cfg.ProjectKey, s.tenantID(), s.cfg.ProjectKey, s.tenantID(), s.cfg.ProjectKey, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditEvent, 0, limit)
	for rows.Next() {
		var (
			event              AuditEvent
			id, memoryID       sql.NullString
			eventType, actor   sql.NullString
			sessionID, payload sql.NullString
			revision           sql.NullInt64
			createdAt          sql.NullString
		)
		if err := rows.Scan(&id, &memoryID, &eventType, &actor, &sessionID, &revision, &payload, &createdAt); err != nil {
			return nil, err
		}
		event = AuditEvent{
			ID: id.String, MemoryID: memoryID.String, EventType: eventType.String,
			Actor: actor.String, SessionID: sessionID.String, Revision: revision.Int64,
			CreatedAt: parseTime(createdAt.String),
		}
		_ = json.Unmarshal([]byte(payload.String), &event.Payload)
		out = append(out, event)
	}
	return out, rows.Err()
}

func (s *Store) ExportJSONL(ctx context.Context) (string, error) {
	db, err := s.ensureV2()
	if err != nil {
		return "", err
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionRead, time.Now().UTC())
	if err != nil {
		return "", err
	}
	entryArgs := append([]interface{}(nil), scopeArgs...)
	rows, err := db.QueryContext(ctx, `
SELECT id, scope, project_key, kind, status, text, normalized_text, tags_json,
       confidence, sensitivity, pinned, retention_class, source_kind, source_session_id,
       source_session_generation,
       source_turn_id, source_refs_json, content_hash, supersedes_id, revision,
       created_at, updated_at, last_used_at, use_count, valid_from, valid_until,
       freshness_status, last_verified_at, revalidate_after, stale_reason,
       deleted_at, metadata_json, title, summary, canonical_id, superseded_by, archived,
       tenant_id, owner_id, agent_id, task_id, scope_kind, scope_key,
       trust_level, trust_reason, trusted_at, feedback_score
 FROM memory_entries WHERE `+scopePredicate+` ORDER BY created_at
`, entryArgs...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return "", err
		}
		line, _ := json.Marshal(map[string]interface{}{"type": "record", "record": record})
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	_ = rows.Close()
	versionPredicate, versionArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionRead, time.Now().UTC())
	if err != nil {
		return "", err
	}
	versionRows, err := db.QueryContext(ctx, `
SELECT id, memory_id, version, project_key, scope_kind, scope_key, record_json,
       changed_by, change_reason, change_type, COALESCE(source_event_id, ''),
       valid_from, valid_until, created_at
FROM memory_versions
WHERE `+versionPredicate+`
ORDER BY memory_id, version
`, versionArgs...)
	if err != nil {
		return "", err
	}
	for versionRows.Next() {
		version, scanErr := scanRecordVersion(versionRows)
		if scanErr != nil {
			_ = versionRows.Close()
			return "", scanErr
		}
		line, _ := json.Marshal(map[string]interface{}{"type": "version", "version": version})
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := versionRows.Err(); err != nil {
		_ = versionRows.Close()
		return "", err
	}
	if err := versionRows.Close(); err != nil {
		return "", err
	}
	summaries, err := s.ListSummaries(ctx, 1000)
	if err != nil {
		return "", err
	}
	for _, summary := range summaries {
		line, _ := json.Marshal(map[string]interface{}{"type": "summary", "summary": summary})
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func (s *Store) ExportMarkdown(ctx context.Context) (string, error) {
	db, err := s.ensureV2()
	if err != nil {
		return "", err
	}
	summaries, err := s.ListSummaries(ctx, 1000)
	if err != nil {
		return "", err
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionRead, time.Now().UTC())
	if err != nil {
		return "", err
	}
	rows, err := db.QueryContext(ctx, `
SELECT id, scope, project_key, kind, status, text, normalized_text, tags_json,
       confidence, sensitivity, pinned, retention_class, source_kind, source_session_id,
       source_session_generation,
       source_turn_id, source_refs_json, content_hash, supersedes_id, revision,
       created_at, updated_at, last_used_at, use_count, valid_from, valid_until,
       freshness_status, last_verified_at, revalidate_after, stale_reason,
       deleted_at, metadata_json, title, summary, canonical_id, superseded_by, archived,
       tenant_id, owner_id, agent_id, task_id, scope_kind, scope_key,
       trust_level, trust_reason, trusted_at, feedback_score
 FROM memory_entries WHERE `+scopePredicate+` ORDER BY created_at, id
`, scopeArgs...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	records := make([]Record, 0, 64)
	for rows.Next() {
		record, scanErr := scanRecord(rows)
		if scanErr != nil {
			return "", scanErr
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Agent Memory Export\n\n")
	for _, summary := range summaries {
		b.WriteString(fmt.Sprintf("## Summary %s (revision %d, %s)\n\n", summary.ID, summary.Revision, summary.Status))
		b.WriteString(strings.TrimSpace(summary.Text))
		b.WriteString("\n\n")
	}
	b.WriteString("## Records\n\n")
	for _, record := range records {
		b.WriteString(fmt.Sprintf("- [%s/%s/%s] `%s` %s\n",
			record.Kind, record.Status, record.Freshness, record.ID, strings.TrimSpace(record.Text)))
	}
	return b.String(), nil
}

func (s *Store) Reset(ctx context.Context) error {
	db, err := s.ensureV2()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	projectKey := s.cfg.ProjectKey
	tenantID := s.tenantID()
	if err := validateMaintenanceLeaseTx(ctx, tx, projectKey); err != nil {
		return err
	}
	statements := []struct {
		query string
		args  []interface{}
	}{
		{`DELETE FROM memory_summary_items
		  WHERE summary_id IN (
		      SELECT id FROM memory_summaries WHERE tenant_id = ? AND project_key = ?
		  )`, []interface{}{tenantID, projectKey}},
		{`DELETE FROM memory_usage
		  WHERE (tenant_id = ? AND project_key = ?)
		     OR memory_id IN (
		         SELECT id FROM memory_entries WHERE tenant_id = ? AND project_key = ?
		     )`, []interface{}{tenantID, projectKey, tenantID, projectKey}},
		{`DELETE FROM memory_core_usage
		  WHERE tenant_id = ? AND project_key = ?`, []interface{}{tenantID, projectKey}},
		{`DELETE FROM memory_recall_traces WHERE tenant_id = ? AND project_key = ?`, []interface{}{tenantID, projectKey}},
		{`DELETE FROM memory_suppressions WHERE tenant_id = ? AND project_key = ?`, []interface{}{tenantID, projectKey}},
		{`DELETE FROM memory_session_modes WHERE project_key = ?`, []interface{}{projectKey}},
		{`DELETE FROM memory_recovery_review WHERE tenant_id = ? AND project_key = ?`, []interface{}{tenantID, projectKey}},
		{`DELETE FROM memory_jobs WHERE tenant_id = ? AND project_key = ?`, []interface{}{tenantID, projectKey}},
		{`DELETE FROM memory_turn_windows WHERE tenant_id = ? AND project_key = ?`, []interface{}{s.tenantID(), projectKey}},
		{`DELETE FROM memory_turn_digests WHERE tenant_id = ? AND project_key = ?`, []interface{}{s.tenantID(), projectKey}},
		{`DELETE FROM memory_runtime_metrics WHERE project_key = ?`, []interface{}{projectKey}},
		{`DELETE FROM memory_sources
		  WHERE memory_id IN (
		      SELECT id FROM memory_entries WHERE tenant_id = ? AND project_key = ?
		  )`, []interface{}{tenantID, projectKey}},
		{`DELETE FROM memory_events
		  WHERE (tenant_id = ? AND project_key = ?)
		     OR memory_id IN (
		         SELECT id FROM memory_entries WHERE tenant_id = ? AND project_key = ?
		     )
		     OR memory_id IN (
		         SELECT id FROM memory_summaries WHERE tenant_id = ? AND project_key = ?
		     )`, []interface{}{tenantID, projectKey, tenantID, projectKey, tenantID, projectKey}},
		{`DELETE FROM memory_summaries WHERE tenant_id = ? AND project_key = ?`, []interface{}{tenantID, projectKey}},
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return err
		}
	}
	if err := purgeRecordVersionsTx(ctx, tx, projectKey, `
DELETE FROM memory_versions WHERE tenant_id = ? AND project_key = ?
`, tenantID, projectKey); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_entries WHERE tenant_id = ? AND project_key = ?`, tenantID, projectKey); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.clearSummaryArtifactsIfNoFreshActiveSummary(ctx, projectKey)
}

func scanSummary(row interface{ Scan(...interface{}) error }) (Summary, error) {
	var (
		summary                                          Summary
		id, scope, projectKey, kind, status, freshness   sql.NullString
		text, watermark, generatedAt, model, contentHash sql.NullString
		recordIDsJSON, metadataJSON                      sql.NullString
		revision, tokens, sourceCount                    sql.NullInt64
	)
	if err := row.Scan(&id, &scope, &projectKey, &kind, &revision, &status, &freshness,
		&text, &tokens, &sourceCount, &watermark, &generatedAt, &model,
		&contentHash, &recordIDsJSON, &metadataJSON); err != nil {
		return Summary{}, err
	}
	summary = Summary{
		ID: id.String, Scope: Scope(scope.String), ProjectKey: projectKey.String,
		SummaryKind: kind.String, Revision: revision.Int64, Status: status.String,
		Freshness: Freshness(freshness.String), Text: text.String,
		TokenEstimate: int(tokens.Int64), SourceCount: int(sourceCount.Int64),
		InputWatermark: watermark.String, GeneratedAt: parseTime(generatedAt.String),
		Model: model.String, ContentHash: contentHash.String,
	}
	_ = json.Unmarshal([]byte(recordIDsJSON.String), &summary.RecordIDs)
	_ = json.Unmarshal([]byte(metadataJSON.String), &summary.Metadata)
	return summary, nil
}
