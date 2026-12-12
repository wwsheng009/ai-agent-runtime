package runtimeapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// apiAgentSessionObligationResolver judges the durable state of one lightweight
// subagent_spawn child session from the same supervision notification plane that
// drives the API host's auto-wake/resume path: ProjectAgentCompletion writes an
// agent_completed/agent_failed/agent_interrupted lifecycle row per child whose
// SupervisionState is terminated. Reading that row back (including resolved
// rows) keeps settle/ledger semantics aligned with the control plane that
// actually decides whether the child is done. This mirrors the CLI host's
// localAgentSessionObligationResolver (cmd/aicli/commands/
// chat_actor_agent_obligations.go) so both hosts answer "did the child finish"
// from the same evidence.
type apiAgentSessionObligationResolver struct {
	store supervision.Store
}

// AgentSessionExecution maps the latest durable lifecycle row onto the unified
// execution record, including failure class and reason.
func (r apiAgentSessionObligationResolver) AgentSessionExecution(ctx context.Context, sessionID string) (subagentbatch.ExecutionRecord, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if r.store == nil || sessionID == "" {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	rows, err := r.store.ListNotifications(ctx, supervision.NotificationFilter{
		SubjectKind:     supervision.SubjectAgentSession,
		SubjectID:       sessionID,
		IncludeResolved: true,
	})
	if err != nil {
		return subagentbatch.ExecutionRecord{}, false, err
	}
	if len(rows) == 0 {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	var latest *supervision.Notification
	for index := range rows {
		row := &rows[index]
		if !apiAgentSessionCompletionLifecycleEvent(row.EventType) {
			continue
		}
		if latest == nil || row.EventSeq > latest.EventSeq {
			latest = row
		}
	}
	record := subagentbatch.ExecutionRecord{
		ExecutionID: sessionID,
		Kind:        subagentbatch.ExecutionKindAgentSession,
		Status:      subagentbatch.ExecutionRunning,
		Disposition: subagentbatch.ResultDispositionPending,
	}
	if latest == nil {
		return record, true, nil
	}
	record.LastProgressAt = latest.CreatedAt
	record.Version = latest.EventSeq
	record.ResultRef = latest.DiagnosticRef
	record.Summary = strings.TrimSpace(latest.Reason)
	// Single mapping: event type -> execution status.
	execution := subagentbatch.ExecutionRunning
	if latest.SupervisionState == supervision.SupervisionTerminated {
		if terminal := subagentbatch.ExecutionStatusForAgentSessionEvent(latest.EventType); terminal != "" {
			execution = terminal
		}
	}
	record.Status = execution
	record.ErrorClass = subagentbatch.ObligationErrorClassForExecution(execution, subagentbatch.ExecutionKindAgentSession)
	record.Disposition = subagentbatch.DispositionForStatus(execution,
		record.Summary != "" || record.ResultRef != "")
	return record, true, nil
}
func apiAgentSessionCompletionLifecycleEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "agent_running", "agent_completed", "agent_failed", "agent_interrupted":
		return true
	default:
		return false
	}
}

// AgentSessionTerminal is the terminal-only projection of AgentSessionExecution.
func (r apiAgentSessionObligationResolver) AgentSessionTerminal(ctx context.Context, sessionID string) (bool, bool, error) {
	record, found, err := r.AgentSessionExecution(ctx, sessionID)
	if err != nil || !found {
		return false, found, err
	}
	return subagentbatch.ExecutionTerminal(record.Status), true, nil
}

// agentSessionObligationResolver returns the durable child-session reader for
// this host, or nil when the supervision control plane is not wired (in which
// case child-session obligations are never parked: a record that could never be
// settled must not be written — design §6.13 I9, same rule as the CLI host).
func (h *Handler) agentSessionObligationResolver() subagentbatch.AgentSessionExecutionResolver {
	if h == nil {
		return nil
	}
	store := h.getSupervisionStore()
	if store == nil {
		return nil
	}
	return apiAgentSessionObligationResolver{store: store}
}

