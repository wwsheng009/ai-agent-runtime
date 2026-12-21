package chat

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// mailboxWaitPollInterval is only the fallback poll for the durable mailbox
// gate. Waiting is driven by mailbox state (required child reports), never by a
// wall-clock deadline: a parent turn stays parked until every required child
// task produces a terminal report or explicitly asks for attention.
const mailboxWaitPollInterval = 250 * time.Millisecond
const mailboxWakeLimit = 32

type mailboxWake struct {
	turnID string
	seq    int64
	reply  chan SubmitResult
}

type mailboxWakeBudget struct {
	watching atomic.Bool
	mu       sync.Mutex
	turnID   string
	seq      int64
	count    int
}

func (budget *mailboxWakeBudget) record(wake *mailboxWake) {
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.turnID != wake.turnID {
		budget.turnID, budget.seq, budget.count = wake.turnID, 0, 0
	}
	budget.seq = wake.seq
	budget.count++
}

func (budget *mailboxWakeBudget) admitted(wake *mailboxWake) bool {
	budget.mu.Lock()
	defer budget.mu.Unlock()
	return budget.turnID != wake.turnID || (wake.seq > budget.seq && budget.count < mailboxWakeLimit)
}

func (wake *mailboxWake) matches(state *RuntimeState) bool {
	return state != nil && state.Status == SessionIdle && state.TurnPhase == ParentTurnPhaseWaiting &&
		state.CurrentTurnID == wake.turnID && state.FinalizedTurnID != wake.turnID && !state.HasPendingInteraction()
}

func (a *SessionActor) admitMailboxWake(ctx context.Context, wake *mailboxWake) bool {
	fail := func(err error) bool {
		if wake != nil && wake.reply != nil {
			select {
			case wake.reply <- SubmitResult{Err: err}:
			default:
			}
		}
		return false
	}
	if wake == nil {
		return fail(errSessionRunSuperseded)
	}
	if !wake.matches(a.stateWithoutToolSurfaces()) || a.activeRunTurnID() != "" || a.LeaseLost() {
		return fail(errSessionRunSuperseded)
	}
	decision, err := a.agent.ParentTurnDecision(ctx, a.id, wake.turnID)
	if err != nil {
		return fail(err)
	}
	if decision.WakeSeq != wake.seq || decision.Finalize || len(decision.Attention) > 0 {
		return fail(errSessionRunSuperseded)
	}
	budget := &a.mailboxBudget
	if !budget.admitted(wake) {
		return fail(errSessionRunSuperseded)
	}
	if a.mailboxLease != nil {
		if err := a.mailboxLease(ctx); err != nil {
			return fail(err)
		}
	}
	return true
}

func (a *SessionActor) ensureMailboxWakeChannel() {
	if a == nil {
		return
	}
	a.mailboxWakeMu.Lock()
	if a.mailboxWakeCh == nil {
		a.mailboxWakeCh = make(chan struct{}, 1)
	}
	a.mailboxWakeMu.Unlock()
}

func (a *SessionActor) mailboxWakeChannel() <-chan struct{} {
	if a == nil {
		return nil
	}
	a.ensureMailboxWakeChannel()
	a.mailboxWakeMu.Lock()
	ch := a.mailboxWakeCh
	a.mailboxWakeMu.Unlock()
	return ch
}

func (a *SessionActor) notifyMailboxWake(message team.MailMessage) {
	if a == nil || !isTerminalMailboxMessage(message) {
		return
	}
	a.ensureMailboxWakeChannel()
	a.mailboxWakeMu.Lock()
	defer a.mailboxWakeMu.Unlock()
	select {
	case a.mailboxWakeCh <- struct{}{}:
	default:
	}
}

func isTerminalMailboxMessage(message team.MailMessage) bool {
	if strings.EqualFold(strings.TrimSpace(message.Kind), string(agentmailbox.KindTerminal)) ||
		strings.EqualFold(strings.TrimSpace(message.Kind), agentcontrol.MailboxKindSubagentCompleted) {
		return true
	}
	return strings.EqualFold(agentcontrol.MetadataString(message.Metadata, agentcontrol.MetadataKeyMailboxKind), agentcontrol.MailboxKindSubagentCompleted)
}

