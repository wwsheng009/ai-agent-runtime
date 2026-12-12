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
	err := h.supervisionWake.DeliverResume(ctx, delivery.Record.SessionID, apiRootScopeIDFor(delivery.Record), nil, nil, resume)
	if _, accepted := supervision.AcceptedDelivery(err); err != nil && !accepted {
		return err
	}
	if !delivery.Partial {
		trigger := supervision.ResumeTriggerTerminal
		if delivery.Attention != "" {
			trigger = supervision.ResumeTriggerAttention
		}
		h.publishTurnResumed(supervision.ResumeAnnouncement{
			TurnID:          delivery.Record.TurnID,
			EpisodeID:       delivery.Record.EpisodeID,
			ParentSessionID: delivery.Record.SessionID,
			RootScopeID:     apiRootScopeIDFor(delivery.Record),
			Trigger:         trigger,
			Terminal:        resume.Terminal,
			PendingCount:    resume.PendingCount,
			Status:          resume.Status,
		})
	}
	return err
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
	// Same rule as the CLI host: project the exact parked segment, never the
	// session-wide ledger and never an empty payload. Without the obligation
	// rows the result receipt can never be recorded and the parked turn keeps
	// re-parking itself at every run end.
	var store subagentbatch.BatchStore
	if h != nil {
		store = h.getSubagentBatchStore()
	}
	return supervision.NewTurnResumeDeliveryContext(ctx, store, delivery)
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
