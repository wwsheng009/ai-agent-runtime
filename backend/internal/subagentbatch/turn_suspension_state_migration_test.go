package subagentbatch

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
)

// TestTurnSuspensionStateMigrationMovesProjectionOntoRow pins the v8 -> v10
// upgrade: the parked-turn state columns move onto turn_suspensions, the old
// projection table is dropped, and a row that was wake_ready keeps its state,
// attempt and claim owner.
func TestTurnSuspensionStateMigrationMovesProjectionOntoRow(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "parked-state-migration.db")

	legacy, err := sql.Open("sqlite3", batchDSNOptions(path))
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	legacy.SetMaxOpenConns(1)
	if err := migrate.Apply(ctx, legacy, batchMigrations[:8]); err != nil {
		t.Fatalf("apply v8 schema: %v", err)
	}
	stamp := Now().UTC().Format(time.RFC3339Nano)
	claimedAt := Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if _, err := legacy.ExecContext(ctx, `
		INSERT INTO turn_suspensions (
			session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
			resume_queue_json, updated_at, episode_id, obligation_policies_json,
			results_consumed, settlement_epoch, results_retry_count, version
		) VALUES ('sess-mig', 'turn-mig', 'sess-mig', '["batch-mig"]', ?, '[]', ?, 'ep-mig', '{}', 0, 3, 2, 7)`,
		stamp, stamp); err != nil {
		t.Fatalf("insert legacy suspension: %v", err)
	}
	if _, err := legacy.ExecContext(ctx, `
		INSERT INTO parked_turn_states (
			session_id, turn_id, episode_id, root_scope_id, settlement_epoch,
			state, attempt, next_attempt_at, claimed_by, claimed_at,
			submitted_at, consumed_at, updated_at
		) VALUES ('sess-mig', 'turn-mig', 'ep-mig', 'sess-mig', 3,
			'wake_ready', 2, NULL, 'owner-a', ?, NULL, NULL, ?)`,
		claimedAt, stamp); err != nil {
		t.Fatalf("insert legacy projection: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	store, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer func() { _ = store.Close() }()

	stateStore, ok := store.(ParkedTurnStateStore)
	if !ok {
		t.Fatal("store does not expose the parked-turn state surface")
	}
	state, found, err := stateStore.GetParkedTurnState(ctx, "sess-mig", "turn-mig")
	if err != nil || !found || state == nil {
		t.Fatalf("GetParkedTurnState = (%v, %v, %v), want a record", state, found, err)
	}
	if state.State != ParkedTurnStateWakeReady || state.Attempt != 2 || state.ClaimedBy != "owner-a" {
		t.Fatalf("migrated state = %+v, want wake_ready/attempt=2/owner-a", state)
	}

	sqlStore, ok := store.(*sqliteBatchStore)
	if !ok {
		t.Fatal("store is not *sqliteBatchStore")
	}
	db, err := sqlStore.dbc(ctx)
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='parked_turn_states'`,
	).Scan(&count); err != nil {
		t.Fatalf("count projection table: %v", err)
	}
	if count != 0 {
		t.Fatal("parked_turn_states must be dropped by the v10 migration")
	}
}
