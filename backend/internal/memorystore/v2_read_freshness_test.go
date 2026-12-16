package memorystore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInjectionRevalidationBeforeSweep(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, behavior, kind string
		disabled, warn       bool
	}{
		{"exclude", "exclude", "workflow", false, false},
		{"warn", "warn", "workflow", false, true},
		{"warn fact", "warn", "fact", false, false},
		{"disabled", "exclude", "fact", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := New(Config{Root: t.TempDir(), Mode: "on", InjectionMode: "hybrid",
				StaleBehavior: tc.behavior, FreshnessDisabled: tc.disabled})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			source := seedActiveDerivedMemory(t, store, "revalidation build procedure", tc.kind)
			ids := []string{source.ID}
			_, err = store.CompileSummary(ctx, Summary{Text: "Build procedure summary"}, ids)
			require.NoError(t, err)
			candidate, err := store.CreateCoreCandidate(ctx, CoreMemoryCandidateOptions{
				Content: "Reviewed build procedure", SourceIDs: ids,
			})
			require.NoError(t, err)
			_, err = store.ActivateCore(ctx, candidate.ID, "reviewer")
			require.NoError(t, err)
			due := time.Now().UTC().Add(time.Hour)
			opts := InjectOptions{Now: due, Query: "revalidation build procedure", TokenBudget: 2000}
			// No deadline is not an implicit expiry, even with a future query clock.
			before, err := store.SelectForInjectV2(opts)
			require.NoError(t, err)
			require.NotNil(t, before.Core)
			require.NotNil(t, before.Summary)
			require.Contains(t, before.IDs, source.ID)
			db, err := store.ensureV2()
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `UPDATE memory_entries SET revalidate_after = ? WHERE id = ?`, due.Format(time.RFC3339Nano), source.ID)
			require.NoError(t, err)
			for _, selectFn := range []func(InjectOptions) (Selection, error){store.SelectForInjectV2, store.DiagnoseInjection} {
				sel, err := selectFn(opts)
				require.NoError(t, err)
				require.Equal(t, tc.disabled, sel.Core != nil)
				require.Equal(t, tc.disabled, sel.Summary != nil)
				switch {
				case tc.warn:
					require.Len(t, sel.Recall, 1)
					require.Equal(t, FreshnessStale, sel.Recall[0].Freshness)
					require.Equal(t, "revalidate_due", sel.Recall[0].StaleReason)
				case tc.disabled:
					require.Contains(t, sel.IDs, source.ID)
				default:
					require.NotContains(t, sel.IDs, source.ID)
				}
			}
			stored, err := store.GetRecord(ctx, source.ID)
			require.NoError(t, err)
			require.Equal(t, FreshnessFresh, stored.Freshness)
			prior, err := store.GatedActiveSummary(ctx, due.Add(-time.Nanosecond))
			require.NoError(t, err)
			require.NotNil(t, prior, "a simulated read must not persist a change")
			_, err = db.ExecContext(ctx, `UPDATE memory_entries SET valid_until = ? WHERE id = ?`, due.Format(time.RFC3339Nano), source.ID)
			require.NoError(t, err)
			expired, err := store.SelectForInjectV2(opts)
			require.NoError(t, err)
			require.Empty(t, expired.IDs, "hard expiry applies even with warn or freshness disabled")
		})
	}
}
