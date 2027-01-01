//go:build live_budget

package llm_test

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

type inventoryLookup struct{ store chat.SessionStorage }

func (inventoryLookup) SessionMeta(string) (usageanalytics.SessionMeta, bool) {
	return usageanalytics.SessionMeta{}, false
}

func (l inventoryLookup) ReadUsageMonitor(ctx context.Context, id string) (*historyguard.SessionMonitor, error) {
	return chat.ReadLocalMonitor(ctx, l.store, id)
}

// Log before assertions so even a failed submission accounts for forwarded
// requests. Only numeric ledger references are used, never thread or call IDs.
func (w *wireAudit) logNew(t *testing.T, m *historyguard.SessionMonitor, start int) {
	t.Helper()
	rows := make(map[int64]historyguard.RequestMetric)
	if m != nil {
		for _, r := range m.Requests {
			rows[r.ID] = r
		}
	}
	for i := start; i < len(w.sends); i++ {
		s := w.sends[i]
		line := fmt.Sprintf("wire=%d id=%d http=%d lite=%t bytes=%d", i+1, s.id, s.status, s.lite, s.bytes)
		r, ok := rows[s.id]
		if !ok {
			t.Logf("%s ledger=missing", line)
			continue
		}
		usage, cached, checks := "unreported", "unreported", "unavailable"
		if r.UsageReported {
			usage = fmt.Sprintf("%d/%d", r.Input, r.Output)
		}
		if r.Cached != nil {
			cached = strconv.Itoa(*r.Cached)
		}
		if a := r.Requirements; a != nil {
			var parts []string
			for _, c := range a.Checks {
				parts = append(parts, fmt.Sprintf("%s=%d/%d:%s", c.Name, c.Actual, c.Minimum, c.Status))
			}
			checks = fmt.Sprintf("%d/%d:%s %s", a.Passed, len(parts), a.Status, strings.Join(parts, " "))
		}
		t.Logf("%s gen=%d window=%d turn=%d status=%s retry=%t ms=%d in/out=%s cached=%s checks=%s",
			line, r.Generation, r.WindowID, r.TurnRef, r.Status, r.Retry, r.DurationMS, usage, cached, checks)
	}
	if m != nil && len(m.Requests) > 0 {
		ref := m.Requests[len(m.Requests)-1].TurnRef
		t.Logf("pending=%d turn=%d summary=%+v", m.Current.Pending, ref, m.RecentTurns[ref])
	} else {
		t.Logf("forwarded=%d ledger=missing", len(w.sends))
	}
}

func (w *wireAudit) check(t *testing.T, m *historyguard.SessionMonitor) {
	t.Helper()
	var total int64
	for i, s := range w.sends {
		r := m.Requests[i]
		require.Equal(t, s.id, r.ID)
		require.Equal(t, http.StatusOK, s.status)
		require.Equal(t, "completed", r.Status)
		require.Equal(t, "http", r.Transport)
		require.Equal(t, s.bytes, r.Bytes)
		require.Equal(t, s.bytes, r.FullBytes)
		require.False(t, r.Retry || r.Prewarm || r.Compact)
		require.Zero(t, r.RetryOf)
		require.NotNil(t, r.Requirements)
		require.Len(t, r.Requirements.Checks, 5)
		ref, count := s.id, 1
		if i < 2 {
			ref, count = w.sends[0].id, 2
		}
		require.Equal(t, ref, r.TurnRef)
		require.Equal(t, &historyguard.MonitorTurn{Sends: count}, m.RecentTurns[ref])
		total += int64(s.bytes)
	}
	require.Len(t, m.RecentTurns, len(w.sends)-1)
	require.Equal(t, total, m.Local.PayloadBytes)
	require.Len(t, m.Tools, 1)
	tool := m.Tools[0]
	require.Equal(t, w.sends[1].id, tool.RequestID)
	require.Equal(t, "get_stock", tool.Name)
	require.False(t, tool.Failed)
	if len(w.sends) == 2 {
		t.Logf("tool=get_stock returned_on=%d ms=%d bytes=%d", tool.RequestID, tool.DurationMS, tool.Bytes)
	}
}

