package agentmailboxadapter

import (
	"strings"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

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
