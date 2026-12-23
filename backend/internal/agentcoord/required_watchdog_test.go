package agentcoord

import (
	"context"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func TestWatchdogAttentionReachesTurnDecisionForCurrentGeneration(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	key := agentmailbox.DirectExecutionKey{
		ParentSessionID:     "parent",
		OriginTurnID:        "turn-1",
		TaskID:              "child",
		ExecutionGeneration: 2,
	}
	if _, err := store.RegisterDirectRequiredTask(ctx, key); err != nil {
		t.Fatalf("register direct required task: %v", err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	options := agentmailbox.RequiredTaskWatchOptions{
		Now:          now,
		MaxAttempts:  1,
		BaseBackoff:  time.Second,
		InitialGrace: time.Second,
		Probe: func(context.Context, agentmailbox.RequiredTaskWatchState) (agentmailbox.RequiredTaskLiveness, string, error) {
			return agentmailbox.RequiredTaskLivenessIdle, "child never started", nil
		},
		Wake: func(context.Context, agentmailbox.RequiredTaskWatchState) error { return nil },
	}
	if _, err := agentmailbox.ReconcileRequiredTasks(ctx, store, options); err != nil {
		t.Fatalf("observe stalled task: %v", err)
	}
	options.Now = now.Add(time.Second)
	result, err := agentmailbox.ReconcileRequiredTasks(ctx, store, options)
	if err != nil {
		t.Fatalf("escalate stalled task: %v", err)
	}
	if result.Attention != 1 {
		t.Fatalf("watchdog attention result = %+v", result)
	}

	coordinator := NewParentCoordinator(store)
	coordinator.Required = func(context.Context, string, string) ([]string, error) {
		return []string{"child"}, nil
	}
	decision, err := coordinator.TurnDecision(ctx, "parent", "turn-1")
	if err != nil {
		t.Fatalf("turn decision: %v", err)
	}
	if decision.Finalize || decision.Reason != "attention_required" ||
		len(decision.Attention) != 1 || decision.Attention[0] != "child" {
		t.Fatalf("watchdog attention must surface in turn decision: %+v", decision)
	}
	if len(decision.Pending) != 1 || decision.Pending[0] != "child" {
		t.Fatalf("required child must remain pending: %+v", decision)
	}
}

func TestWatchdogAttentionForOlderGenerationDoesNotSurface(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	first := agentmailbox.DirectExecutionKey{
		ParentSessionID: "parent", OriginTurnID: "turn-1", TaskID: "child", ExecutionGeneration: 1,
	}
	if _, err := store.RegisterDirectRequiredTask(ctx, first); err != nil {
		t.Fatalf("register generation 1: %v", err)
	}
	stale, err := (agentmailbox.Message{
		MessageID:           agentmailbox.StableMessageID("child", "parent", 1, agentmailbox.KindAttention, agentmailbox.StatusNeedsAttention, "old"),
		ParentSessionID:     "parent",
		OriginTurnID:        "turn-1",
		ExecutionGeneration: 1,
		TaskID:              "child",
		ChildID:             "child",
		Kind:                agentmailbox.KindAttention,
		Status:              agentmailbox.StatusNeedsAttention,
		Summary:             "old generation stalled",
	}).Normalize()
	if err != nil {
		t.Fatalf("normalize stale attention: %v", err)
	}
	if _, _, err := store.Append(ctx, stale); err != nil {
		t.Fatalf("append stale attention: %v", err)
	}
	second := first
	second.ExecutionGeneration = 2
	if _, err := store.RegisterDirectRequiredTask(ctx, second); err != nil {
		t.Fatalf("register generation 2: %v", err)
	}
	decision, err := NewGate(store).decide(ctx, "parent", "turn-1", []string{"child"}, 0)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if len(decision.Attention) != 0 || decision.Reason != "pending_children" {
		t.Fatalf("stale generation attention must be filtered: %+v", decision)
	}
}
