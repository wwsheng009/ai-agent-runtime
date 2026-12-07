package supervision

import (
	"context"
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
}

// NudgeResult reports what one Nudge actually did.
type NudgeResult struct {
	Found   bool
	Settled bool
	Partial bool
	Armed   bool
}

// TurnResumeService is the single resume entry point for a parked turn:
//
//	not found            -> no-op
//	all obligations done -> arm wake_ready and drain the settlement wake
//	some still running   -> deliver one bounded partial report (if a sink exists)
//
// It never clears the suspension and never decides that the parent work is
// complete; settlement still requires the parent run-end path.
type TurnResumeService struct {
	Host TurnResumeHost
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

// NudgeRecord resumes one already-loaded aggregate row.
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
	views, err := subagentbatch.JoinObligationViews(ctx, s.Host.Batches, record, s.Host.Resolvers)
	if err != nil {
		return result, err
	}
	verdict := subagentbatch.VerdictFromObligationViews(views)
	if !verdict.AllTerminal(false) {
		if s.Host.PartialReport == nil {
			return result, nil
		}
		cfg := s.Host.PartialReportConfig
		if cfg.Debounce == 0 && cfg.MinGap == 0 && cfg.MaxPerEpoch == 0 && cfg.FallbackInterval == 0 {
			cfg = DefaultPartialReportConfig()
		}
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

	stateStore, ok := s.Host.Batches.(subagentbatch.TurnStateStore)
	if !ok {
		result.Settled = true
		return result, nil
	}
	armed, armErr := stateStore.MarkTurnWakeReady(ctx, record.SessionID, record.TurnID)
	if armErr != nil {
		return result, armErr
	}
	result.Settled = true
	result.Armed = armed
	if !armed {
		// A previous sweep already armed the row; draining still delivers it.
		if current, found, getErr := s.Host.Batches.GetTurnSuspension(ctx, record.SessionID, record.TurnID); getErr == nil &&
			found && current != nil && (current.State == subagentbatch.TurnStateWakeReady ||
			current.State == subagentbatch.TurnStateConsumed) {
			result.Armed = true
		}
	}
	if result.Armed && s.Host.Drain != nil {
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
