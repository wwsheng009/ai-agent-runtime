package runtimeapi

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/runsupervisor"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

type handlerTeamLifecycleService struct {
	handler           *Handler
	supervisor        *runsupervisor.Supervisor
	terminalCleanupMu sync.Mutex
	terminalCleanup   map[string]struct{}
}

const teamTerminalCleanupTimeout = 10 * time.Second

func newHandlerTeamLifecycleService(handler *Handler) *handlerTeamLifecycleService {
	if handler == nil {
		return nil
	}
	service := &handlerTeamLifecycleService{handler: handler}
	var supervisorConfig runsupervisor.Config
	if handler.runtimeConfig != nil {
		supervisorConfig = runtimehost.BuildRunSupervisorConfig(handler.runtimeConfig)
	}
	service.supervisor = runsupervisor.New(supervisorConfig, runsupervisor.Hooks{
		DesiredRuns:  service.desiredRunIDs,
		RunLoop:      service.runLoop,
		OwnerAllowed: service.runOwnerAllowed,
		OnEvent:      service.publishSupervisorEvent,
		OnSettled:    service.ReplayStoredTerminalEvents,
	})
	return service
}

func (h *Handler) teamLifecycleService() *handlerTeamLifecycleService {
	if h == nil {
		return nil
	}
	h.teamStoreMu.Lock()
	if h.teamLifecycle == nil {
		h.teamLifecycle = newHandlerTeamLifecycleService(h)
	}
	service := h.teamLifecycle
	h.teamStoreMu.Unlock()
	return service
}

func (s *handlerTeamLifecycleService) desiredRunIDs(ctx context.Context) ([]string, error) {
	if s == nil || s.handler == nil {
		return nil, nil
	}
	store := s.handler.getTeamStore()
	if store == nil {
		return nil, nil
	}
	if s.handler.getTeamOrchestrator() == nil {
		return nil, nil
	}
	teams, err := store.ListRuns(ctx, team.RunFilter{Status: team.RunStatusActive})
	if err != nil {
		return nil, err
	}
	teamIDs := make([]string, 0, len(teams))
	for _, item := range teams {
		if teamID := strings.TrimSpace(item.ID); teamID != "" {
			teamIDs = append(teamIDs, teamID)
		}
	}
	return teamIDs, nil
}

// runOwnerAllowed consults the durable orchestrator lease before starting a loop.
// The orchestrator still acquires/renews the authoritative lease in
// RunWithWake; this hook only avoids needlessly starting a guaranteed-loser
// loop while another live host owns the team.
func (s *handlerTeamLifecycleService) runOwnerAllowed(ctx context.Context, teamID string) bool {
	if s == nil || s.handler == nil {
		return false
	}
	orchestrator := s.handler.getTeamOrchestrator()
	ownerID := ""
	if orchestrator != nil {
		ownerID = strings.TrimSpace(orchestrator.OwnerID)
	}
	return runtimehost.RunOwnerAllowed(ctx, s.handler.getTeamStore(), teamID, ownerID, time.Now().UTC())
}

func (s *handlerTeamLifecycleService) runLoop(ctx context.Context, teamID string, wake <-chan struct{}) error {
	if s == nil || s.handler == nil {
		return nil
	}
	orchestrator := s.handler.getTeamOrchestrator()
	if orchestrator == nil {
		return nil
	}
	err := orchestrator.RunWithWake(ctx, teamID, wake)
	if errors.Is(err, team.ErrOrchestratorLeaseHeld) {
		// Another instance holds the durable owner lease. The loop is not
		// broken: exit quietly and let the next reconcile attempt re-check,
		// which is how a live backup instance takes over after a crash.
		s.publishSupervisorEvent(runsupervisor.Event{
			Type:   "team.orchestrator.owner_lease_held",
			RunID:  teamID,
			Reason: "durable_owner_lease_held_by_another_instance",
		})
		return nil
	}
	return err
}

func (s *handlerTeamLifecycleService) SyncLoops() {
	if s == nil || s.supervisor == nil {
		return
	}
	_ = s.supervisor.Reconcile(context.Background())
}

// ResumeTeamLoops kicks the team supervisor once during process startup so Team
// Runs that were still active before a restart keep executing. Without this,
// loops only start when an unrelated API call happens to reach SyncLoops, and an
// interrupted run silently stays active but idle until someone pauses/resumes it.
func (h *Handler) ResumeTeamLoops() {
	if h == nil {
		return
	}
	go func() {
		if lifecycle := h.teamLifecycleService(); lifecycle != nil {
			lifecycle.SyncLoops()
		}
	}()
}