// apiTurnIDForSession resolves the turn identity a subagent_spawn child must be
// parked under. The broker call context carries the running loop's turn
// annotation on both the actor path and the direct /api/agent/chat path; when it
// is absent (e.g. detached/delegated callers) the parent's runtime state is the
// authoritative fallback: CurrentTurnID for a running turn, SuspendedTurnID for
// an already parked one. Empty means "no turn to park".
func (c *sessionAgentController) apiTurnIDForSession(ctx context.Context, sessionID string) string {
	if turnID := strings.TrimSpace(agent.TurnIDFromContext(ctx)); turnID != "" {
		return turnID
	}
	if c == nil || c.handler == nil {
		return ""
	}
	store := c.handler.getSessionRuntimeStore()
	if store == nil {
		return ""
	}
	state, err := store.LoadState(ctx, sessionID)
	if err != nil || state == nil {
		return ""
	}
	if turnID := strings.TrimSpace(state.CurrentTurnID); turnID != "" {
		return turnID
	}
	if turnID := strings.TrimSpace(state.SuspendedTurnID); turnID != "" {
		return turnID
	}
	// The runtime state is a cache; a suspension row that landed after the
	// finalization write is still the authoritative logical turn for a new
	// obligation. Without this fallback the child is left unparked and the
	// settlement wake has no owner.
	if record, err := c.handler.latestAPITurnSuspension(ctx, sessionID); err == nil && record != nil {
		return strings.TrimSpace(record.TurnID)
	}
	return ""
}

// parkAgentChildObligation records that the current parent turn handed work to
// one live subagent_spawn child session and parks the turn on it (§6.12), mirroring
// the CLI host's parkLocalAgentChildObligation. The obligation id is
// prefix-encoded (agent_session:<session_id>) so it reuses the existing
// obligation_ids_json representation with no schema migration; settlement reads
// it back through TurnObligationsSettledWith and the wait ledger through
// BuildWaitLedgerWith.
//
// Best-effort by contract (runtimeapi style): a missing durable batch store, a
// missing child-session resolver, an unreadable turn id or a write error simply
// leaves the turn unparked — the child-completion wake still fires on the normal
// projection path, and this helper never fails or delays the spawn.
func (c *sessionAgentController) parkAgentChildObligation(ctx context.Context, parentSessionID, childSessionID string) {
	c.parkAgentChildObligationWithRestart(ctx, parentSessionID, childSessionID, false)
}

func (c *sessionAgentController) parkAgentChildObligationWithRestart(ctx context.Context, parentSessionID, childSessionID string, restart bool) {
	if c == nil || c.handler == nil {
		return
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	if parentSessionID == "" || childSessionID == "" {
		return
	}
	if c.handler.agentSessionObligationResolver() == nil {
		// Without a durable judge the record could never settle; do not write
		// an unparkable suspension (I9 conservative direction). Checked before
		// the store accessor so an unwired host never lazy-creates a batch DB
		// just to discard the write.
		return
	}
	store := c.handler.getSubagentBatchStore()
	if store == nil || !store.IsDurable() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	turnID := c.apiTurnIDForSession(ctx, parentSessionID)
	if turnID == "" {
		return
	}
	obligationID := subagentbatch.AgentSessionObligationID(childSessionID)
	record, _, _, err := subagentbatch.AppendTurnSuspensionObligation(
		ctx,
		store,
		parentSessionID,
		turnID,
		strings.TrimSpace(agent.EpisodeIDFromContext(ctx)),
		parentSessionID,
		obligationID,
		restart,
	)
	if err != nil || record == nil {
		return
	}
	// Spawn/followup starts the child before this host-side park is persisted.
	// Reconcile only after the durable write so a terminal child cannot leave
	// the parent parked with no wake.
	_ = c.handler.reconcileParkedTurnSettlement(ctx, record)
}

// bindAPIAgentChildParentTurn snapshots the caller's logical turn/episode onto
// the target child session before a triggered follow-up/input run starts. The
// completion projection then carries the exact parent identity instead of
// reverse-looking it up from the child id (which becomes ambiguous after a
// child session is resumed or reused).
func (c *sessionAgentController) bindAPIAgentChildParentTurn(ctx context.Context, childSessionID string) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return
	}
	turnID := strings.TrimSpace(agent.TurnIDFromContext(ctx))
	episodeID := strings.TrimSpace(agent.EpisodeIDFromContext(ctx))
	if turnID == "" && episodeID == "" {
		return
	}
	childSessionID = strings.TrimSpace(childSessionID)
	if childSessionID == "" {
		return
	}
	childSession, err := c.handler.sessionManager.Get(ctx, childSessionID)
	if err != nil || childSession == nil {
		return
	}
	changed := false
	if turnID != "" && apiSessionContextString(childSession, toolbroker.AgentSessionContextParentTurnID) != turnID {
		childSession.SetContext(toolbroker.AgentSessionContextParentTurnID, turnID)
		changed = true
	}
	if episodeID != "" && apiSessionContextString(childSession, toolbroker.AgentSessionContextParentEpisodeID) != episodeID {
		childSession.SetContext(toolbroker.AgentSessionContextParentEpisodeID, episodeID)
		changed = true
	}
	if changed {
		_ = c.handler.sessionManager.Update(ctx, childSession)
	}
}

