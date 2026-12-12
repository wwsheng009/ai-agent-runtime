package supervision

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TurnResumeHost supplies the host-specific I/O for one resume decision. It is
// the same shape the reconcile/sweep path already used; Nudge is the only
// decision point that reads the obligation verdict.
type TurnResumeHost struct {
	Batches   subagentbatch.BatchStore
	Resolvers subagentbatch.ObligationResolvers
	// RootScopeID optionally overrides the record's own root scope.
	RootScopeID string
	// Observe is a read-only projection hook. It must never settle the turn.
	Observe func(*subagentbatch.TurnSuspension)
	// Drain asks the host to deliver the settlement wake just armed.
	Drain func(rootScopeID, sessionID string)
	// PartialReport optionally delivers a progress-only resume when the turn is
	// not fully terminal.
	PartialReport func(ctx context.Context, report PartialReport) error
	// PartialReportConfig configures the partial delta gate.
	PartialReportConfig PartialReportConfig
	// InjectResume optionally delivers the same-turn resume directly, without
	// a durable wake row. When set it replaces arm+drain for settlement and the
	// PartialReport sink for progress reports.
	InjectResume ResumeInjector
	// Runnable gates every settlement/progress delivery mode: a busy parent
	// keeps the turn parked and the runnable transition nudges it. Nil means
	// runnable. A partial-report sink may itself submit a parent resume.
	Runnable func(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) bool
	// DeferSettlement asks the host to re-check this parked turn shortly. It is
	// called when a settlement resume was skipped because the parent was busy.
	// The turn-end edge is the only automatic nudge a parked turn gets, and it
	// fires before the actor publishes "idle", so without a bounded re-check
	// the skipped nudge is simply lost. Hosts must cap the retries; nil keeps
	// the historical drop-on-busy behavior.
	DeferSettlement func(ctx context.Context, record *subagentbatch.TurnSuspension)
}

// ResumeDelivery is one direct same-turn delivery request.
type ResumeDelivery struct {
	Record  *subagentbatch.TurnSuspension
	Views   []subagentbatch.ObligationView
	Verdict subagentbatch.TurnJoinVerdict
	Partial bool
	Delta   []subagentbatch.ObligationView
	// Attention resumes decision-making without proving a successful join or
	// consuming child results.
	Attention string
}

// ResumeInjector delivers one resume into the parked parent turn. A nil error
// or AcceptedDeliveryError means the prompt was durably accepted; an error
// after acceptance must not release the lease and submit the same prompt again.
type ResumeInjector func(ctx context.Context, delivery ResumeDelivery) error

// NudgeResult reports what one Nudge actually did.
type NudgeResult struct {
	Found    bool
	Settled  bool
	Partial  bool
	Armed    bool
	Injected bool
	// Deferred reports that the settlement was ready but the parent was busy,
	// so the host was asked to re-check later.
	Deferred bool
	// AttemptRecorded reports that this delivery spent one automatic-resume
	// attempt of the bounded budget.
	AttemptRecorded bool
	Attention       bool
}

// TurnResumeService is the single resume entry point for a parked turn:
//
//	not found            -> no-op
//	all obligations done -> arm wake_ready and drain the settlement wake
//	some still running   -> deliver one bounded partial report (if a sink exists)
//	fault/stall/exhausted -> deliver a deduplicated decision-only attention resume
//
// It never clears the suspension and never decides that the parent work is
// complete; settlement still requires the parent run-end path.
type TurnResumeService struct {
	Host TurnResumeHost
}

func partialReportConfigOrDefault(cfg PartialReportConfig) PartialReportConfig {
	if cfg.Debounce == 0 && cfg.MinGap == 0 && cfg.MaxPerEpoch == 0 && cfg.FallbackInterval == 0 {
		return DefaultPartialReportConfig()
	}
	return cfg
}

