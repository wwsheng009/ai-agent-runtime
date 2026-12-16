package memorystore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

type UsageKind string

const (
	UsageCited        UsageKind = "cited"
	UsageRead         UsageKind = "read"
	UsageInjectedOnly UsageKind = "injected_only"
)

type UsageRecord struct {
	ID        string    `json:"id"`
	MemoryID  string    `json:"memory_id"`
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id,omitempty"`
	MessageID string    `json:"message_id,omitempty"`
	UsedAt    time.Time `json:"used_at"`
	UseKind   UsageKind `json:"use_kind"`
}

type UsageFilter struct {
	MemoryID  string
	SessionID string
	TurnID    string
	UseKind   UsageKind
	Limit     int
}

type Exposure struct {
	MemoryIDs []string
	SessionID string
	TurnID    string
	MessageID string
	UseKind   UsageKind
	UsedAt    time.Time
}

type ExposureResult struct {
	Recorded   int
	Skipped    int
	UseCounted int
	// UsedAt is the timestamp stamped on every usage row written by this call.
	UsedAt time.Time
}

// usageExposureBatchSize keeps multi-row INSERT/SELECT statements under the
// conservative SQLite variable limit (999) while collapsing per-id round trips.
const usageExposureBatchSize = 64

type exposureEntry struct {
	id        string
	tenantID  string
	scopeKind string
	scopeKey  string
}

