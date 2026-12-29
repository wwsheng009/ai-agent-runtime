package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestChatRequestProgressLiveToolContinuation(t *testing.T) {
	for _, mode := range []string{"", "turn", "request"} {
		t.Run("mode="+mode, func(t *testing.T) {
			s := &ChatSession{
				RuntimeSession: runtimechat.NewSession("test"),
				Model:          "a/b", ProviderName: "p",
				Provider: config.Provider{ModelCapabilities: map[string]config.ModelCapabilitySpec{
					"a/b": {AutoCompactRoundLimit: 80, AutoCompactRoundMode: mode},
				}},
			}
			s.Interaction = newTestChatInteractionCoordinator(t, s)
			bridge := newChatRuntimeEventBridge(s)
			appendRuntimeMessage(s, *types.NewUserMessage("read both"))
			emit := func(kind, id string, n, generation int, success bool) {
				t.Helper()
				payload := map[string]any{
					"provider": "p", "model": "a/b", "llm_request_id": id,
					"compact_request_generation": generation,
				}
				committed := n
				if kind == "llm.request.started" {
					payload["compact_request_number"] = n
					payload["compact_request_source"] = "assistant"
					if id == "first" {
						payload["compact_request_source"] = "user"
					}
					committed--
				} else {
					payload["success"] = success
					if success {
						payload["compact_request_count"] = n
					}
				}
				if committed > 0 && generation == 0 {
					payload["compact_user_requests"] = 1
					payload["compact_assistant_requests"] = committed - 1
				} else {
					payload["compact_assistant_requests"] = committed
				}
				bridge.applyLLMRequestStatus(events.Event{Type: kind, SessionID: s.RuntimeSession.ID, Payload: payload})
			}
			check := func(split, want string, committed int) {
				t.Helper()
				s.Interaction.mu.Lock()
				line := style.StatusLineDocument(s.Interaction.persistentStatusModel, 160).PlainText()
				s.Interaction.mu.Unlock()
				if mode == "request" {
					require.Contains(t, line, split+" "+want+"/80 req")
					require.NotContains(t, line, "/80 turn")
				} else {
					require.Contains(t, line, "1/80 turn")
					require.Contains(t, line, want+" req")
				}
				require.Equal(t, committed, chatRequestProgress(s).Get("p", "a/b").Count)
			}
			emit("llm.request.started", "first", 1, 0, false)
			check("[1+0]", "1", 0)
			emit("llm.request.finished", "first", 1, 0, true)
			check("[1+0]", "1", 1)
			appendRuntimeMessage(s, *types.NewToolMessage("a", "one"))
			appendRuntimeMessage(s, *types.NewToolMessage("b", "two"))
			emit("llm.request.started", "next", 2, 0, false)
			emit("llm.request.started", "next", 2, 0, false)
			emit("llm.request.finished", "first", 1, 0, true)
			check("[1+1]", "2", 1)
			emit("llm.request.finished", "next", 2, 0, true)
			check("[1+1]", "2", 2)
			emit("llm.request.started", "failed", 3, 0, false)
			check("[1+2]", "3", 2)
			emit("llm.request.finished", "failed", 0, 0, false)
			check("[1+1]", "2", 2)
			emit("llm.request.started", "reset", 1, 1, false)
			emit("llm.request.started", "old", 4, 0, false)
			check("[0+1]", "1", 0)
			emit("llm.request.finished", "reset", 1, 1, true)
			check("[0+1]", "1", 1)
		})
	}
}