// NudgeParentParked nudges every parked turn of a parent and reports whether any
// resume was actually delivered (settlement injection or progress report). It is
// the notification-retry entry: a busy parent leaves the notice undelivered for
// the next scan.
func NudgeParentParked(ctx context.Context, host TurnResumeHost, sessionID string) (bool, error) {
	if host.Batches == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, nil
	}
	records, err := host.Batches.ListTurnSuspensions(ctx, sessionID)
	if err != nil {
		return false, err
	}
	service := TurnResumeService{Host: host}
	delivered := false
	for _, record := range records {
		if record == nil {
			continue
		}
		result, nudgeErr := service.NudgeRecord(ctx, record)
		if result.Injected || result.Partial {
			delivered = true
		}
		if nudgeErr != nil {
			return delivered, nudgeErr
		}
	}
	return delivered, nil
}

// NudgeSession nudges every parked turn of one parent session. It is the
// session-level entry shared by the terminal projector and the periodic sweep.
func NudgeSession(ctx context.Context, host TurnResumeHost, sessionID string) (int, error) {
	if host.Batches == nil {
		return 0, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0, nil
	}
	records, err := host.Batches.ListTurnSuspensions(ctx, sessionID)
	if err != nil {
		return 0, err
	}
	service := TurnResumeService{Host: host}
	nudged := 0
	for _, record := range records {
		if record == nil {
			continue
		}
		result, nudgeErr := service.NudgeRecord(ctx, record)
		if nudgeErr != nil {
			return nudged, nudgeErr
		}
		if result.Armed {
			nudged++
		}
	}
	return nudged, nil
}

