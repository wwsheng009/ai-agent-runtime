package usageanalytics

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

func TestMonitorHistoryWindowsAndIdentity(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	m := testMonitor(now)
	m.Requests[2].WindowID = 0
	m.Requests = append(m.Requests,
		historyguard.RequestMetric{Provider: "p", Generation: 1, ID: 7, WindowID: 1, SentAt: now.UnixMilli(), Bytes: 80, Status: "completed", Compact: true},
		historyguard.RequestMetric{Provider: "q", Generation: 1, ID: 8, SentAt: now.UnixMilli(), Bytes: 300, Status: "completed"},
		historyguard.RequestMetric{Provider: "p", Generation: 2, ID: 9, SentAt: now.UnixMilli(), Bytes: 500, Status: "completed"})
	m.Revision = 12
	m.Current.ModelAttempts++
	m.Rotations = []historyguard.UpstreamSessionProgress{m.Current}
	m.Current = historyguard.UpstreamSessionProgress{Provider: "p", Generation: 2, SessionTotals: historyguard.SessionTotals{ModelAttempts: 1}}
	s, _ := newTestService(t, monitorFixture{snapshot: m}, now)
	store := s.Store()
	require.NoError(t, store.archiveMonitor("s", m))
	require.NoError(t, store.archiveMonitor("other", m))
	old := *m
	old.ArchiveID = "old"
	old.Requests = []historyguard.RequestMetric{{Provider: "p", Generation: 1, ID: 6, SentAt: now.UnixMilli(), Bytes: 999, Status: "completed"}}
	require.NoError(t, store.archiveMonitor("s", &old))
	query := MonitorQuery{Provider: "p", Generation: 1, Limit: 2}
	read := func() MonitorHistory {
		t.Helper()
		out, err := s.MonitorHistory(context.Background(), "s", m, query)
		require.NoError(t, err)
		return out
	}
	out := read()
	require.Empty(t, out.PartialReasons)
	require.Equal(t, 4, out.Archived)
	require.EqualValues(t, 5, out.NextBefore)
	require.Len(t, out.Windows, 2)
	require.Zero(t, out.Windows[0].Eligible)
	w := out.Windows[1]
	require.EqualValues(t, 60, w.PayloadBytes)
	require.EqualValues(t, 9, 100*w.CacheRead/w.ReportedInput)
	require.Equal(t, 2, w.CacheReports)
	require.Equal(t, 3, w.Eligible)
	query.Before = out.NextBefore
	out = read()
	require.Zero(t, out.NextBefore)
	require.Equal(t, m.Tools, out.Tools)
	require.Equal(t, w, out.Windows[0])
	require.Len(t, out.Requests, 2)
	require.EqualValues(t, 3, out.Requests[0].ID)
	require.EqualValues(t, 1, out.Requests[1].ID)
	query.Before, query.WindowID = 0, new(0)
	require.EqualValues(t, 5, read().Requests[0].ID)
	query.WindowID = new(99)
	out = read()
	require.Empty(t, out.Requests)
	require.Empty(t, out.Windows)
	require.Empty(t, out.PartialReasons)
	require.Equal(t, 4, out.Archived)
	require.Equal(t, 1, out.ArchivedTools)
	query.WindowID = new(0)
	query.Generation = 2
	require.EqualValues(t, 9, read().Requests[0].ID)
	query.Generation = 1
	_, err := store.PruneDetailBefore(context.Background(), PruneOptions{Cutoff: now.Add(2 * time.Second)})
	require.NoError(t, err)
	out = read()
	require.Equal(t, 1, out.Archived)
	require.ElementsMatch(t, []string{"attempt_gap", "receipt_gap"}, out.PartialReasons)
	require.Equal(t, now.Add(2*time.Second).UnixMilli(), out.RetentionSince)
}

func TestMonitorTurnSummaryAcrossPages(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	m := testMonitor(now)
	for i := range m.Requests {
		m.Requests[i].TurnRef = 1
	}
	first, retry, last := &m.Requests[0], &m.Requests[1], &m.Requests[2]
	first.Status, first.Issue = "no_output", &historyguard.TransportIssue{Kind: "http", Code: 429}
	retry.Retry, retry.RetryOf = true, first.ID
	last.Status, last.Issue = "uncertain", &historyguard.TransportIssue{Kind: "ws_close", Code: 1009}
	m.Tools[0].Failed = true
	m.Tools = append(m.Tools, historyguard.ToolMetric{RequestID: retry.ID, Name: "other", Provider: "p", Generation: 1})
	m.Current.ToolExecutions++
	// Only turns on the page are returned. A different generation, provider,
	// archive, local session or a send beyond the revision must not contribute.
	m.Requests = append(m.Requests,
		historyguard.RequestMetric{ID: 6, Provider: "p", Generation: 1, TurnRef: 6, Status: "completed", SentAt: now.UnixMilli()},
		historyguard.RequestMetric{ID: 7, Provider: "p", Generation: 2, TurnRef: 1, Status: "completed", SentAt: now.UnixMilli()},
		historyguard.RequestMetric{ID: 8, Provider: "q", Generation: 1, TurnRef: 1, Status: "completed", SentAt: now.UnixMilli()},
		historyguard.RequestMetric{ID: 9, Provider: "p", Generation: 1, TurnRef: 1, Status: "completed", SentAt: now.UnixMilli()})
	m.Revision, m.Current.ModelAttempts = 9, 4
	s, _ := newTestService(t, monitorFixture{snapshot: m}, now)
	require.NoError(t, s.Store().archiveMonitor("s", m))
	require.NoError(t, s.Store().archiveMonitor("other", m))
	old := *m
	old.ArchiveID = "old"
	require.NoError(t, s.Store().archiveMonitor("s", &old))
	m.Revision = 8
	q := MonitorQuery{Provider: "p", Generation: 1, Limit: 1, Before: 6}
	read := func() MonitorHistory {
		t.Helper()
		out, err := s.MonitorHistory(t.Context(), "s", m, q)
		require.NoError(t, err)
		return out
	}
	for _, id := range []int64{5, 3, 1} {
		out := read()
		require.Len(t, out.Requests, 1)
		require.Equal(t, id, out.Requests[0].ID)
		require.Empty(t, out.PartialReasons)
		require.Len(t, out.Turns, 1)
		require.Equal(t, &historyguard.MonitorTurn{
			Sends: 3, NoOutput: 1, Uncertain: 1, ToolFailures: 1, Retries: 1, CompletedRetries: 1,
			Issues: 2, LastIssueID: 5, LastIssue: &historyguard.TransportIssue{Kind: "ws_close", Code: 1009},
		}, out.Turns[1])
		q.Before = out.NextBefore
	}
	q.WindowID = new(1)
	require.Equal(t, 3, read().Turns[1].Sends)
	_, err := s.Store().PruneDetailBefore(t.Context(), PruneOptions{Cutoff: now.Add(2 * time.Second)})
	require.NoError(t, err)
	out := read()
	require.Contains(t, out.PartialReasons, "attempt_gap")
	require.Equal(t, 1, out.Turns[1].Sends)
	require.Zero(t, out.Turns[1].ToolFailures)
}

