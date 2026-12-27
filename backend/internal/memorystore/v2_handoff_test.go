package memorystore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHandoffEndsWithDurableTaskCompletion(t *testing.T) {
	ctx := context.Background()
	s, err := New(Config{Root: t.TempDir(), Mode: "on", InjectionMode: "hybrid"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	episode := func(task string, outcome EpisodeOutcome, at time.Time) Episode {
		t.Helper()
		e, err := s.CreateEpisode(ctx, EpisodeInput{TaskID: task, SessionID: "B", Problem: "Volcano deployment " + task,
			Outcome: outcome, EndedAt: at, SourceEventIDs: []string{task + string(outcome)}})
		require.NoError(t, err)
		_, err = s.PromoteEpisode(ctx, e.ID)
		require.NoError(t, err)
		return e
	}
	blocked := episode("alpha", EpisodeOutcomeBlocked, time.Now().Add(-time.Hour))
	episode("other", EpisodeOutcomeSuccess, time.Now())
	opts := InjectOptions{TaskID: "alpha", SessionID: "C", TokenBudget: 300, Limit: 1}
	selection, err := s.SelectForInjectV2(opts)
	require.NoError(t, err)
	require.Equal(t, []string{blocked.MemoryID}, selection.IDs)
	require.Len(t, selection.Recall, 1)
	require.Empty(t, selection.Stable)
	require.LessOrEqual(t, selection.TokenEstimate, opts.TokenBudget)
	episode("alpha", EpisodeOutcomeSuccess, time.Now())
	for _, query := range []string{"", "Volcano", "resume"} {
		opts.Query = query
		selection, err = s.SelectForInjectV2(opts)
		require.NoError(t, err)
		require.Empty(t, selection.IDs, "completed tasks must not reappear in ordinary recall")
	}
}

func TestHandoffResumeHintsNeverWidenProjectVisibility(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	open := func(tenant, project string) *Store {
		t.Helper()
		s, err := New(Config{
			Root: root, Mode: "on", InjectionMode: "hybrid", ProjectKey: project,
			Scope: ScopeContext{TenantID: tenant, ProjectKey: project},
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	owner := open("tenant-a", "project-a")
	ep, err := owner.CreateEpisode(ctx, EpisodeInput{
		TaskID: "shared-task", SessionID: "shared-session", Problem: "Orchid deployment",
		Outcome: EpisodeOutcomePartial, EndedAt: time.Now(), SourceEventIDs: []string{"event"},
	})
	require.NoError(t, err)
	_, err = owner.PromoteEpisode(ctx, ep.ID)
	require.NoError(t, err)
	otherTenant := open("tenant-b", "project-a")
	otherProject := open("tenant-a", "project-b")
	for _, query := range []string{"", "继续", "Orchid"} {
		opts := InjectOptions{Query: query, SessionID: ep.SessionID, TaskID: ep.TaskID}
		selection, err := owner.SelectForInjectV2(opts)
		require.NoError(t, err)
		require.Equal(t, []string{ep.MemoryID}, selection.IDs)
		for _, other := range []*Store{otherTenant, otherProject} {
			selection, err := other.SelectForInjectV2(opts)
			require.NoError(t, err)
			require.Empty(t, selection.IDs)
			require.Empty(t, selection.Recall)
		}
	}
}

func TestHandoffRejectsPreviouslyCompiledMixedBriefAndCore(t *testing.T) {
	ctx := context.Background()
	s, err := New(Config{Root: t.TempDir(), Mode: "on", InjectionMode: "hybrid"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	durable := seedActiveDerivedMemory(t, s, "Build with copper.", "decision")
	progress := seedActiveDerivedMemory(t, s, "Orchid rollout pending.", "reference")
	ids := []string{durable.ID, progress.ID}
	_, err = s.CompileSummary(ctx, Summary{Text: "Copper; Orchid pending."}, ids)
	require.NoError(t, err)
	candidate, err := s.CreateCoreCandidate(ctx, CoreMemoryCandidateOptions{
		Content: "Copper; Orchid pending.", SourceIDs: ids,
	})
	require.NoError(t, err)
	_, err = s.ActivateCore(ctx, candidate.ID, "reviewer")
	require.NoError(t, err)
	before, err := s.SelectForInjectV2(InjectOptions{})
	require.NoError(t, err)
	require.NotNil(t, before.Summary)
	require.NotNil(t, before.Core)

	// Simulate legacy artifacts linked to an ephemeral reference. The old
	// revision and content hash still match; only the source policy changed.
	db, err := s.ensureV2()
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE memory_entries SET retention_class='ephemeral' WHERE id=?`, progress.ID)
	require.NoError(t, err)
	after, err := s.SelectForInjectV2(InjectOptions{Query: "copper"})
	require.NoError(t, err)
	require.Nil(t, after.Summary)
	require.Nil(t, after.Core)
	require.Equal(t, []string{durable.ID}, after.IDs)
}

func TestHandoffSelectionIsRelevanceGatedAndBudgeted(t *testing.T) {
	ctx := context.Background()
	s, err := New(Config{Root: t.TempDir(), Mode: "on", InjectionMode: "hybrid", StaleBehavior: "warn"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	record := seedActiveDerivedMemory(t, s, "火山部署尚待验收", "open_question")
	seedActiveDerivedMemory(t, s, "Independent compilation policy", "decision")
	_, err = s.CompileSummary(ctx, Summary{Text: "not durable"}, []string{record.ID})
	require.Error(t, err)
	_, err = s.CreateCoreCandidate(ctx, CoreMemoryCandidateOptions{Content: "not durable", SourceIDs: []string{record.ID}})
	require.Error(t, err)
	for _, q := range []string{"", "天文望远镜", "继续检查星系", "unrelated-topic"} {
		sel, err := s.SelectForInjectV2(InjectOptions{Query: q, SessionID: record.SourceSessionID})
		require.NoError(t, err)
		require.Empty(t, sel.IDs, q)
	}
	opts := InjectOptions{Query: "火山", Limit: 1, TokenBudget: 300}
	sel, err := s.SelectForInjectV2(opts)
	require.NoError(t, err)
	require.Equal(t, []string{record.ID}, sel.IDs)
	require.LessOrEqual(t, sel.TokenEstimate, opts.TokenBudget*30/100)
	opts.TokenBudget = 20
	sel, err = s.SelectForInjectV2(opts)
	require.NoError(t, err)
	require.Empty(t, sel.IDs)
	require.Contains(t, sel.Dropped, DroppedRecord{ID: record.ID, Reason: "memory_budget"})
	opts.TokenBudget = 300
	s.cfg.CategoryBudgetsEnabled = true
	s.cfg.CategoryBudgets = InjectionCategoryBudgets{Retrieved: 1}
	sel, err = s.SelectForInjectV2(opts)
	require.NoError(t, err)
	require.Empty(t, sel.IDs)
	require.Contains(t, sel.Dropped, DroppedRecord{ID: record.ID, Reason: "category_budget", Category: InjectionCategoryTask})
}
