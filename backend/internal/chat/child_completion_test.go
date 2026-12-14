package chat

import (
	"testing"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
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
