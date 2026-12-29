package chat

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// mailboxWaitPollInterval is only the fallback poll for the durable mailbox
// gate. Required children have no wall-clock deadline. Only auto-promoted
// shells can wake a parked turn with a non-terminal wait-budget notice.
const mailboxWaitPollInterval = 250 * time.Millisecond
const mailboxWakeLimit = 32

const childAttentionReason = "child_attention_required"

var (
	errMailboxWakeLimit     = errors.New("mailbox wake budget exhausted")
	errMailboxCursorStalled = errors.New("mailbox wake cursor did not advance")
)

// WatchingMailbox includes a parked turn temporarily blocked on a child
// interaction. Infrastructure and budget failures require explicit input.
func (s *RuntimeState) WatchingMailbox() bool {
	return s != nil && s.CurrentTurnID != "" && s.CurrentTurnID != s.FinalizedTurnID &&
		(s.TurnPhase == ParentTurnPhaseWaiting ||
			(s.TurnPhase == ParentTurnPhaseAttention && s.LastRunTerminalReason == childAttentionReason))
}

type mailboxWake struct {
	turnID    string
	episodeID string
	seq       int64
	reply     chan SubmitResult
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
	return budget.check(wake) == nil
}

func (budget *mailboxWakeBudget) check(wake *mailboxWake) error {
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.turnID == wake.turnID {
		if wake.seq <= budget.seq {
			return errMailboxCursorStalled
		}
		if budget.count >= mailboxWakeLimit {
			return errMailboxWakeLimit
		}
	}
	return nil
}

func (wake *mailboxWake) matches(state *RuntimeState) bool {
	return state != nil && state.Status == SessionIdle && state.TurnPhase == ParentTurnPhaseWaiting &&
		state.CurrentTurnID == wake.turnID && state.CurrentEpisodeID == wake.episodeID &&
		state.FinalizedTurnID != wake.turnID && !state.HasPendingInteraction()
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
	if err := a.mailboxBudget.check(wake); err != nil {
		return fail(err)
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
	if a == nil || a.agent == nil || a.agent.ParentCoordinator() == nil ||
		!a.stateWithoutToolSurfaces().WatchingMailbox() || !a.mailboxBudget.watching.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer func() {
			// Release first. A replacement run may have parked while this
			// watcher still owned the flag and was finishing an older turn.
			a.mailboxBudget.watching.Store(false)
			if !a.IsStopped() && !a.LeaseLost() && a.stateWithoutToolSurfaces().WatchingMailbox() {
				a.watchWaitingMailbox()
			}
		}()
		ticker := time.NewTicker(mailboxWaitPollInterval)
		defer ticker.Stop()
		wakeCh := a.mailboxWakeChannel()
		failures := 0
		for {
			select {
			case <-a.stop:
				return
			case <-wakeCh:
			case <-ticker.C:
			}
			state := a.stateWithoutToolSurfaces()
			if !state.WatchingMailbox() {
				return
			}
			if state.Status != SessionIdle || a.activeRunTurnID() != "" || state.HasPendingInteraction() || a.LeaseLost() {
				continue
			}
			if err := a.checkWaitingMailbox(state); err != nil && !errors.Is(err, errSessionRunSuperseded) {
				failures++
				if failures == 1 || failures%12 == 0 {
					logpkg.Warnf("mailbox check failed: session=%s turn=%s failures=%d error=%v", a.id, state.CurrentTurnID, failures, err)
				}
				select {
				case <-a.stop:
					return
				case <-time.After(mailboxWaitPollInterval << min(failures-1, 4)):
				}
			} else {
				failures = 0
			}
		}
	}()
}

