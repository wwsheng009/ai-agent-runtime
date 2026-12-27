package memoryruntime

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

// Nil means unavailable, not an empty outbox. Reporting never publishes raw
// identities, errors or transcripts. The session and project reads are separate
// snapshots; a committed job awaiting acknowledgement is NOT a missing job.
type CaptureBacklog struct {
	Window            string         `json:"window"`
	Limit             int            `json:"limit"`
	Complete          bool           `json:"complete"`
	OutcomesAvailable bool           `json:"outcomes_available"`
	Scanned           int            `json:"scanned"`
	ByState           map[string]int `json:"by_state"`
	DeferredReasons   map[string]int `json:"deferred_reasons"`
	Excluded          int            `json:"policy_excluded"`
	Review            int            `json:"manual_review"`
	Due               int            `json:"due"`
	Waiting           int            `json:"not_due"`
	NoJob             int            `json:"no_job"`
	DeferredNoJob     int            `json:"deferred_no_job"`
	AckPending        int            `json:"ack_pending"`
	OldestSeconds     int64          `json:"oldest_wait_seconds"`
	LatencyP95MS      *int64         `json:"materialization_p95_ms,omitempty"`
	Failed            int            `json:"failed"`
	ZeroCandidates    int            `json:"zero_candidates"`
	WithCandidates    int            `json:"with_candidates"`
	MissingOutput     int            `json:"missing_output"`
}

func deferCategory(reason string) string {
	switch reason {
	case "capture_workspace_mismatch", "capture_workspace_missing", "capture_subagent", "capture_ephemeral", "capture_rollout_age", "capture_session_mode_disabled", "capture_session_mode_polluted", "session_mode_error", "canonical_review":
		return reason
	}
	if strings.HasPrefix(reason, "canonical validation:") {
		return "canonical_validation"
	}
	return "other"
}

func (r *Runtime) captureBacklog(ctx context.Context, store *memorystore.Store, limit int) *CaptureBacklog {
	source, ok := r.Source.(chat.CaptureRouteStore)
	if !ok || !r.captureStoreMatches() {
		return nil
	}
	now := r.now()
	rows, err := source.ListRoutedCaptures(ctx, chat.CaptureRouteQuery{Workspace: r.Config.Workspace, Diagnostics: true, Limit: limit + 1})
	if err != nil {
		return nil
	}
	b := &CaptureBacklog{Window: "pending_oldest_then_materialized_newest", Limit: limit, Complete: len(rows) <= limit, ByState: map[string]int{}, DeferredReasons: map[string]int{}}
	if !b.Complete {
		rows = rows[:limit]
	}
	keys := make([]memorystore.CaptureDiagnosticKey, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, memorystore.CaptureDiagnosticKey{ID: row.ID, Session: row.SessionID, Generation: row.SessionGeneration})
	}
	outcomes, err := store.CaptureOutcomes(ctx, keys)
	b.OutcomesAvailable = err == nil
	var latencies []time.Duration
	for _, row := range rows {
		b.Scanned++
		switch row.State {
		case "captured", "materializing", "deferred", "materialized":
			b.ByState[row.State]++
		default:
			b.ByState["other"]++
			continue
		}
		if row.State == "deferred" {
			b.DeferredReasons[deferCategory(row.LastError)]++
		}
		if !b.OutcomesAvailable {
			continue // session policy and Job correlation are unknown
		}
		out := outcomes[row.ID]
		if row.State != "materialized" {
			switch {
			case row.Ephemeral, row.Subagent && !r.Config.IncludeSubagents,
				!row.ActivityAt.IsZero() && r.Config.MaxRolloutAge > 0 && now.Sub(row.ActivityAt) > r.Config.MaxRolloutAge,
				out.Mode == memorystore.SessionModeDisabled, out.Mode == memorystore.SessionModePolluted:
				b.Excluded++
				continue
			case row.LastError == "canonical_review":
				b.Review++
				continue
			case row.RetryAt.After(now):
				b.Waiting++
			default:
				b.Due++
			}
			if age := int64(now.Sub(row.CreatedAt).Seconds()); !row.CreatedAt.IsZero() && age > b.OldestSeconds {
				b.OldestSeconds = age
			}
			if out.Status == "" {
				b.NoJob++
				if row.State == "deferred" {
					b.DeferredNoJob++
				}
			} else {
				b.AckPending++
			}
		} else if !row.CreatedAt.IsZero() && !row.MaterializedAt.Before(row.CreatedAt) {
			latencies = append(latencies, row.MaterializedAt.Sub(row.CreatedAt))
		}
		switch out.Status {
		case "failed", "dead_letter":
			b.Failed++
		case "succeeded":
			switch {
			case !out.CandidateCount.Valid:
				b.MissingOutput++
			case out.CandidateCount.Int64 == 0:
				b.ZeroCandidates++
			default:
				b.WithCandidates++
			}
		}
	}
	if n := len(latencies); n > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		ms := latencies[(95*n-1)/100].Milliseconds()
		b.LatencyP95MS = &ms
	}
	return b
}
