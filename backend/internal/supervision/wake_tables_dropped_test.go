package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSchemaHasNoWakeTables pins S5: the supervision schema must end without
// the three durable-wake tables even though historical migrations still create
// them before v15 drops them.
func TestSchemaHasNoWakeTables(t *testing.T) {
	store := newTestStore(t, "wake-tables-dropped")
	rows, err := store.db.QueryContext(context.Background(), `
		SELECT name FROM sqlite_master
		WHERE type = 'table' AND name IN (
			'supervision_wake_pending',
			'supervision_wake_claims',
			'supervision_wake_delivered'
		)`)
	require.NoError(t, err)
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	require.Empty(t, names, "wake tables must be dropped by migration v15")
}