// parkTriggeredChildObligation registers a triggered follow-up/input delivery
// to an existing child session as a durable obligation of the caller's current
// turn. This mirrors the CLI host's localActorRegistry.parkTriggeredChildObligation;
// without it the API host could end a turn while the child it just re-triggered
// is still running, and only the generic in-flight signal would be left.
func (c *sessionAgentController) parkTriggeredChildObligation(ctx context.Context, callerSessionID, targetSessionID string) {
	if c == nil || c.handler == nil {
		return
	}
	callerSessionID = strings.TrimSpace(callerSessionID)
	targetSessionID = strings.TrimSpace(targetSessionID)
	if callerSessionID == "" || targetSessionID == "" || strings.EqualFold(callerSessionID, targetSessionID) {
		return
	}
	store := c.handler.getAgentControlAgentStore()
	if store == nil {
		return
	}
	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		AgentID:       targetSessionID,
		IncludeClosed: true,
		Limit:         1,
	})
	if err != nil || len(records) == 0 {
		return
	}
	record := records[0].Normalize()
	if record.Depth <= 0 {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(record.ParentSessionID), callerSessionID) {
		return
	}
	if record.IsTeamTeammate() {
		return
	}
	c.markAPIAgentChildRunning(ctx, callerSessionID, targetSessionID)
	c.parkAgentChildObligationWithRestart(ctx, callerSessionID, targetSessionID, true)
}

// markAPIAgentChildRunning writes a non-terminal lifecycle marker before a
// triggered follow-up starts a new run on a reused child session. The
// obligation resolver reads the latest lifecycle row, so without this marker
// the previous run's terminal row could settle the parent too early.
func (c *sessionAgentController) markAPIAgentChildRunning(ctx context.Context, parentSessionID, childSessionID string) {
	if c == nil || c.handler == nil {
		return
	}
	store := c.handler.getSupervisionStore()
	if store == nil {
		return
	}
	identity := supervision.AgentCompletionIdentity{
		ParentTurnID:    strings.TrimSpace(agent.TurnIDFromContext(ctx)),
		ParentEpisodeID: strings.TrimSpace(agent.EpisodeIDFromContext(ctx)),
		TerminalEventID: fmt.Sprintf("trigger:%d", time.Now().UTC().UnixNano()),
	}
	_, _ = supervision.ProjectAgentSessionRunning(
		ctx,
		store,
		strings.TrimSpace(parentSessionID),
		strings.TrimSpace(parentSessionID),
		strings.TrimSpace(childSessionID),
		identity,
	)
}

func apiSessionContextString(session *chat.Session, key string) string {
	if session == nil {
		return ""
	}
	value, ok := session.GetContext(key)
	if !ok || value == nil {
		return ""
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}
