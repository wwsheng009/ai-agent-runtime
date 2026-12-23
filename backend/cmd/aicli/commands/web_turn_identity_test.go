package commands

import (
	"testing"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

func TestChatWebTurnRecorderWaitingInterruptIdentity(t *testing.T) {
	for _, identified := range []bool{false, true} {
		session, bus := newTurnRecorderTestSession(t)
		ensureChatWebTurnRecorder(session)
		bus.Publish(runtimeevents.Event{Type: runtimechat.EventSessionStart, SessionID: "session_t", Payload: map[string]interface{}{"turn_id": "parked"}})
		bus.Publish(runtimeevents.Event{Type: runtimechat.EventSessionEnd, SessionID: "session_t", Payload: map[string]interface{}{"turn_id": "parked", "turn_phase": "waiting"}})
		payload := map[string]interface{}{"final": true}
		if identified {
			payload["turn_id"] = "parked"
		}
		bus.Publish(runtimeevents.Event{Type: runtimechat.EventSessionInterrupted, SessionID: "session_t", Payload: payload})
		record := recorderForSession(session).lookup("parked")
		if record == nil || record.Status != "interrupted" || record.FinishedAt == "" {
			t.Fatalf("identified=%t: parked interruption = %+v", identified, record)
		}
	}
}

func TestChatWebTurnRecorderLateTerminalCannotFinishSuccessor(t *testing.T) {
	session, bus := newTurnRecorderTestSession(t)
	ensureChatWebTurnRecorder(session)
	for _, id := range []string{"old", "new"} {
		bus.Publish(runtimeevents.Event{Type: runtimechat.EventSessionStart, SessionID: "session_t", Payload: map[string]interface{}{"turn_id": id}})
		if id == "old" {
			bus.Publish(runtimeevents.Event{Type: runtimechat.EventSessionEnd, SessionID: "session_t", Payload: map[string]interface{}{"turn_id": id, "success": true}})
		}
	}
	for _, typ := range []string{runtimechat.EventSessionEnd, runtimechat.EventSessionInterrupted} {
		for _, id := range []string{"old", "unknown"} {
			bus.Publish(runtimeevents.Event{Type: typ, SessionID: "session_t", Payload: map[string]interface{}{"turn_id": id, "success": false}})
		}
	}
	if record := recorderForSession(session).lookup("new"); record == nil || record.Status != "running" {
		t.Fatalf("successor changed by late terminal: %+v", record)
	}
	if record := recorderForSession(session).lookup("old"); record == nil || record.Status != "completed" {
		t.Fatalf("terminal winner changed: %+v", record)
	}
}
