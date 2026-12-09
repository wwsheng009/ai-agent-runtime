package subagentbatch

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLegacyLifecycleTablesNeverRecreated pins U4's "no compatibility dual-write"
// guarantee at the schema level: after migrating a fresh store, none of the
// retired wake/claim/projection tables exist. A future change that fenced one
// back in as a compatibility mirror would fail here.
func TestLegacyLifecycleTablesNeverRecreated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-tables.db")
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	// Force a write so migrations definitely ran.
	created, err := store.CreateBatch(t.Context(), &SubagentBatch{
		BatchID: "batch-legacy-check", ParentSessionID: "sess-legacy",
		ExecutionMode: ExecutionModeBackground, Status: BatchQueued, TaskCount: 1,
	}, nil)
	require.NoError(t, err)
	require.True(t, created)

	db, err := sql.Open("sqlite3", batchDSNOptions(path))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	for _, table := range []string{
		"parked_turn_states",
		"supervision_wake_pending",
		"supervision_wake_claims",
		"supervision_wake_delivered",
	} {
		var count int
		require.NoError(t, db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&count))
		require.Zero(t, count, "retired lifecycle table %q must not be recreated", table)
	}
}