func (s *handlerTeamLifecycleService) publishSupervisorEvent(event runsupervisor.Event) {
	if s == nil || s.handler == nil {
		return
	}
	payload := map[string]interface{}{
		"team_id":       strings.TrimSpace(event.RunID),
		"generation":    event.Generation,
		"restart_count": event.RestartCount,
		"reason":        strings.TrimSpace(event.Reason),
		"timestamp":     event.Timestamp.UTC().Format(time.RFC3339Nano),
	}
	switch event.Type {
	case "team.orchestrator.loop.started":
		payload["start_reason"] = event.Reason
	case "team.orchestrator.loop.stopped", "team.orchestrator.loop.error":
		payload["stop_reason"] = event.Reason
	}
	if event.Error != "" {
		payload["error"] = event.Error
	}
	if !event.NextRestartAt.IsZero() {
		payload["next_restart_at"] = event.NextRestartAt.UTC().Format(time.RFC3339Nano)
	}
	s.handler.publishRuntimeEvent(event.Type, "trace_"+uuid.NewString(), payload)
}

func (s *handlerTeamLifecycleService) ReplayStoredTerminalEvents(teamID string) {
	if s == nil || s.handler == nil {
		return
	}
	store := s.handler.getTeamStore()
	if store == nil {
		return
	}
	ctx := context.Background()
	teamID = strings.TrimSpace(teamID)
	s.handler.syncTeamRunTerminalState(store, teamID)
	events, err := team.ReadReplayableTeamLifecycleEvents(ctx, store, teamID)
	if err != nil {
		return
	}
	publish := func(event team.TeamEvent) {
		payload := map[string]interface{}{}
		for key, value := range event.Payload {
			payload[key] = value
		}
		if event.TeamID != "" {
			payload["team_id"] = event.TeamID
		}
		s.handler.getRuntimeEventBus().Publish(runtimeevents.Event{
			Type:      normalizeTeamEventType(event.Type),
			AgentName: "team-orchestrator",
			Payload:   payload,
			Timestamp: event.Timestamp,
		})
	}
	for _, event := range events {
		publish(event.TeamEvent)
		if strings.EqualFold(strings.TrimSpace(event.Type), "team.completed") {
			s.closeTerminalWorkersAsync(teamID)
		}
	}
	// A settled loop may have lost its lease. Only replay a terminal Team's
	// current body, never a superseded summary from the bounded history page.
	record, err := store.GetRun(ctx, teamID)
	if err != nil || record == nil || !team.IsTerminalRunStatus(record.Status) {
		return
	}
	summary, err := team.ReadTeamSummary(ctx, store, teamID, record.Status)
	if err == nil && summary.Event != nil && summary.Text != "" {
		publish(summary.Event.TeamEvent)
	}
}

// closeTerminalWorkersAsync mirrors the CLI host's terminal-team cleanup:
// after a team reaches terminal state, stop its non-lead child sessions. The
// close path is idempotent and best-effort; a team whose status is still active
// is never torn down.
//
// Do not call ReconcileTerminalRunState here. team.completed is emitted by
// finalizeTerminalTeamState before it generates and persists the terminal
// summary; re-entering reconciliation from the event bus lets a second caller
// win the summary lock and overwrite the original caller's structured summary
// metadata (trace/error type/fallback details). The terminal event is
// authoritative: wait for the sessions to settle and close the teammates.
func (s *handlerTeamLifecycleService) closeTerminalWorkersAsync(teamID string) {
	if s == nil || s.handler == nil {
		return
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return
	}
	s.terminalCleanupMu.Lock()
	if s.terminalCleanup == nil {
		s.terminalCleanup = map[string]struct{}{}
	}
	if _, exists := s.terminalCleanup[teamID]; exists {
		s.terminalCleanupMu.Unlock()
		return
	}
	s.terminalCleanup[teamID] = struct{}{}
	s.terminalCleanupMu.Unlock()
	go func() {
		defer func() {
			s.terminalCleanupMu.Lock()
			delete(s.terminalCleanup, teamID)
			s.terminalCleanupMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), teamTerminalCleanupTimeout)
		defer cancel()
		s.waitForTeamSessionsSettled(ctx, teamID)
		_ = s.closeTerminalWorkers(context.Background(), teamID)
	}()
}