// Nudge loads the aggregate row and resumes it.
func (s *TurnResumeService) Nudge(ctx context.Context, sessionID, turnID string) (NudgeResult, error) {
	var result NudgeResult
	if s == nil || s.Host.Batches == nil {
		return result, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return result, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	record, found, err := s.Host.Batches.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil || !found || record == nil {
		return result, err
	}
	return s.NudgeRecord(ctx, record)
}

// RecoverExpired releases expired leases and immediately nudges each turn so
// the next run can re-lease it.
func (s *TurnResumeService) RecoverExpired(ctx context.Context, before time.Time, limit int) (int, error) {
	if s == nil || s.Host.Batches == nil {
		return 0, nil
	}
	store, ok := s.Host.Batches.(subagentbatch.TurnStateStore)
	if !ok {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := store.ListExpiredLeases(ctx, before, limit)
	if err != nil {
		return 0, err
	}
	recovered := 0
	for _, row := range rows {
		if row == nil || strings.TrimSpace(row.LeaseOwner) == "" {
			continue
		}
		released, releaseErr := store.ReleaseTurnLease(ctx, row.SessionID, row.TurnID, row.LeaseOwner, time.Now().UTC())
		if releaseErr != nil {
			return recovered, releaseErr
		}
		if !released {
			continue
		}
		recovered++
		if _, nudgeErr := s.Nudge(ctx, row.SessionID, row.TurnID); nudgeErr != nil {
			return recovered, nudgeErr
		}
	}
	return recovered, nil
}

// NudgeRecord resumes one already-loaded aggregate row.
func resumeRootScopeID(record *subagentbatch.TurnSuspension, override string) string {
	if root := strings.TrimSpace(override); root != "" {
		return root
	}
	if record == nil {
		return ""
	}
	if root := strings.TrimSpace(record.RootScopeID); root != "" {
		return root
	}
	return strings.TrimSpace(record.SessionID)
}

func (s *TurnResumeService) NudgeRecord(ctx context.Context, record *subagentbatch.TurnSuspension) (NudgeResult, error) {
	var result NudgeResult
	if s == nil || record == nil || s.Host.Batches == nil {
		return result, nil
	}
	result.Found = true
	if ctx == nil {
		ctx = context.Background()
	}
	if s.Host.Observe != nil {
		s.Host.Observe(record)
	}
	// Only an idle open turn may be leased; delivering/running/done rows already
	// have an owner (or a prior delivery) and must not be nudged again.
	if record.Status != "" && record.Status != subagentbatch.TurnStatusParked &&
		record.Status != subagentbatch.TurnStatusNeedsAttention {
		return result, nil
	}
	views, err := subagentbatch.JoinObligationViews(ctx, s.Host.Batches, record, s.Host.Resolvers)
	if err != nil {
		result, attentionErr := s.deliverTurnAttention(ctx, record, views, TurnAttentionReadError)
		return result, errors.Join(err, attentionErr)
	}
	if record.ResultsRetryExhausted() {
		return s.deliverTurnAttention(ctx, record, views, TurnAttentionResults)
	}
	if reason := turnAttentionReason(record, views, time.Now().UTC()); reason != "" {
		return s.deliverTurnAttention(ctx, record, views, reason)
	}
	verdict := subagentbatch.VerdictFromObligationViews(views)
	if !verdict.AllTerminal(true) {
		// The legacy sink can enter the same parent actor as InjectResume.
		// Never fall back to it when the parent is busy: this nudge may be
		// running inside a parent tool that already holds the actor turn gate.
		if s.Host.Runnable != nil && !s.Host.Runnable(ctx, resumeRootScopeID(record, s.Host.RootScopeID), record.SessionID, "") {
			return result, nil
		}
		if s.Host.InjectResume != nil {
			delta := subagentbatch.NewlyTerminalObligations(views, record.ReportedObligationIDs)
			if len(delta) == 0 {
				return result, nil
			}
			// The injected path is the production path, so it must apply the same
			// documented cadence as the sink path: failures immediate, successful
			// deltas debounced/coalesced, bounded per epoch.
			if due, _ := subagentbatch.PartialReportDue(record, delta, time.Now().UTC(), partialReportConfigOrDefault(s.Host.PartialReportConfig)); !due {
				return result, nil
			}
			injectErr := s.Host.InjectResume(ctx, ResumeDelivery{
				Record: record, Views: views, Verdict: verdict, Partial: true, Delta: delta,
			})
			if injectErr != nil {
				if _, accepted := AcceptedDelivery(injectErr); !accepted {
					return result, injectErr
				}
			}
			result.Injected = true
			stateStore, ok := s.Host.Batches.(subagentbatch.TurnStateStore)
			if !ok {
				return result, injectErr
			}
			ids := make([]string, 0, len(delta))
			for _, view := range delta {
				ids = append(ids, view.ID)
			}
			written, markErr := stateStore.MarkPartialReportDelivered(ctx, record.SessionID, record.TurnID, record.Version, ids, time.Now().UTC())
			result.Partial = written
			return result, errors.Join(injectErr, markErr)
		}
		if s.Host.PartialReport == nil {
			return result, nil
		}
		cfg := partialReportConfigOrDefault(s.Host.PartialReportConfig)

		delivered, reportErr := ReportParkedTurn(
			ctx, s.Host.Batches, record, s.Host.Resolvers,
			time.Now().UTC(), cfg, s.Host.PartialReport,
		)
		if reportErr != nil {
			return result, reportErr
		}
		result.Partial = delivered
		return result, nil
	}

	store, _ := s.Host.Batches.(subagentbatch.TurnStateStore)
	now := time.Now().UTC()
	parentRunnable := s.Host.Runnable == nil || s.Host.Runnable(ctx, resumeRootScopeID(record, s.Host.RootScopeID), record.SessionID, "")
	if store == nil {
		result.Settled = true
		return result, nil
	}
	// A busy parent leaves the turn parked; the next runnable transition nudges it.
	// The gate applies to every delivery mode: a no-injector host still leases and
	// marks the turn running before draining, so it must not bypass this check.
	if !parentRunnable {
		// Actor ownership may already be released while the foreground host
		// gate or session lease still blocks admission. A run-end event is not
		// an admission barrier. Register a bounded host-side re-check rather
		// than relying on another user turn or the next periodic sweep.
		result.Deferred = true
		if s.Host.DeferSettlement != nil {
			s.Host.DeferSettlement(ctx, record)
		}
		return result, nil
	}
	result.Settled = true
	owner := "resume:" + now.Format(time.RFC3339Nano)
	leased, won, leaseErr := store.TryLeaseTurn(
		ctx, record.SessionID, record.TurnID, owner, record.Version,
		now, now.Add(subagentbatch.TurnResumeLeaseWindow),
	)
	if leaseErr != nil {
		return result, leaseErr
	}
	if !won {
		return result, nil
	}
	result.Armed = true
	var acceptedErr error
	if s.Host.InjectResume != nil {
		injectErr := s.Host.InjectResume(ctx, ResumeDelivery{
			Record: leased, Views: views, Verdict: verdict, Partial: false,
		})
		if injectErr != nil {
			if _, accepted := AcceptedDelivery(injectErr); !accepted {
				// A failed submission is not a delivered resume. Keep it
				// retryable without spending the result-consumption budget.
				_, releaseErr := store.ReleaseTurnLease(ctx, record.SessionID, record.TurnID, owner, time.Now().UTC())
				return result, errors.Join(injectErr, releaseErr)
			}
			acceptedErr = injectErr
		}
		result.Injected = true
	}
	// Only direct injection has a durable acceptance receipt. Merely arming
	// the legacy drain path does not prove delivery and must not spend budget.
	var recordErr error
	if result.Injected {
		if deliveryStore, ok := s.Host.Batches.(subagentbatch.TurnResumeDeliveryStore); ok && deliveryStore != nil {
			result.AttemptRecorded, recordErr = deliveryStore.RecordTurnResumeDelivery(
				ctx, leased,
				subagentbatch.MaxUnconsumedSettlementRetries, time.Now().UTC(),
			)
		}
	}
	// Even a failed post-acceptance marker must leave the delivery owned. A
	// second nudge may not turn a bookkeeping failure into a duplicate prompt.
	if _, err := store.MarkTurnRunning(ctx, record.SessionID, record.TurnID, owner, time.Now().UTC()); err != nil {
		return result, errors.Join(acceptedErr, recordErr, err)
	}
	if acceptedErr != nil || recordErr != nil {
		return result, errors.Join(acceptedErr, recordErr)
	}
	if s.Host.InjectResume == nil && s.Host.Drain != nil {
		rootScopeID := strings.TrimSpace(s.Host.RootScopeID)
		if rootScopeID == "" {
			rootScopeID = strings.TrimSpace(record.RootScopeID)
		}
		if rootScopeID == "" {
			rootScopeID = record.SessionID
		}
		s.Host.Drain(rootScopeID, record.SessionID)
	}
	return result, nil
}

// Complete applies the single terminal decision. A strict-ready turn is done
// when it has no result-bearing obligation (trivially consumed) or its results
// are consumed. An unconsumed result-bearing segment is reparked with epoch+1;
// at the ceiling it requires an explicit decision; Nudge/Sweep deliver one
// bounded attention resume rather than silently abandoning it.
//
// The bounded retry budget is spent by NudgeRecord when a settlement resume is
// actually delivered (TurnResumeDeliveryStore), never here: a run end proves
// only that a turn ended, not that the parent was ever offered the child
// results. Stores without a delivery receipt capability do not infer one from
// run end either.
func (s *TurnResumeService) Complete(ctx context.Context, sessionID, turnID string, expectedEpoch int) (subagentbatch.TurnCompletion, error) {
	var completion subagentbatch.TurnCompletion
	if s == nil || s.Host.Batches == nil {
		return completion, nil
	}
	store, ok := s.Host.Batches.(subagentbatch.TurnStateStore)
	if !ok {
		return completion, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return completion, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	record, found, err := store.GetTurn(ctx, sessionID, turnID)
	if err != nil || !found || record == nil {
		return completion, err
	}
	if record.Epoch != expectedEpoch {
		return completion, nil
	}
	views, err := subagentbatch.JoinObligationViews(ctx, s.Host.Batches, record, s.Host.Resolvers)
	if err != nil {
		if attention, ok := s.Host.Batches.(subagentbatch.TurnAttentionStore); ok {
			matched, attentionErr := attention.RequireTurnAttention(ctx, record, time.Now().UTC())
			if matched || record.Status == subagentbatch.TurnStatusNeedsAttention {
				completion = attentionCompletion(record)
			}
			return completion, errors.Join(err, attentionErr)
		}
		return completion, err
	}
	verdict := subagentbatch.VerdictFromObligationViews(views)
	ready := verdict.AllTerminal(true)
	trivialResults := !record.HasChildResults()
	if ready && (trivialResults || record.ResultsConsumed) {
		// A turn whose obligations cannot produce child results has nothing to
		// consume; persist that decision here instead of making callers guess.
		if trivialResults && !record.ResultsConsumed {
			if _, err := store.MarkResultsConsumed(ctx, sessionID, turnID, int64(expectedEpoch), time.Now().UTC()); err != nil {
				return completion, err
			}
		}
		completion, err = store.CompleteTurn(ctx, sessionID, turnID, int64(expectedEpoch), true, time.Now().UTC())
		return completion, err
	}
	// The durable retry budget is spent only for result-bearing obligations
	// whose packet has not been consumed. It is bounded and never resets the
	// attempt counter, so a missing consumer cannot loop forever.
	if record.ResultsRetryExhausted() || turnAttentionReason(record, views, time.Now().UTC()) != "" {
		if attention, ok := s.Host.Batches.(subagentbatch.TurnAttentionStore); ok {
			matched, attentionErr := attention.RequireTurnAttention(ctx, record, time.Now().UTC())
			if attentionErr != nil {
				return completion, attentionErr
			}
			if matched || record.Status == subagentbatch.TurnStatusNeedsAttention {
				return attentionCompletion(record), nil
			}
			return completion, nil // stale run-end snapshot
		}
	}
	if !ready {
		// A healthy in-flight cohort has no run-end settlement transition.
		// Fault decisions above are deliberately evaluated before this guard.
		return subagentbatch.TurnCompletion{
			Status: record.Status, ResultsConsumed: record.ResultsConsumed,
			Epoch: record.Epoch, Attempt: record.Attempt,
		}, nil
	}
	completion, err = store.CompleteTurn(ctx, sessionID, turnID, int64(expectedEpoch), false, time.Now().UTC())
	return completion, err
}

// SweepOutcome reports one parked-turn maintenance pass.
type SweepOutcome struct {
	Supported      bool
	Scanned        int
	WakesScheduled int
	Retained       int
	Failed         int
}

// Sweep nudges a bounded window of open turns, including attention and partial
// reports. Production stores rotate the window durably before resolution so
// unchanged, busy or broken rows cannot starve later turns. RecoverExpired must
// run first so expired deliveries return to the work set.
func (s *TurnResumeService) Sweep(ctx context.Context, limit int) (SweepOutcome, error) {
	outcome := SweepOutcome{}
	if s == nil || s.Host.Batches == nil {
		return outcome, nil
	}
	store, ok := s.Host.Batches.(subagentbatch.TurnStateStore)
	if !ok {
		return outcome, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 256
	}
	outcome.Supported = true
	var records []*subagentbatch.TurnSuspension
	var listErr error
	if fair, ok := s.Host.Batches.(subagentbatch.TurnSweepStore); ok {
		records, listErr = fair.TakeTurnSweep(ctx, limit)
	} else {
		// Compatibility for non-production stores without rotation support.
		records, listErr = store.ListParkedTurns(ctx, limit)
	}
	if listErr != nil && len(records) == 0 {
		return outcome, listErr
	}
	sweepErr := listErr
	for _, record := range records {
		if record == nil {
			continue
		}
		outcome.Scanned++
		result, nudgeErr := s.NudgeRecord(ctx, record)
		if nudgeErr != nil {
			outcome.Failed++
			sweepErr = errors.Join(sweepErr, nudgeErr)
			continue
		}
		if result.Armed {
			outcome.WakesScheduled++
		}
		if result.Settled {
			outcome.Retained++
		}
	}
	return outcome, sweepErr
}