func (a *SessionActor) checkWaitingMailbox(state *RuntimeState) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	coordinator := a.agent.ParentCoordinator()
	decision, err := coordinator.TurnDecision(ctx, a.id, state.CurrentTurnID)
	if err != nil {
		return err
	}
	if state.TurnPhase == ParentTurnPhaseAttention {
		if !decision.ResolvedInteraction || decision.Finalize || len(decision.Attention) != 0 {
			return nil
		}
		if a.mailboxLease != nil {
			if err := a.mailboxLease(ctx); err != nil {
				return err
			}
		}
		return a.changeMailboxPhase(ctx, state, ParentTurnPhaseWaiting, "", &decision)
	}
	if len(decision.Attention) > 0 {
		return a.changeMailboxPhase(ctx, state, ParentTurnPhaseAttention, childAttentionReason, nil)
	}
	if decision.Finalize {
		return a.changeMailboxPhase(ctx, state, ParentTurnPhaseAttention, "mailbox_no_pending_tasks", nil)
	}
	if decision.WakeSeq == 0 && !decision.HasShellWaitNotices() {
		return nil // No deadline for children that are still running.
	}
	if a.mailboxTurnGate != nil {
		release, err := a.mailboxTurnGate(ctx, a.id)
		if err != nil {
			return err
		}
		defer release()
	}
	wake := &mailboxWake{turnID: state.CurrentTurnID, episodeID: state.CurrentEpisodeID, seq: decision.WakeSeq, reply: make(chan SubmitResult, 1)}
	if decision.HasShellWaitNotices() {
		if !wake.matches(a.stateWithoutToolSurfaces()) || a.activeRunTurnID() != "" || a.LeaseLost() || a.IsStopped() {
			return errSessionRunSuperseded
		}
		if a.mailboxLease != nil {
			if err := a.mailboxLease(ctx); err != nil {
				return err
			}
		}
		// Re-read on the next tick. Only the durable, unread message (or a
		// concurrent terminal result) can authorize the normal continuation.
		err := decision.PublishShellWaitNotices(ctx, coordinator.Mailbox)
		if errors.Is(err, agentmailbox.ErrMailboxFull) {
			return a.changeMailboxPhase(ctx, state, ParentTurnPhaseAttention, "mailbox_full", nil)
		}
		return err
	}
	// The continuation has the same lifetime as a user run and must
	// survive a long child execution.
	if err := a.ContinueAsync(context.Background(), state.CurrentRunMeta, ContinueOption{mailbox: wake}); err != nil {
		return err
	}
	cancel()
	select {
	case result := <-wake.reply:
		if result.Err == nil || errors.Is(result.Err, errSessionRunSuperseded) {
			return nil
		}
		reason := "mailbox_resume_failed"
		switch {
		case errors.Is(result.Err, errMailboxWakeLimit):
			reason = "mailbox_wake_blocked"
		case errors.Is(result.Err, errMailboxCursorStalled):
			reason = "mailbox_cursor_stalled"
		}
		attentionCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		return a.changeMailboxPhase(attentionCtx, state, ParentTurnPhaseAttention, reason, nil)
	case <-a.stop:
		return nil
	}
}

func (a *SessionActor) mailboxAttention(ctx context.Context, turnID string) {
	state := a.stateWithoutToolSurfaces()
	if state != nil && state.CurrentTurnID == turnID && state.TurnPhase == ParentTurnPhaseWaiting {
		_ = a.changeMailboxPhase(ctx, state, ParentTurnPhaseAttention, "mailbox_resume_unavailable", nil)
	}
}

// Keep the event bounded even for a large fan-out. Identify the oldest
// outstanding job, not the last job launched or one already consumed.
func annotateMailboxWait(payload map[string]any, d agentcoord.Decision, now time.Time) {
	payload["reason"] = d.Reason
	payload["pending_count"] = len(d.Pending)
	payload["unconsumed_count"] = len(d.MissingResults)
	if len(d.PendingJobs) == 0 {
		return
	}
	job := d.PendingJobs[0]
	for _, other := range d.PendingJobs[1:] {
		if !other.StartedAt.IsZero() && (job.StartedAt.IsZero() || other.StartedAt.Before(job.StartedAt)) {
			job = other
		}
	}
	payload["pending_job_count"] = len(d.PendingJobs)
	payload["job_id"] = job.ID
	payload["job_status"] = job.Status
	if job.CommandName != "" {
		payload["command_name"] = job.CommandName
	}
	if !job.StartedAt.IsZero() {
		payload["elapsed_ms"] = max(0, now.Sub(job.StartedAt).Milliseconds())
	}
	if !job.WaitUntil.IsZero() {
		payload["shell_wait_until"] = job.WaitUntil.UTC().Format(time.RFC3339Nano)
	}
}

func (a *SessionActor) changeMailboxPhase(ctx context.Context, before *RuntimeState, phase ParentTurnPhase, reason string, wait *agentcoord.Decision) error {
	var payload map[string]interface{}
	err := a.updateState(ctx, func(state *RuntimeState) error {
		if !state.WatchingMailbox() || state.Status != SessionIdle || state.HasPendingInteraction() ||
			state.CurrentTurnID != before.CurrentTurnID || state.CurrentEpisodeID != before.CurrentEpisodeID ||
			state.TurnPhase != before.TurnPhase || a.IsStopped() {
			return errSessionRunSuperseded
		}
		state.TurnPhase = phase
		state.LastRunTerminalReason = reason
		state.UpdatedAt = time.Now().UTC()
		payload = map[string]interface{}{
			"turn_id": state.CurrentTurnID,
			"phase":   string(state.TurnPhase),
			"reason":  reason,
		}
		annotateLogicalTurnPayload(payload, state.CurrentEpisodeID, state.TurnPhase)
		if wait != nil {
			annotateMailboxWait(payload, *wait, state.UpdatedAt)
		}
		return nil
	})
	if err == nil {
		a.publish(runtimeevents.Event{Type: "parent.turn." + string(phase), SessionID: a.id, Payload: payload})
	}
	return err
}
