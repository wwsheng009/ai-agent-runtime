package commands

import (
	"context"
	"strings"
	"testing"
)

// E4（P2-6）：cleanup 结果诚实性——只有真正完成清理才清 Stopping；
// 超时/未完成时保留 Stopping 并追加可重试提示。

func TestFinishInterruptCleanupUIKeepsStoppingOnIncompleteOutcome(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetAgentStage(chatAgentStageStopping)

	session.finishInterruptCleanupUIAfter(chatInterruptCleanupOutcome{
		stopped:      false,
		actors:       2,
		failedActors: 1,
	})

	if got := coord.AgentStage(); got != chatAgentStageStopping {
		t.Fatalf("incomplete cleanup must keep Stopping, got stage %v", got)
	}
}

func TestFinishInterruptCleanupUIClearsStoppingOnCompleteOutcome(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetAgentStage(chatAgentStageStopping)

	session.finishInterruptCleanupUIAfter(chatInterruptCleanupOutcome{stopped: true})

	if got := coord.AgentStage(); got != chatAgentStageIdle {
		t.Fatalf("completed cleanup must return to Idle, got stage %v", got)
	}
}

func TestFinishInterruptCleanupUIReportsParkedAbandonFailure(t *testing.T) {
	session := &ChatSession{}
	bridge := newChatRuntimeEventBridge(session)
	session.RuntimeEventBridge = bridge
	coord := newTestChatInteractionCoordinator(t, session)
	t.Cleanup(coord.Shutdown)
	session.Interaction = coord
	coord.SetAgentStage(chatAgentStageStopping)

	session.finishInterruptCleanupUIAfter(chatInterruptCleanupOutcome{
		stopped:         false,
		actors:          1,
		abandonFailures: 1,
	})
	coord.waitUIActorIdle()

	if got := coord.AgentStage(); got != chatAgentStageStopping {
		t.Fatalf("failed parked abandon must keep Stopping, got stage %v", got)
	}
	snapshot := bridge.sceneSnapshot()
	if snapshot == nil || len(snapshot.Cells) == 0 {
		t.Fatalf("expected a visible abandon-failure supplement, got %+v", snapshot)
	}
	found := false
	for _, cell := range snapshot.Cells {
		if strings.Contains(cell.Source, "挂起回合未能完整放弃") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("abandon-failure supplement missing: %+v", snapshot.Cells)
	}
}

func TestFinishInterruptCleanupUIReportsSuccessfulParkedAbandon(t *testing.T) {
	session := &ChatSession{}
	bridge := newChatRuntimeEventBridge(session)
	session.RuntimeEventBridge = bridge
	coord := newTestChatInteractionCoordinator(t, session)
	t.Cleanup(coord.Shutdown)
	session.Interaction = coord
	coord.SetAgentStage(chatAgentStageStopping)

	session.finishInterruptCleanupUIAfter(chatInterruptCleanupOutcome{
		stopped:         true,
		actors:          1,
		abandonedActors: 1,
	})
	coord.waitUIActorIdle()

	if got := coord.AgentStage(); got != chatAgentStageIdle {
		t.Fatalf("successful cleanup must return to Idle, got stage %v", got)
	}
	snapshot := bridge.sceneSnapshot()
	if snapshot == nil || len(snapshot.Cells) == 0 {
		t.Fatalf("expected a successful abandon supplement, got %+v", snapshot)
	}
	found := false
	for _, cell := range snapshot.Cells {
		if strings.Contains(cell.Source, "已放弃 1 个挂起回合") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("successful abandon supplement missing: %+v", snapshot.Cells)
	}
}

func TestInterruptActiveRunsNilHostReportsStopped(t *testing.T) {
	var host *localChatRuntimeHost
	outcome := host.interruptActiveRuns(context.Background(), "session-1", "", "")
	if !outcome.stopped {
		t.Fatalf("nil host has nothing to stop and must report stopped, got %#v", outcome)
	}
	if outcome.actors != 0 || outcome.failedActors != 0 {
		t.Fatalf("nil host must not report actors, got %#v", outcome)
	}
}

func TestRecordInterruptActorOutcomeCountsAbandonAndFailure(t *testing.T) {
	host := &localChatRuntimeHost{}
	outcome := chatInterruptCleanupOutcome{stopped: true}

	host.recordInterruptActorOutcome(&outcome, chatInterruptActorOutcome{
		stopped:         true,
		abandonedTurnID: "turn-parked",
	})
	host.recordInterruptActorOutcome(&outcome, chatInterruptActorOutcome{
		stopped:      true,
		abandonError: "child still busy",
	})

	if outcome.abandonedActors != 1 {
		t.Fatalf("abandonedActors = %d, want 1", outcome.abandonedActors)
	}
	if outcome.abandonFailures != 1 {
		t.Fatalf("abandonFailures = %d, want 1", outcome.abandonFailures)
	}
}
