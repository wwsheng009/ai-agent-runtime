package memorystore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// RecoveryFilter keeps the durable exclusion inside the queue query. A sweep
// never loads the ledger or sends all of its subject IDs back to SQLite.
type RecoveryFilter struct {
	Source, Queue string
	Now           time.Time
	LocalIDs      []string // bounded fallback for non-durable sources
}

// table and column are fixed by the queue implementation, never by the caller.
func (f *RecoveryFilter) predicate(table, column string, args *[]any) string {
	if f == nil {
		return "1"
	}
	if f.Source != "" {
		*args = append(*args, f.Source, f.Queue, f.Now.UnixMilli())
		return `NOT EXISTS (SELECT 1 FROM memory_recovery_review AS rr
 WHERE rr.tenant_id=` + table + `.tenant_id AND rr.project_key=` + table + `.project_key
 AND rr.source_key=? AND rr.queue=? AND rr.subject_id=` + table + `.` + column + `
 AND rr.released_ms IS NULL AND rr.until_ms>?)`
	}
	if len(f.LocalIDs) == 0 {
		return "1" // json_each(null) would suppress every candidate via NOT IN
	}
	data, _ := json.Marshal(f.LocalIDs)
	*args = append(*args, string(data))
	return column + " NOT IN (SELECT value FROM json_each(?))"
}

// RecoveryReview is a local negative lookup, not a disposition of the shared
// job. Rotate the opaque review ID on each new observation so an old approval
// cannot release a later hold. Session IDs never leave the worker.
type RecoveryReview struct {
	ID      string `json:"review_id"`
	Queue   string `json:"queue"`
	Reason  string `json:"reason"`
	Misses  int    `json:"misses"`
	FirstMS int64  `json:"first_ms"`
	LastMS  int64  `json:"last_ms"`
	UntilMS int64  `json:"until_ms"`
}

// RecordRecoveryMisses writes one batch per sweep, not one transaction per
// missing receipt. Concurrent workers observing the same miss count only once.
func (s *Store) RecordRecoveryMisses(ctx context.Context, source, queue string, misses map[string]string, now time.Time) error {
	if len(misses) == 0 {
		return nil
	}
	if source == "" || queue == "" {
		return fmt.Errorf("memorystore: recovery review requires a source and queue")
	}
	db, err := s.ensureV2()
	if err != nil {
		return err
	}
	data, err := json.Marshal(misses)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := validateMaintenanceLeaseTx(ctx, tx, s.cfg.ProjectKey); err != nil {
		return err
	}
	// Avoid a long write lock on the first sweep after an extended outage.
	if _, err = tx.ExecContext(ctx, `DELETE FROM memory_recovery_review WHERE rowid IN (
 SELECT rowid FROM memory_recovery_review
 WHERE tenant_id=? AND project_key=? AND last_ms < ? ORDER BY last_ms LIMIT 1000)`,
		s.tenantID(), s.cfg.ProjectKey, now.Add(-30*24*time.Hour).UnixMilli()); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO memory_recovery_review
 (tenant_id,project_key,source_key,queue,subject_id,review_id,reason,misses,first_ms,last_ms,until_ms)
SELECT ?,?,?,?,key,lower(hex(randomblob(16))),value,1,?,?,?
FROM json_each(?) WHERE key <> ''
ON CONFLICT(tenant_id,project_key,source_key,queue,subject_id) DO UPDATE SET
 review_id=excluded.review_id,reason=excluded.reason,last_ms=excluded.last_ms,
 first_ms=CASE WHEN released_ms IS NULL THEN first_ms ELSE excluded.first_ms END,
 misses=CASE WHEN released_ms IS NULL THEN misses+1 ELSE 1 END,
 until_ms=CASE WHEN released_ms IS NULL AND misses>=2 THEN ? ELSE excluded.until_ms END,
 released_ms=NULL
WHERE until_ms<=excluded.last_ms OR released_ms<excluded.last_ms`,
		s.tenantID(), s.cfg.ProjectKey, source, queue, now.UnixMilli(), now.UnixMilli(),
		now.Add(15*time.Minute).UnixMilli(), string(data), now.Add(time.Hour).UnixMilli())
	if err != nil {
		return fmt.Errorf("memorystore: record recovery review: %w", err)
	}
	return tx.Commit()
}

// ActiveRecoveryReviews returns a bounded page and full queue counts from one
// snapshot. A release preview uses the unique review ID, never a backlog scan.
func (s *Store) ActiveRecoveryReviews(ctx context.Context, source, id string, now time.Time, limit int) ([]RecoveryReview, map[string]int, error) {
	if source == "" {
		return nil, nil, fmt.Errorf("memorystore: missing recovery source")
	}
	db, err := s.ensureV2()
	if err != nil {
		return nil, nil, err
	}
	tx, err := sqliteutil.BeginReadTx(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	const active = ` FROM memory_recovery_review WHERE tenant_id=? AND project_key=? AND source_key=?
 AND released_ms IS NULL AND until_ms>?`
	query := `SELECT review_id,queue,reason,misses,first_ms,last_ms,until_ms` + active
	args := []any{s.tenantID(), s.cfg.ProjectKey, source, now.UnixMilli()}
	counts := make(map[string]int)
	if id != "" {
		query += " AND review_id=?"
		args = append(args, id)
	} else {
		rows, err := tx.QueryContext(ctx, "SELECT queue,COUNT(*)"+active+" GROUP BY queue", args...)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var queue string
			var n int
			if err := rows.Scan(&queue, &n); err != nil {
				return nil, nil, err
			}
			counts[queue] = n
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		query += " ORDER BY misses DESC,first_ms,review_id LIMIT ?"
		args = append(args, min(500, max(1, limit)))
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var items []RecoveryReview
	for rows.Next() {
		var item RecoveryReview
		if err := rows.Scan(&item.ID, &item.Queue, &item.Reason, &item.Misses, &item.FirstMS, &item.LastMS, &item.UntilMS); err != nil {
			return nil, nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return items, counts, nil
}

// ReleaseRecoveryReview only allows a new source check. It never grants a
// lease, requeues a failed job, or modifies a canonical receipt.
func (s *Store) ReleaseRecoveryReview(ctx context.Context, source, id string, now time.Time) (bool, error) {
	db, err := s.ensureV2()
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `UPDATE memory_recovery_review SET released_ms=?
WHERE tenant_id=? AND project_key=? AND source_key=? AND review_id=? AND released_ms IS NULL AND until_ms>?`,
		now.UnixMilli(), s.tenantID(), s.cfg.ProjectKey, source, id, now.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
