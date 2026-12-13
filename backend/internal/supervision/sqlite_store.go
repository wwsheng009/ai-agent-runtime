package supervision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"

	_ "github.com/wwsheng009/ai-agent-runtime/internal/sqlitedriver"
)

// SQLiteSupervisionStore persists the supervision control plane in SQLite.
// The database is opened lazily on first use so bootstrap can wire the store
// without paying the open/migrate cost up front (same pattern as the team
// store).
type SQLiteSupervisionStore struct {
	cfg  StoreConfig
	path string

	openOnce sync.Once
	openMu   sync.RWMutex
	openErr  error
	closed   bool

	db     *sql.DB
	dsn    string
	ownsDB bool
}

var _ Store = (*SQLiteSupervisionStore)(nil)

// NewSQLiteSupervisionStore creates a SQLite-backed supervision store.
func NewSQLiteSupervisionStore(cfg *StoreConfig) (*SQLiteSupervisionStore, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	cfgCopy := *cfg
	dsn, path, err := resolveSupervisionDSN(&cfgCopy)
	if err != nil {
		return nil, err
	}
	store := &SQLiteSupervisionStore{
		cfg:  cfgCopy,
		path: path,
		dsn:  dsn,
	}
	if path == "" || supervisionMemoryDSN(dsn) {
		if err := store.ensure(); err != nil {
			return nil, err
		}
	}
	return store, nil
}

// Opened reports whether the durable backend has been opened.
func (s *SQLiteSupervisionStore) Opened() bool {
	if s == nil {
		return false
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.db != nil
}

// Path returns the configured on-disk path when one is used.
func (s *SQLiteSupervisionStore) Path() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.path)
}

// Close closes the underlying database when owned by this store.
func (s *SQLiteSupervisionStore) Close() error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	s.closed = true
	db := s.db
	s.db = nil
	s.openMu.Unlock()
	if db != nil && s.ownsDB {
		return db.Close()
	}
	return nil
}

func (s *SQLiteSupervisionStore) ensure() error {
	if s == nil {
		return fmt.Errorf("supervision store is not initialized")
	}
	s.openMu.RLock()
	if s.closed {
		s.openMu.RUnlock()
		return fmt.Errorf("supervision store is closed")
	}
	if s.db != nil || s.openErr != nil {
		err := s.openErr
		s.openMu.RUnlock()
		return err
	}
	s.openMu.RUnlock()

	s.openOnce.Do(func() {
		if pathKey := strings.TrimSpace(s.path); pathKey != "" {
			if err := ensureSupervisionStoreDirectory(pathKey); err != nil {
				s.openErr = err
				return
			}
		}
		db, err := func() (*sql.DB, error) {
			if supervisionMemoryDSN(s.dsn) {
				db, err := sql.Open("sqlite3", s.dsn)
				if err != nil {
					return nil, err
				}
				db.SetMaxOpenConns(1)
				db.SetMaxIdleConns(1)
				return db, nil
			}
			// 共享文件库统一并发基线：WAL + busy_timeout + 单连接池 + 锁重试。
			return sqliteutil.OpenFile(s.dsn, true)
		}()
		if err != nil {
			s.openErr = fmt.Errorf("open supervision db: %w", err)
			return
		}
		s.openMu.Lock()
		if s.closed {
			s.openMu.Unlock()
			_ = db.Close()
			return
		}
		s.db = db
		s.ownsDB = true
		s.openMu.Unlock()
		if err := s.init(context.Background()); err != nil {
			s.openErr = err
			return
		}
	})

	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.openErr
}

func (s *SQLiteSupervisionStore) dbOrErr() (*sql.DB, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	if s.db == nil {
		return nil, fmt.Errorf("supervision store is not open")
	}
	return s.db, nil
}

func ensureSupervisionStoreDirectory(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if strings.TrimSpace(dir) == "" || dir == "." {
		return nil
	}
	info, err := os.Stat(dir)
	if err == nil && info.IsDir() {
		return nil
	}
	if os.IsNotExist(err) {
		return os.MkdirAll(dir, 0o755)
	}
	return err
}

func supervisionMemoryDSN(dsn string) bool {
	dsn = strings.ToLower(strings.TrimSpace(dsn))
	return strings.Contains(dsn, "mode=memory")
}

func resolveSupervisionDSN(cfg *StoreConfig) (string, string, error) {
	if cfg == nil {
		cfg = &StoreConfig{}
	}
	if path := strings.TrimSpace(cfg.Path); path != "" {
		return supervisionDSNOptions(path), path, nil
	}
	if dsn := strings.TrimSpace(cfg.DSN); dsn != "" {
		return supervisionDSNOptions(dsn), "", nil
	}
	// The in-memory database name must be unique per store instance: two
	// stores created inside the same clock tick would otherwise share one
	// database through cache=shared and observe each other's rows.
	return supervisionDSNOptions("file:supervision-" + uniqueSupervisionID("") + "?mode=memory&cache=shared"), "", nil
}

func supervisionDSNOptions(dsn string) string {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return dsn
	}
	if strings.HasPrefix(strings.ToLower(dsn), "file:") || strings.Contains(dsn, "?") {
		return supervisionAppendOption(dsn, "_txlock", "immediate")
	}
	return supervisionAppendOption("file:"+dsn, "_txlock", "immediate")
}

func supervisionAppendOption(dsn, key, value string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	lower := strings.ToLower(dsn)
	if strings.Contains(lower, strings.ToLower(key)+"=") {
		return dsn
	}
	return dsn + sep + key + "=" + value
}

// --- time / json helpers ---

