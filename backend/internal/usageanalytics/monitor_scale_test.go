package usageanalytics

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

// Exercise the actual SQLite projections with enough rows to cross both
// page and batch boundaries. The candidate reader stands in for the other DB.
func monitorScaleFixture(t testing.TB) *Service {
	t.Helper()
	store, err := Open(Config{Path: filepath.Join(t.TempDir(), DefaultDBFileName)})
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	_, err = store.db.Exec(`WITH RECURSIVE seq(n) AS (
 SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < 10001)
 INSERT INTO usage_sessions(session_id,provider) SELECT 's'||n,'p' FROM seq`)
	require.NoError(t, err)
	_, err = store.db.Exec(`WITH RECURSIVE seq(n) AS (
 SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < 10000)
 INSERT INTO usage_monitor_attempts
 (session_id,archive_id,attempt,provider,generation,window_id,started_at_unix_nano,
 payload_bytes,eligible,reported_input,cache_read,request_json,tools_json,tool_count)
 SELECT 's1','book',n,'p',1,(n-1)/20,0,50,1,10,5,
 json_object('id',n,'status','completed','window_id',(n-1)/20,'turn_ref',n-(n-1)%20),'[]',0 FROM seq`)
	require.NoError(t, err)
	return &Service{store: store, monitorEnabled: true}
}

func scalePage(t testing.TB, s *Service) {
	t.Helper()
	m := &historyguard.SessionMonitor{ArchiveID: "book", Revision: 9999,
		Current: historyguard.UpstreamSessionProgress{Provider: "p", Generation: 1,
			SessionTotals: historyguard.SessionTotals{ModelAttempts: 9999}}}
	out, err := s.MonitorHistory(t.Context(), "s1", m, MonitorQuery{Provider: "p", Generation: 1, Before: 5006})
	require.NoError(t, err)
	require.Empty(t, out.PartialReasons)
	require.Equal(t, 9999, out.Archived)
	require.EqualValues(t, 4996, out.NextBefore)
	require.Len(t, out.Turns, 2)
	require.Equal(t, 20, out.Turns[4981].Sends)
	require.Equal(t, 20, out.Turns[5001].Sends)
	require.Len(t, out.Windows, 2)
	require.Equal(t, 250, out.Windows[0].WindowID)
	require.Equal(t, 249, out.Windows[1].WindowID)
	require.EqualValues(t, 1000, out.Windows[0].PayloadBytes)
	require.Equal(t, 20, out.Windows[1].Attempts)
}

func scaleCandidates(t testing.TB, s *Service) {
	t.Helper()
	q := Query{Provider: "p", Limit: 10, Offset: 10000}
	batches := 0
	err := s.FilterMonitors(t.Context(), &q, "partial", func(rows []SessionRollup) error {
		batches++
		require.LessOrEqual(t, len(rows), 400)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 26, batches)
	result, err := s.ListSessions(q)
	require.NoError(t, err)
	require.Equal(t, 10001, result.Total)
	require.Len(t, result.Sessions, 1)
}

func TestMonitorScale(t *testing.T) {
	s := monitorScaleFixture(t)
	scalePage(t, s)
	scaleCandidates(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := Query{}
	batches := 0
	err := s.FilterMonitors(ctx, &q, "partial", func(rows []SessionRollup) error {
		batches++
		cancel()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, batches)
	require.False(t, q.MonitorFiltered())
}

func BenchmarkMonitorScale(b *testing.B) {
	s := monitorScaleFixture(b)
	for name, run := range map[string]func(testing.TB, *Service){"page": scalePage, "filter": scaleCandidates} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				run(b, s)
			}
		})
	}
}
