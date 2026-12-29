package commands

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// TestChatRuntimeEventBridge_MailboxResumeSurvivesStaleEndRun reproduces the
// live mailbox-resume race: the parked foreground executor's deferred EndRun
// runs after the resume session_start. The resume must own a new event-adopted
// epoch, and that stale EndRun must not close it.
func TestChatRuntimeEventBridge_MailboxResumeSurvivesStaleEndRun(t *testing.T) {
	session := &ChatSession{Stream: true, RuntimeSession: &runtimechat.Session{ID: "session-mailbox-resume"}}
	bridge := newChatRuntimeEventBridge(session)
	bridge.setPrimarySessionID("session-mailbox-resume")

	bridge.BeginRun()
	startedAt := time.Date(2026, 12, 14, 20, 50, 0, 0, time.Local)
	bridge.renderMu.Lock()
	bridge.activeTurnID = "turn-mailbox-resume"
	bridge.executorTurnID = "turn-mailbox-resume"
	bridge.renderMu.Unlock()

	resume := runtimeevents.Event{
		Type:      runtimechat.EventSessionStart,
		SessionID: "session-mailbox-resume",
		Timestamp: startedAt,
		Payload: map[string]interface{}{
			"turn_id":        "turn-mailbox-resume",
			"mailbox_resume": true,
		},
	}
	bridge.maybeAdoptPrimaryRunTurn(resume)

	bridge.renderMu.Lock()
	require.True(t, bridge.runActive)
	require.Equal(t, chatRunKindInternal, bridge.runKind)
	require.Equal(t, "turn-mailbox-resume", bridge.adoptedTurnID)
	require.Equal(t, "turn-mailbox-resume", bridge.activeTurnID)
	adoptedEpoch := bridge.adoptedRunEpoch
	require.NotZero(t, adoptedEpoch)
	require.Equal(t, startedAt, bridge.logicalTurnStartedAt)
	bridge.renderMu.Unlock()

	// The old foreground executor is still returning and will call EndRun.
	bridge.EndRun()

	bridge.renderMu.Lock()
	require.True(t, bridge.runActive, "stale foreground EndRun must not close the mailbox resume epoch")
	require.Equal(t, "turn-mailbox-resume", bridge.adoptedTurnID)
	require.Equal(t, adoptedEpoch, bridge.runEpoch)
	require.Equal(t, "turn-mailbox-resume", bridge.activeTurnID)
	bridge.renderMu.Unlock()

	reasoning := runtimeevents.Event{
		Type:      runtimechat.EventAssistantReasoning,
		SessionID: "session-mailbox-resume",
		Payload: map[string]interface{}{
			"turn_id": "turn-mailbox-resume",
			"text":    "resume reasoning",
		},
	}
	require.False(t, bridge.shouldSuppressMismatchedPrimaryTurnEvent(reasoning),
		"resume stream events must not be fenced by the stale foreground run")

	parkedEnd := runtimeevents.Event{
		Type:      runtimechat.EventSessionEnd,
		SessionID: "session-mailbox-resume",
		Payload: map[string]interface{}{
			"turn_id":    "turn-mailbox-resume",
			"turn_phase": "waiting",
			"final":      false,
		},
	}
	require.False(t, bridge.shouldEndAdoptedRun(parkedEnd),
		"a parked session_end must not close the mailbox resume episode")
}

// TestChatRuntimeEventBridge_ParentFinalizedInClosingTail keeps the durable
// logical-turn terminal edge in the event log when it arrives in the same tail
// as assistant_message/session_end after EndRun.
func TestChatRuntimeEventBridge_ParentFinalizedInClosingTail(t *testing.T) {
	bridge, _ := endRunTailTestBridge(t)
	var lines []string
	bridge.eventLogSinkOverride = func(line []byte) {
		lines = append(lines, string(line))
	}

	finalized := endRunTailEvent("parent.turn.finalized", "turn-closed", map[string]interface{}{
		"phase":      "finalized",
		"turn_phase": "finalized",
		"final":      true,
	})
	require.False(t, bridge.shouldSuppressMismatchedPrimaryTurnEvent(finalized))
	require.False(t, bridge.shouldSuppressLatePrimaryRunEvent(finalized))

	bridge.handleEvent(finalized)
	joined := strings.Join(lines, "\n")
	require.Contains(t, joined, `"type":"parent.turn.finalized"`)
	require.Contains(t, joined, `"turn_id":"turn-closed"`)
}

func TestChatRuntimeEventBridge_ParentWaitingInClosingTail(t *testing.T) {
	bridge, _ := endRunTailTestBridge(t)
	var lines []string
	bridge.eventLogSinkOverride = func(line []byte) { lines = append(lines, string(line)) }
	wait := endRunTailEvent("parent.turn.waiting", "turn-closed", map[string]any{
		"phase": "waiting", "turn_phase": "waiting", "final": false,
		"reason": "background_job_pending", "command_name": "du", "job_id": "job_1",
	})
	require.Equal(t, eventClassCritical, classifyChatRuntimeEvent(wait.Type))
	require.False(t, bridge.shouldSuppressMismatchedPrimaryTurnEvent(wait))
	bridge.handleEvent(wait)
	require.Contains(t, strings.Join(lines, "\n"), `"job_id":"job_1"`)
	require.True(t, bridge.shouldSuppressMismatchedPrimaryTurnEvent(endRunTailEvent(wait.Type, "foreign", nil)))
	bridge.handleEvent(endRunTailEvent(runtimechat.EventSessionEnd, "turn-closed", map[string]any{"turn_phase": "waiting"}))
	require.True(t, bridge.shouldSuppressMismatchedPrimaryTurnEvent(wait))
}
