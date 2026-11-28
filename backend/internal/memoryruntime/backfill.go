package memoryruntime

import (
	"context"
	"fmt"
)

// LegacyBackfillOptions controls an explicit historical-session backfill.
// Apply=false is a read-only preview; Apply=true is bounded by Limit and uses
// the normal legacy extraction path, never the receipt-backed path.
type LegacyBackfillOptions struct {
	Limit int
	Apply bool
}

type LegacyBackfillResult struct {
	Limit         int      `json:"limit"`
	Apply         bool     `json:"apply"`
	Examined      int      `json:"examined"`
	Eligible      int      `json:"eligible"`
	CaptureBacked int      `json:"capture_backed"`
	Skipped       int      `json:"skipped"`
	Processed     int      `json:"processed"`
	Candidates    int      `json:"candidates"`
	Failed        int      `json:"failed"`
	Errors        []string `json:"errors,omitempty"`
}

// BackfillLegacySessions scans bounded historical sessions and, when Apply is
// true, runs the normal manual-session extraction for sessions that have no
// canonical capture receipt. It is intentionally explicit: the normal runtime
// sweep does not replay capture-less historical transcripts.
func (r *Runtime) BackfillLegacySessions(ctx context.Context, options LegacyBackfillOptions) (LegacyBackfillResult, error) {
	result := LegacyBackfillResult{Limit: options.Limit, Apply: options.Apply}
	if r == nil || r.Store == nil {
		return result, fmt.Errorf("memoryruntime: backfill store is nil")
	}
	if r.Source == nil {
		return result, fmt.Errorf("memoryruntime: backfill session source is nil")
	}
	if !r.enabled() {
		return result, nil
	}
	if result.Limit <= 0 {
		result.Limit = 20
	}
	if result.Limit > 500 {
		result.Limit = 500
	}
	sessions, err := r.Source.ListSessions(ctx, r.Config.Workspace, result.Limit)
	if err != nil {
		return result, err
	}
	for _, session := range sessions {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		result.Examined++
		captureBacked, err := r.captureBackedSession(ctx, session)
		if err != nil {
			result.Failed++
			result.Errors = append(result.Errors, session.ID+": "+safeMemoryErrorText(safeMemoryError(err)))
			continue
		}
		if captureBacked {
			result.CaptureBacked++
			continue
		}
		if ok, _ := r.eligible(ctx, session, TriggerManual); !ok {
			result.Skipped++
			continue
		}
		result.Eligible++
		if !result.Apply {
			continue
		}
		run, runErr := r.RunSession(ctx, TriggerManual, session.ID)
		result.Processed += run.Processed
		result.Candidates += run.Candidates
		result.Skipped += run.Skipped
		result.Failed += run.Failed
		if runErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, session.ID+": "+safeMemoryErrorText(safeMemoryError(runErr)))
		}
	}
	return result, nil
}
