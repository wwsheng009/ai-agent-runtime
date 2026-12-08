package runtimeapi

import (
	"context"
	"os"
	"strings"
	"time"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func (h *Handler) turnResumeInjector() supervision.ResumeInjector {
	if h == nil || h.supervisionWake == nil || h.supervisionWake.DeliverResume == nil {
		return nil
	}
	return h.injectTurnResume
}

func (h *Handler) turnResumeRunnable() func(context.Context, string, string, string) bool {
	if h == nil || h.supervisionWake == nil {
		return nil
	}
	base := h.supervisionWake.Runnable
	return func(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) bool {
		if base != nil && !base(ctx, rootScopeID, parentSessionID, parentTeamID) {
			return false
		}
		return sessionLeaseHeldByThisProcess(ctx, h.getSessionRuntimeStore(), parentSessionID)
	}
}

// sessionLeaseHeldByThisProcess verifies the documented management-write
// precondition: a resume may only mutate a session leased by this process.
// Stores without a lease capability are test/legacy hosts and keep the old
// behavior.
func sessionLeaseHeldByThisProcess(ctx context.Context, store runtimechat.RuntimeStateStore, sessionID string) bool {
	leases, ok := store.(runtimechat.SessionLeaseStore)
	if !ok || leases == nil {
		return true
	}
	lease, err := leases.GetLease(ctx, sessionID)
	if err != nil || lease == nil {
		return false
	}
	if !lease.ExpiresAt.IsZero() && !time.Now().UTC().Before(lease.ExpiresAt) {
		return false
	}
	hostname, _ := os.Hostname()
	return lease.PID == os.Getpid() && (lease.Hostname == "" || lease.Hostname == hostname)
}

func (h *Handler) injectTurnResume(ctx context.Context, delivery supervision.ResumeDelivery) error {
	if h == nil || h.supervisionWake == nil || h.supervisionWake.DeliverResume == nil || delivery.Record == nil {
		return nil
	}
	resume := h.buildTurnResumeContext(ctx, delivery)
	if err := h.supervisionWake.DeliverResume(ctx, delivery.Record.SessionID, apiRootScopeIDFor(delivery.Record), nil, nil, resume); err != nil {
		return err
	}
	if !delivery.Partial {
		h.publishTurnResumed(supervision.ResumeAnnouncement{
			TurnID:          delivery.Record.TurnID,
			EpisodeID:       delivery.Record.EpisodeID,
			ParentSessionID: delivery.Record.SessionID,
			RootScopeID:     apiRootScopeIDFor(delivery.Record),
			Trigger:         supervision.ResumeTriggerTerminal,
			Terminal:        resume.Terminal,
			PendingCount:    resume.PendingCount,
			Status:          resume.Status,
		})
	}
	return nil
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
	if builder := h.supervisionWake.ResumeBuilder; builder != nil {
		resume = builder(ctx, supervision.ResumeContextRequest{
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
	resume.Epoch = record.Epoch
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
