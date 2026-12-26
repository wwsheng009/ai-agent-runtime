package runtimeapi

import (
	"context"
	"strings"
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
	handler         *Handler
	supervisor      *runsupervisor.Supervisor
	terminalCleanup runtimehost.TerminalWorkerCleanup
}

func newHandlerTeamLifecycleService(handler *Handler) *handlerTeamLifecycleService {
	if handler == nil {
		return nil
	}
	service := &handlerTeamLifecycleService{handler: handler}
	service.supervisor = runtimehost.NewTeamSupervisor(runtimehost.BuildRunSupervisorConfig(handler.runtimeConfig), runtimehost.TeamLifecycleHooks{
		Store:        handler.getTeamStore,
		Orchestrator: handler.getTeamOrchestrator,
		Publish: func(event team.TeamEvent) {
			handler.publishRuntimeEvent(event.Type, "trace_"+uuid.NewString(), event.Payload)
		},
		OnSettled: service.ReplayStoredTerminalEvents,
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

func (s *handlerTeamLifecycleService) ReplayStoredTerminalEvents(teamID string) {
	if s == nil || s.handler == nil {
		return
	}
	store := s.handler.getTeamStore()
	runtimehost.ReplayTeamTerminalEvents(store, teamID, func(id string) {
		s.handler.syncTeamRunTerminalState(store, id)
	}, func(event team.TeamEvent) {
		payload := make(map[string]interface{}, len(event.Payload)+1)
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
		if event.Type == "team.completed" {
			s.closeTerminalWorkersAsync(teamID)
		}
	})
}

// The completion event can precede the structured summary. Re-entering
// terminal reconciliation here would race its writer.
func (s *handlerTeamLifecycleService) closeTerminalWorkersAsync(teamID string) {
	if s == nil || s.handler == nil {
		return
	}
	s.terminalCleanup.Start(teamID, s.waitForTeamSessionsSettled, s.closeTerminalWorkers)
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
	return runtimehost.CloseTerminalWorkers(ctx, s.handler.getTeamStore(), teamID, s.closeWorkerSession)
}

func (s *handlerTeamLifecycleService) closeWorkerSession(ctx context.Context, leadSessionID, sessionID string) error {
	if controller := s.handler.getAgentSessionController(); controller != nil {
		_, err := controller.Close(toolctx.WithSessionID(ctx, leadSessionID), sessionID)
		return err
	}
	// Keep mailbox reconciliation on the fallback direct-close path.
	err := s.handler.applyTerminalSessionAction(ctx, sessionID, "team_completed", func(actionCtx context.Context, id string) error {
		if s.handler.sessionManager == nil {
			return nil
		}
		err := s.handler.sessionManager.Close(actionCtx, id)
		if err == chat.ErrSessionNotFound {
			return nil
		}
		return err
	})
	s.handler.releaseSessionSupervisionObligations(ctx, sessionID)
	return err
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