func (s *handlerTeamLifecycleService) waitForTeamSessionsSettled(ctx context.Context, teamID string) {
	if s == nil || s.handler == nil || s.handler.getSessionRuntimeStore() == nil {
		return
	}
	store := s.handler.getTeamStore()
	if store == nil {
		return
	}
	record, err := store.GetRun(ctx, teamID)
	if err != nil || record == nil {
		return
	}
	teammates, err := store.ListRunWorkers(ctx, teamID)
	if err != nil {
		return
	}
	sessionIDs := make([]string, 0, len(teammates)+1)
	if lead := strings.TrimSpace(record.LeadSessionID); lead != "" {
		sessionIDs = append(sessionIDs, lead)
	}
	for _, teammate := range teammates {
		if sessionID := strings.TrimSpace(teammate.SessionID); sessionID != "" {
			sessionIDs = append(sessionIDs, sessionID)
		}
	}
	runtimeStore := s.handler.getSessionRuntimeStore()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		busy := false
		for _, sessionID := range sessionIDs {
			state, stateErr := runtimeStore.LoadState(ctx, sessionID)
			if stateErr != nil || state == nil {
				continue
			}
			switch state.Status {
			case chat.SessionRunning, chat.SessionWaitingApproval, chat.SessionWaitingInput, chat.SessionRewinding:
				busy = true
			}
		}
		if !busy {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *handlerTeamLifecycleService) closeTerminalWorkers(ctx context.Context, teamID string) error {
	if s == nil || s.handler == nil {
		return nil
	}
	store := s.handler.getTeamStore()
	if store == nil {
		return nil
	}
	record, err := store.GetRun(ctx, teamID)
	if err != nil {
		return err
	}
	if record == nil || record.Status == team.RunStatusActive {
		return nil
	}
	leadSessionID := strings.TrimSpace(record.LeadSessionID)
	teammates, err := store.ListRunWorkers(ctx, teamID)
	if err != nil {
		return err
	}
	controller := s.handler.getAgentSessionController()
	var closeErr error
	for _, teammate := range teammates {
		sessionID := strings.TrimSpace(teammate.SessionID)
		if sessionID == "" || strings.EqualFold(sessionID, leadSessionID) ||
			strings.EqualFold(strings.TrimSpace(teammate.ID), "lead") {
			continue
		}
		if controller != nil {
			if _, err := controller.Close(toolctx.WithSessionID(ctx, leadSessionID), sessionID); err != nil && closeErr == nil {
				closeErr = err
			}
			continue
		}
		// The fallback host still has to use the durable direct-close
		// protocol.  A stopped actor or a missing actor is not itself a
		// cancellation terminal, so do not ignore either the stop or close
		// errors and do not bypass mailbox reconciliation.
		if err := s.handler.applyTerminalSessionAction(ctx, sessionID, "team_completed", func(actionCtx context.Context, id string) error {
			if s.handler.sessionManager == nil {
				return nil
			}
			err := s.handler.sessionManager.Close(actionCtx, id)
			if err == chat.ErrSessionNotFound {
				return nil
			}
			return err
		}); err != nil && closeErr == nil {
			closeErr = err
		}
		s.handler.releaseSessionSupervisionObligations(ctx, sessionID)
	}
	return closeErr
}

func (s *handlerTeamLifecycleService) StopLoop(teamID string) {
	if s == nil || s.supervisor == nil {
		return
	}
	s.supervisor.StopLoop(teamID, "explicit_stop")
}

func (s *handlerTeamLifecycleService) StopAllLoops() {
	if s == nil || s.supervisor == nil {
		return
	}
	s.supervisor.Stop()
}

func (s *handlerTeamLifecycleService) HasLoop(teamID string) bool {
	return s != nil && s.supervisor != nil && s.supervisor.HasLoop(teamID)
}

func (s *handlerTeamLifecycleService) LoopCount() int {
	if s == nil || s.supervisor == nil {
		return 0
	}
	return s.supervisor.LoopCount()
}

func (s *handlerTeamLifecycleService) SupervisorSnapshot() runsupervisor.Snapshot {
	if s == nil || s.supervisor == nil {
		return runsupervisor.Snapshot{}
	}
	return s.supervisor.Snapshot()
}
