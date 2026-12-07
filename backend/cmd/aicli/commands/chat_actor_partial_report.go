package commands

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// deliverPartialReport turns one bounded terminal delta into a progress-only
// same-turn resume. It never arms a settlement wake and never closes the
// results-consumption gate: the turn stays parked, and the model decides
// whether to wait, cancel a sibling, or continue with the partial results.
func (h *localChatRuntimeHost) deliverPartialReport(ctx context.Context, report supervision.PartialReport) error {
	if h == nil || h.supervisionWake == nil || report.Record == nil {
		return nil
	}
	record := report.Record
	var resume *supervision.ResumeContext
	if h.Supervision != nil && h.Supervision.Wakes != nil {
		resume = h.Supervision.Wakes.BuildResumeContext(ctx, supervision.ResumeContextRequest{
			ParentSessionID: record.SessionID,
			RootScopeID:     record.RootScopeID,
			TurnID:          record.TurnID,
			ParentEpisodeID: record.EpisodeID,
			WakeReasons:     []string{supervision.WakeReasonPartialReport},
		})
	}
	if resume == nil {
		resume = &supervision.ResumeContext{}
	}
	resume.TurnID = record.TurnID
	resume.ParentSessionID = record.SessionID
	resume.RootScopeID = record.RootScopeID
	resume.EpisodeID = record.EpisodeID
	resume.Partial = true
	resume.Terminal = false
	resume.TotalCount = report.Verdict.Total
	resume.PendingCount = report.Verdict.Pending
	resume.WakeReasons = append(resume.WakeReasons, supervision.WakeReasonPartialReport)
	for _, view := range report.Delta {
		resume.NewlyTerminal = append(resume.NewlyTerminal, supervision.ObligationRef{
			ID:    view.ID,
			Kind:  view.Kind,
			State: string(view.State),
		})
	}
	rootScopeID := strings.TrimSpace(record.RootScopeID)
	if rootScopeID == "" {
		rootScopeID = record.SessionID
	}
	if h.supervisionWake.DeliverResume == nil {
		return nil
	}
	return h.supervisionWake.DeliverResume(ctx, record.SessionID, rootScopeID, nil, nil, resume)
}

var _ = subagentbatch.TurnStateParked
