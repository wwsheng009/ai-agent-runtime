package runtimeapi

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func (h *Handler) turnResumeInjector() supervision.ResumeInjector {
	if h == nil || h.supervisionWake == nil || h.supervisionWake.DeliverResume == nil {
		return nil
	}
	return h.injectTurnResume
}

func (h *Handler) injectTurnResume(ctx context.Context, delivery supervision.ResumeDelivery) error {
	if h == nil || h.supervisionWake == nil || h.supervisionWake.DeliverResume == nil || delivery.Record == nil {
		return nil
	}
	resume := h.buildTurnResumeContext(ctx, delivery)
	return h.supervisionWake.DeliverResume(ctx, delivery.Record.SessionID, apiRootScopeIDFor(delivery.Record), nil, nil, resume)
}

// deliverPartialReport turns one terminal delta into a progress-only same-turn
// resume. It never marks results consumed and never arms a settlement wake.
func (h *Handler) deliverPartialReport(ctx context.Context, report supervision.PartialReport) error {
	if h == nil || report.Record == nil {
		return nil
	}
	return h.injectTurnResume(ctx, supervision.ResumeDelivery{
		Record:  report.Record,
		Verdict: report.Verdict,
		Partial: true,
		Delta:   report.Delta,
	})
}

func (h *Handler) buildTurnResumeContext(ctx context.Context, delivery supervision.ResumeDelivery) *supervision.ResumeContext {
	record := delivery.Record
	var resume *supervision.ResumeContext
	if h.supervisionWake.Wakes != nil {
		resume = h.supervisionWake.Wakes.BuildResumeContext(ctx, supervision.ResumeContextRequest{
			ParentSessionID: record.SessionID,
			RootScopeID:     record.RootScopeID,
			TurnID:          record.TurnID,
			ParentEpisodeID: record.EpisodeID,
			WakeReasons:     []string{supervision.WakeReasonObligationSettled},
		})
	}
	if resume == nil {
		resume = &supervision.ResumeContext{}
	}
	resume.TurnID = record.TurnID
	resume.ParentSessionID = record.SessionID
	resume.RootScopeID = record.RootScopeID
	resume.EpisodeID = record.EpisodeID
	resume.Partial = delivery.Partial
	resume.Terminal = !delivery.Partial && delivery.Verdict.AllTerminal(false)
	resume.TotalCount = delivery.Verdict.Total
	resume.PendingCount = delivery.Verdict.Pending
	if delivery.Partial {
		resume.WakeReasons = append(resume.WakeReasons, supervision.WakeReasonPartialReport)
		for _, view := range delivery.Delta {
			resume.NewlyTerminal = append(resume.NewlyTerminal, supervision.ObligationRef{
				ID:    view.ID,
				Kind:  view.Kind,
				State: string(view.State),
			})
		}
	}
	return resume
}

func apiRootScopeIDFor(record *subagentbatch.TurnSuspension) string {
	if record == nil {
		return ""
	}
	root := strings.TrimSpace(record.RootScopeID)
	if root == "" {
		root = strings.TrimSpace(record.SessionID)
	}
	return root
}
