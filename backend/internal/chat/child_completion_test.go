package chat

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestIsFinalChildCompletionEventWaitingEpisodeIsNonTerminal(t *testing.T) {
	waiting := runtimeevents.Event{Type: EventSessionEnd, Payload: map[string]interface{}{"final": false}}
	if IsFinalChildCompletionEvent(waiting) {
		t.Fatal("waiting episode must not close child completion subscription")
	}
	unmarked := runtimeevents.Event{Type: EventSessionEnd, Payload: map[string]interface{}{}}
	if IsFinalChildCompletionEvent(unmarked) {
		t.Fatal("unmarked session_end must not be completion evidence")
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
	for _, payload := range []map[string]interface{}{
		nil,
		{"success": true},
		{"output_present": true},
		{"success": true, "output_present": "true"},
	} {
		if got := ChildCompletionSummary(session, payload); got != "" {
			t.Fatalf("terminal without output evidence borrowed history: payload=%#v summary=%q", payload, got)
		}
	}
}

func TestChildCompletionSummaryKeepsEventProductAcrossTurns(t *testing.T) {
	session := NewSession("child")
	session.SetContext(agentcontrol.SessionContextParentTurnID, "new-turn")
	session.SetContext(agentcontrol.SessionContextExecutionGeneration, int64(2))
	session.AddMessage(*runtimetypes.NewAssistantMessage("NEW_ANSWER"))
	payload := map[string]interface{}{
		"success": true, "output_present": true,
		"origin_turn_id": "old-turn", "origin_episode_id": "old-episode",
		"execution_generation": int64(1), "summary": "OLD_ANSWER",
	}
	if got := ChildCompletionSummary(session, payload); got != "OLD_ANSWER" {
		t.Fatalf("historical completion product = %q, want OLD_ANSWER", got)
	}
	copy := map[string]interface{}{}
	CopyChildCompletionFields(copy, payload)
	if copy["origin_episode_id"] != "old-episode" || copy["summary"] != "OLD_ANSWER" {
		t.Fatalf("completion copy lost event-owned evidence: %#v", copy)
	}
	delete(payload, "summary")
	if got := ChildCompletionSummary(session, payload); got != "" {
		t.Fatalf("historical event borrowed newer transcript: %q", got)
	}
	payload["origin_turn_id"] = "new-turn"
	if got := ChildCompletionSummary(session, payload); got != "" {
		t.Fatalf("older generation borrowed newer transcript: %q", got)
	}
	payload["execution_generation"] = int64(2)
	if got := ChildCompletionSummary(session, payload); got != "NEW_ANSWER" {
		t.Fatalf("matching legacy snapshot summary = %q, want NEW_ANSWER", got)
	}
}

func TestAppendChildDispatchPayloadEchoesRecipientIdentity(t *testing.T) {
	session := NewSession("child")
	session.SetContext(agentcontrol.SessionContextParentTurnID, "parent-turn")
	session.SetContext(agentcontrol.SessionContextParentEpisodeID, "parent-episode")
	session.SetContext(agentcontrol.SessionContextExecutionGeneration, int64(7))
	payload := map[string]interface{}{}
	appendChildDispatchPayload(payload, session)
	if payload["origin_turn_id"] != "parent-turn" ||
		payload["origin_episode_id"] != "parent-episode" ||
		payload["execution_generation"] != int64(7) {
		t.Fatalf("recipient dispatch identity = %#v", payload)
	}
}
