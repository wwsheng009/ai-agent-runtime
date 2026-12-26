package agentmailboxadapter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func TestPublishAttentionRecoversOnlyUnambiguousDirectEvents(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	key := agentmailbox.DirectExecutionKey{ParentSessionID: "p", OriginTurnID: "turn", TaskID: "child"}
	_, err := store.RegisterDirectRequiredTask(ctx, key)
	require.NoError(t, err)
	legacy := map[string]any{"question_id": "q"}
	publish := func(payload map[string]any) error {
		return PublishAttention(ctx, store, "p", "child", "child", "", "turn", "question_requested", payload, false)
	}
	require.NoError(t, publish(legacy))
	require.NotContains(t, legacy, "execution_generation")
	_, err = store.RegisterDirectRequiredTask(ctx, key)
	require.NoError(t, err)
	require.ErrorIs(t, publish(legacy), agentmailbox.ErrDirectExecutionMismatch)
	require.NoError(t, publish(map[string]any{"question_id": "q", "origin_turn_id": "turn", "execution_generation": 2}))
	page, err := store.ReadAfter(ctx, "p", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, page, 2)
	require.Equal(t, int64(1), page[0].ExecutionGeneration)
	require.Equal(t, int64(2), page[1].ExecutionGeneration)
}

func TestDirectAttentionAndResolutionUseEventGeneration(t *testing.T) {
	ctx := context.Background()
	s := agentmailbox.NewMemoryStore()
	p := agentcoord.NewParentCoordinator(s)
	p.Required = s.ListRequiredTasks
	for _, gen := range []int64{1, 2} {
		_, err := s.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "child", ExecutionGeneration: gen})
		require.NoError(t, err)
	}
	payload := map[string]any{"request_id": "approval", "origin_turn_id": "turn", "execution_generation": float64(2)}
	msg, ok, err := AttentionReport("parent", "child", "child", "", "old", "approval_requested", payload, time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	_, _, err = s.Append(ctx, msg)
	require.NoError(t, err)
	d, err := p.TurnDecision(ctx, "parent", "turn")
	require.NoError(t, err)
	require.Equal(t, []string{"child"}, d.Attention)
	for _, gen := range []int64{1, 2} {
		payload["execution_generation"] = gen
		resolved, ok, err := AttentionResolutionReport("parent", "child", "child", "", "old", "approval_resolved", payload, time.Now())
		require.NoError(t, err)
		require.True(t, ok)
		_, _, err = s.Append(ctx, resolved)
		require.NoError(t, err)
		d, err = p.TurnDecision(ctx, "parent", "turn")
		require.NoError(t, err)
		require.Equal(t, gen == 1, len(d.Attention) > 0)
		require.False(t, d.Finalize)
	}
}

func TestAttentionReportApprovalIsModelVisibleButNotTerminal(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	message, ok, err := AttentionReport(
		"parent-1",
		"task-1",
		"child-1",
		"worker",
		"turn-1",
		"approval_requested",
		map[string]interface{}{
			"request_id": "approval-1",
			"tool_name":  "shell_exec",
			"reason":     "writes outside workspace",
		},
		now,
	)
	if err != nil || !ok {
		t.Fatalf("AttentionReport: ok=%v err=%v", ok, err)
	}
	if message.Kind != agentmailbox.KindAttention || message.Status != agentmailbox.StatusNeedsAttention {
		t.Fatalf("unexpected attention identity: %+v", message)
	}
	if message.TaskID != "task-1" || message.ChildID != "child-1" || message.OriginTurnID != "turn-1" {
		t.Fatalf("unexpected attention scope: %+v", message)
	}
	if message.ErrorClass != "approval_required" || message.ResultRef != "attention:approval-1" {
		t.Fatalf("unexpected attention fields: %+v", message)
	}
}

func TestAttentionReportUsesStableMessageIDForRepeatedRequest(t *testing.T) {
	first, _, err := AttentionReport(
		"parent-1", "task-1", "child-1", "worker", "turn-1", "approval_requested",
		map[string]interface{}{"request_id": "approval-1", "tool_name": "shell_exec"},
		time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
	)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := AttentionReport(
		"parent-1", "task-1", "child-1", "worker", "turn-1", "approval_requested",
		map[string]interface{}{"request_id": "approval-1", "tool_name": "shell_exec"},
		time.Date(2026, 12, 14, 12, 1, 0, 0, time.UTC),
	)
	if err != nil {
		t.Fatal(err)
	}
	if first.MessageID != second.MessageID {
		t.Fatalf("repeated request changed message id: %s != %s", first.MessageID, second.MessageID)
	}
}

func TestAttentionReportQuestionUsesPrompt(t *testing.T) {
	message, ok, err := AttentionReport(
		"parent-1", "task-1", "child-1", "worker", "turn-1", "question_asked",
		map[string]interface{}{"question_id": "q-1", "prompt": "which environment?"},
		time.Now().UTC(),
	)
	if err != nil || !ok {
		t.Fatalf("AttentionReport: ok=%v err=%v", ok, err)
	}
	if message.ErrorClass != "input_required" || message.Summary != "which environment?" {
		t.Fatalf("unexpected question attention: %+v", message)
	}
}

func TestAttentionResolutionReportSupersedesAttentionWithProgress(t *testing.T) {
	message, ok, err := AttentionResolutionReport(
		"parent-1", "task-1", "child-1", "worker", "turn-1", "approval_resolved",
		map[string]interface{}{"request_id": "approval-1", "reason": "user allowed once"},
		time.Now().UTC(),
	)
	if err != nil || !ok {
		t.Fatalf("AttentionResolutionReport: ok=%v err=%v", ok, err)
	}
	if message.Kind != agentmailbox.KindProgress || message.Status != agentmailbox.StatusRunning {
		t.Fatalf("unexpected resolution identity: %+v", message)
	}
	if message.TaskID != "task-1" || message.ChildID != "child-1" || message.OriginTurnID != "turn-1" {
		t.Fatalf("unexpected resolution scope: %+v", message)
	}
	if !strings.Contains(message.Summary, "user allowed once") {
		t.Fatalf("resolution summary missing decision: %q", message.Summary)
	}
}
