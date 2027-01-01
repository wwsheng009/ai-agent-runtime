package usageanalytics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

func TestMonitorFilterBeforePaginationAndCacheIsolation(t *testing.T) {
	now := time.Now().UTC()
	s, bus := newTestService(t, nil, now)
	for i, id := range []string{"a", "b", "c", "d"} {
		publishRequestStarted(bus, id, "req-"+id, id, id, 1, now.Add(time.Duration(i)*time.Second), "provider", "model")
		publishRequestFinished(bus, id, "req-"+id, usagePayload(10, 1, 11, 0))
	}
	base := Query{Provider: "provider", Limit: 1, Offset: 1}
	for range 3 {
		list, err := s.ListSessions(base)
		require.NoError(t, err)
		require.Equal(t, 4, list.Total)
		require.Nil(t, list.Sessions[0].Budget)
		list.Sessions[0].Budget = &SessionBudgetSummary{Revision: 42}
	}
	for _, tc := range []struct {
		filter string
		count  int
		id     string
	}{
		{"missing_pairs", 1, "a"}, {"near_limit", 2, "a"}, {"unmet", 2, "a"}, {"partial", 2, "b"},
	} {
		q := base
		q.Offset = tc.count - 1
		batches := 0
		err := s.FilterMonitors(t.Context(), &q, tc.filter, func(rows []SessionRollup) error {
			batches++
			require.Len(t, rows, 4)
			for i := range rows {
				switch rows[i].SessionID {
				case "a":
					rows[i].Budget = &SessionBudgetSummary{MissingPairs: true, Requirements: "unmet", Calls: &historyguard.Allowance{Limit: 95, UntilHandoff: 0}}
				case "b":
					rows[i].Budget = &SessionBudgetSummary{Partial: true, PendingPairs: new(2), Requirements: "unmet"}
				case "c":
					rows[i].Budget = &SessionBudgetSummary{Requirements: "met", Turns: &historyguard.Allowance{Limit: 80, UntilHandoff: 0}}
				}
			}
			return nil
		})
		require.NoError(t, err)
		list, err := s.ListSessions(q)
		require.NoError(t, err)
		require.Equal(t, tc.count, list.Total, tc.filter)
		require.Len(t, list.Sessions, 1)
		require.Equal(t, tc.id, list.Sessions[0].SessionID)
		require.NotNil(t, list.Sessions[0].Budget)
		summary, err := s.Summarize(q)
		require.NoError(t, err)
		require.Equal(t, tc.count, summary.Totals.Sessions)
		require.Equal(t, 1, batches)
	}
}