// RecordExposure writes usage rows for a bounded id set. Only cited/read
// events update use_count and last_used_at; injected_only remains an exposure
// signal and never inflates the usage counter.
func (s *Store) RecordExposure(ctx context.Context, exposure Exposure) (ExposureResult, error) {
	var result ExposureResult
	db, err := s.ensureV2()
	if err != nil {
		return result, err
	}
	kind := UsageKind(strings.ToLower(strings.TrimSpace(string(exposure.UseKind))))
	if kind == "" {
		kind = UsageInjectedOnly
	}
	if kind != UsageCited && kind != UsageRead && kind != UsageInjectedOnly {
		return result, fmt.Errorf("memorystore: invalid usage kind %q", kind)
	}
	sessionID := strings.TrimSpace(exposure.SessionID)
	if sessionID == "" {
		return result, fmt.Errorf("memorystore: usage session id is required")
	}
	ids := uniqueStrings(exposure.MemoryIDs)
	if len(ids) == 0 {
		return result, nil
	}
	usedAt := exposure.UsedAt.UTC()
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}
	result.UsedAt = usedAt
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()
	useCounts := kind == UsageCited || kind == UsageRead
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionRead, usedAt)
	if err != nil {
		return result, err
	}
	// Resolve all visible entries in bounded batches instead of one SELECT per id.
	matched := make([]exposureEntry, 0, len(ids))
	for start := 0; start < len(ids); start += usageExposureBatchSize {
		chunk := ids[start:min(start+usageExposureBatchSize, len(ids))]
		query := `SELECT id, tenant_id, scope_kind, scope_key FROM memory_entries WHERE id IN (` +
			strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + `) AND ` + scopePredicate
		args := make([]interface{}, 0, len(chunk)+len(scopeArgs))
		for _, id := range chunk {
			args = append(args, id)
		}
		args = append(args, scopeArgs...)
		rows, rowsErr := tx.QueryContext(ctx, query, args...)
		if rowsErr != nil {
			return result, rowsErr
		}
		for rows.Next() {
			var entry exposureEntry
			if scanErr := rows.Scan(&entry.id, &entry.tenantID, &entry.scopeKind, &entry.scopeKey); scanErr != nil {
				_ = rows.Close()
				return result, scanErr
			}
			matched = append(matched, entry)
		}
		if rowsErr = rows.Err(); rowsErr != nil {
			_ = rows.Close()
			return result, rowsErr
		}
		_ = rows.Close()
	}
	result.Skipped = len(ids) - len(matched)
	if len(matched) > 0 {
		usedAtText := usedAt.Format(time.RFC3339Nano)
		turnID := nullableString(exposure.TurnID)
		messageID := nullableString(exposure.MessageID)
		for start := 0; start < len(matched); start += usageExposureBatchSize {
			chunk := matched[start:min(start+usageExposureBatchSize, len(matched))]
			var query strings.Builder
			query.WriteString(`INSERT INTO memory_usage (id, project_key, memory_id, session_id, turn_id, message_id, used_at, use_kind, tenant_id, scope_kind, scope_key) VALUES `)
			args := make([]interface{}, 0, len(chunk)*11)
			for index, entry := range chunk {
				if index > 0 {
					query.WriteString(",")
				}
				query.WriteString("(?,?,?,?,?,?,?,?,?,?,?)")
				args = append(args,
					"usage_"+uuid.NewString(), s.cfg.ProjectKey, entry.id, sessionID,
					turnID, messageID, usedAtText, string(kind),
					entry.tenantID, entry.scopeKind, entry.scopeKey)
			}
			if _, err := tx.ExecContext(ctx, query.String(), args...); err != nil {
				return result, err
			}
			result.Recorded += len(chunk)
		}
		if useCounts {
			for start := 0; start < len(matched); start += usageExposureBatchSize {
				chunk := matched[start:min(start+usageExposureBatchSize, len(matched))]
				query := `UPDATE memory_entries SET use_count = use_count + 1, last_used_at = ? WHERE id IN (` +
					strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + `) AND ` + scopePredicate
				args := make([]interface{}, 0, 1+len(chunk)+len(scopeArgs))
				args = append(args, usedAtText)
				for _, entry := range chunk {
					args = append(args, entry.id)
				}
				args = append(args, scopeArgs...)
				res, execErr := tx.ExecContext(ctx, query, args...)
				if execErr != nil {
					return result, execErr
				}
				affected, affectedErr := res.RowsAffected()
				if affectedErr != nil {
					return result, affectedErr
				}
				result.UseCounted += int(affected)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}

func (s *Store) ListUsage(ctx context.Context, filter UsageFilter) ([]UsageRecord, error) {
	db, err := s.ensureV2()
	if err != nil {
		return nil, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "e", ScopePermissionRead, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	where := []string{scopePredicate}
	args := append([]interface{}(nil), scopeArgs...)
	if id := strings.TrimSpace(filter.MemoryID); id != "" {
		where = append(where, "u.memory_id = ?")
		args = append(args, id)
	}
	if id := strings.TrimSpace(filter.SessionID); id != "" {
		where = append(where, "u.session_id = ?")
		args = append(args, id)
	}
	if id := strings.TrimSpace(filter.TurnID); id != "" {
		where = append(where, "u.turn_id = ?")
		args = append(args, id)
	}
	if kind := strings.TrimSpace(string(filter.UseKind)); kind != "" {
		where = append(where, "u.use_kind = ?")
		args = append(args, kind)
	}
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, `
SELECT u.id, u.memory_id, u.session_id, COALESCE(u.turn_id, ''),
       COALESCE(u.message_id, ''), u.used_at, u.use_kind
FROM memory_usage u
JOIN memory_entries e ON e.id = u.memory_id
WHERE `+strings.Join(where, " AND ")+`
ORDER BY u.used_at DESC LIMIT ?
`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UsageRecord, 0, limit)
	for rows.Next() {
		var (
			record                               UsageRecord
			id, memoryID, session, turn, message sql.NullString
			usedAt, kind                         sql.NullString
		)
		if err := rows.Scan(&id, &memoryID, &session, &turn, &message, &usedAt, &kind); err != nil {
			return nil, err
		}
		record = UsageRecord{
			ID: id.String, MemoryID: memoryID.String, SessionID: session.String,
			TurnID: turn.String, MessageID: message.String,
			UsedAt: parseTime(usedAt.String), UseKind: UsageKind(kind.String),
		}
		out = append(out, record)
	}
	return out, rows.Err()
}
