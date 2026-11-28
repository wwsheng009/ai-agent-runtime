package memorystore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

func TestMemoryV34UpgradeAddsDreamUsageColumnsWithoutRewritingHistory(t *testing.T) {
	ctx := context.Background()
	db, err := sqliteutil.OpenFile(filepath.Join(t.TempDir(), "memory-v33.db"), false)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	migrations := memoryMigrations()
	upToV33 := make([]migrate.Migration, 0, len(migrations))
	for _, migration := range migrations {
		if migration.Version <= 33 {
			upToV33 = append(upToV33, migration)
		}
	}
	require.NoError(t, migrate.Apply(ctx, db, upToV33))
	_, err = db.ExecContext(ctx, `
INSERT INTO memory_dream_runs (
    id, tenant_id, project_key, status, input_count, patch_count, token_cost,
    error, reflection_text, model, shadow, created_at
) VALUES (?, ?, ?, 'succeeded', 2, 1, 44, '', 'legacy reflection', 'legacy-model', 0,
          '2026-11-25T00:00:00Z')
`, "dream_v33", "tenant-a", "project-a")
	require.NoError(t, err)

	require.NoError(t, migrate.Apply(ctx, db, migrations))
	var promptTokens, completionTokens, totalTokens, tokenCost int
	var reflection string
	require.NoError(t, db.QueryRowContext(ctx, `
SELECT prompt_tokens, completion_tokens, total_tokens, token_cost, reflection_text
FROM memory_dream_runs WHERE id = ?
`, "dream_v33").Scan(&promptTokens, &completionTokens, &totalTokens, &tokenCost, &reflection))
	require.Zero(t, promptTokens)
	require.Zero(t, completionTokens)
	require.Zero(t, totalTokens)
	require.Equal(t, 44, tokenCost)
	require.Equal(t, "legacy reflection", reflection)

	var version int
	require.NoError(t, db.QueryRowContext(ctx, `
SELECT COALESCE(MAX(version), 0) FROM schema_migrations
`).Scan(&version))
	require.GreaterOrEqual(t, version, 34)
}
