package runtimehost

import (
	"context"
	"errors"
	"strings"
	"time"

	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/runsupervisor"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// BuildRunSupervisorConfig maps the runtime's scan interval and restart policy.
func BuildRunSupervisorConfig(config *runtimecfg.RuntimeConfig) runsupervisor.Config {
	supervisorConfig := runsupervisor.Config{}
	if config == nil {
		return supervisorConfig
	}
	orchestrator := config.Team.Orchestrator
	supervisorConfig.ScanInterval = orchestrator.ReconcileInterval
	supervisorConfig.RestartBackoff = orchestrator.RestartBackoff
	supervisorConfig.MaxRestartBackoff = orchestrator.MaxRestartBackoff
	return supervisorConfig
}

// TeamLifecycleHooks resolves dependencies lazily because hosts may attach
// their store or orchestrator after constructing the lifecycle service.
type TeamLifecycleHooks struct {
	Store        func() team.Store
	Orchestrator func() *team.Orchestrator
	IncludeRun   func(team.RunRecord) bool
	Publish      func(team.TeamEvent)
	OnSettled    func(string)
}

// NewTeamSupervisor keeps discovery read-only. Only the loop that acquires
// the durable owner lease may repair or schedule work.
func NewTeamSupervisor(config runsupervisor.Config, hooks TeamLifecycleHooks) *runsupervisor.Supervisor {
	return runsupervisor.New(config, runsupervisor.Hooks{
		DesiredRuns:  hooks.desiredRuns,
		OwnerAllowed: hooks.ownerAllowed,
		RunLoop:      hooks.runLoop,
		OnEvent:      hooks.publishEvent,
		OnSettled:    hooks.OnSettled,
	})
}

func (h TeamLifecycleHooks) desiredRuns(ctx context.Context) ([]string, error) {
	store := h.Store()
	if store == nil || h.Orchestrator() == nil {
		return nil, nil
	}
	runs, err := store.ListRuns(ctx, team.RunFilter{Status: team.RunStatusActive})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		id := strings.TrimSpace(run.ID)
		if id != "" && (h.IncludeRun == nil || h.IncludeRun(run)) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (h TeamLifecycleHooks) ownerAllowed(ctx context.Context, id string) bool {
	orchestrator := h.Orchestrator()
	return orchestrator != nil && RunOwnerAllowed(ctx, orchestrator.Store, id, orchestrator.OwnerID, time.Now().UTC())
}

func (h TeamLifecycleHooks) runLoop(ctx context.Context, id string, wake <-chan struct{}) error {
	orchestrator := h.Orchestrator()
	if orchestrator == nil {
		return nil
	}
	err := orchestrator.RunWithWake(ctx, id, wake)
	if errors.Is(err, team.ErrOrchestratorLeaseHeld) {
		// A competing host won between the advisory check and acquisition.
		// Let the next scan recheck it without counting a loop failure.
		h.publishEvent(runsupervisor.Event{
			Type:      "team.orchestrator.owner_lease_held",
			RunID:     id,
			Reason:    "durable_owner_lease_held_by_another_instance",
			Timestamp: time.Now().UTC(),
		})
		return nil
	}
	return err
}

func (h TeamLifecycleHooks) publishEvent(event runsupervisor.Event) {
	if h.Publish == nil {
		return
	}
	id := strings.TrimSpace(event.RunID)
	payload := map[string]interface{}{
		"team_id":       id,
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
	h.Publish(team.TeamEvent{Type: event.Type, TeamID: id, Payload: payload, Timestamp: event.Timestamp})
}