func TestMonitorTurnRecentTailAndPendingArchive(t *testing.T) {
	now := time.Now()
	m := testMonitor(now)
	for i := range m.Requests {
		m.Requests[i].TurnRef = 1
	}
	issue := &historyguard.TransportIssue{Kind: "http", Code: 429}
	m.Requests[0].Status, m.Requests[0].Issue = "no_output", issue
	m.Requests[1].Retry, m.Requests[1].RetryOf = true, 1
	m.Requests[2].Status = "pending"
	m.Revision, m.Current.Pending = 5, 1
	s, _ := newTestService(t, monitorFixture{snapshot: m}, now)
	read := func() MonitorHistory {
		t.Helper()
		m.SummarizeRecentTurns()
		require.NoError(t, s.Store().archiveMonitor("local", m))
		out, err := s.MonitorHistory(t.Context(), "local", m, MonitorQuery{Provider: "p", Generation: 1, Limit: 1})
		require.NoError(t, err)
		require.Empty(t, out.PartialReasons)
		require.Len(t, out.Requests, 1)
		require.Equal(t, 3, out.Expected)
		return out
	}

	// Recent sends include the reservation; the archive only has #1 and #3.
	out := read()
	require.Equal(t, 3, m.RecentTurns[1].Sends)
	require.Equal(t, 1, out.Pending)
	require.Equal(t, 2, out.Archived)
	require.EqualValues(t, 3, out.Requests[0].ID)
	require.Equal(t, 2, out.Turns[1].Sends)

	// Simulate #1 falling out of the retained tail as #5 settles. The archive
	// must still report the off-page 429 and must not count #3 twice.
	m.Requests = m.Requests[1:]
	m.Requests[1].Status = "completed"
	m.Revision, m.Current.Pending = 6, 0
	out = read()
	require.Zero(t, out.Pending)
	require.Equal(t, 3, out.Archived)
	require.EqualValues(t, 5, out.Requests[0].ID)
	require.Equal(t, &historyguard.MonitorTurn{Sends: 2, Retries: 1, CompletedRetries: 1}, m.RecentTurns[1])
	require.Equal(t, &historyguard.MonitorTurn{
		Sends: 3, NoOutput: 1, Retries: 1, CompletedRetries: 1, Issues: 1, LastIssueID: 1, LastIssue: issue,
	}, out.Turns[1])
}

func TestMonitorReadOnlyMissingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), DefaultDBFileName)
	s, err := Attach(nil, Options{Config: Config{Path: path, ReadOnly: true}})
	require.NoError(t, err)
	t.Cleanup(s.Close)
	q := Query{}
	require.NoError(t, s.FilterMonitors(t.Context(), &q, "partial", func([]SessionRollup) error {
		t.Fatal("empty archive should not read session metadata")
		return nil
	}))
	require.True(t, q.MonitorFiltered())
	m := testMonitor(time.Now())
	out, err := s.MonitorHistory(t.Context(), "s", m, MonitorQuery{Provider: "p", Generation: 1})
	require.NoError(t, err)
	require.Contains(t, out.PartialReasons, "collection_off")
	require.Equal(t, 3, out.Expected)
	require.Zero(t, out.Archived)
	require.NoFileExists(t, path)
}

func TestMonitorHistoryLegacyAndCollectionOff(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestService(t, nil, time.Now())
	m := testMonitor(time.Now())
	q := MonitorQuery{Provider: "p", Generation: 1}
	out, err := s.MonitorHistory(ctx, "s", m, q)
	require.NoError(t, err)
	require.Contains(t, out.PartialReasons, "collection_off")
	_, err = s.Store().db.Exec(`DROP TABLE usage_monitor_attempts`)
	require.NoError(t, err)
	path := s.DBPath()
	s.Close()
	old, err := Attach(nil, Options{Config: Config{Path: path, ReadOnly: true}})
	require.NoError(t, err)
	defer old.Close()
	out, err = old.MonitorHistory(ctx, "s", m, q)
	require.NoError(t, err)
	require.Contains(t, out.PartialReasons, "legacy_archive")
	m.ArchiveID = ""
	out, err = old.MonitorHistory(ctx, "s", m, q)
	require.NoError(t, err)
	require.Contains(t, out.PartialReasons, "legacy_ledger")
}
