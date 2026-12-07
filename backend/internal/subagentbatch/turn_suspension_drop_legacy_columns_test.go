package subagentbatch

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
)

func readTurnSuspensionColumns(t *testing.T, db *sql.DB, ctx context.Context) map[string]bool {
	t.Helper()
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
	return columns
}

func assertLegacyTurnColumnsDropped(t *testing.T, columns map[string]bool) {
	t.Helper()
	for _, legacy := range []string{
		"state", "claimed_by", "claimed_at", "submitted_at", "consumed_at",
		"resume_queue_json", "settlement_epoch", "results_retry_count",
	} {
		if columns[legacy] {
			t.Errorf("legacy column %q must not exist after migration v13", legacy)
		}
	}
	for _, kept := range []string{
		"session_id", "turn_id", "root_scope_id", "obligation_ids_json",
		"parked_at", "decision_window_until", "updated_at", "episode_id",
		"obligation_policies_json", "results_consumed", "report_seq",
		"last_report_at", "reported_obligation_ids_json", "status", "epoch",
		"lease_owner", "lease_until", "attempt", "resumed_at", "completed_at",
		"version",
	} {
		if !columns[kept] {
			t.Errorf("column %q must be preserved after migration v13", kept)
		}
	}
}

func TestTurnSuspensionDropsLegacyColumns(t *testing.T) {
	ctx := context.Background()

	t.Run("fresh store", func(t *testing.T) {
		store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "fresh-v13.db")})
		if err != nil {
			t.Fatalf("open fresh store: %v", err)
		}
		defer func() { _ = store.Close() }()
		db, err := store.(*sqliteBatchStore).dbc(ctx)
		if err != nil {
			t.Fatalf("db handle: %v", err)
		}
		assertLegacyTurnColumnsDropped(t, readTurnSuspensionColumns(t, db, ctx))
	})

	t.Run("v12 upgrade preserves new state", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "upgrade-v13.db")
		legacy, err := sql.Open("sqlite3", batchDSNOptions(path))
		if err != nil {
			t.Fatalf("open legacy db: %v", err)
		}
		legacy.SetMaxOpenConns(1)
		if err := migrate.Apply(ctx, legacy, batchMigrations[:12]); err != nil {
			t.Fatalf("apply v12 schema: %v", err)
		}
		stamp := Now().UTC().Format(time.RFC3339Nano)
		if _, err := legacy.ExecContext(ctx, `
			INSERT INTO turn_suspensions (
				session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
				resume_queue_json, updated_at, episode_id, obligation_policies_json,
				results_consumed, settlement_epoch, results_retry_count, version,
				state, attempt, next_attempt_at, claimed_by, claimed_at,
				submitted_at, consumed_at, report_seq, last_report_at,
				reported_obligation_ids_json, status, epoch, lease_owner,
				lease_until, resumed_at, completed_at
			) VALUES (
				'sess-v13', 'turn-v13', 'sess-v13', '["batch-v13"]', ?,
				'[]', ?, 'ep-v13', '{}',
				1, 9, 3, 7,
				'running', 4, NULL, 'owner-v13', NULL,
				NULL, NULL, 2, ?,
				'["batch-v13"]', 'running', 5, 'owner-v13',
				?, ?, NULL
			)`,
			stamp, stamp, stamp, stamp, stamp); err != nil {
			t.Fatalf("insert v12 row: %v", err)
		}
		if err := legacy.Close(); err != nil {
			t.Fatalf("close legacy db: %v", err)
		}

		store, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
		if err != nil {
			t.Fatalf("open migrated store: %v", err)
		}
		defer func() { _ = store.Close() }()
		db, err := store.(*sqliteBatchStore).dbc(ctx)
		if err != nil {
			t.Fatalf("db handle: %v", err)
		}
		assertLegacyTurnColumnsDropped(t, readTurnSuspensionColumns(t, db, ctx))

		var (
			status, leaseOwner, lastReport, reported string
			epoch, attempt, resultsConsumed          int
			reportSeq                                int
		)
		if err := db.QueryRowContext(ctx, `
			SELECT status, epoch, attempt, results_consumed, report_seq,
				last_report_at, reported_obligation_ids_json, lease_owner
			FROM turn_suspensions WHERE session_id = 'sess-v13' AND turn_id = 'turn-v13'`,
		).Scan(&status, &epoch, &attempt, &resultsConsumed, &reportSeq, &lastReport, &reported, &leaseOwner); err != nil {
			t.Fatalf("read migrated row: %v", err)
		}
		if status != "running" || epoch != 5 || attempt != 4 || resultsConsumed != 1 || reportSeq != 2 {
			t.Fatalf("preserved state = %s/%d/%d/%d/%d, want running/5/4/1/2",
				status, epoch, attempt, resultsConsumed, reportSeq)
		}
		if leaseOwner != "owner-v13" || lastReport != stamp || reported != `["batch-v13"]` {
			t.Fatalf("preserved fields = %q/%q/%q", leaseOwner, lastReport, reported)
		}
		// The lease timestamp was formatted by SQLite; it must survive as a
		// real timestamp, not be dropped with the legacy claimed_at column.
		record, found, err := store.(*sqliteBatchStore).GetTurnSuspension(ctx, "sess-v13", "turn-v13")
		if err != nil || !found || record == nil {
			t.Fatalf("read migrated suspension: found=%v err=%v", found, err)
		}
		if record.LeaseUntil.IsZero() || record.Epoch != 5 || record.Status != TurnStatusRunning {
			t.Fatalf("migrated lease/state = %+v", record)
		}
	})
}
