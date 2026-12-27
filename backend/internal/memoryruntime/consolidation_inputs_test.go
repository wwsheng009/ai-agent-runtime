package memoryruntime

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

// One timestamp for the whole corpus deliberately exercises the ID tie-break
// at both page boundaries. Positions are 1-based in public list order.
func seedConsolidationCorpus(t testing.TB, store *memorystore.Store, n int, status string) *sql.DB {
	t.Helper()
	_, err := store.SchemaVersion()
	require.NoError(t, err)
	db, err := sqliteutil.OpenFile(store.DBPath(), true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
INSERT INTO memory_entries (id,scope,project_key,scope_key,status,kind,text,normalized_text,content_hash,source_kind,
 source_session_id,confidence,trust_level,use_count,created_at,updated_at)
SELECT printf('item-%06d',100001-i),'project',?,?,?,
 CASE i WHEN 201 THEN 'preference' WHEN 257 THEN 'correction' WHEN 2500 THEN 'decision'
 ELSE CASE WHEN i%10=0 THEN 'decision' ELSE 'fact' END END,
 'Synthetic claim number '||i,'claim '||i,'hash-'||i,'session_extract',
 CASE WHEN i=2601 THEN 'focus' ELSE 'older' END,
 CASE WHEN ?='candidate' AND i NOT IN (201,401) THEN 0.1 ELSE 0.95 END,
 CASE WHEN i IN (201,257) THEN 'user_confirmed' ELSE 'agent_inference' END,
 CASE WHEN i=2500 THEN 50 ELSE 0 END,?,? FROM seq`, n, store.ProjectKey(), store.ProjectKey(), status, status,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano))
	require.NoError(t, err)
	return db
}

func corpusID(rank int) string { return fmt.Sprintf("item-%06d", 100001-rank) }

func TestConsolidationInputsBeyondRecentPage(t *testing.T) {
	ctx := context.Background()
	c, store := newConsolidatorForTest(t)
	c.Config.MaxConsolidationRecords = 256
	db := seedConsolidationCorpus(t, store, 3000, "active")
	old, err := store.ListRecords(ctx, memorystore.RecordFilter{Status: memorystore.StatusActive, Limit: 256})
	require.NoError(t, err)
	require.Len(t, old.Items, 200)
	require.Equal(t, corpusID(200), old.Items[199].ID)
	for rank, column := range []string{"sensitivity='private'", "freshness_status='stale'", "deleted_at=updated_at",
		"archived=1", "valid_until=created_at", "revalidate_after=created_at", "status='deleted'",
		"scope_kind='session', scope_key='focus'", "tenant_id='foreign'", "pinned=1", "source_kind='manual'"} {
		_, err = db.Exec(`UPDATE memory_entries SET use_count=999,`+column+` WHERE id=?`, corpusID(rank+1))
		require.NoError(t, err)
	}
	_, err = db.Exec(`INSERT INTO memory_suppressions(id,scope,project_key,content_hash,reason,created_at)
SELECT 'forgotten',scope,project_key,content_hash,'forget',created_at FROM memory_entries WHERE id=?`, corpusID(12))
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE memory_entries SET source_session_id='purged',use_count=998 WHERE id=?`, corpusID(13))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO memory_session_purges(project_key,session_id,generation,fenced_session_generation,created_at,updated_at)
SELECT project_key,source_session_id,1,1,created_at,updated_at FROM memory_entries WHERE id=?`, corpusID(13))
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE memory_entries SET valid_from='2099-01-01T00:00:00Z',use_count=998 WHERE id=?`, corpusID(14))
	require.NoError(t, err)
	now := time.Now()
	rows, err := store.ConsolidationInputs(ctx, now, now.AddDate(0, 0, -30), "focus", 256)
	require.NoError(t, err)
	inputs := make(map[string]bool)
	for _, row := range rows {
		inputs[row.ID] = true
	}
	for rank := 1; rank <= 14; rank++ {
		// Manual and pinned anchors are checked for conflicts only.
		require.Equal(t, rank == 10 || rank == 11, inputs[corpusID(rank)], "rank %d", rank)
	}
	result, err := c.RunForcedForSession(ctx, "compact", "focus")
	require.NoError(t, err)
	summary, err := store.ActiveSummary(ctx)
	require.NoError(t, err)
	require.NotNil(t, summary)
	require.True(t, inputs[corpusID(2601)], "the explicit session lane remains available to diagnostics")
	require.NotContains(t, summary.RecordIDs, corpusID(2601), "session focus alone cannot reserve a brief slot")
	for _, rank := range []int{201, 257, 2500} {
		require.Contains(t, summary.RecordIDs, corpusID(rank), "rank %d", rank)
	}
	for rank := 1; rank <= 14; rank++ {
		require.NotContains(t, summary.RecordIDs, corpusID(rank))
	}
	require.LessOrEqual(t, result.TokenCount, c.Config.SummaryTokenBudget)
	t.Logf("recent=%d multi-set=%d selected=%d tokens=%d", len(old.Items), result.ActiveScanned, len(summary.RecordIDs), result.TokenCount)
}

