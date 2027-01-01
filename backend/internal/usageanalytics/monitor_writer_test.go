package usageanalytics

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

type monitorFixture struct {
	testLookup
	snapshot *historyguard.SessionMonitor
}

func (f monitorFixture) ReadUsageMonitor(_ context.Context, id string) (*historyguard.SessionMonitor, error) {
	if id != "local" {
		return nil, nil
	}
	return f.snapshot, nil
}

func testMonitor(at time.Time) *historyguard.SessionMonitor {
	m := &historyguard.SessionMonitor{ArchiveID: "ledger", Revision: 6}
	m.Current.Provider, m.Current.Generation = "p", 1
	for i := range 3 {
		m.Requests = append(m.Requests, historyguard.RequestMetric{
			ID: int64(i*2 + 1), Provider: "p", Generation: 1, WindowID: i / 2,
			Status: "completed", SentAt: at.Add(time.Duration(i) * time.Second).UnixMilli(), Bytes: (i + 1) * 10,
			UsageReported: true, Input: []int{100, 900, 800}[i], Cached: []*int{new(90), new(0), nil}[i],
		})
	}
	m.Tools = []historyguard.ToolMetric{{Provider: "p", Generation: 1, RequestID: 3, Name: "read"}}
	m.Current.ModelAttempts, m.Current.ToolExecutions = 3, 1
	m.Local = m.Current.SessionTotals
	return m
}

func archiveCount(t *testing.T, s *Store, want int) {
	t.Helper()
	var count int
	require.NoError(t, s.readDB().QueryRow(`SELECT COUNT(*) FROM usage_monitor_attempts`).Scan(&count))
	require.Equal(t, want, count)
}

func TestMonitorWriterDrainRestartAndDisabled(t *testing.T) {
	now := time.Now()
	lookup := monitorFixture{snapshot: testMonitor(now)}
	s, bus := newTestService(t, lookup, now)
	path := s.DBPath()
	publishRequestFinished(bus, "local", "first", nil)
	publishRequestStarted(bus, "local", "first", "", "", 1, now, "p", "m")
	publishRequestFinished(bus, "local", "first", nil)
	publishSessionEnd(bus, "local")
	s.Close()
	s.Close()
	require.Nil(t, s.collector)
	opts := Options{Config: Config{Path: path}, Lookup: lookup}
	reopened, err := Attach(runtimeevents.NewBus(), opts)
	require.NoError(t, err)
	defer reopened.Close()
	archiveCount(t, reopened.Store(), 3)
	reopened.collector.archive.enqueue("local")
	reopened.collector.archive.close()
	archiveCount(t, reopened.Store(), 3)
	for _, readOnly := range []bool{false, true} {
		var events *runtimeevents.Bus
		if readOnly {
			events = runtimeevents.NewBus()
		}
		opts.ReadOnly = readOnly
		disabled, err := Attach(events, opts)
		require.NoError(t, err)
		require.True(t, disabled.collector == nil || disabled.collector.archive == nil)
		disabled.Close()
	}
}

func TestMonitorWriterPendingAndPruneFence(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	s, _ := newTestService(t, nil, now)
	store := s.Store()
	pending := testMonitor(now)
	pending.Requests[0].Status = "pending"
	pending.Revision--
	require.NoError(t, store.archiveMonitor("local", pending))
	archiveCount(t, store, 2)
	complete := testMonitor(now)
	require.NoError(t, store.archiveMonitor("local", complete))
	require.NoError(t, store.archiveMonitor("local", pending))
	archiveCount(t, store, 3)
	require.NoError(t, store.archiveMonitor("other", pending))
	stats, err := store.PruneDetailBefore(context.Background(), PruneOptions{Cutoff: now.Add(2 * time.Second), BatchSize: 1})
	require.NoError(t, err)
	require.EqualValues(t, 3, stats.MonitorAttempts)
	for _, id := range []string{"local", "other"} {
		require.NoError(t, store.archiveMonitor(id, complete))
	}
	archiveCount(t, store, 2)
}
