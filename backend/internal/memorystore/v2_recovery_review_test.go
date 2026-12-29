package memorystore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

func TestRecoveryReviewBackoffScopeAndStaleRelease(t *testing.T) {
	ctx := context.Background()
	s := newScopedTestStore(t, "project-a", "tenant-a")
	start := time.Now().UTC()
	record := func(at time.Time) RecoveryReview {
		t.Helper()
		require.NoError(t, s.RecordRecoveryMisses(ctx, "source", "legacy_jobs",
			map[string]string{"job-a": "session_not_in_local_scope"}, at))
		items, counts, err := s.ActiveRecoveryReviews(ctx, "source", "", at, 1)
		require.NoError(t, err)
		require.Equal(t, map[string]int{"legacy_jobs": 1}, counts)
		require.Len(t, items, 1)
		return items[0]
	}
	first := record(start)
	require.Equal(t, first, record(start.Add(time.Second)), "overlapping sweep")
	require.Equal(t, start.Add(15*time.Minute).UnixMilli(), first.UntilMS)
	applied, err := s.ReleaseRecoveryReview(ctx, "source", first.ID, start.Add(15*time.Minute))
	require.NoError(t, err)
	require.False(t, applied, "already expired")
	second := record(start.Add(15 * time.Minute))
	require.NotEqual(t, first.ID, second.ID)
	third := record(start.Add(30 * time.Minute))
	require.Equal(t, 3, third.Misses)
	require.Equal(t, first.FirstMS, third.FirstMS)
	require.Equal(t, start.Add(90*time.Minute).UnixMilli(), third.UntilMS)
	now := start.Add(31 * time.Minute)
	for _, scope := range []ScopeContext{
		{TenantID: "tenant-b", ProjectKey: "project-a"},
		{TenantID: "tenant-a", ProjectKey: "project-b"},
	} {
		other, err := New(Config{Root: s.Root(), Mode: "on", ProjectKey: scope.ProjectKey, Scope: scope})
		require.NoError(t, err)
		require.Equal(t, s.DBPath(), other.DBPath())
		items, _, err := other.ActiveRecoveryReviews(ctx, "source", "", now, 10)
		require.NoError(t, err)
		require.Empty(t, items)
		applied, err := other.ReleaseRecoveryReview(ctx, "source", third.ID, now)
		require.NoError(t, err)
		require.False(t, applied)
		require.NoError(t, other.Close())
	}
	for _, tc := range []struct {
		id   string
		want bool
	}{{second.ID, false}, {third.ID, true}, {third.ID, false}} {
		applied, err := s.ReleaseRecoveryReview(ctx, "source", tc.id, now)
		require.NoError(t, err)
		require.Equal(t, tc.want, applied)
		now = now.Add(time.Second)
	}
	rechecked := record(now)
	require.Equal(t, 1, rechecked.Misses)
	require.Equal(t, now.UnixMilli(), rechecked.FirstMS)
	require.NoError(t, s.Reset(ctx))
	items, _, err := s.ActiveRecoveryReviews(ctx, "source", "", now, 1)
	require.NoError(t, err)
	require.Empty(t, items)
}

func TestRecoveryReviewV34DiagnosticsDoNotMigrate(t *testing.T) {
	ctx := context.Background()
	cfg := Config{Root: t.TempDir(), Mode: "on", StorePath: "legacy.db"}
	db, err := sqliteutil.OpenFile(filepath.Join(cfg.Root, cfg.StorePath), false)
	require.NoError(t, err)
	var legacy []migrate.Migration
	for _, m := range memoryMigrations() {
		if m.Version <= 34 {
			legacy = append(legacy, m)
		}
	}
	require.NoError(t, migrate.Apply(ctx, db, legacy))
	require.NoError(t, db.Close())
	view, err := NewDiagnostics(ctx, cfg)
	require.NoError(t, err)
	_, _, err = view.ActiveRecoveryReviews(ctx, "source", "", time.Now(), 1)
	require.Error(t, err)
	version, err := view.SchemaVersion()
	require.NoError(t, err)
	require.Equal(t, 34, version)
	require.NoError(t, view.Close())
	store, err := New(cfg)
	require.NoError(t, err)
	defer store.Close()
	items, _, err := store.ActiveRecoveryReviews(ctx, "source", "", time.Now(), 1)
	require.NoError(t, err)
	require.Empty(t, items)
}