func TestConsolidationRechecksSuppressionBeforePromotion(t *testing.T) {
	ctx := context.Background()
	_, store := newConsolidatorForTest(t)
	db := seedConsolidationCorpus(t, store, 1, "candidate")
	_, err := db.Exec(`UPDATE memory_entries SET confidence=0.95`)
	require.NoError(t, err)
	page, err := store.ConsolidationCandidates(ctx, time.Now(), memorystore.ConsolidationProgress{}, 10)
	require.NoError(t, err)
	require.Len(t, page, 1)
	_, err = db.Exec(`INSERT INTO memory_suppressions(id,scope,project_key,content_hash,reason,created_at)
SELECT 'late',scope,project_key,content_hash,'forget',created_at FROM memory_entries WHERE id=?`, page[0].ID)
	require.NoError(t, err)
	_, err = store.PromoteCandidateRevision(ctx, page[0].ID, page[0].Revision)
	require.Error(t, err)
	item, err := store.GetRecord(ctx, page[0].ID)
	require.NoError(t, err)
	require.Equal(t, memorystore.StatusCandidate, item.Status)
}

func TestConsolidationRechecksSuppressionBeforeSummaryReuse(t *testing.T) {
	ctx := context.Background()
	c, store := newConsolidatorForTest(t)
	db := seedConsolidationCorpus(t, store, 1, "active")
	result, err := c.Run(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, result.SummaryID)
	current, err := store.GatedActiveSummary(ctx, time.Now())
	require.NoError(t, err)
	require.NotNil(t, current)
	// A suppression is independent of the entry's revision and watermark.
	_, err = db.Exec(`INSERT INTO memory_suppressions(id,scope,project_key,content_hash,reason,created_at)
SELECT 'late',scope,project_key,content_hash,'forget',created_at FROM memory_entries WHERE id=?`, corpusID(1))
	require.NoError(t, err)
	current, err = store.GatedActiveSummary(ctx, time.Now())
	require.NoError(t, err)
	require.Nil(t, current, "suppressed source must block injection of an already compiled summary")
}

func TestConsolidationCandidateKeysetAndResume(t *testing.T) {
	ctx := context.Background()
	c, store := newConsolidatorForTest(t)
	seedConsolidationCorpus(t, store, 401, "candidate")
	first, err := c.RunForced(ctx, "test")
	require.NoError(t, err)
	require.Equal(t, 400, first.CandidateScanned)
	require.Equal(t, 1, first.Promoted)
	require.True(t, first.CandidateMore)
	r, err := store.GetRecord(ctx, corpusID(201))
	require.NoError(t, err)
	require.Equal(t, memorystore.StatusActive, r.Status)
	second, err := NewConsolidator(store, c.Config).RunForced(ctx, "test")
	require.NoError(t, err)
	require.Equal(t, 1, second.CandidateScanned)
	require.Equal(t, 1, second.Promoted)
	require.False(t, second.CandidateMore)
}

func TestConsolidationCompilesWinnerAfterSupersession(t *testing.T) {
	ctx := context.Background()
	c, store := newConsolidatorForTest(t)
	for _, item := range []struct {
		text       string
		confidence float64
	}{{"API timeout is 30s", 0.6}, {"API timeout is 60s", 0.95}} {
		record, err := store.InsertCandidate(ctx, memorystore.Candidate{
			SessionID: "settings", Kind: "fact", Text: item.text,
			Confidence: item.confidence, SourceRevision: 1, SourceHash: item.text,
		})
		require.NoError(t, err)
		_, err = store.PromoteCandidate(ctx, record.ID)
		require.NoError(t, err)
	}
	result, err := c.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, result.Superseded)
	summary, err := store.GatedActiveSummary(ctx, time.Now())
	require.NoError(t, err)
	require.NotNil(t, summary)
	require.Contains(t, summary.Text, "API timeout is 60s")
	require.NotContains(t, summary.Text, "30s")
}

type editDuringSummary struct{ store *memorystore.Store }

func (e editDuringSummary) SummarizeProject(ctx context.Context, input ProjectSummaryInput) (ProjectSummaryOutput, error) {
	corrected := "New project decision after selection."
	for _, item := range input.Records {
		if item.Text == "Decision to revise." {
			if _, err := e.store.UpdateRecord(ctx, item.ID, memorystore.RecordPatch{Text: &corrected}); err != nil {
				return ProjectSummaryOutput{}, err
			}
		}
	}
	return ProjectSummaryOutput{Text: "Generated before the edit."}, nil
}

func TestConsolidationChangedRevisionKeepsPreviousSummary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, store := newConsolidatorForTest(t)
	insertSummaryReuseCandidate(t, store, "Existing stable decision.")
	first, err := c.Run(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, first.SummaryID)
	insertSummaryReuseCandidate(t, store, "Decision to revise.")
	c.Config.Summarizer = editDuringSummary{store}
	_, err = c.RunForced(ctx, "revision")
	require.ErrorContains(t, err, "changed during generation")
	current, err := store.GatedActiveSummary(ctx, time.Now())
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, first.SummaryID, current.ID)
}