func TestChatRequestProgressStatusAndEventOrdering(t *testing.T) {
	s := &ChatSession{
		RuntimeSession: runtimechat.NewSession("test"),
		Model:          "a/b", ProviderName: "p",
		Provider: config.Provider{ModelCapabilities: map[string]config.ModelCapabilitySpec{
			"*": {AutoCompactRoundLimit: 80, AutoCompactRoundMode: "request"},
		}},
	}
	status := func() string {
		return style.StatusLineDocument(buildChatPersistentStatusModelForWidth(s, 160), 160).PlainText()
	}
	emit := func(id string, count, generation int, success bool) {
		applyChatRequestProgress(s, id, map[string]any{
			"provider": "p", "model": "a/b", "success": success,
			"compact_request_count": count, "compact_request_generation": generation,
			"compact_user_requests": 1, "compact_assistant_requests": count - 1,
		})
	}
	id := s.RuntimeSession.ID
	require.Contains(t, status(), "[0+0] 0/80 req")
	appendRuntimeMessage(s, *types.NewUserMessage("not a model request"))
	require.Contains(t, status(), "[0+0] 0/80 req")
	emit(id, 29, 0, true)
	emit(id, 29, 0, true)
	emit(id, 28, 0, true)
	emit(id, 30, 0, false)
	emit("child", 70, 0, true)
	require.Contains(t, status(), "[1+28] 29/80 req")
	s.Model = "b"
	require.Contains(t, status(), "[0+0] 0/80 req")
	s.Model, s.ProviderName = "a/b", "q"
	require.Contains(t, status(), "[0+0] 0/80 req")
	s.ProviderName = "p"
	require.Contains(t, status(), "[1+28] 29/80 req")
	summary := types.NewUserMessage("summary")
	summary.Metadata["context_stage"] = "compaction"
	appendRuntimeMessage(s, *summary)
	emit(id, 1, 1, true)
	emit(id, 80, 0, true)
	require.Contains(t, status(), "[1+0] 1/80 req")
}

func TestChatRequestProgressBreakdownAndWidth(t *testing.T) {
	s := &ChatSession{
		RuntimeSession: runtimechat.NewSession("test"),
		Model:          "a/b", ProviderName: "p",
		Provider: config.Provider{ModelCapabilities: map[string]config.ModelCapabilitySpec{
			"a/b": {AutoCompactRoundLimit: 10, AutoCompactRoundMode: "request"},
		}},
	}
	appendRuntimeMessage(s, *types.NewUserMessage("first"))
	appendRuntimeMessage(s, *types.NewAssistantMessage("answer"))
	appendRuntimeMessage(s, *types.NewUserMessage("second"))
	applyChatRequestProgress(s, s.RuntimeSession.ID, map[string]any{
		"provider": "p", "model": "a/b", "success": true, "compact_request_count": 3,
	})
	// Legacy totals cannot be split using the number of messages.
	require.Equal(t, "3/10 req", chatSurfaceCompactTurnsStatusSegment(s).full)
	applyChatRequestProgress(s, s.RuntimeSession.ID, map[string]any{
		"provider": "p", "model": "a/b", "success": true, "compact_request_count": 3,
		"compact_user_requests": 2, "compact_assistant_requests": 1,
	})
	for _, width := range []int{80, 160} {
		model := buildChatPersistentStatusModelForWidth(s, width)
		doc := style.StatusLineDocument(model, width)
		require.Contains(t, doc.PlainText(), "[2+1] 3/10 req")
		roles := map[string]string{}
		for _, span := range doc.Blocks[0].Lines[0].Spans {
			roles[span.Text] = span.Style.Role
		}
		require.Equal(t, string(style.RoleTextMuted), roles["[2+1] "])
		require.Equal(t, string(style.RoleProgress), roles["3/10 req"])
		require.Contains(t, style.StatusLineDocument(model, 60).PlainText(), "3/10 req")
	}
	for _, width := range []int{40, 60} {
		line := style.StatusLineDocument(buildChatPersistentStatusModelForWidth(s, width), width).PlainText()
		require.Contains(t, line, "3/10 req")
		require.NotContains(t, line, "[2+1]")
	}
}

func TestLegacyRequestWindowExcludesCheckpointAndRetainedTail(t *testing.T) {
	messages := []types.Message{
		*types.NewAssistantMessage("old"),
		{Role: "user", Metadata: types.Metadata{"context_stage": "compaction", "replacement_tail_message_id": "tail"}},
		*types.NewUserMessage("retained"),
		{Role: "assistant", Metadata: types.Metadata{"message_id": "tail"}},
		*types.NewUserMessage("new"),
		*types.NewAssistantMessage("use tool"),
		*types.NewToolMessage("call", "evidence"),
		*types.NewAssistantMessage("done"),
	}
	require.Zero(t, legacyRequestWindow(messages[:4]))
	require.Equal(t, 2, legacyRequestWindow(messages))
	require.Equal(t, 1, historyguard.CountUserTurnsSinceCompaction(messages))
}
