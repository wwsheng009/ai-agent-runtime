package commands

import (
	"context"
	"os"
	"strings"
	"time"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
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
	base := h.supervisionWake.Runnable
	// The lease precondition must read the store that actually owns session
	// leases. The CLI keeps RuntimeStore and LeaseStore in two different
	// SQLite files, and the runtime store's session_actor_leases table is a
	// legacy projection that stopped receiving heartbeats. Reading it makes
	// every parked turn look unowned, so NudgeRecord returns before leasing
	// or injecting and the parent waits forever without a single log line.
	leases := h.sessionLeaseStore()
	return func(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) bool {
		// Actor idle is not host admission: session_end is dispatched after
		// actor ownership is released, while the executor may still be draining
		// the terminal UI epoch with its turn gate held. Do not lease/charge a
		// resume just to wait on that same gate (possibly on a tool stack).
		if !h.actorTurnGateAvailable(parentSessionID) {
			return false
		}
		if base != nil && !base(ctx, rootScopeID, parentSessionID, parentTeamID) {
			return false
		}
		return sessionLeaseHeldByThisProcess(ctx, leases, parentSessionID)
	}
}

// actorTurnGateAvailable is an advisory readiness check, not a reservation.
// The delivery path must still acquire the gate and honor cancellation if a
// foreground caller wins it between this check and admission.
func (h *localChatRuntimeHost) actorTurnGateAvailable(sessionID string) bool {
	h.actorTurnGateMu.Lock()
	defer h.actorTurnGateMu.Unlock()
	gate := h.actorTurnGates[strings.TrimSpace(sessionID)]
	return gate == nil || len(gate) > 0
}

// sessionLeaseStore returns the store that owns the live actor lease. It
// prefers the dedicated lease store and only falls back to the runtime store
// for hosts that never split the two (single-file layouts and tests).
func (h *localChatRuntimeHost) sessionLeaseStore() runtimechat.SessionLeaseStore {
	if h == nil {
		return nil
	}
	if h.LeaseStore != nil {
		return h.LeaseStore
	}
	if leases, ok := h.RuntimeStore.(runtimechat.SessionLeaseStore); ok {
		return leases
	}
	return nil
}

// sessionLeaseHeldByThisProcess verifies the documented management-write
// precondition: a resume may only mutate a session leased by this process.
// Stores without a lease capability are test/legacy hosts and keep the old
// behavior.
func sessionLeaseHeldByThisProcess(ctx context.Context, leases runtimechat.SessionLeaseStore, sessionID string) bool {
	if leases == nil {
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

// sessionLeaseHeldByThisProcessStore is retained for callers that still hold a
// generic runtime store handle.
func sessionLeaseHeldByThisProcessStore(ctx context.Context, store runtimechat.RuntimeStateStore, sessionID string) bool {
	leases, ok := store.(runtimechat.SessionLeaseStore)
	if !ok || leases == nil {
		return true
	}
	return sessionLeaseHeldByThisProcess(ctx, leases, sessionID)
}

// injectTurnResume delivers the Nudge decision directly, without a durable wake
// row. Settlement injections carry Terminal=true; partial injections carry the
// bounded delta and attention injections request a decision, never closing the
// results-consumption gate.
func (h *localChatRuntimeHost) injectTurnResume(ctx context.Context, delivery supervision.ResumeDelivery) error {
	if h == nil || h.supervisionWake == nil || h.supervisionWake.DeliverResume == nil || delivery.Record == nil {
		return nil
	}
	resume := h.buildTurnResumeContext(ctx, delivery)
	err := h.supervisionWake.DeliverResume(ctx, delivery.Record.SessionID, rootScopeIDFor(delivery.Record), nil, nil, resume)
	if _, accepted := supervision.AcceptedDelivery(err); err != nil && !accepted {
		return err
	}
	if !delivery.Partial {
		trigger := supervision.ResumeTriggerTerminal
		if delivery.Attention != "" {
			trigger = supervision.ResumeTriggerAttention
		}
		h.publishLocalTurnResumed(supervision.ResumeAnnouncement{
			TurnID:          delivery.Record.TurnID,
			EpisodeID:       delivery.Record.EpisodeID,
			ParentSessionID: delivery.Record.SessionID,
			RootScopeID:     rootScopeIDFor(delivery.Record),
			Trigger:         trigger,
			Terminal:        resume.Terminal,
			PendingCount:    resume.PendingCount,
			Status:          resume.Status,
		})
	}
	return err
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
	// The payload must describe the exact segment this settle decision was made
	// on. Building it from the session-wide ledger (or leaving it empty when no
	// ResumeBuilder is wired) drops the obligation rows, which leaves
	// BuildAgentSessionResumePrompt's cohort gate permanently false: the parent
	// never records a results-consumption receipt, every run end re-parks the
	// turn, and the UI stays on "Waiting for subagents" until the retry budget
	// runs out.
	var store subagentbatch.BatchStore
	if h != nil {
		store = h.SubagentBatches
	}
	return supervision.NewTurnResumeDeliveryContext(ctx, store, delivery)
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