func (a *SessionActor) watchWaitingMailbox() {
	if a == nil || a.agent == nil || a.agent.ParentCoordinator() == nil || !a.mailboxBudget.watching.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer a.mailboxBudget.watching.Store(false)
		ticker := time.NewTicker(mailboxWaitPollInterval)
		defer ticker.Stop()
		wakeCh := a.mailboxWakeChannel()
		for {
			select {
			case <-a.stop:
				return
			case <-wakeCh:
			case <-ticker.C:
			}
			state := a.stateWithoutToolSurfaces()
			if state == nil {
				return
			}
			switch state.TurnPhase {
			case ParentTurnPhaseFinalized, ParentTurnPhaseCanceled, ParentTurnPhaseAttention:
				return
			case ParentTurnPhaseRunning, ParentTurnPhaseFinalizing:
				// A terminal notification may arrive while the parent is still
				// running. Never preempt that run. The ticker remains as a
				// catch-up path after the run enters the waiting phase.
				continue
			case ParentTurnPhaseWaiting:
			}
			if state.Status != SessionIdle || a.activeRunTurnID() != "" || state.HasPendingInteraction() || a.LeaseLost() {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			decision, err := a.agent.ParentTurnDecision(ctx, a.id, state.CurrentTurnID)
			if err != nil {
				cancel()
				continue
			}
			// The gate decision is authoritative. Required children that are
			// still running keep the parent waiting with no fixed timeout: every
			// terminal outcome (succeeded, failed, canceled, skipped, timed out)
			// becomes a terminal mailbox message and advances WakeSeq. Only an
			// explicit child attention report asks for user intervention.
			// decision.Finalize here means the required-task ledger disappeared
			// while the turn was parked; surface it instead of spinning forever.
			if len(decision.Attention) > 0 {
				a.mailboxAttentionWithReason(ctx, state.CurrentTurnID, "child_attention_required")
				cancel()
				return
			}
			if decision.Finalize {
				a.mailboxAttentionWithReason(ctx, state.CurrentTurnID, "mailbox_no_pending_tasks")
				cancel()
				return
			}
			if decision.WakeSeq == 0 {
				// Pending required children have not produced a terminal report
				// yet. Keep waiting on mailbox state.
				cancel()
				continue
			}
			release := func() {}
			if a.mailboxTurnGate != nil {
				release, err = a.mailboxTurnGate(ctx, a.id)
				if err != nil {
					cancel()
					continue
				}
			}
			wake := &mailboxWake{turnID: state.CurrentTurnID, seq: decision.WakeSeq, reply: make(chan SubmitResult, 1)}
			// A passive continuation is a real model run. Its lifetime is bounded
			// by the actor's stop/interrupt controls and the agent loop's own
			// limits; any fixed wall-clock timeout here would abort legitimate
			// long-running continuations (for example when they wait for more
			// children).
			err = a.ContinueAsync(context.Background(), state.CurrentRunMeta, ContinueOption{mailbox: wake})
			cancel()
			if err == nil {
				select {
				case result := <-wake.reply:
					if result.Err != nil && !errors.Is(result.Err, errSessionRunSuperseded) {
						attentionCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
						a.mailboxAttentionWithReason(attentionCtx, state.CurrentTurnID, "mailbox_resume_failed")
						done()
					}
				case <-a.stop:
					release()
					return
				}
			}
			release()
		}
	}()
}

func (a *SessionActor) mailboxAttention(ctx context.Context, turnID string) {
	a.mailboxAttentionWithReason(ctx, turnID, "mailbox_resume_unavailable")
}

func (a *SessionActor) mailboxAttentionWithReason(ctx context.Context, turnID, reason string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "mailbox_resume_unavailable"
	}
	var payload map[string]interface{}
	err := a.updateState(ctx, func(state *RuntimeState) error {
		if state.CurrentTurnID != turnID || state.TurnPhase != ParentTurnPhaseWaiting || state.HasPendingInteraction() {
			return errSessionRunSuperseded
		}
		state.TurnPhase = ParentTurnPhaseAttention
		state.LastRunTerminalReason = reason
		state.UpdatedAt = time.Now().UTC()
		payload = map[string]interface{}{
			"turn_id": turnID,
			"phase":   string(state.TurnPhase),
			"reason":  reason,
		}
		annotateLogicalTurnPayload(payload, state.CurrentEpisodeID, state.TurnPhase)
		return nil
	})
	if err == nil {
		a.publish(runtimeevents.Event{Type: "parent.turn.attention_required", SessionID: a.id, Payload: payload})
	}
}
