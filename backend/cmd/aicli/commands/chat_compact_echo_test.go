package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func compactEchoSession(t *testing.T) (*ChatSession, *chatRuntimeEventBridge, *bytes.Buffer) {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AICLI_SCENE_PRESENTER", "")
	s := &ChatSession{RuntimeSession: chat.NewSession("test"), ProviderName: "p", Model: "m"}
	b := newChatRuntimeEventBridge(s)
	b.eventLogPathOverride = filepath.Join(t.TempDir(), "runtime-events.jsonl")
	s.RuntimeEventBridge = b
	s.Interaction = newTestChatInteractionCoordinator(t, s)
	out := new(bytes.Buffer)
	s.Interaction.SetWriter(out)
	return s, b, out
}

func compactEchoUsers(t *testing.T, b *chatRuntimeEventBridge) []string {
	t.Helper()
	var users []string
	for _, c := range bridgeSceneCells(t, b) {
		if c.Kind == scene.KindUser {
			users = append(users, c.Source)
		}
	}
	return users
}

func TestSharedCompactEchoPendingBatch(t *testing.T) {
	s, b, out := compactEchoSession(t)
	s.Provider = agentconfig.Provider{
		Protocol: "openai", BaseURL: "http://127.0.0.1:1", DefaultModel: "m",
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {AutoCompactMode: "deterministic"}},
	}
	b.commitUserInput("继续")
	history := []types.Message{
		*types.NewUserMessage("old intent"),
		*types.NewAssistantMessage(strings.Repeat("Earlier analysis. ", 200)),
		*types.NewUserMessage("继续"),
		*types.NewSystemMessage("private context"),
		*types.NewUserMessage("first line\nsecond line"),
	}
	compact := buildSharedChatPromptPreflightCompactor(s, newAICLIEventRenderer(s))
	require.NotNil(t, compact)
	next, applied, err := compact(t.Context(), history)
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, history[2:], next[len(next)-3:])
	require.Equal(t, []string{"继续", "继续", "first line\nsecond line"}, compactEchoUsers(t, b))
	require.Contains(t, out.String(), "> 继续")
	require.NotContains(t, out.String(), "private context")
}

func TestCompactEchoAfterCommitBeforeTools(t *testing.T) {
	s, b, out := compactEchoSession(t)
	id := s.RuntimeSession.ID
	b.commitUserInput("继续")
	b.BeginRun()
	b.handleEvent(events.Event{Type: chat.EventSessionStart, SessionID: id, Payload: map[string]any{"turn_id": "now"}})
	const resume = "任意指令\n从这里继续"
	complete := events.Event{
		Type: chat.EventSessionCompactCompleted, SessionID: id,
		Payload: map[string]any{"turn_id": "now", "window_id": 1, "window_revision": 0,
			"provider": "p", "model": "m", "phase": "pre_turn", "message": "applied"},
		LocalUserEcho: []string{resume, "继续", "继续"},
	}
	s.Interaction.SetPromptInput("继续")
	b.handleEvent(complete)
	require.Equal(t, "继续", s.Interaction.PromptInputSnapshot().Text)
	cells := bridgeSceneCells(t, b)
	require.Equal(t, []string{"继续", resume, "继续", "继续"}, compactEchoUsers(t, b))
	require.Equal(t, "applied", cells[len(cells)-4].Source)
	require.Contains(t, out.String(), "> 任意指令")
	require.Equal(t, 2, strings.Count(out.String(), "> 继续"))
	require.Empty(t, s.Messages)
	require.Zero(t, chatRequestProgress(s).Get("p", "m").Count)

	b.handleEvent(events.Event{Type: chat.EventToolStarted, SessionID: id,
		Payload: map[string]any{"turn_id": "now", "tool_call_id": "one", "tool_name": "view"}})
	cells = bridgeSceneCells(t, b)
	require.Equal(t, scene.KindToolChain, cells[len(cells)-1].Kind)
	b.handleEvent(complete)
	complete.Type = "context.mid_turn_compact.completed"
	complete.LocalUserEcho = []string{"next instruction"}
	complete.Payload["window_id"] = 2
	b.handleEvent(complete)
	complete.Payload["window_id"] = 1
	b.handleEvent(complete)
	require.Equal(t, []string{"继续", resume, "继续", "继续", "next instruction"}, compactEchoUsers(t, b))
	retry, known := b.trailingUserCellRetryState("next instruction")
	require.True(t, known)
	require.False(t, retry)

	// Display copies are not submissions, including after a journal replay.
	replay := newChatRuntimeEventBridge(s)
	replay.eventLogPathOverride = b.eventLogPathOverride
	_, err := replay.replayEventLog()
	require.NoError(t, err)
	require.Equal(t, []string{"继续"}, compactEchoUsers(t, replay))
	raw, err := os.ReadFile(b.eventLogPathOverride)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "任意指令")
	require.Equal(t, 1, strings.Count(string(raw), `"user_input"`))
}

