package chat

import (
	"testing"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestIsFinalChildCompletionEventWaitingEpisodeIsNonTerminal(t *testing.T) {
	waiting := runtimeevents.Event{Type: EventSessionEnd, Payload: map[string]interface{}{"final": false}}
	if IsFinalChildCompletionEvent(waiting) {
		t.Fatal("waiting episode must not close child completion subscription")
	}
	legacy := runtimeevents.Event{Type: EventSessionEnd, Payload: map[string]interface{}{}}
	if !IsFinalChildCompletionEvent(legacy) {
		t.Fatal("legacy session_end without final flag remains terminal")
	}
}

func TestChildCompletionSummaryUsesOnlySuccessfulOutput(t *testing.T) {
	session := NewSession("parent")
	session.AddMessage(*runtimetypes.NewAssistantMessage("DIRECT_CHILD_ANSWER"))

	if got := ChildCompletionSummary(session, map[string]interface{}{
		"success":        true,
		"output_present": true,
	}); got != "DIRECT_CHILD_ANSWER" {
		t.Fatalf("successful child summary = %q, want DIRECT_CHILD_ANSWER", got)
	}
	if got := ChildCompletionSummary(session, map[string]interface{}{
		"success":        false,
		"output_present": true,
	}); got != "" {
		t.Fatalf("failed child must not borrow history as summary, got %q", got)
	}
	if got := ChildCompletionSummary(session, map[string]interface{}{
		"success":        true,
		"output_present": false,
	}); got != "" {
		t.Fatalf("no-output child must not borrow history as summary, got %q", got)
	}
}
