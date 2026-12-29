package memorystore

import (
	"context"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/stretchr/testify/require"
)

// Compare just the store reads on a warm synthetic project (10% decisions).
// SQLite FULLSCAN_STEP excludes indexed range walks; report VM steps as well
// so top-N sorts over a large kind cannot masquerade as free queries.
func BenchmarkConsolidationInputs100K(b *testing.B) {
	ctx := context.Background()
	s, err := New(Config{Root: b.TempDir(), Mode: "on", ProjectKey: "bench", InjectionMode: "hybrid"})
	require.NoError(b, err)
	defer s.Close()
	db, err := s.ensureV2()
	require.NoError(b, err)
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	_, err = db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<100000)
INSERT INTO memory_entries (id,scope,project_key,scope_key,status,kind,text,normalized_text,content_hash,source_kind,
 confidence,trust_level,use_count,created_at,updated_at)
SELECT printf('item-%06d',i),'project','bench','bench','active',
 CASE WHEN i%10=0 THEN 'decision' WHEN i%31=0 THEN 'preference' WHEN i%47=0 THEN 'correction' ELSE 'fact' END,
 'Claim '||i,'claim '||i,'hash-'||i,'session_extract',0.9,'agent_inference',i%101,?,? FROM seq`, stamp, stamp)
	require.NoError(b, err)
	var full, steps int
	var busy time.Duration
	conn, err := db.Conn(ctx)
	require.NoError(b, err)
	require.NoError(b, conn.Raw(func(raw any) error {
		c := raw.(driver.Conn).Raw()
		if err := c.BusyHandler(func(ctx context.Context, count int) bool {
			start := time.Now()
			time.Sleep(time.Millisecond)
			busy += time.Since(start)
			return ctx.Err() == nil && count < 100
		}); err != nil {
			return err
		}
		return c.Trace(sqlite3.TRACE_PROFILE, func(_ sqlite3.TraceEvent, stmt, _ any) error {
			s := stmt.(*sqlite3.Stmt)
			full += s.Status(sqlite3.STMTSTATUS_FULLSCAN_STEP, true)
			steps += s.Status(sqlite3.STMTSTATUS_VM_STEP, true)
			return nil
		})
	}))
	require.NoError(b, conn.Close())
	// Exercise the request-side gate with a fixed number of linked sources.
	// It must not walk all 100K rows or run background selection.
	page, err := s.ListRecords(ctx, RecordFilter{Status: StatusActive, Limit: 24})
	require.NoError(b, err)
	require.Len(b, page.Items, 24)
	_, err = s.CompilePreparedSummary(ctx, Summary{Text: "Synthetic project summary"}, page.Items)
	require.NoError(b, err)
	progress, err := s.InsertCandidate(ctx, Candidate{
		SessionID: "previous", Kind: "open_question", Confidence: 1,
		Text: "Which adapter is next?", SourceMessageIDs: []string{"m1"},
	})
	require.NoError(b, err)
	_, err = s.PromoteCandidate(ctx, progress.ID)
	require.NoError(b, err)
	for _, name := range []string{"recent", "multi", "request_gate", "resume"} {
		b.Run(name, func(b *testing.B) {
			read := func() int {
				switch name {
				case "resume":
					selection, err := s.SelectForInjectV2(InjectOptions{
						Query: "继续上次任务", SessionID: "new", TaskID: "unrelated", TokenBudget: 800, SkipTrace: true,
					})
					require.NoError(b, err)
					require.NotNil(b, selection.Summary)
					require.Len(b, selection.Recall, 1)
					return len(selection.IDs)
				case "request_gate":
					summary, err := s.GatedActiveSummary(ctx, now)
					require.NoError(b, err)
					require.NotNil(b, summary)
					return len(summary.RecordIDs)
				case "recent":
					p, err := s.ListRecords(ctx, RecordFilter{Status: StatusActive, Limit: 256})
					require.NoError(b, err)
					return len(p.Items)
				}
				items, err := s.ConsolidationInputs(ctx, now, now.AddDate(0, 0, -30), "", 256)
				require.NoError(b, err)
				return len(items)
			}
			read()
			full, steps, busy = 0, 0, 0
			n := 0
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				n += read()
			}
			b.StopTimer()
			require.Positive(b, steps, "SQLite profiling must cover the measured connection")
			if name == "request_gate" || name == "resume" {
				require.Zero(b, full, "request path must use indexed lookups")
			}
			b.ReportMetric(float64(n)/float64(b.N), "rows/op")
			b.ReportMetric(float64(full)/float64(b.N), "fullscan-steps/op")
			b.ReportMetric(float64(steps)/float64(b.N), "vm-steps/op")
			b.ReportMetric(float64(busy)/float64(b.N), "busy-ns/op")
		})
	}
}
