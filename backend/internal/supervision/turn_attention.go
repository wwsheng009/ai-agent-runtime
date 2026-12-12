package supervision

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

const (
	TurnAttentionUnknown        = "obligation_state_unavailable"
	TurnAttentionReadError      = "obligation_read_failed"
	TurnAttentionResults        = "results_delivery_exhausted"
	TurnAttentionDecisionWindow = "decision_window_expired"
	TurnAttentionStalled        = "obligation_progress_stalled"
	// This is a parent decision check, not a child execution deadline. Even
	// legacy/misprojected "running" rows without a deadline must not park a
	// parent silently forever. A long task may continue after this check.
	TurnAttentionProgressWindow = 5 * time.Minute
)

func turnAttentionReason(record *subagentbatch.TurnSuspension, views []subagentbatch.ObligationView, now time.Time) string {
	for _, view := range views {
		if view.State == subagentbatch.ObligationUnknown {
			return TurnAttentionUnknown
		}
	}
	if record != nil && !record.DecisionWindowUntil.IsZero() &&
		!now.Before(record.DecisionWindowUntil) &&
		!subagentbatch.VerdictFromObligationViews(views).AllTerminal(true) {
		return TurnAttentionDecisionWindow
	}
	if record != nil {
		for _, view := range views {
			if turnAttentionProgressStalled(record, view, now) {
				return TurnAttentionStalled
			}
		}
	}
	return ""
}

func turnAttentionProgressAt(record *subagentbatch.TurnSuspension, view subagentbatch.ObligationView) time.Time {
	if !view.LastProgressAt.IsZero() {
		return view.LastProgressAt
	}
	return record.ParkedAt
}

func turnAttentionProgressStalled(record *subagentbatch.TurnSuspension, view subagentbatch.ObligationView, now time.Time) bool {
	if view.Terminal {
		return false
	}
	progress := turnAttentionProgressAt(record, view)
	if progress.After(now) {
		// A corrupt/clock-skewed source timestamp must not postpone a parent
		// check forever. Fall back to the durable start of this park episode.
		progress = record.ParkedAt
	}
	return progress.IsZero() || progress.After(now) || now.Sub(progress) >= TurnAttentionProgressWindow
}

// One unchanged fault is delivered once per cohort, not once per sweep/epoch.
// Reparking alone is not new progress and must not create an infinite wake loop.
func turnAttentionKey(record *subagentbatch.TurnSuspension, views []subagentbatch.ObligationView, reason string, now time.Time) string {
	ids := append([]string(nil), record.RequiredObligationIDs()...)
	// A new failure subset or a newly terminal sibling is actionable progress.
	// Do not hash timestamps/error messages: heartbeats and volatile diagnostics
	// must not turn an unchanged fault into an unbounded wake source.
	for _, view := range views {
		ids = append(ids, view.ID+":"+string(view.State)+":"+view.ErrorClass)
		if reason == TurnAttentionStalled && turnAttentionProgressStalled(record, view, now) {
			// New observed progress starts a new stall episode. An unchanged
			// timestamp deduplicates across sweeps/restarts; wall time does not
			// participate in the key.
			progress := turnAttentionProgressAt(record, view)
			if progress.After(now) {
				progress = record.ParkedAt
			}
			ids = append(ids, view.ID+":progress:"+progress.UTC().Format(time.RFC3339Nano))
		}
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(record.EpisodeID + "\x00" + strings.Join(ids, "\x00")))
	return fmt.Sprintf("$attention:%s:%x", reason, sum[:12])
}

func (s *TurnResumeService) deliverTurnAttention(ctx context.Context, record *subagentbatch.TurnSuspension, views []subagentbatch.ObligationView, reason string) (NudgeResult, error) {
	result := NudgeResult{Found: true, Attention: true}
	key := turnAttentionKey(record, views, reason, time.Now().UTC())
	store, ok := s.Host.Batches.(subagentbatch.TurnAttentionStore)
	if !ok {
		return result, fmt.Errorf("turn attention store is unavailable")
	}
	reported, err := store.HasTurnAttention(ctx, record, key)
	if err != nil {
		return result, err
	}
	if reported {
		if record.Status == subagentbatch.TurnStatusParked {
			_, err := store.RequireTurnAttention(ctx, record, time.Now().UTC())
			return result, err
		}
		return result, nil
	}
	if s.Host.InjectResume == nil {
		return result, fmt.Errorf("turn attention requires a resume injector: %s", reason)
	}
	if s.Host.Runnable != nil && !s.Host.Runnable(ctx, resumeRootScopeID(record, s.Host.RootScopeID), record.SessionID, "") {
		result.Deferred = true
		if s.Host.DeferSettlement != nil {
			s.Host.DeferSettlement(ctx, record)
		}
		return result, nil
	}
	now := time.Now().UTC()
	owner := "attention:" + now.Format(time.RFC3339Nano)
	claimed, won, err := store.ClaimTurnAttention(ctx, record, key, owner, now, now.Add(subagentbatch.TurnResumeLeaseWindow))
	if err != nil || !won {
		return result, err
	}
	result.Armed = true
	injectErr := s.Host.InjectResume(ctx, ResumeDelivery{
		Record: claimed, Views: views, Verdict: subagentbatch.VerdictFromObligationViews(views),
		Attention: reason,
	})
	if injectErr != nil {
		if _, accepted := AcceptedDelivery(injectErr); !accepted {
			state, ok := s.Host.Batches.(subagentbatch.TurnStateStore)
			if !ok {
				return result, injectErr
			}
			_, releaseErr := state.ReleaseTurnLease(ctx, record.SessionID, record.TurnID, owner, time.Now().UTC())
			return result, errors.Join(injectErr, releaseErr)
		}
	}
	result.Injected = true
	marked, markErr := store.AcceptTurnAttention(ctx, claimed, key, time.Now().UTC())
	if markErr == nil && !marked {
		markErr = fmt.Errorf("turn attention accepted but receipt lost its claim")
	}
	return result, errors.Join(injectErr, markErr)
}

func attentionCompletion(record *subagentbatch.TurnSuspension) subagentbatch.TurnCompletion {
	return subagentbatch.TurnCompletion{
		Status: subagentbatch.TurnStatusNeedsAttention, ResultsConsumed: record.ResultsConsumed,
		Epoch: record.Epoch, Attempt: record.Attempt, RetryExhausted: record.ResultsRetryExhausted(),
	}
}
