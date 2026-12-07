package subagentbatch

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
)

// TestTurnStateColumnsMigrationAddsColumnsAndIndex pins migration v12's schema
// surface: a fresh store must expose the documented status/epoch/lease columns
// and the status+lease index.
func TestTurnStateColumnsMigrationAddsColumnsAndIndex(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "fresh-columns.db")})
	if err != nil {
		t.Fatalf("open fresh store: %v", err)
	}
	defer func() { _ = store.Close() }()

	sqlStore, ok := store.(*sqliteBatchStore)
	if !ok {
		t.Fatal("store is not *sqliteBatchStore")
	}
	db, err := sqlStore.dbc(ctx)
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}

	rows, err := db.QueryContext(ctx, `PRAGMA table_info(turn_suspensions)`)
	if err != nil {
		t.Fatalf("table_info: %v", err)
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var (
			cid       int
			name      string
			columnTyp string
			notNull   int
			defaultV  sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &columnTyp, &notNull, &defaultV, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info rows: %v", err)
	}
	for _, name := range []string{
		"status", "epoch", "lease_owner", "lease_until",
		"resumed_at", "completed_at", "version",
	} {
		if !columns[name] {
			t.Fatalf("turn_suspensions missing column %q; columns=%v", name, columns)
		}
	}

	var indexes int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name = 'idx_turn_suspensions_status_lease'
	`).Scan(&indexes); err != nil {
		t.Fatalf("count status lease index: %v", err)
	}
	if indexes != 1 {
		t.Fatalf("status lease index count = %d, want 1", indexes)
	}

	// A fresh v9-API write must leave the v12 columns at their documented
	// defaults: this phase intentionally does not change Go read/write semantics.
	if err := store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID:     "sess-defaults",
		TurnID:        "turn-defaults",
		RootScopeID:   "sess-defaults",
		ObligationIDs: []string{"batch-defaults"},
		ParkedAt:      Now(),
	}); err != nil {
		t.Fatalf("park fresh suspension: %v", err)
	}
	var (
		status                         string
		epoch                          int
		leaseOwner                     string
		leaseUntil, resumed, completes sql.NullString
		version                        int64
	)
	if err := db.QueryRowContext(ctx, `
		SELECT status, epoch, lease_owner, lease_until, resumed_at, completed_at, version
		FROM turn_suspensions WHERE session_id = 'sess-defaults' AND turn_id = 'turn-defaults'`,
	).Scan(&status, &epoch, &leaseOwner, &leaseUntil, &resumed, &completes, &version); err != nil {
		t.Fatalf("read default row: %v", err)
	}
	if status != "parked" || epoch != 0 || leaseOwner != "" || version != 1 {
		t.Fatalf("fresh defaults = %s/%d/%s/v%d, want parked/0//v1", status, epoch, leaseOwner, version)
	}
	if leaseUntil.Valid || resumed.Valid || completes.Valid {
		t.Fatalf("fresh lease/resume/complete should be NULL, got %+v/%+v/%+v", leaseUntil, resumed, completes)
	}
}

// TestTurnStateColumnsMigrationBackfillsLegacyRows pins v12's backfill on a
// real v11 database: status is derived from the v9 state machine, epoch from
// settlement_epoch, lease_owner from claimed_by, and claimed rows receive a
// lease_until of claimed_at+5m.
func TestTurnStateColumnsMigrationBackfillsLegacyRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "columns-backfill.db")
	legacy, err := sql.Open("sqlite3", batchDSNOptions(path))
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	legacy.SetMaxOpenConns(1)
	if err := migrate.Apply(ctx, legacy, batchMigrations[:11]); err != nil {
		t.Fatalf("apply v11 schema: %v", err)
	}
	stamp := Now().UTC().Format(time.RFC3339Nano)
	claimedAt := Now().UTC().Add(-2 * time.Minute).Truncate(time.Millisecond)
	insertLegacy := func(sessionID, turnID, state string, settlementEpoch int, claimedBy string, claimedAtValue interface{}, version int) {
		t.Helper()
		if _, err := legacy.ExecContext(ctx, `
			INSERT INTO turn_suspensions (
				session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
				resume_queue_json, updated_at, episode_id, obligation_policies_json,
				results_consumed, settlement_epoch, results_retry_count, version,
				state, attempt, next_attempt_at, claimed_by, claimed_at,
				submitted_at, consumed_at
			) VALUES (?, ?, ?, '["batch-x"]', ?, '[]', ?, 'ep-x', '{}', 0, ?, 0, ?,
				?, 0, NULL, ?, ?, NULL, NULL)`,
			sessionID, turnID, sessionID, stamp, stamp, settlementEpoch, version,
			state, claimedBy, claimedAtValue); err != nil {
			t.Fatalf("insert legacy row %s: %v", turnID, err)
		}
	}
	insertLegacy("sess-submitted", "turn-submitted", string(TurnStateSubmitted), 4, "owner-sub", nil, 3)
	insertLegacy("sess-settled", "turn-settled", string(TurnStateSettled), 2, "", nil, 5)
	insertLegacy("sess-claimed", "turn-claimed", string(TurnStateClaimed), 1, "owner-claim", claimedAt.Format(time.RFC3339Nano), 8)
	insertLegacy("sess-consumed", "turn-consumed", string(TurnStateConsumed), 6, "", nil, 9)
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	store, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer func() { _ = store.Close() }()
	sqlStore := store.(*sqliteBatchStore)
	db, err := sqlStore.dbc(ctx)
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}

	read := func(sessionID, turnID string) (status string, epoch int, leaseOwner string, leaseUntil sql.NullString, resumedAt, completedAt sql.NullString, version int64) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `
			SELECT status, epoch, lease_owner, lease_until, resumed_at, completed_at, version
			FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`,
			sessionID, turnID,
		).Scan(&status, &epoch, &leaseOwner, &leaseUntil, &resumedAt, &completedAt, &version); err != nil {
			t.Fatalf("read migrated row %s/%s: %v", sessionID, turnID, err)
		}
		return
	}

	status, epoch, leaseOwner, leaseUntil, resumedAt, completedAt, version := read("sess-submitted", "turn-submitted")
	if status != "running" || epoch != 4 || leaseOwner != "owner-sub" || version != 3 {
		t.Fatalf("submitted backfill = %s/%d/%s/v%d, want running/4/owner-sub/v3", status, epoch, leaseOwner, version)
	}
	if leaseUntil.Valid || resumedAt.Valid || completedAt.Valid {
		t.Fatalf("submitted lease/resume/complete should be NULL, got %+v/%+v/%+v", leaseUntil, resumedAt, completedAt)
	}

	status, epoch, leaseOwner, _, _, _, version = read("sess-settled", "turn-settled")
	if status != "done" || epoch != 2 || leaseOwner != "" || version != 5 {
		t.Fatalf("settled backfill = %s/%d/%s/v%d, want done/2//v5", status, epoch, leaseOwner, version)
	}

	status, epoch, leaseOwner, _, _, _, version = read("sess-consumed", "turn-consumed")
	if status != "parked" || epoch != 6 || leaseOwner != "" || version != 9 {
		t.Fatalf("consumed backfill = %s/%d/%s/v%d, want parked/6//v9", status, epoch, leaseOwner, version)
	}

	status, epoch, leaseOwner, leaseUntil, _, _, version = read("sess-claimed", "turn-claimed")
	if status != "parked" || epoch != 1 || leaseOwner != "owner-claim" || version != 8 {
		t.Fatalf("claimed backfill = %s/%d/%s/v%d, want parked/1/owner-claim/v8", status, epoch, leaseOwner, version)
	}
	if !leaseUntil.Valid {
		t.Fatal("claimed row lease_until is NULL, want claimed_at+5m")
	}
	parsed, err := time.Parse(time.RFC3339Nano, leaseUntil.String)
	if err != nil {
		t.Fatalf("parse lease_until %q: %v", leaseUntil.String, err)
	}
	wantUntil := claimedAt.Add(5 * time.Minute)
	if diff := parsed.Sub(wantUntil); diff < -time.Second || diff > time.Second {
		t.Fatalf("lease_until = %s, want ~%s (diff %s)", parsed, wantUntil, diff)
	}
}
