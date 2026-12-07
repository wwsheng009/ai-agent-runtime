package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func seedAPILateParkedSuspension(t *testing.T, controller *sessionAgentController, parentID, childID, turnID, episodeID string) *subagentbatch.TurnSuspension {
	t.Helper()
	ctx := context.Background()
	handler := controller.handler
	_, err := supervision.ProjectAgentCompletion(
		ctx,
		handler.getSupervisionStore(),
		handler.getSupervisionWakeScheduler(),
		parentID,
		parentID,
		childID,
		"completed",
		"agent.completed",
	)
	require.NoError(t, err)
	record, _, _, err := subagentbatch.AppendTurnSuspensionObligation(
		ctx,
		handler.getSubagentBatchStore(),
		parentID,
		turnID,
		episodeID,
		parentID,
		subagentbatch.AgentSessionObligationID(childID),
		false,
	)
	require.NoError(t, err)
	require.NotNil(t, record)
	return record
}

// TestAPIResumeAdmissionProjectsLateSuspensionOntoStaleRuntimeState pins the
// dispatch-before-park repair end to end: the runtime state cache may still say
// finalized/idle after the parent run ended, while the durable suspension lands
// later. Admission must read the ledger as the source of truth and deliver the
// settled wake instead of retrying forever.
// TestRuntimeParkedProjectionUsesDurableSuspension pins the UI read path: the
// banner/state projection must not depend on the stale RuntimeState cache.
func TestRuntimeParkedProjectionUsesDurableSuspension(t *testing.T) {
	ctx := context.Background()
	controller, sessionManager := newAPIAgentObligationFixture(t)
	parent, err := sessionManager.Create(ctx, "user-api-parked-projection")
	require.NoError(t, err)
	child, err := sessionManager.Create(ctx, "user-api-parked-projection-child")
	require.NoError(t, err)

	handler := controller.handler
	scheduler := supervision.NewWakeScheduler(handler.getSupervisionStore(), supervision.WakeSchedulerConfig{})
	handler.SetSupervisionWakeScheduler(scheduler)
	seedAPILateParkedSuspension(t, controller, parent.ID, child.ID, "turn-projection", "ep-projection")

	stale := &chat.RuntimeState{
		SessionID:     parent.ID,
		Status:        chat.SessionIdle,
		CurrentTurnID: "turn-projection",
	}
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(ctx, stale))

	projected, record, err := handler.projectAPIRuntimeState(ctx, parent.ID, stale)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.NotNil(t, projected)
	require.Equal(t, chat.SessionIdle, projected.Status)
	require.Empty(t, projected.CurrentTurnID)
	require.Equal(t, "turn-projection", projected.SuspendedTurnID)
	require.Equal(t, "ep-projection", projected.SuspendedEpisodeID)
	require.Equal(t, chat.ParentTurnPhaseParked, projected.TurnPhase)

	payload := handler.runtimeParkedTurnPayloadFromRecord(projected, record)
	require.NotNil(t, payload)
	require.Equal(t, "turn-projection", payload["turn_id"])
	require.Equal(t, "ep-projection", payload["episode_id"])
	require.Equal(t, 1, payload["obligation_count"])
}

// TestAPIRunnableFallsBackToDurableParkedSnapshot pins the admission gate: the
// actor in-memory summary is not allowed to keep a durable parked turn
// unrunnable. Even with no live actor (evicted/restart), the ledger-backed
// snapshot must authorize the dispatcher attempt.
func TestAPIRunnableFallsBackToDurableParkedSnapshot(t *testing.T) {
	ctx := context.Background()
	controller, sessionManager := newAPIAgentObligationFixture(t)
	parent, err := sessionManager.Create(ctx, "user-api-runnable-fallback")
	require.NoError(t, err)
	child, err := sessionManager.Create(ctx, "user-api-runnable-fallback-child")
	require.NoError(t, err)

	handler := controller.handler
	scheduler := supervision.NewWakeScheduler(handler.getSupervisionStore(), supervision.WakeSchedulerConfig{})
	handler.SetSupervisionWakeScheduler(scheduler)
	seedAPILateParkedSuspension(t, controller, parent.ID, child.ID, "turn-runnable", "ep-runnable")
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID:     parent.ID,
		Status:        chat.SessionIdle,
		CurrentTurnID: "turn-runnable",
	}))
	// Force the actor lookup to fail so only the durable snapshot can make the
	// parent runnable; the session was already created and seeded above.
	handler.sessionManager = nil

	var deliveries int
	consumer := handler.supervisionResumeDispatcher(scheduler)
	require.NotNil(t, consumer)
	consumer.Deliver = nil
	consumer.DeliverResume = func(context.Context, string, string, *supervision.Digest, []string, *supervision.ResumeContext) error {
		deliveries++
		return nil
	}
	require.True(t, consumer.Runnable(ctx, parent.ID, parent.ID, ""),
		"a durable parked snapshot must remain runnable without an in-process actor")

	_, err = supervision.NudgeParkedSession(ctx, supervision.SettledSweepHost{
		Batches:   handler.getSubagentBatchStore(),
		Resolvers: handler.obligationResolvers(),
		InjectResume: func(context.Context, supervision.ResumeDelivery) error {
			deliveries++
			return nil
		},
	}, parent.ID, parent.ID)
	require.NoError(t, err)
	require.Equal(t, 1, deliveries, "the durable snapshot must be injected exactly once")
}

// TestParkedStateRepairWorkerConvergesRuntimeCache pins the write side of the
// cache/ledger convergence: the durable suspension is projected into the actor
// RuntimeState by the lifecycle-owned repair worker, not by a request/event
// stack.
func TestParkedStateRepairWorkerConvergesRuntimeCache(t *testing.T) {
	ctx := context.Background()
	controller, sessionManager := newAPIAgentObligationFixture(t)
	parent, err := sessionManager.Create(ctx, "user-api-parked-repair")
	require.NoError(t, err)
	child, err := sessionManager.Create(ctx, "user-api-parked-repair-child")
	require.NoError(t, err)
	handler := controller.handler
	scheduler := supervision.NewWakeScheduler(handler.getSupervisionStore(), supervision.WakeSchedulerConfig{})
	handler.SetSupervisionWakeScheduler(scheduler)
	record := seedAPILateParkedSuspension(t, controller, parent.ID, child.ID, "turn-repair", "ep-repair")
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID:     parent.ID,
		Status:        chat.SessionIdle,
		CurrentTurnID: "turn-repair",
	}))

	handler.enqueueParkedStateRepair(record)
	handler.parkedStateRepairMu.Lock()
	require.NotNil(t, handler.parkedStateRepairCh, "the lifecycle-owned repair worker must be started")
	handler.parkedStateRepairMu.Unlock()
	require.Eventually(t, func() bool {
		state, err := handler.getSessionRuntimeStore().LoadState(ctx, parent.ID)
		return err == nil && state != nil &&
			state.SuspendedTurnID == "turn-repair" &&
			state.TurnPhase == chat.ParentTurnPhaseParked &&
			state.CurrentTurnID == ""
	}, 15*time.Second, 10*time.Millisecond)
}