func TestCompactEchoWhenProgressArrivesFirst(t *testing.T) {
	s, b, _ := compactEchoSession(t)
	id := s.RuntimeSession.ID
	b.BeginRun()
	b.handleEvent(events.Event{Type: chat.EventSessionStart, SessionID: id, Payload: map[string]any{"turn_id": "now"}})
	b.handleEvent(events.Event{Type: "context.window.updated", SessionID: id, Payload: map[string]any{
		"turn_id": "now", "provider": "p", "model": "m", "window_id": 2, "window_revision": 1,
		"compact_request_count": 1, "compact_user_requests": 1,
	}})
	progress := chatRequestProgress(s)
	require.Equal(t, 2, progress.WindowID)
	require.Equal(t, 1, progress.Revision)
	s.ContextTokenCount = 1234
	for _, window := range []int{1, 2, 2} {
		b.handleEvent(events.Event{Type: "context.pre_turn_compact.completed", SessionID: id,
			Payload: map[string]any{"turn_id": "now", "provider": "p", "model": "m",
				"window_id": window, "window_revision": 0, "token_after": 42},
			LocalUserEcho: []string{"new input"},
		})
		if window == 1 {
			require.Empty(t, compactEchoUsers(t, b))
		}
	}
	require.Equal(t, []string{"new input"}, compactEchoUsers(t, b))
	require.Equal(t, progress, chatRequestProgress(s))
	require.Equal(t, 1234, s.ContextTokenCount)
}

func TestCompactEchoUnifiedBeforeFirstTool(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	s, c, out, _ := newRuntimeHostTestSession(t)
	bus := events.NewBus()
	s.LocalRuntimeHost.EventBus = bus
	b := s.RuntimeEventBridge
	b.eventLogPathOverride = filepath.Join(t.TempDir(), "runtime-events.jsonl")
	b.start()
	defer b.Shutdown()
	var submissions atomic.Int32
	defer bus.SubscribeCancelable(chatWebUserSubmittedBusEvent, func(events.Event) { submissions.Add(1) })()
	c.RenderSubmittedUserInput("pending")
	c.SetPromptInput("draft")
	b.BeginRun()
	id := s.RuntimeSession.ID
	bus.Publish(events.Event{Type: chat.EventSessionStart, SessionID: id, Payload: map[string]any{"turn_id": "now"}})
	bus.Publish(events.Event{Type: chat.EventSessionCompactCompleted, SessionID: id,
		Payload: map[string]any{"turn_id": "now", "window_id": 1, "window_revision": 0,
			"provider": "p", "model": "m", "phase": "pre_turn", "message": "applied"},
		LocalUserEcho: []string{"resume here", "pending"},
	})
	require.True(t, b.WaitForCurrentEvents(3*time.Second))
	awaitUnifiedPresenterIdle(t, c)
	require.Equal(t, []string{"pending", "resume here", "pending"}, compactEchoUsers(t, b))
	require.Contains(t, out.String(), "> resume here")
	require.Contains(t, out.String()[strings.Index(out.String(), "> resume here"):], "> pending")
	require.Equal(t, int32(1), submissions.Load())
	require.Equal(t, "draft", c.PromptInputSnapshot().Text)

	bus.Publish(events.Event{Type: chat.EventToolStarted, SessionID: id,
		Payload: map[string]any{"turn_id": "now", "tool_call_id": "one", "tool_name": "view"}})
	require.True(t, b.WaitForCurrentEvents(3*time.Second))
	cells := c.uiActor.AppState().Transcript.Cells
	require.GreaterOrEqual(t, len(cells), 3)
	require.Equal(t, "resume here", cells[len(cells)-3].Source)
	require.Equal(t, "pending", cells[len(cells)-2].Source)
	require.Equal(t, scene.KindToolChain, cells[len(cells)-1].Kind)
}

func TestCompactEchoRejectsUnownedAndUncommitted(t *testing.T) {
	s, b, out := compactEchoSession(t)
	id := s.RuntimeSession.ID
	b.BeginRun()
	b.handleEvent(events.Event{Type: chat.EventSessionStart, SessionID: id, Payload: map[string]any{"turn_id": "now"}})
	for _, tc := range []struct{ kind, session, turn, flag string }{
		{chat.EventSessionCompactSkipped, id, "now", ""},
		{chat.EventSessionCompactFailed, id, "now", ""},
		{chat.EventSessionCompactCompleted, id, "now", "manual"},
		{chat.EventSessionCompactCompleted, "child", "now", ""},
		{chat.EventSessionCompactCompleted, id, "old", ""},
		{"context.pre_turn_compact.completed", id, "now", "prompt_only"},
	} {
		payload := map[string]any{"turn_id": tc.turn, "window_id": 1}
		if tc.flag != "" {
			payload[tc.flag] = true
		}
		b.handleEvent(events.Event{Type: tc.kind, SessionID: tc.session, Payload: payload, LocalUserEcho: []string{"hidden"}})
	}
	require.Empty(t, compactEchoUsers(t, b))
	require.NotContains(t, out.String(), "hidden")
}