func checkInventoryArchive(t *testing.T, path, id string, m *historyguard.SessionMonitor) {
	t.Helper()
	reader, err := usageanalytics.Attach(nil, usageanalytics.Options{
		Config: usageanalytics.Config{Path: path, ReadOnly: true},
	})
	require.NoError(t, err)
	defer reader.Close()

	// In this scenario each generation has exactly one window. The first
	// turn spans two pages; only the return page should have a tool receipt.
	require.Greater(t, m.Requests[3].WindowID, m.Requests[2].WindowID)
	start := 0
	for _, gen := range []historyguard.UpstreamSessionProgress{m.Rotations[0], m.Current} {
		q := usageanalytics.MonitorQuery{Provider: gen.Provider, Generation: gen.Generation, Limit: 1}
		rows := m.Requests[start : start+gen.ModelAttempts]
		start += len(rows)
		window := usageanalytics.MonitorWindow{
			WindowID: rows[0].WindowID, Attempts: len(rows), Eligible: len(rows), Tools: gen.ToolExecutions,
			PayloadBytes: gen.PayloadBytes, CacheReports: gen.CacheReports,
			ReportedInput: int64(gen.ReportedInput), CacheRead: int64(gen.CacheRead),
		}
		var input, output int
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			h, err := reader.MonitorHistory(t.Context(), id, m, q)
			if err != nil {
				t.Fatalf("archive read failed for attempt %d (%T)", r.ID, err)
			}
			require.Empty(t, h.PartialReasons)
			require.Zero(t, h.Pending)
			require.Equal(t, len(rows), h.Archived)
			require.Equal(t, gen.ToolExecutions, h.ArchivedTools)
			require.Equal(t, []usageanalytics.MonitorWindow{window}, h.Windows)
			require.Equal(t, []historyguard.RequestMetric{r}, h.Requests)
			require.Equal(t, historyguard.MonitorTurns{r.TurnRef: m.RecentTurns[r.TurnRef]}, h.Turns)
			if m.Tools[0].RequestID == r.ID {
				require.Equal(t, m.Tools, h.Tools)
			} else {
				require.Empty(t, h.Tools)
			}
			if i > 0 {
				require.Equal(t, r.ID, h.NextBefore)
			} else {
				require.Zero(t, h.NextBefore)
			}
			q.Before = h.NextBefore
			input += r.Input
			output += r.Output
		}
		require.Equal(t, gen.InputTokens, input)
		require.Equal(t, gen.OutputTokens, output)
		t.Logf("archive gen=%d pages=%d gaps=0 in/out=%d/%d window=%+v", gen.Generation, len(rows), input, output, window)
	}

	// This fixture is serial and retry-free: one analytics step per send,
	// ordered by start time. Only the step distinguishes estimates from usage
	// reported by the provider; cache presence comes from the request ledger.
	detail, err := reader.Store().SessionUsage(id)
	if err != nil {
		t.Fatalf("usage detail unavailable (%T)", err)
	}
	require.Len(t, detail.Steps, len(m.Requests))
	var sources []string
	for i, step := range detail.Steps {
		r := m.Requests[i]
		require.True(t, step.Success)
		require.Equal(t, r.Input, step.PromptTokens)
		require.Equal(t, r.Output, step.CompletionTokens)
		if r.Cached != nil {
			require.Equal(t, *r.Cached, step.CacheReadTokens)
		}
		source := step.UsageSource
		if source != "local_estimate" && source != "provider_reported" {
			source = "unknown"
		}
		sources = append(sources, fmt.Sprintf("#%d:%s", r.ID, source))
	}
	t.Logf("usage sources=%s", strings.Join(sources, " "))
}
