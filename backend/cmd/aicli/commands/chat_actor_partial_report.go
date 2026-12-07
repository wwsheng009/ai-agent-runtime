package commands

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// turnResumeInjector returns the direct same-turn injector only when the host
// can actually deliver a resume. Returning nil keeps the legacy arm+drain path
// for tests and partially constructed hosts.
func (h *localChatRuntimeHost) turnResumeInjector() supervision.ResumeInjector {
	if h == nil || h.supervisionWake == nil || h.supervisionWake.DeliverResume == nil {
		return nil
	}
	return h.injectTurnResume
}

func (h *localChatRuntimeHost) turnResumeRunnable() func(context.Context, string, string, string) bool {
	if h == nil || h.supervisionWake == nil {
		return nil
	}
	return h.supervisionWake.Runnable
}

// injectTurnResume delivers the Nudge decision directly, without a durable wake
// row. Settlement injections carry Terminal=true; partial injections carry the
// bounded delta and never close the results-consumption gate.
func (h *localChatRuntimeHost) injectTurnResume(ctx context.Context, delivery supervision.ResumeDelivery) error {
	if h == nil || h.supervisionWake == nil || h.supervisionWake.DeliverResume == nil || delivery.Record == nil {
		return nil
	}
	resume := h.buildTurnResumeContext(ctx, delivery)
	return h.supervisionWake.DeliverResume(ctx, delivery.Record.SessionID, rootScopeIDFor(delivery.Record), nil, nil, resume)
}

// deliverPartialReport turns one bounded terminal delta into a progress-only
// same-turn resume. It never arms a settlement wake and never closes the
// results-consumption gate.
func (h *localChatRuntimeHost) deliverPartialReport(ctx context.Context, report supervision.PartialReport) error {
	if h == nil || h.supervisionWake == nil || report.Record == nil {
		return nil
	}
	delivery := supervision.ResumeDelivery{
		Record:  report.Record,
		Verdict: report.Verdict,
		Partial: true,
		Delta:   report.Delta,
	}
	resume := h.buildTurnResumeContext(ctx, delivery)
	if h.supervisionWake.DeliverResume == nil {
		return nil
	}
	return h.supervisionWake.DeliverResume(ctx, report.Record.SessionID, rootScopeIDFor(report.Record), nil, nil, resume)
}

func (h *localChatRuntimeHost) buildTurnResumeContext(ctx context.Context, delivery supervision.ResumeDelivery) *supervision.ResumeContext {
	record := delivery.Record
	var resume *supervision.ResumeContext
	if h.supervisionWake != nil && h.supervisionWake.ResumeBuilder != nil {
		resume = h.supervisionWake.ResumeBuilder(ctx, supervision.ResumeContextRequest{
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
	if identity := record.SettlementIdentity(); identity != "" {
		resume.SettlementIdentity = identity
	}
	resume.ParkedAt = record.ParkedAt
	resume.SettlementEpoch = record.SettlementEpoch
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

func rootScopeIDFor(record *subagentbatch.TurnSuspension) string {
	if record == nil {
		return ""
	}
	root := strings.TrimSpace(record.RootScopeID)
	if root == "" {
		root = strings.TrimSpace(record.SessionID)
	}
	return root
}