func formatSupervisionTime(value time.Time) string {
	if value.IsZero() {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func formatNullableSupervisionTime(value *time.Time) interface{} {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseNullableSupervisionTime(raw sql.NullString) *time.Time {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw.String)
	if err != nil {
		return nil
	}
	return &parsed
}

func supervisionJSONList(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

func parseSupervisionJSONList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

// --- Notifications ---

// UpsertNotification inserts or refreshes a notification by idempotency key
// (doc 6.3 rule 2). A refresh keeps the original notification_id and
// created_at, updates state fields and bumps version so CAS readers observe
// the change.
func (s *SQLiteSupervisionStore) UpsertNotification(ctx context.Context, n Notification) (Notification, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return n, err
	}
	n.NotificationID = strings.TrimSpace(n.NotificationID)
	if n.NotificationID == "" {
		n.NotificationID = notificationIDFor(n)
	}
	now := time.Now().UTC()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return n, fmt.Errorf("begin upsert notification: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existingID string
	var existingVersion int64
	var existingEventSeq int64
	var existingDecisionState string
	var existingResolutionState string
	var existingNotifiedAt sql.NullString
	var existingNotifiedSeq int64
	err = tx.QueryRowContext(ctx, `
		SELECT notification_id, version, event_seq, decision_state, resolution_state, notified_at, notified_seq
		FROM supervision_lifecycle_notifications
		WHERE root_scope_id = ? AND subject_kind = ? AND subject_id = ? AND subject_version = ? AND event_type = ?
	`, n.RootScopeID, string(n.SubjectKind), n.SubjectID, n.SubjectVersion, n.EventType).Scan(
		&existingID,
		&existingVersion,
		&existingEventSeq,
		&existingDecisionState,
		&existingResolutionState,
		&existingNotifiedAt,
		&existingNotifiedSeq,
	)
	switch {
	case err == nil:
		// Refresh existing row, keeping original id and created_at.
		n.NotificationID = existingID
		n.Version = existingVersion + 1
		n.NotifiedAt = parseNullableSupervisionTime(existingNotifiedAt)
		n.NotifiedSeq = existingNotifiedSeq
		n.CreatedAt = parseExistingCreatedAt(ctx, tx, existingID, n.CreatedAt)
		n.UpdatedAt = now
		// EventSeq is a root-scope cursor, not ordinary refreshable payload.
		// At-least-once projections commonly replay with the zero sentinel that
		// asked the store to allocate the original sequence. Never let that
		// sentinel (or an older explicit cursor) move an existing notification
		// backwards. Repair legacy zero-cursor rows while they are being replayed.
		switch {
		case existingEventSeq > 0 && n.EventSeq < existingEventSeq:
			n.EventSeq = existingEventSeq
		case n.EventSeq <= 0:
			n.EventSeq, err = nextNotificationEventSeq(ctx, tx, n.RootScopeID)
			if err != nil {
				return n, err
			}
		}
		// An at-least-once lifecycle replay must not regress decisions or
		// resolutions already made by the parent. Reopening requires a new
		// subject version/event idempotency key, not a refresh of the same row.
		if n.DecisionState == "" {
			n.DecisionState = DecisionState(existingDecisionState)
		} else if n.DecisionState == DecisionUnacknowledged &&
			DecisionState(existingDecisionState) != "" &&
			DecisionState(existingDecisionState) != DecisionUnacknowledged {
			n.DecisionState = DecisionState(existingDecisionState)
		}
		if n.ResolutionState == ResolutionUnresolved &&
			ResolutionState(existingResolutionState) != "" &&
			ResolutionState(existingResolutionState) != ResolutionUnresolved {
			n.ResolutionState = ResolutionState(existingResolutionState)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE supervision_lifecycle_notifications SET
				target_parent_session_id = ?, target_parent_team_id = ?,
				event_seq = ?, severity = ?, supervision_state = ?, reason = ?,
				diagnostic_ref = ?, recommended_action = ?, allowed_actions_json = ?,
				auto_action_id = ?, defer_until = ?,
				delivery_state = COALESCE(NULLIF(?, ''), delivery_state),
				decision_state = COALESCE(NULLIF(?, ''), decision_state),
				resolution_state = COALESCE(NULLIF(?, ''), resolution_state),
				delivered_at = COALESCE(NULLIF(?, ''), delivered_at),
				seen_at = COALESCE(NULLIF(?, ''), seen_at),
				acknowledged_at = COALESCE(NULLIF(?, ''), acknowledged_at),
				resolved_at = COALESCE(NULLIF(?, ''), resolved_at),
				updated_at = ?, version = ?
			WHERE notification_id = ?
		`,
			nullSupervisionString(n.TargetParentSessionID),
			nullSupervisionString(n.TargetParentTeamID),
			n.EventSeq,
			string(n.Severity),
			string(n.SupervisionState),
			n.Reason,
			n.DiagnosticRef,
			n.RecommendedAction,
			supervisionJSONList(n.AllowedActions),
			n.AutoActionID,
			formatNullableSupervisionTime(n.DeferUntil),
			string(n.DeliveryState),
			string(n.DecisionState),
			string(n.ResolutionState),
			formatNullableSupervisionTime(n.DeliveredAt),
			formatNullableSupervisionTime(n.SeenAt),
			formatNullableSupervisionTime(n.AcknowledgedAt),
			formatNullableSupervisionTime(n.ResolvedAt),
			formatSupervisionTime(now),
			n.Version,
			existingID,
		); err != nil {
			return n, fmt.Errorf("refresh notification: %w", err)
		}
	case err == sql.ErrNoRows:
		n.CreatedAt = now
		n.UpdatedAt = now
		if n.Version <= 0 {
			n.Version = 1
		}
		if n.DeliveryState == "" {
			n.DeliveryState = DeliveryPending
		}
		if n.DecisionState == "" {
			n.DecisionState = DecisionUnacknowledged
		}
		if n.ResolutionState == "" {
			n.ResolutionState = ResolutionUnresolved
		}
		if n.EventSeq <= 0 {
			n.EventSeq, err = nextNotificationEventSeq(ctx, tx, n.RootScopeID)
			if err != nil {
				return n, err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO supervision_lifecycle_notifications (
				notification_id, root_scope_id, target_parent_session_id, target_parent_team_id,
				subject_kind, subject_id, subject_version, event_seq, event_type, severity,
				supervision_state, reason, diagnostic_ref, recommended_action, allowed_actions_json,
				auto_action_id, delivery_state, decision_state, resolution_state, defer_until,
				delivered_at, seen_at, acknowledged_at, resolved_at, created_at, updated_at, version
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			n.NotificationID,
			n.RootScopeID,
			nullSupervisionString(n.TargetParentSessionID),
			nullSupervisionString(n.TargetParentTeamID),
			string(n.SubjectKind),
			n.SubjectID,
			n.SubjectVersion,
			n.EventSeq,
			n.EventType,
			string(n.Severity),
			string(n.SupervisionState),
			n.Reason,
			n.DiagnosticRef,
			n.RecommendedAction,
			supervisionJSONList(n.AllowedActions),
			n.AutoActionID,
			string(n.DeliveryState),
			string(n.DecisionState),
			string(n.ResolutionState),
			formatNullableSupervisionTime(n.DeferUntil),
			formatNullableSupervisionTime(n.DeliveredAt),
			formatNullableSupervisionTime(n.SeenAt),
			formatNullableSupervisionTime(n.AcknowledgedAt),
			formatNullableSupervisionTime(n.ResolvedAt),
			formatSupervisionTime(n.CreatedAt),
			formatSupervisionTime(n.UpdatedAt),
			n.Version,
		); err != nil {
			return n, fmt.Errorf("insert notification: %w", err)
		}
	default:
		return n, fmt.Errorf("lookup notification: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return n, fmt.Errorf("commit upsert notification: %w", err)
	}
	return n, nil
}

func nextNotificationEventSeq(ctx context.Context, tx *sql.Tx, rootScopeID string) (int64, error) {
	var lastSeq int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(event_seq), 0)
		FROM supervision_lifecycle_notifications
		WHERE root_scope_id = ?
	`, rootScopeID).Scan(&lastSeq); err != nil {
		return 0, fmt.Errorf("allocate notification event sequence: %w", err)
	}
	return lastSeq + 1, nil
}

func parseExistingCreatedAt(ctx context.Context, tx *sql.Tx, notificationID string, fallback time.Time) time.Time {
	var raw sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT created_at FROM supervision_lifecycle_notifications WHERE notification_id = ?`, notificationID).Scan(&raw); err == nil && raw.Valid {
		if parsed, err := time.Parse(time.RFC3339Nano, raw.String); err == nil {
			return parsed
		}
	}
	if fallback.IsZero() {
		return time.Now().UTC()
	}
	return fallback
}

func notificationIDFor(n Notification) string {
	sum := hashString(n.IdempotencyKey())
	return fmt.Sprintf("n-%s-%x", sanitizeID(n.SubjectID), sum)
}

// ListUndeliveredCriticalNotifications returns unresolved critical notices whose
// current event sequence has not been delivered to the parent yet.
func (s *SQLiteSupervisionStore) ListUndeliveredCriticalNotifications(ctx context.Context, limit int) ([]Notification, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	db := s.db
	if db == nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT notification_id FROM supervision_lifecycle_notifications
WHERE severity = ? AND resolution_state = ? AND notified_seq < event_seq
ORDER BY event_seq ASC LIMIT ?`,
		string(SeverityCritical), string(ResolutionUnresolved), limit)
	if err != nil {
		return nil, fmt.Errorf("supervision: list undelivered critical notifications: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	notifications := make([]Notification, 0, len(ids))
	for _, id := range ids {
		n, err := s.GetNotification(ctx, id)
		if err != nil {
			return notifications, err
		}
		if n != nil {
			notifications = append(notifications, *n)
		}
	}
	return notifications, nil
}

// MarkNotificationNotified records that the current event_seq was delivered at
// least once. It is a CAS: a newer event for the same notification stays due.
func (s *SQLiteSupervisionStore) MarkNotificationNotified(ctx context.Context, notificationID string, eventSeq int64, at time.Time) (bool, error) {
	if s == nil {
		return false, nil
	}
	notificationID = strings.TrimSpace(notificationID)
	if notificationID == "" {
		return false, nil
	}
	db := s.db
	if db == nil {
		return false, nil
	}
	result, err := db.ExecContext(ctx, `
UPDATE supervision_lifecycle_notifications
SET notified_at = ?, notified_seq = ?
WHERE notification_id = ? AND notified_seq < ?`,
		formatSupervisionTime(at.UTC()), eventSeq, notificationID, eventSeq)
	if err != nil {
		return false, fmt.Errorf("supervision: mark notification notified: %w", err)
	}
	affected, err := result.RowsAffected()
	return affected > 0, err
}
// notificationSelectColumns is the single column projection for notification
// reads. Keep GetNotification and ListNotifications on the same list so a new
// durable field cannot be scanned by one path and missed by the other.
const notificationSelectColumns = `notification_id, root_scope_id, target_parent_session_id, target_parent_team_id,
	subject_kind, subject_id, subject_version, event_seq, event_type, severity,
	supervision_state, reason, diagnostic_ref, recommended_action, allowed_actions_json,
	auto_action_id, delivery_state, decision_state, resolution_state, defer_until,
	delivered_at, seen_at, acknowledged_at, resolved_at, notified_at, notified_seq,
	created_at, updated_at, version`

func (s *SQLiteSupervisionStore) GetNotification(ctx context.Context, notificationID string) (*Notification, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx,
		"SELECT "+notificationSelectColumns+" FROM supervision_lifecycle_notifications WHERE notification_id = ?",
		notificationID)
	record, err := scanNotification(row)
	if err != nil {
		// The Store contract keeps "no such notification" in the caller
		// (LocalControlService turns nil into ErrActionNotFound with the scope
		// check). Leaking sql.ErrNoRows here made a stale/fabricated
		// notification_id surface as an opaque
		// "load notification <id>: no rows in result set" broker failure.
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &record, nil
}

func (s *SQLiteSupervisionStore) ListNotifications(ctx context.Context, filter NotificationFilter) ([]Notification, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	clauses := []string{"1=1"}
	args := []interface{}{}
	if v := strings.TrimSpace(filter.RootScopeID); v != "" {
		clauses = append(clauses, "root_scope_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.TargetParentSessionID); v != "" {
		clauses = append(clauses, "target_parent_session_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.TargetParentTeamID); v != "" {
		clauses = append(clauses, "target_parent_team_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.SubjectKind)); v != "" {
		clauses = append(clauses, "subject_kind = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.SubjectID); v != "" {
		clauses = append(clauses, "subject_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.Severity)); v != "" {
		clauses = append(clauses, "severity = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.DecisionState)); v != "" {
		clauses = append(clauses, "decision_state = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.ResolutionState)); v != "" {
		clauses = append(clauses, "resolution_state = ?")
		args = append(args, v)
	}
	if !filter.IncludeResolved {
		clauses = append(clauses, "resolution_state = ?")
		args = append(args, string(ResolutionUnresolved))
	}
	if filter.AfterSeq > 0 {
		clauses = append(clauses, "event_seq > ?")
		args = append(args, filter.AfterSeq)
	}
	if filter.ActionRequiredOnly {
		clauses = append(clauses, "decision_state IN (?, ?)")
		args = append(args, string(DecisionUnacknowledged), string(DecisionDeferred))
		clauses = append(clauses, "resolution_state = ?")
		args = append(args, string(ResolutionUnresolved))
	}
	if len(filter.EventTypes) > 0 {
		placeholders := make([]string, 0, len(filter.EventTypes))
		for _, eventType := range filter.EventTypes {
			if v := strings.TrimSpace(eventType); v != "" {
				placeholders = append(placeholders, "?")
				args = append(args, v)
			}
		}
		if len(placeholders) > 0 {
			clauses = append(clauses, "event_type IN ("+strings.Join(placeholders, ", ")+")")
		}
	}
	order := " ORDER BY event_seq ASC, created_at ASC"
	if filter.NewestFirst {
		order = " ORDER BY event_seq DESC, created_at DESC"
	}
	if filter.Limit > 0 {
		order += " LIMIT " + fmt.Sprintf("%d", filter.Limit)
	}
	query := "SELECT " + notificationSelectColumns + " FROM supervision_lifecycle_notifications WHERE " + strings.Join(clauses, " AND ") + order
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()
	var records []Notification
	for rows.Next() {
		record, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *SQLiteSupervisionStore) LastNotificationSeq(ctx context.Context, rootScopeID string) (int64, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return 0, err
	}
	var seq int64
	err = db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(event_seq), 0) FROM supervision_lifecycle_notifications WHERE root_scope_id = ?
	`, rootScopeID).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("last notification seq: %w", err)
	}
	return seq, nil
}

func (s *SQLiteSupervisionStore) MarkNotificationDelivered(ctx context.Context, notificationID string, at time.Time) error {
	return s.updateNotificationTimestamp(ctx, notificationID, "delivery_state", string(DeliveryDelivered), "delivered_at", at)
}

func (s *SQLiteSupervisionStore) MarkNotificationSeen(ctx context.Context, notificationID string, at time.Time) error {
	return s.updateNotificationTimestamp(ctx, notificationID, "delivery_state", string(DeliverySeen), "seen_at", at)
}

func (s *SQLiteSupervisionStore) updateNotificationTimestamp(ctx context.Context, notificationID, stateCol, stateValue, atCol string, at time.Time) error {
	db, err := s.dbOrErr()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE supervision_lifecycle_notifications
		SET `+stateCol+` = ?, `+atCol+` = ?, updated_at = ?, version = version + 1
		WHERE notification_id = ?
	`, stateValue, formatSupervisionTime(at), formatSupervisionTime(at), notificationID)
	if err != nil {
		return fmt.Errorf("update notification %s: %w", atCol, err)
	}
	return nil
}

func (s *SQLiteSupervisionStore) AcknowledgeNotification(ctx context.Context, notificationID string, at time.Time, expectedVersion int64) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
		UPDATE supervision_lifecycle_notifications
		SET decision_state = ?, acknowledged_at = ?, updated_at = ?, version = version + 1
		WHERE notification_id = ? AND version = ?
	`, string(DecisionAcknowledged), formatSupervisionTime(at), formatSupervisionTime(at), notificationID, expectedVersion)
	if err != nil {
		return false, fmt.Errorf("acknowledge notification: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

func (s *SQLiteSupervisionStore) DeferNotification(ctx context.Context, notificationID string, until time.Time, reason string, expectedVersion int64) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
		UPDATE supervision_lifecycle_notifications
		SET decision_state = ?, defer_until = ?, reason = ?, updated_at = ?, version = version + 1
		WHERE notification_id = ? AND version = ?
	`, string(DecisionDeferred), formatNullableSupervisionTime(&until), reason, formatSupervisionTime(time.Now().UTC()), notificationID, expectedVersion)
	if err != nil {
		return false, fmt.Errorf("defer notification: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

func (s *SQLiteSupervisionStore) ResolveNotification(ctx context.Context, notificationID string, resolution ResolutionState, at time.Time, expectedVersion int64) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	resolution = ResolutionState(strings.TrimSpace(string(resolution)))
	if resolution == "" {
		resolution = ResolutionRecovered
	}
	result, err := db.ExecContext(ctx, `
		UPDATE supervision_lifecycle_notifications
		SET resolution_state = ?, resolved_at = ?, updated_at = ?, version = version + 1
		WHERE notification_id = ? AND version = ?
	`, string(resolution), formatSupervisionTime(at), formatSupervisionTime(at), notificationID, expectedVersion)
	if err != nil {
		return false, fmt.Errorf("resolve notification: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

type notificationScanner interface {
	Scan(dest ...interface{}) error
}

func scanNotification(scanner notificationScanner) (Notification, error) {
	var n Notification
	var allowedJSON, targetParentSession, targetParentTeam sql.NullString
	var deferUntil, deliveredAt, seenAt, ackedAt, resolvedAt, notifiedAt sql.NullString
	var createdAt, updatedAt sql.NullString
	err := scanner.Scan(
		&n.NotificationID, &n.RootScopeID, &targetParentSession, &targetParentTeam,
		&n.SubjectKind, &n.SubjectID, &n.SubjectVersion, &n.EventSeq, &n.EventType, &n.Severity,
		&n.SupervisionState, &n.Reason, &n.DiagnosticRef, &n.RecommendedAction, &allowedJSON,
		&n.AutoActionID, &n.DeliveryState, &n.DecisionState, &n.ResolutionState, &deferUntil,
		&deliveredAt, &seenAt, &ackedAt, &resolvedAt, &notifiedAt, &n.NotifiedSeq,
		&createdAt, &updatedAt, &n.Version,
	)
	if err != nil {
		return n, err
	}
	n.TargetParentSessionID = targetParentSession.String
	n.TargetParentTeamID = targetParentTeam.String
	n.AllowedActions = parseSupervisionJSONList(allowedJSON.String)
	n.DeferUntil = parseNullableSupervisionTime(deferUntil)
	n.DeliveredAt = parseNullableSupervisionTime(deliveredAt)
	n.SeenAt = parseNullableSupervisionTime(seenAt)
	n.NotifiedAt = parseNullableSupervisionTime(notifiedAt)
	n.AcknowledgedAt = parseNullableSupervisionTime(ackedAt)
	n.ResolvedAt = parseNullableSupervisionTime(resolvedAt)
	n.CreatedAt = parseSupervisionTime(createdAt)
	n.UpdatedAt = parseSupervisionTime(updatedAt)
	return n, nil
}

func parseSupervisionTime(raw sql.NullString) time.Time {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw.String)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func nullSupervisionString(value string) interface{} {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

// --- Actions ---

func (s *SQLiteSupervisionStore) CreateAction(ctx context.Context, a ActionRecord) (ActionRecord, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return a, err
	}
	a.ActionID = strings.TrimSpace(a.ActionID)
	if a.ActionID == "" {
		a.ActionID = uniqueSupervisionID("act-")
	}
	a.CreatedAt = time.Now().UTC()
	if a.Status == "" {
		a.Status = ActionRequested
	}
	if a.Version <= 0 {
		a.Version = 1
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO supervision_actions (
			action_id, root_scope_id, requested_by_kind, requested_by_id,
			target_kind, target_id, action, cascade_mode, reason,
			expected_version, expected_fencing_token, status, result, result_detail,
			extend_by_ms, new_deadline, extend_which,
			created_at, started_at, finished_at, version
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		a.ActionID,
		a.RootScopeID,
		a.RequestedByKind,
		a.RequestedByID,
		string(a.TargetKind),
		a.TargetID,
		string(a.Action),
		string(a.CascadeMode),
		a.Reason,
		a.ExpectedVersion,
		a.ExpectedFencingToken,
		string(a.Status),
		a.Result,
		a.ResultDetail,
		int64(a.ExtendBy/time.Millisecond),
		formatNullableSupervisionTime(a.NewDeadline),
		strings.TrimSpace(a.ExtendWhich),
		formatSupervisionTime(a.CreatedAt),
		formatNullableSupervisionTime(a.StartedAt),
		formatNullableSupervisionTime(a.FinishedAt),
		a.Version,
	)
	if err != nil {
		return a, fmt.Errorf("create action: %w", err)
	}
	return a, nil
}

func (s *SQLiteSupervisionStore) GetAction(ctx context.Context, actionID string) (*ActionRecord, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, `
		SELECT action_id, root_scope_id, requested_by_kind, requested_by_id,
			target_kind, target_id, action, cascade_mode, reason,
			expected_version, expected_fencing_token, status, result, result_detail,
			extend_by_ms, new_deadline, extend_which,
			created_at, started_at, finished_at, version
		FROM supervision_actions WHERE action_id = ?
	`, actionID)
	record, err := scanAction(row)
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (s *SQLiteSupervisionStore) ListActions(ctx context.Context, filter ActionFilter) ([]ActionRecord, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	clauses := []string{"1=1"}
	args := []interface{}{}
	if v := strings.TrimSpace(filter.RootScopeID); v != "" {
		clauses = append(clauses, "root_scope_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.TargetKind)); v != "" {
		clauses = append(clauses, "target_kind = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.TargetID); v != "" {
		clauses = append(clauses, "target_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.Action)); v != "" {
		clauses = append(clauses, "action = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.Status)); v != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, v)
	}
	order := " ORDER BY created_at DESC"
	if filter.Limit > 0 {
		order += " LIMIT " + fmt.Sprintf("%d", filter.Limit)
	}
	query := "SELECT action_id, root_scope_id, requested_by_kind, requested_by_id, target_kind, target_id, action, cascade_mode, reason, expected_version, expected_fencing_token, status, result, result_detail, extend_by_ms, new_deadline, extend_which, created_at, started_at, finished_at, version FROM supervision_actions WHERE " + strings.Join(clauses, " AND ") + order
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list actions: %w", err)
	}
	defer rows.Close()
	var records []ActionRecord
	for rows.Next() {
		record, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *SQLiteSupervisionStore) UpdateActionStatus(ctx context.Context, a ActionRecord, expectedVersion int64) (bool, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return false, err
	}
	result, err := db.ExecContext(ctx, `
		UPDATE supervision_actions
		SET status = ?, result = ?, result_detail = ?, started_at = ?, finished_at = ?, version = version + 1
		WHERE action_id = ? AND version = ?
	`,
		string(a.Status),
		a.Result,
		a.ResultDetail,
		formatNullableSupervisionTime(a.StartedAt),
		formatNullableSupervisionTime(a.FinishedAt),
		a.ActionID,
		expectedVersion,
	)
	if err != nil {
		return false, fmt.Errorf("update action status: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

type actionScanner interface {
	Scan(dest ...interface{}) error
}

func scanAction(scanner actionScanner) (ActionRecord, error) {
	var a ActionRecord
	var startedAt, finishedAt, createdAt, newDeadline sql.NullString
	var extendByMs int64
	err := scanner.Scan(
		&a.ActionID, &a.RootScopeID, &a.RequestedByKind, &a.RequestedByID,
		&a.TargetKind, &a.TargetID, &a.Action, &a.CascadeMode, &a.Reason,
		&a.ExpectedVersion, &a.ExpectedFencingToken, &a.Status, &a.Result, &a.ResultDetail,
		&extendByMs, &newDeadline, &a.ExtendWhich,
		&createdAt, &startedAt, &finishedAt, &a.Version,
	)
	if err != nil {
		return a, err
	}
	a.ExtendBy = time.Duration(extendByMs) * time.Millisecond
	a.NewDeadline = parseNullableSupervisionTime(newDeadline)
	a.CreatedAt = parseSupervisionTime(createdAt)
	a.StartedAt = parseNullableSupervisionTime(startedAt)
	a.FinishedAt = parseNullableSupervisionTime(finishedAt)
	return a, nil
}

// --- Wake pending ---

// ReleaseWakePending returns an ordinary claim to the pending queue without
// deleting the row (plan C2-5 / A6 deferral). It also releases an accepted row
// for control-plane marker-repair retry while preserving delivery_state. The
// claimed_by guard keeps a concurrent drainer's claim intact: only the owner
// can un-claim, so a late release can never affect a successor claim. A
// submitting row remains fenced and is never released here.
// MarkWakeDeliverySubmitting durably closes the replay window before crossing
// the host acceptance boundary. On restart, a submitting row is ambiguous and
// must follow control-plane recovery rather than another prompt submission.
// MarkWakeDeliveryRejected clears a submitting fence only when the host
// explicitly confirmed that it accepted no prompt. Accepted/ambiguous rows
// cannot be made eligible for normal prompt delivery again.
// MarkWakeDeliveryAccepted records the host's durable prompt receipt. The
// accepted state is monotonic: retries may add a marker-repair obligation, but
// neither accepted nor submitting rows can return to normal prompt delivery.
// ReleaseStaleSubmittingWakePending clears stale claims without clearing the
// submitting fence. The rows become visible to recovery, but never eligible
// for another prompt submission.
// ReopenStaleSubmittingWakePending clears the no-replay fence only for rows
// whose admission recovery proved that no prompt was accepted. The timestamp
// predicate is a fencing guard: a worker that renewed the row after recovery
// cannot be reopened by a stale recovery pass.
// AcceptStaleSubmittingWakePending converts an ambiguous row to an accepted
// marker-repair state only after admission recovery positively proves that its
// model turn started. The wake remains durable until result-consumption and
// delivery-ledger writes converge.
func supervisionBoolToSQLiteInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// --- Wake budget claims ---

// --- Wake delivery ledger (C2-4 #15 / B4) ---

type wakeDeliveryExecutor interface {
	ExecContext(context.Context, string, ...interface{}) (sql.Result, error)
}

// PruneNotifications removes one bounded batch of retention-expired lifecycle
// projections. The design contract is explicit: an unresolved critical item is
// never physically deleted (it must be archived or escalated first), while
// resolved critical rows and every non-critical row become eligible after the
// retention window. The latest completion-family row per child session is the
// obligation resolver's durable authority and is always retained.
//
// Long-lived stores accumulate one warning notification per background job, so
// this pass must also cover non-agent-session rows; otherwise the notification
// table grows without bound and every subject lookup degrades to a full scan.
func (s *SQLiteSupervisionStore) PruneNotifications(ctx context.Context, policy NotificationPrunePolicy) (int64, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return 0, err
	}
	before := policy.Before
	if before.IsZero() {
		before = time.Now().UTC().Add(-DefaultNotificationRetention)
	}
	limit := policy.Limit
	if limit <= 0 {
		limit = DefaultNotificationPruneLimit
	}
	if limit > MaxNotificationPruneLimit {
		limit = MaxNotificationPruneLimit
	}
	result, err := db.ExecContext(ctx, `
WITH eligible AS (
	SELECT n.rowid AS rowid
	FROM supervision_lifecycle_notifications n
	WHERE n.updated_at < ?
	  AND (n.severity != ? OR n.resolution_state != ?)
	  AND NOT (
		n.subject_kind = ?
		AND n.event_type IN ('agent_running', 'agent_completed', 'agent_failed', 'agent_interrupted')
		AND NOT EXISTS (
			SELECT 1 FROM supervision_lifecycle_notifications newer
			WHERE newer.root_scope_id = n.root_scope_id
			  AND newer.subject_kind = n.subject_kind
			  AND newer.subject_id = n.subject_id
			  AND newer.event_type IN ('agent_running', 'agent_completed', 'agent_failed', 'agent_interrupted')
			  AND newer.event_seq > n.event_seq
		)
	  )
	ORDER BY n.updated_at ASC
	LIMIT ?
)
DELETE FROM supervision_lifecycle_notifications
WHERE rowid IN (SELECT rowid FROM eligible)`,
		formatSupervisionTime(before),
		string(SeverityCritical), string(ResolutionUnresolved),
		string(SubjectAgentSession), limit)
	if err != nil {
		return 0, fmt.Errorf("prune lifecycle notifications: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return affected, nil
}

// --- Team parent edges ---

func (s *SQLiteSupervisionStore) UpsertTeamEdge(ctx context.Context, edge TeamEdge) (TeamEdge, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return edge, err
	}
	edge.EdgeID = strings.TrimSpace(edge.EdgeID)
	if edge.EdgeID == "" {
		edge.EdgeID = fmt.Sprintf("edge-%x", hashString(edge.ParentTeamID+"|"+edge.ChildTeamID))
	}
	if edge.Status == "" {
		edge.Status = TeamEdgeStatusActive
	}
	edge.CreatedAt = time.Now().UTC()
	if edge.Version <= 0 {
		edge.Version = 1
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO supervision_team_edges (
			edge_id, root_scope_id, root_team_id, parent_team_id, parent_kind, parent_id,
			child_team_id, relation, created_by, created_at, closed_at, status, version
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(parent_team_id, child_team_id) DO UPDATE SET
			root_scope_id = excluded.root_scope_id,
			root_team_id = excluded.root_team_id,
			parent_kind = excluded.parent_kind,
			parent_id = excluded.parent_id,
			relation = excluded.relation,
			created_by = excluded.created_by,
			status = excluded.status,
			closed_at = excluded.closed_at,
			version = supervision_team_edges.version + 1
	`,
		edge.EdgeID,
		edge.RootScopeID,
		edge.RootTeamID,
		edge.ParentTeamID,
		edge.ParentKind,
		edge.ParentID,
		edge.ChildTeamID,
		edge.Relation,
		edge.CreatedBy,
		formatSupervisionTime(edge.CreatedAt),
		formatNullableSupervisionTime(edge.ClosedAt),
		edge.Status,
		edge.Version,
	)
	if err != nil {
		return edge, fmt.Errorf("upsert team edge: %w", err)
	}
	return edge, nil
}

func (s *SQLiteSupervisionStore) GetTeamEdge(ctx context.Context, edgeID string) (*TeamEdge, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	row := db.QueryRowContext(ctx, `
		SELECT edge_id, root_scope_id, root_team_id, parent_team_id, parent_kind, parent_id,
			child_team_id, relation, created_by, created_at, closed_at, status, version
		FROM supervision_team_edges WHERE edge_id = ?
	`, edgeID)
	edge, err := scanTeamEdge(row)
	if err != nil {
		return nil, err
	}
	return &edge, nil
}

func (s *SQLiteSupervisionStore) ListChildTeams(ctx context.Context, parentTeamID string) ([]TeamEdge, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT edge_id, root_scope_id, root_team_id, parent_team_id, parent_kind, parent_id,
			child_team_id, relation, created_by, created_at, closed_at, status, version
		FROM supervision_team_edges
		WHERE parent_team_id = ? AND status = ?
		ORDER BY created_at ASC
	`, parentTeamID, TeamEdgeStatusActive)
	if err != nil {
		return nil, fmt.Errorf("list child teams: %w", err)
	}
	defer rows.Close()
	var edges []TeamEdge
	for rows.Next() {
		edge, err := scanTeamEdge(rows)
		if err != nil {
			return nil, err
		}
		edges = append(edges, edge)
	}
	return edges, rows.Err()
}

// ListTeamAncestors walks parent edges from childTeamID up to the root and
// returns the chain root-first. Cycles are rejected after maxTeamEdgeDepth
// hops.
func (s *SQLiteSupervisionStore) ListTeamAncestors(ctx context.Context, childTeamID string) ([]TeamEdge, error) {
	db, err := s.dbOrErr()
	if err != nil {
		return nil, err
	}
	var chain []TeamEdge
	seen := map[string]bool{}
	current := strings.TrimSpace(childTeamID)
	for hop := 0; hop < maxTeamEdgeDepth && current != ""; hop++ {
		if seen[current] {
			return nil, fmt.Errorf("team edge cycle detected at %q", current)
		}
		seen[current] = true
		edge, err := s.parentTeamEdge(ctx, db, current)
		if err != nil {
			return nil, err
		}
		if edge == nil {
			break
		}
		chain = append([]TeamEdge{*edge}, chain...)
		current = strings.TrimSpace(edge.ParentTeamID)
	}
	return chain, nil
}

const maxTeamEdgeDepth = 64

func (s *SQLiteSupervisionStore) parentTeamEdge(ctx context.Context, db *sql.DB, childTeamID string) (*TeamEdge, error) {
	row := db.QueryRowContext(ctx, `
		SELECT edge_id, root_scope_id, root_team_id, parent_team_id, parent_kind, parent_id,
			child_team_id, relation, created_by, created_at, closed_at, status, version
		FROM supervision_team_edges
		WHERE child_team_id = ? AND status = ?
		ORDER BY created_at DESC
		LIMIT 1
	`, childTeamID, TeamEdgeStatusActive)
	edge, err := scanTeamEdge(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &edge, nil
}

func (s *SQLiteSupervisionStore) CloseTeamEdge(ctx context.Context, edgeID string, at time.Time) error {
	db, err := s.dbOrErr()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
		UPDATE supervision_team_edges
		SET status = ?, closed_at = ?, version = version + 1
		WHERE edge_id = ?
	`, TeamEdgeStatusClosed, formatSupervisionTime(at), edgeID)
	if err != nil {
		return fmt.Errorf("close team edge: %w", err)
	}
	return nil
}

type teamEdgeScanner interface {
	Scan(dest ...interface{}) error
}

func scanTeamEdge(scanner teamEdgeScanner) (TeamEdge, error) {
	var e TeamEdge
	var createdAt, closedAt sql.NullString
	err := scanner.Scan(
		&e.EdgeID, &e.RootScopeID, &e.RootTeamID, &e.ParentTeamID, &e.ParentKind, &e.ParentID,
		&e.ChildTeamID, &e.Relation, &e.CreatedBy, &createdAt, &closedAt, &e.Status, &e.Version,
	)
	if err != nil {
		return e, err
	}
	e.CreatedAt = parseSupervisionTime(createdAt)
	e.ClosedAt = parseNullableSupervisionTime(closedAt)
	return e, nil
}

// hashString is a small stable FNV-1a hash used for derived ids.
func hashString(value string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	hash := uint64(offset64)
	for i := 0; i < len(value); i++ {
		hash ^= uint64(value[i])
		hash *= prime64
	}
	return hash
}

func sanitizeID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	result := strings.Trim(b.String(), "-")
	if result == "" {
		return "unknown"
	}
	if len(result) > 48 {
		result = result[:48]
	}
	return result
}
func (s *SQLiteSupervisionStore) init(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("supervision store is not initialized")
	}
	migrations := []migrate.Migration{
		{
			Version: 1,
			Name:    "supervision_control_plane",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS supervision_lifecycle_notifications (
					notification_id TEXT PRIMARY KEY,
					root_scope_id TEXT NOT NULL,
					target_parent_session_id TEXT,
					target_parent_team_id TEXT,
					subject_kind TEXT NOT NULL,
					subject_id TEXT NOT NULL,
					subject_version INTEGER NOT NULL DEFAULT 0,
					event_seq INTEGER NOT NULL DEFAULT 0,
					event_type TEXT NOT NULL,
					severity TEXT NOT NULL,
					supervision_state TEXT NOT NULL,
					reason TEXT NOT NULL DEFAULT '',
					diagnostic_ref TEXT NOT NULL DEFAULT '',
					recommended_action TEXT NOT NULL DEFAULT '',
					allowed_actions_json TEXT NOT NULL DEFAULT '[]',
					auto_action_id TEXT NOT NULL DEFAULT '',
					delivery_state TEXT NOT NULL DEFAULT 'pending',
					decision_state TEXT NOT NULL DEFAULT 'unacknowledged',
					resolution_state TEXT NOT NULL DEFAULT 'unresolved',
					defer_until TEXT,
					delivered_at TEXT,
					seen_at TEXT,
					acknowledged_at TEXT,
					resolved_at TEXT,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL,
					version INTEGER NOT NULL DEFAULT 1,
					UNIQUE(root_scope_id, subject_kind, subject_id, subject_version, event_type)
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_notifications_scope
					ON supervision_lifecycle_notifications(root_scope_id, event_seq);
				CREATE INDEX IF NOT EXISTS idx_supervision_notifications_parent
					ON supervision_lifecycle_notifications(target_parent_session_id, resolution_state, decision_state);
				CREATE TABLE IF NOT EXISTS supervision_actions (
					action_id TEXT PRIMARY KEY,
					root_scope_id TEXT NOT NULL,
					requested_by_kind TEXT NOT NULL,
					requested_by_id TEXT NOT NULL,
					target_kind TEXT NOT NULL,
					target_id TEXT NOT NULL,
					action TEXT NOT NULL,
					cascade_mode TEXT NOT NULL DEFAULT 'none',
					reason TEXT NOT NULL DEFAULT '',
					expected_version INTEGER NOT NULL DEFAULT 0,
					expected_fencing_token TEXT NOT NULL DEFAULT '',
					status TEXT NOT NULL DEFAULT 'requested',
					result TEXT NOT NULL DEFAULT '',
					result_detail TEXT NOT NULL DEFAULT '',
					created_at TEXT NOT NULL,
					started_at TEXT,
					finished_at TEXT,
					version INTEGER NOT NULL DEFAULT 1
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_actions_scope
					ON supervision_actions(root_scope_id, status);
				CREATE INDEX IF NOT EXISTS idx_supervision_actions_target
					ON supervision_actions(target_kind, target_id);
				CREATE TABLE IF NOT EXISTS supervision_wake_pending (
					wake_id TEXT PRIMARY KEY,
					root_scope_id TEXT NOT NULL,
					target_parent_session_id TEXT,
					target_parent_team_id TEXT,
					wake_reason TEXT NOT NULL DEFAULT '',
					notification_seq INTEGER NOT NULL DEFAULT 0,
					dedup_key TEXT NOT NULL,
					created_at TEXT NOT NULL,
					claimed_at TEXT,
					claimed_by TEXT NOT NULL DEFAULT '',
					UNIQUE(dedup_key)
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_wake_scope
					ON supervision_wake_pending(root_scope_id, target_parent_session_id);
				CREATE TABLE IF NOT EXISTS supervision_wake_claims (
					claim_id TEXT PRIMARY KEY,
					root_scope_id TEXT NOT NULL,
					budget_class TEXT NOT NULL DEFAULT '',
					wake_reason TEXT NOT NULL DEFAULT '',
					target_parent_session_id TEXT,
					claimed_at TEXT NOT NULL,
					claimed_by TEXT NOT NULL DEFAULT ''
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_wake_claims_budget
					ON supervision_wake_claims(root_scope_id, budget_class, claimed_at);
				CREATE TABLE IF NOT EXISTS supervision_team_edges (
					edge_id TEXT PRIMARY KEY,
					root_scope_id TEXT NOT NULL,
					root_team_id TEXT NOT NULL,
					parent_team_id TEXT NOT NULL,
					parent_kind TEXT NOT NULL DEFAULT '',
					parent_id TEXT NOT NULL DEFAULT '',
					child_team_id TEXT NOT NULL,
					relation TEXT NOT NULL DEFAULT 'spawned',
					created_by TEXT NOT NULL DEFAULT '',
					created_at TEXT NOT NULL,
					closed_at TEXT,
					status TEXT NOT NULL DEFAULT 'active',
					version INTEGER NOT NULL DEFAULT 1,
					UNIQUE(parent_team_id, child_team_id)
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_team_edges_child
					ON supervision_team_edges(child_team_id, status);
				CREATE INDEX IF NOT EXISTS idx_supervision_team_edges_root
					ON supervision_team_edges(root_team_id, status);
			`,
		},
		{
			Version: 2,
			Name:    "execution_runs_and_completion_outbox",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS supervision_execution_runs (
					run_id TEXT PRIMARY KEY,
					kind TEXT NOT NULL,
					workflow TEXT NOT NULL DEFAULT '',
					root_session_id TEXT NOT NULL DEFAULT '',
					parent_session_id TEXT NOT NULL DEFAULT '',
					parent_run_id TEXT NOT NULL DEFAULT '',
					session_id TEXT NOT NULL DEFAULT '',
					agent_id TEXT NOT NULL DEFAULT '',
					attempt INTEGER NOT NULL DEFAULT 1,
					status TEXT NOT NULL,
					owner_id TEXT NOT NULL DEFAULT '',
					owner_lease_until TEXT,
					started_at TEXT,
					last_heartbeat_at TEXT,
					last_progress_at TEXT,
					progress_seq INTEGER NOT NULL DEFAULT 0,
					execution_deadline_at TEXT,
					progress_deadline_at TEXT,
					approval_deadline_at TEXT,
					cancel_requested_at TEXT,
					cancel_deadline_at TEXT,
					cancel_source TEXT NOT NULL DEFAULT '',
					finished_at TEXT,
					max_attempts INTEGER NOT NULL DEFAULT 1,
					fencing_token INTEGER NOT NULL DEFAULT 0,
					result_ref TEXT NOT NULL DEFAULT '',
					error_code TEXT NOT NULL DEFAULT '',
					version INTEGER NOT NULL DEFAULT 1,
					created_at TEXT NOT NULL,
					updated_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_runs_active
					ON supervision_execution_runs(status, execution_deadline_at);
				CREATE INDEX IF NOT EXISTS idx_supervision_runs_session
					ON supervision_execution_runs(session_id, created_at);
				CREATE INDEX IF NOT EXISTS idx_supervision_runs_root
					ON supervision_execution_runs(root_session_id, status);
				CREATE TABLE IF NOT EXISTS supervision_completion_outbox (
					outbox_id TEXT PRIMARY KEY,
					run_id TEXT NOT NULL,
					session_id TEXT NOT NULL DEFAULT '',
					parent_session_id TEXT NOT NULL DEFAULT '',
					root_session_id TEXT NOT NULL DEFAULT '',
					status TEXT NOT NULL,
					idempotency_key TEXT NOT NULL UNIQUE,
					payload_json TEXT NOT NULL DEFAULT '{}',
					attempts INTEGER NOT NULL DEFAULT 0,
					last_error TEXT NOT NULL DEFAULT '',
					delivered_at TEXT,
					parent_mailbox_seq INTEGER NOT NULL DEFAULT 0,
					created_at TEXT NOT NULL
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_outbox_pending
					ON supervision_completion_outbox(delivered_at, created_at);
			`,
		},
		{
			// P0 / C1-3: ledger fields for turn-scoped join and extend_deadline.
			// Additive with zero-value defaults so pre-existing rows read back as
			// "not declared" instead of erroring, and the migration is applied
			// exactly once through schema_migrations (AC-P0-3a).
			Version: 3,
			Name:    "execution_run_turn_and_extension_fields",
			UpSQL: `
				ALTER TABLE supervision_execution_runs ADD COLUMN turn_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_execution_runs ADD COLUMN declared_budget INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE supervision_execution_runs ADD COLUMN extension_count INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE supervision_execution_runs ADD COLUMN extended_total INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE supervision_execution_runs ADD COLUMN decision_window_until TEXT;
				CREATE INDEX IF NOT EXISTS idx_supervision_runs_turn
					ON supervision_execution_runs(turn_id, status);
			`,
		},
		{
			// P0 / C1-2: extend_deadline payload columns (doc 6.5). Additive with
			// zero-value defaults so pre-existing action rows read back as "not an
			// extension" instead of erroring, and the migration is applied exactly
			// once through schema_migrations (same discipline as AC-P0-3a).
			Version: 4,
			Name:    "action_extend_deadline_payload",
			UpSQL: `
				ALTER TABLE supervision_actions ADD COLUMN extend_by_ms INTEGER NOT NULL DEFAULT 0;
				ALTER TABLE supervision_actions ADD COLUMN new_deadline TEXT;
				ALTER TABLE supervision_actions ADD COLUMN extend_which TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			// P1 / C2-1: wake 升级为 resume。wake 行携带挂起 turn 的 id（提示
			// 值；权威 turn_id 在投递时由 obligation 账本再校准），使一次唤醒
			// 可以续跑同一 turn 而不是新开一轮（I3）。Additive + 零值默认，旧
			// 行读回为空 ⇒ 保持 legacy "新 turn" 投递语义。
			Version: 5,
			Name:    "wake_pending_turn_id",
			UpSQL: `
				ALTER TABLE supervision_wake_pending ADD COLUMN turn_id TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			// P1 / C2-4 (#15): notification idempotency key (B4 / doc 6.6).
			// The wake row carries the structured identity of the event it
			// delivers, and supervision_wake_delivered keeps the delivered keys
			// so "same terminal state ⇒ one resume" outlives the pending row.
			// Additive + zero-value defaults: legacy rows read back with an
			// empty key and keep the coalescing-only behavior.
			Version: 6,
			Name:    "wake_notify_key_idempotency",
			UpSQL: `
				ALTER TABLE supervision_wake_pending ADD COLUMN notify_key TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN event_kind TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN obligation_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN event_seq INTEGER NOT NULL DEFAULT 0;
				CREATE TABLE IF NOT EXISTS supervision_wake_delivered (
					notify_key TEXT PRIMARY KEY,
					root_scope_id TEXT NOT NULL DEFAULT '',
					target_parent_session_id TEXT,
					target_parent_team_id TEXT,
					wake_id TEXT NOT NULL DEFAULT '',
					turn_id TEXT NOT NULL DEFAULT '',
					event_kind TEXT NOT NULL DEFAULT '',
					obligation_id TEXT NOT NULL DEFAULT '',
					event_seq INTEGER NOT NULL DEFAULT 0,
					delivered_at TEXT NOT NULL,
					delivered_by TEXT NOT NULL DEFAULT ''
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_wake_delivered_scope
					ON supervision_wake_delivered(root_scope_id, delivered_at);
			`,
		},
		{
			// P3 / C4-2 (§6.12): retention GC scans terminal rows by
			// (status, finished_at). The existing active index is keyed on
			// execution_deadline_at, so without this the prune pass would
			// table-scan the whole ledger on every supervisor tick.
			Version: 7,
			Name:    "execution_runs_terminal_retention_index",
			UpSQL: `
				CREATE INDEX IF NOT EXISTS idx_supervision_runs_terminal
					ON supervision_execution_runs(status, finished_at);
			`,
		},
		{
			// §4.2 运行中水位：把子 run 当前 turn 的预算水位（level/line/ratio）
			// 落进执行账本，供监督面/操作者读到"tokens 84%"这类实时读数。Additive
			// + 零值默认：旧行读回为空串/0，即"未上报"，行为与字节输出不变。
			Version: 8,
			Name:    "execution_run_budget_watermark",
			UpSQL: `
				ALTER TABLE supervision_execution_runs ADD COLUMN budget_level TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_execution_runs ADD COLUMN budget_line TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_execution_runs ADD COLUMN budget_ratio REAL NOT NULL DEFAULT 0;
			`,
		},
		{
			// P0 parent-turn hardening: a wake now carries the parent episode,
			// finalization policy and durable settlement identity. Existing rows
			// read back empty and remain non-resumable under the new admission
			// path instead of silently resuming an unknown turn.
			Version: 9,
			Name:    "wake_parent_episode_policy_and_settlement",
			UpSQL: `
				ALTER TABLE supervision_wake_pending ADD COLUMN parent_turn_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN parent_episode_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN finalization_policy TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN settlement_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN settlement_cohort_id TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_delivered ADD COLUMN consumption TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_delivered ADD COLUMN reason TEXT NOT NULL DEFAULT '';
			`,
		},
		{
			// Exactly-once automatic resume: the claim key is derived from
			// (parent session, turn, episode, settlement cohort). A claimed row
			// is CAS-guarded through version; submitted rows are never retried
			// as a second model turn.
			Version: 10,
			Name:    "resume_claims",
			UpSQL: `
				CREATE TABLE IF NOT EXISTS supervision_resume_claims (
					claim_key TEXT PRIMARY KEY,
					root_scope_id TEXT NOT NULL DEFAULT '',
					parent_session_id TEXT NOT NULL DEFAULT '',
					parent_turn_id TEXT NOT NULL DEFAULT '',
					parent_episode_id TEXT NOT NULL DEFAULT '',
					settlement_id TEXT NOT NULL DEFAULT '',
					settlement_cohort_id TEXT NOT NULL DEFAULT '',
					state TEXT NOT NULL DEFAULT 'claimed',
					claimed_at TEXT NOT NULL,
					submitted_at TEXT,
					model_turn_id TEXT NOT NULL DEFAULT '',
					delivery_attempt INTEGER NOT NULL DEFAULT 0,
					version INTEGER NOT NULL DEFAULT 1
				);
				CREATE INDEX IF NOT EXISTS idx_supervision_resume_claims_settlement
					ON supervision_resume_claims(parent_session_id, parent_turn_id, parent_episode_id, settlement_cohort_id);
			`,
		},
		{
			// Crash recovery must distinguish a resume that really started from
			// one abandoned between `claimed` and model-turn submission. The
			// outcome is additive; old rows read as "not recovered".
			Version: 11,
			Name:    "resume_claim_recovery_outcome",
			UpSQL: `
				ALTER TABLE supervision_resume_claims ADD COLUMN recovery_outcome TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_resume_claims ADD COLUMN recovered_at TEXT;
			`,
		},
		{
			// Prompt acceptance is a durable fence. Once the host has accepted a
			// wake, recovery must never mistake an unclaimed row for permission to
			// submit the original prompt again.
			Version: 12,
			Name:    "wake_delivery_acceptance_fence",
			UpSQL: `
				ALTER TABLE supervision_wake_pending ADD COLUMN delivery_state TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_wake_pending ADD COLUMN marker_repair_required INTEGER NOT NULL DEFAULT 0;
			`,
		},
		{
			// S8: resume claims live on parked_turn_states (claimed_by/claimed_at/
			// submitted_at). The separate ledger is no longer written or read.
			Version: 13,
			Name:    "drop_resume_claims",
			UpSQL:   `DROP TABLE IF EXISTS supervision_resume_claims;`,
		},
		{
			// Direct delivery replaces durable wakes: the periodic scan retries a
			// critical notification until its current event_seq was delivered once.
			Version: 14,
			Name:    "notification_delivery_tracking",
			UpSQL: `
				ALTER TABLE supervision_lifecycle_notifications ADD COLUMN notified_at TEXT NOT NULL DEFAULT '';
				ALTER TABLE supervision_lifecycle_notifications ADD COLUMN notified_seq INTEGER NOT NULL DEFAULT 0;
				CREATE INDEX IF NOT EXISTS idx_supervision_notifications_delivery
					ON supervision_lifecycle_notifications(severity, resolution_state, notified_seq);
			`,
		},
		{
			// S5: durable wakes are gone; direct delivery + the critical
			// notification scan replace them.
			Version: 15,
			Name:    "drop_wake_tables",
			UpSQL: `
				DROP TABLE IF EXISTS supervision_wake_pending;
				DROP TABLE IF EXISTS supervision_wake_claims;
				DROP TABLE IF EXISTS supervision_wake_delivered;
			`,
		},
		{
			// The obligation resolver filters by (subject_kind, subject_id)
			// and orders by event_seq. Long-lived stores accumulate hundreds
			// of thousands of job/run notifications, so without this index
			// every parked-turn nudge degenerates into a full-table scan plus
			// a temp B-tree sort. The retention index keeps the bounded GC
			// pass from scanning the whole table on every interval.
			Version: 16,
			Name:    "notification_subject_lookup_and_retention_index",
			UpSQL: `
				CREATE INDEX IF NOT EXISTS idx_supervision_notifications_subject
					ON supervision_lifecycle_notifications(subject_kind, subject_id, event_seq, created_at);
				CREATE INDEX IF NOT EXISTS idx_supervision_notifications_retention
					ON supervision_lifecycle_notifications(updated_at);
			`,
		},
	}
	return migrate.Apply(ctx, s.db, migrations)
}
