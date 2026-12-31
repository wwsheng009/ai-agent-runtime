package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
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
					} else {
						committed = chatRequestProgress(s).Get("p", "a/b").Count
					}
				}
				payload["window_id"], payload["window_revision"] = generation, committed
				if n > 0 {
					// Prefix + question (or checkpoint), followed by tool calls.
					payload["window_users"], payload["window_assistants"] = 2, n-1
				}
				if committed > 0 && generation == 0 {
					payload["compact_user_requests"] = 1
					payload["compact_assistant_requests"] = committed - 1
				} else {
					payload["compact_assistant_requests"] = committed
				}
				bridge.applyLLMRequestStatus(events.Event{Type: kind, SessionID: s.RuntimeSession.ID, Payload: payload})
			}
			check := func(ordinal, committed int) {
				t.Helper()
				s.Interaction.mu.Lock()
				line := style.StatusLineDocument(s.Interaction.persistentStatusModel, 160).PlainText()
				s.Interaction.mu.Unlock()
				if mode == "request" {
					want := fmt.Sprintf("%d/80 req", ordinal)
					if ordinal > 0 {
						want = fmt.Sprintf("[2+%d] msg %s", ordinal-1, want)
					}
					require.Contains(t, line, want)
					require.NotContains(t, line, "/80 turn")
				} else {
					require.Contains(t, line, fmt.Sprintf("[2+%d] %d/80 turn", ordinal-1, ordinal+1))
					require.NotContains(t, line, " req")
				}
				require.Equal(t, committed, chatRequestProgress(s).Get("p", "a/b").Count)
			}
			emit("llm.request.started", "first", 1, 0, false)
			check(1, 0)
			emit("llm.request.finished", "first", 1, 0, true)
			check(1, 1)
			appendRuntimeMessage(s, *types.NewToolMessage("a", "one"))
			appendRuntimeMessage(s, *types.NewToolMessage("b", "two"))
			emit("llm.request.started", "next", 2, 0, false)
			emit("llm.request.started", "next", 2, 0, false)
			emit("llm.request.finished", "first", 1, 0, true)
			check(2, 1)
			emit("llm.request.finished", "next", 2, 0, true)
			check(2, 2)
			emit("llm.request.started", "failed", 3, 0, false)
			check(3, 2)
			emit("llm.request.finished", "failed", 0, 0, false)
			check(2, 2)
			emit("llm.request.started", "reset", 1, 1, false)
			emit("llm.request.started", "old", 4, 0, false)
			check(1, 0)
			emit("llm.request.finished", "reset", 1, 1, true)
			check(1, 1)
			emit("llm.request.finished", "ninth", 9, 1, true)
			emit("llm.request.started", "tenth", 10, 1, false)
			emit("llm.request.finished", "old", 80, 0, true)
			check(10, 9)
			emit("llm.request.finished", "tenth", 0, 1, false)
			check(9, 9)
			emit("llm.request.finished", "retry", 10, 1, true)
			emit("llm.request.finished", "retry", 10, 1, true)
			check(10, 10)
			if mode == "request" {
				// The next checkpoint must be visible even if the turn stops
				// before another model call. A late replay must not rewind it.
				checkpoint := events.Event{Type: "context.mid_turn_compact.completed", SessionID: s.RuntimeSession.ID, Payload: map[string]any{
					"provider": "p", "model": "a/b", "compact_request_generation": 2,
					"window_id": 2, "window_revision": 0,
				}}
				bridge.applySessionCompactStatus(checkpoint)
				emit("llm.request.finished", "late", 80, 1, true)
				check(0, 0)
				emit("llm.request.started", "after", 1, 2, false)
				bridge.applySessionCompactStatus(checkpoint)
				check(1, 0)
				emit("llm.request.finished", "after", 1, 2, true)
				bridge.applySessionCompactStatus(checkpoint)
				check(1, 1)
			}
		})
	}
}

func TestChatRequestProgressTurnWindowDuringActorCompaction(t *testing.T) {
	s := &ChatSession{
		RuntimeSession: runtimechat.NewSession("test"),
		Model:          "m", ProviderName: "p",
		Provider: config.Provider{ModelCapabilities: map[string]config.ModelCapabilitySpec{
			"m": {AutoCompactRoundLimit: 80, AutoCompactRoundMode: "turn"},
		}},
	}
	s.setPromptMessages([]types.Message{*types.NewUserMessage("old"), *types.NewAssistantMessage("old")})
	b := newChatRuntimeEventBridge(s)
	event := func(kind string, window, rev, users, assistants int) events.Event {
		payload := map[string]any{
			"provider": "p", "model": "m", "window_id": window, "window_revision": rev,
			"compact_request_count": rev, "compact_assistant_requests": rev,
		}
		historyguard.ConversationWindow{Users: users, Assistants: assistants}.AddEventSnapshot(payload)
		return events.Event{Type: kind, SessionID: s.RuntimeSession.ID, Payload: payload}
	}
	check := func(want string) {
		t.Helper()
		require.Equal(t, want, chatSurfaceCompactTurnsStatusSegment(s).full)
	}
	check("0/80 turn")
	saveChatRequestProgress(s, chatRequestProgress(s).Record("p", "m"))
	check("-/80 turn") // a legacy total is not a measured message count
	first := event("context.mid_turn_compact.completed", 1, 0, 0, 0)
	first.Payload["token_after"] = 43
	b.applySessionCompactStatus(first)
	check("0/80 turn")
	late := event("llm.request.finished", 0, 8, 1, 8)
	late.Payload["usage_prompt_tokens"] = 9000
	late.Payload["success"] = true
	b.applyLLMRequestStatus(late)
	require.Equal(t, 43, s.ContextTokenCount)
	update := event("context.window.updated", 1, 1, 0, 1)
	b.handleEvent(update)
	b.handleEvent(update)
	b.applySessionCompactStatus(first)
	check("[0+1] 1/80 turn")
	require.Empty(t, bridgeSceneCells(t, b), "window updates belong in the status bar, not the transcript")
	b.applySessionCompactStatus(event("context.pre_turn_compact.completed", 2, 0, 2, 0))
	b.handleEvent(update)
	check("0/80 turn") // prepared summary and pending input have not been sent
	require.Empty(t, bridgeSceneCells(t, b), "late window updates must also stay silent")
	withReminder := event("context.window.updated", 2, 1, 3, 1)
	b.applyLLMRequestStatus(withReminder)
	check("[3+1] 4/80 turn")
	next := event("llm.request.started", 2, 1, 2, 0)
	next.Payload["llm_request_id"] = "next"
	next.Payload["compact_request_number"] = 2
	b.applyLLMRequestStatus(next)
	b.applyLLMRequestStatus(withReminder)
	check("[2+0] 2/80 turn")
	require.Equal(t, "old", s.Messages[0].Content)
	s.setPromptMessages([]types.Message{*types.NewUserMessage("actual")})
	check("[2+0] 2/80 turn")
}

func TestChatRequestProgressMissedCheckpointUsesOwnerRevision(t *testing.T) {
	s := &ChatSession{RuntimeSession: runtimechat.NewSession("test")}
	id := s.RuntimeSession.ID
	emit := func(model string, revision int) {
		payload := map[string]any{
			"window_id": 3, "window_revision": revision, "retained_turns": 2,
			"provider": "p", "model": model, "success": true,
			"compact_request_count": 1, "compact_assistant_requests": 1,
		}
		applyChatRequestProgress(s, events.Event{Type: "llm.request.finished", SessionID: id, Payload: payload})
	}
	emit("a", 7)
	emit("a", 7)
	emit("b", 4)
	for _, payload := range []map[string]any{
		{"compact_request_generation": 9},
		{"window_id": 9},
		{"window_id": 3, "window_revision": 8, "compact_request_generation": 4},
	} {
		payload["provider"], payload["model"], payload["success"] = "p", "b", true
		payload["compact_request_count"] = 50
		applyChatRequestProgress(s, events.Event{Type: "llm.request.finished", SessionID: id, Payload: payload})
	}
	p := chatRequestProgress(s)
	require.Equal(t, 3, p.WindowID)
	require.Equal(t, 7, p.Revision)
	require.Equal(t, 2, p.RetainedTurns)
	require.Equal(t, 1, p.Get("p", "a").AssistantRequests)
	require.Zero(t, p.Get("p", "b").Count)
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
		applyChatRequestProgress(s, events.Event{Type: "llm.request.finished", SessionID: id, Payload: map[string]any{
			"provider": "p", "model": "a/b", "success": success,
			"window_id": generation, "window_revision": count,
			"compact_request_count": count, "compact_request_generation": generation,
			"compact_user_requests": 1, "compact_assistant_requests": count - 1,
			"window_users": 2, "window_assistants": count - 1,
		}})
	}
	id := s.RuntimeSession.ID
	require.Contains(t, status(), "0/80 req")
	appendRuntimeMessage(s, *types.NewUserMessage("not a model request"))
	require.Contains(t, status(), "0/80 req")
	emit(id, 29, 0, true)
	emit(id, 29, 0, true)
	emit(id, 28, 0, true)
	emit(id, 30, 0, false)
	emit("child", 70, 0, true)
	require.Contains(t, status(), "[2+28] msg 29/80 req")
	s.Model = "b"
	require.Contains(t, status(), "0/80 req")
	s.Model, s.ProviderName = "a/b", "q"
	require.Contains(t, status(), "0/80 req")
	s.ProviderName = "p"
	require.Contains(t, status(), "[2+28] msg 29/80 req")
	summary := types.NewUserMessage("summary")
	summary.Metadata["context_stage"] = "compaction"
	appendRuntimeMessage(s, *summary)
	emit(id, 1, 1, true)
	emit(id, 80, 0, true)
	require.Equal(t, "[2+0] msg 1/80 req", chatSurfaceCompactTurnsStatusSegment(s).full)
	applyChatRequestProgress(s, events.Event{Type: "llm.request.finished", SessionID: id, Payload: map[string]any{
		"provider": "p", "model": "a/b", "success": true,
		"compact_request_count": 1, "compact_request_generation": 1,
	}})
	require.Contains(t, status(), "[2+0] msg 1/80 req")
	emit(id, 2, 1, true)
	require.Contains(t, status(), "[2+1] msg 2/80 req")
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
	applyChatRequestProgress(s, events.Event{Type: runtimechat.EventLLMRequestFinished, SessionID: s.RuntimeSession.ID, Payload: map[string]any{
		"provider": "p", "model": "a/b", "success": true, "compact_request_count": 3,
	}})
	// Legacy totals cannot be split using the number of messages.
	require.Equal(t, "3/10 req", chatSurfaceCompactTurnsStatusSegment(s).full)
	applyChatRequestProgress(s, events.Event{Type: runtimechat.EventLLMRequestFinished, SessionID: s.RuntimeSession.ID, Payload: map[string]any{
		"provider": "p", "model": "a/b", "success": true, "compact_request_count": 3,
		"compact_user_requests": 1, "compact_assistant_requests": 2,
		"window_id": 0, "window_revision": 3, "window_users": 2, "window_assistants": 1,
	}})
	for _, width := range []int{80, 160} {
		model := buildChatPersistentStatusModelForWidth(s, width)
		doc := style.StatusLineDocument(model, width)
		require.Contains(t, doc.PlainText(), "[2+1] msg 3/10 req")
		roles := map[string]string{}
		for _, span := range doc.Blocks[0].Lines[0].Spans {
			roles[span.Text] = span.Style.Role
		}
		require.Equal(t, string(style.RoleTextMuted), roles["[2+1] msg "])
		require.Equal(t, string(style.RoleProgress), roles["3/10 req"])
		require.Contains(t, style.StatusLineDocument(model, 60).PlainText(), "3/10 req")
	}
	for _, width := range []int{40, 60} {
		line := style.StatusLineDocument(buildChatPersistentStatusModelForWidth(s, width), width).PlainText()
		require.Contains(t, line, "3/10 req")
		require.NotContains(t, line, "[2+1]")
	}
}

func TestChatRequestProgressProjectedUsers(t *testing.T) {
	s := &ChatSession{
		RuntimeSession: runtimechat.NewSession("test"),
		Model:          "m", ProviderName: "p",
		Provider: config.Provider{ModelCapabilities: map[string]config.ModelCapabilitySpec{
			"m": {AutoCompactRoundLimit: 80},
		}},
	}
	check := func(want string) {
		t.Helper()
		model := buildChatPersistentStatusModelForWidth(s, 160)
		require.Contains(t, style.StatusLineDocument(model, 160).PlainText(), want)
	}
	prefix := prompt.SessionUserContext{Workspace: "# AGENTS.md instructions", Environment: "<environment_context>test</environment_context>"}
	s.RuntimeSession.SetContext(sessionmeta.WorkspaceInstructions, prefix.Workspace)
	s.RuntimeSession.SetContext(sessionmeta.EnvironmentContextBlock, prefix.Environment)
	require.Equal(t, "0/80 turn", chatSurfaceCompactTurnsStatusSegment(s).full)

	// Resume a tool chain. Compare the actual Codex input with the TUI's
	// independent session snapshot, both before and after assistant commit.
	owner := runtimechat.NewSession("test")
	owner.ID = s.RuntimeSession.ID
	summary := types.NewUserMessage(types.CompactionSummaryHeading + "\nKeep checking the logs.")
	summary.Metadata[types.MetadataKeyContextStage] = "compaction"
	owner.AddMessage(*summary)
	for i := range 11 {
		id := fmt.Sprintf("call_%d", i)
		owner.AddMessage(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id, Name: "read"}}})
		owner.AddMessage(*types.NewToolMessage(id, "result"))
	}
	var users []string
	var calls, results []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []struct {
				Type    string
				CallID  string `json:"call_id"`
				Role    string
				Content json.RawMessage
			}
			Stream bool
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		for _, item := range body.Input {
			if item.Role == "user" {
				users = append(users, string(item.Content))
			}
			switch item.Type {
			case "function_call":
				calls = append(calls, item.CallID)
			case "function_call_output":
				results = append(results, item.CallID)
			}
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		fmt.Fprint(w, matrixResponse("codex", body.Stream))
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{
		Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
		Codex: config.CodexConfig{SupportsWebsockets: new(false)}, ModelCapabilities: s.Provider.ModelCapabilities,
	})
	require.NoError(t, err)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	defer rt.Responses.Close()
	require.NoError(t, rt.RegisterProvider("p", provider))
	a := agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "p", Model: "m", UserContext: prefix}, nil, rt)
	defer a.Close()
	bus := events.NewBus()
	a.SetEventBus(bus)
	var start, update events.Event
	bus.Subscribe("llm.request.started", func(e events.Event) { start = e })
	bus.Subscribe("context.window.updated", func(e events.Event) { update = e })
	_, err = agent.NewReActLoop(a, rt, &agent.LoopReActConfig{}).ContinueWithSession(t.Context(), owner)
	require.NoError(t, err)
	server.Close()
	require.Len(t, users, 2)
	require.Contains(t, users[0], "AGENTS.md")
	require.Contains(t, users[0], "environment_context")
	require.Contains(t, users[1], types.CompactionSummaryHeading)
	require.Equal(t, len(users), start.Payload["window_users"])
	// This fixture sends exactly one call per logical assistant message.
	require.Len(t, calls, 11)
	require.Equal(t, calls, results)
	require.Equal(t, len(calls), start.Payload["window_assistants"])
	bridge := newChatRuntimeEventBridge(s)
	bridge.applyLLMRequestStatus(start)
	check("[2+11] 13/80 turn")
	for range 2 {
		bridge.applyLLMRequestStatus(update)
		check("[2+11] 13/80 turn")
	}
	last := lastChatCodexRequest(s)
	require.NotNil(t, last)
	require.Equal(t, 11, last.Sent.ModelOutputs)
	require.Equal(t, 11, last.Sent.Codex.FunctionCalls)
	require.Equal(t, 11, last.Sent.Codex.ToolResults)
	require.Equal(t, 0, last.Sent.Codex.AssistantText)
	require.Equal(t, 2, last.Sent.Codex.Users)
	require.Zero(t, last.Sent.Codex.WebSocketBytes)
	status := strings.Join(buildChatStatusBoxLines(s, 100), "\n")
	require.Contains(t, status, "11 function · 0 custom · 11 results")
	require.Contains(t, status, "0 total · 0 commentary · 0 partial · 0 final")
	require.NotContains(t, status, "WebSocket frame")
	t.Logf("Codex user inputs: %d, tool pairs: %d; status: %s", len(users), len(calls), chatSurfaceCompactTurnsStatusSegment(s).full)
	// Both an already projected snapshot and restored history must agree.
	history := owner.GetMessages()
	s.setPromptMessages(prefix.Inject(history))
	check("[2+11] 13/80 turn")
	s.setPromptMessages(history)
	check("[2+11] 13/80 turn")
	appendRuntimeMessage(s, types.Message{Role: "user", Content: "reminder", Metadata: types.Metadata{"system_reminder": true}})
	check("[2+11] 13/80 turn")
}

func TestLegacyRequestWindowCountsUserSummaryButNotAsNewSubmission(t *testing.T) {
	messages := []types.Message{
		*types.NewAssistantMessage("old"),
		{Role: "user", Content: "summary", Metadata: types.Metadata{"context_stage": "compaction", "replacement_tail_message_id": "tail"}},
		*types.NewUserMessage("retained"),
		{Role: "assistant", Metadata: types.Metadata{"message_id": "tail"}},
		*types.NewUserMessage("new"),
		*types.NewAssistantMessage("use tool"),
		*types.NewToolMessage("call", "evidence"),
		*types.NewAssistantMessage("done"),
	}
	index := historyguard.IndexWindow(messages[1:])
	require.Equal(t, 3, index.Users)
	require.Equal(t, 3, index.Assistants)
	require.Equal(t, 1, historyguard.CountUserTurnsSinceCompaction(messages))
}

func TestChatRequestProgressCodexStatusSnapshot(t *testing.T) {
	session := &ChatSession{RuntimeSession: runtimechat.NewSession("test"), ProviderName: "p", Model: "m", Provider: config.Provider{Protocol: "codex"}}
	old := chatDebugDisplaySessionProvider
	chatDebugDisplaySessionProvider = func() *ChatSession { return session }
	t.Cleanup(func() { chatDebugDisplaySessionProvider = old })
	require.Nil(t, lastChatCodexRequest(session))
	payload := map[string]any{
		"provider": "p", "model": "m", "success": true, "window_id": 2, "window_revision": 71,
		"compact_request_count": 71, "compact_request_generation": 2, "window_users": 3, "window_assistants": 73, "window_model_outputs": 70,
		"codex_input": map[string]any{"items": 193, "assistant_text": 7, "commentary": 5, "final_answers": 2, "function_calls": 64, "custom_calls": 4, "tool_results": 68, "websocket_bytes": 1706, "websocket_items": 1, "incremental": true},
	}
	emit := func() {
		applyChatRequestProgress(session, events.Event{Type: "llm.request.finished", SessionID: session.RuntimeSession.ID, Payload: payload})
	}
	emit()
	payload["success"] = false
	payload["compact_request_count"] = 72
	payload["codex_input"] = nil
	emit()
	snap := BuildChatDebugDisplaySnapshot()
	require.NotNil(t, snap.LastCodexRequest)
	require.Equal(t, 193, snap.LastCodexRequest.Sent.Codex.Items)
	require.Equal(t, 70, snap.LastCodexRequest.Sent.ModelOutputs)
	status := strings.Join(buildChatStatusBoxLines(session, 100), "\n")
	require.Contains(t, status, "7 total · 5 commentary · 0 partial · 2 final")
	require.Contains(t, status, "incremental · 1 items · 1706 bytes")
	require.NotContains(t, chatSurfaceCompactTurnsStatusSegment(session).full, "commentary")
	payload["success"] = true
	payload["window_revision"] = 72
	emit()
	require.Nil(t, lastChatCodexRequest(session))
}

func TestChatRequestProgressCodexPartialEvents(t *testing.T) {
	for _, first := range []string{"source", "details"} {
		t.Run(first, func(t *testing.T) {
			session := &ChatSession{RuntimeSession: runtimechat.NewSession("test"), ProviderName: "p", Model: "m", Provider: config.Provider{Protocol: "codex"}}
			emit := func(source bool, revision int) {
				payload := map[string]any{
					"provider": "p", "model": "m", "success": true, "window_id": 2, "window_revision": revision,
					"compact_request_count": 1, "window_users": 1, "window_assistants": 0,
				}
				if source {
					payload["compact_user_requests"] = 1
				} else {
					payload["codex_input"] = historyguard.CodexInput{Items: 1, Users: 1}
				}
				applyChatRequestProgress(session, events.Event{Type: "llm.request.finished", SessionID: session.RuntimeSession.ID, Payload: payload})
			}
			emit(first == "source", 5)
			emit(first != "source", 5)
			for _, revision := range []int{5, 6} {
				emit(first == "source", revision)
				progress := chatRequestProgress(session)
				require.Equal(t, revision, progress.Revision)
				require.Equal(t, 1, progress.Get("p", "m").UserRequests)
				require.Equal(t, 1, progress.Get("p", "m").Sent.Codex.Items)
				require.NotNil(t, lastChatCodexRequest(session))
			}
			progress := chatRequestProgress(session)
			partial := historyguard.RequestProgress{SessionID: progress.SessionID, WindowID: progress.WindowID}
			partial = partial.With(partial.Get("p", "m").Next(historyguard.RequestFromUser))
			partial.Revision = progress.Revision
			saveChatRequestProgress(session, partial)
			require.Equal(t, progress, chatRequestProgress(session))
		})
	}
}

func TestChatRequestProgressCodexUnlimitedWindowReset(t *testing.T) {
	session := &ChatSession{RuntimeSession: runtimechat.NewSession("test"), ProviderName: "p", Model: "m", Provider: config.Provider{Protocol: "codex"}}
	bridge := newChatRuntimeEventBridge(session)
	request := events.Event{Type: "llm.request.finished", SessionID: session.RuntimeSession.ID, Payload: map[string]any{
		"provider": "p", "model": "m", "success": true, "window_id": 0, "window_revision": 1,
		"compact_request_count": 1, "window_users": 1, "window_assistants": 0,
		"codex_input": historyguard.CodexInput{Items: 1, Users: 1},
	}}
	bridge.applyLLMRequestStatus(request)
	bridge.applyLLMRequestStatus(request)
	require.Empty(t, chatSurfaceCompactTurnsStatusSegment(session).full)
	require.Contains(t, strings.Join(buildChatStatusBoxLines(session, 100), "\n"), "Codex · Last successful request")
	require.Equal(t, 1, lastChatCodexRequest(session).Count)
	session.Model = "other"
	require.Nil(t, lastChatCodexRequest(session))
	session.Model = "m"
	checkpoint := events.Event{Type: "context.mid_turn_compact.completed", SessionID: session.RuntimeSession.ID, Payload: map[string]any{
		"provider": "p", "model": "m", "window_id": 1, "window_revision": 0, "prompt_only": true,
	}}
	bridge.applySessionCompactStatus(checkpoint)
	require.NotNil(t, lastChatCodexRequest(session))
	checkpoint.Payload["prompt_only"] = false
	bridge.applySessionCompactStatus(checkpoint)
	bridge.applyLLMRequestStatus(request)
	require.Equal(t, 1, chatRequestProgress(session).WindowID)
	require.Nil(t, lastChatCodexRequest(session))
	require.NotContains(t, strings.Join(buildChatStatusBoxLines(session, 100), "\n"), "Codex · Last successful request")
	require.Empty(t, chatSurfaceCompactTurnsStatusSegment(session).full)
}

func TestChatRequestProgressLegacyResume(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	manager := runtimechat.NewSessionManager(store, nil)
	t.Cleanup(manager.Stop)
	loaded := runtimechat.NewSession("tester")
	loaded.AddMessage(*types.NewUserMessage("summary"))
	item := historyguard.RequestCount{
		Provider: "p", Model: "a/b", Generation: 1, Count: 10, AssistantRequests: 10,
	}
	loaded.SetContext(historyguard.RequestProgressKey, loaded.RequestProgress().With(item))
	require.NoError(t, store.Save(ctx, loaded))
	logger := NewChatLogger("p", "", "a/b", false, "")
	require.NoError(t, logger.SetSessionID(loaded.ID))
	require.NoError(t, logger.SetLogDir(t.TempDir()))
	path := chatRuntimeEventLogPath(logger)
	event := func(id, kind string, payload map[string]any) string {
		t.Helper()
		payload["provider"], payload["model"] = "p", "a/b"
		line, err := json.Marshal(events.Event{SessionID: id, Type: kind, Payload: payload})
		require.NoError(t, err)
		return string(line) + "\n"
	}
	finish := func(generation, users, assistants int) string {
		return event(loaded.ID, "llm.request.finished", map[string]any{
			"success": true, "compact_request_count": users + assistants, "compact_request_generation": generation,
			"compact_user_requests": users, "compact_assistant_requests": assistants,
		})
	}
	closed, open := finish(0, 2, 78), finish(1, 0, 10)
	checkpoint := event(loaded.ID, "context.mid_turn_compact.completed", map[string]any{
		"trigger_reason": "request_round_limit", "model_capability_auto_compact_round_limit": 80,
	})
	s := &ChatSession{
		Logger: logger, Ephemeral: true, Model: "a/b", ProviderName: "p",
		Provider: config.Provider{ModelCapabilities: map[string]config.ModelCapabilitySpec{
			"a/b": {AutoCompactRoundLimit: 80, AutoCompactRoundMode: "request"},
		}},
	}
	for name, lines := range map[string]string{
		"missing log":        "",
		"missing checkpoint": closed + open,
		"short tail":         finish(0, 2, 77) + checkpoint + open,
		"other model":        strings.Replace(closed, `"a/b"`, `"b"`, 1) + checkpoint + open,
		"missing generation": finish(1, 2, 78) + checkpoint + open,
		"stale":              closed + checkpoint + finish(1, 0, 9),
		"split mismatch":     closed + checkpoint + finish(1, 1, 9),
		"corrupt":            closed + checkpoint + open + `{"compact_request_count":`,
	} {
		t.Run(name, func(t *testing.T) {
			if lines != "" {
				require.NoError(t, os.WriteFile(path, []byte(lines), 0600))
				t.Cleanup(func() { require.NoError(t, os.Remove(path)) })
			}
			s.RuntimeSession = loaded.CloneWithoutHistory()
			require.Equal(t, "10/80 req", chatSurfaceCompactTurnsStatusSegment(s).full)
			require.Equal(t, item, chatRequestProgress(s).Get("p", "a/b"))
		})
	}

	t.Run("two checkpoints and an empty open window", func(t *testing.T) {
		preTurn := event(loaded.ID, runtimechat.EventSessionCompactCompleted, map[string]any{
			"trigger_reason": "round_limit", "auto_compact_round_mode": "request", "auto_compact_round_limit": 80,
		})
		require.NoError(t, os.WriteFile(path, []byte(closed+checkpoint+finish(1, 1, 79)+preTurn), 0600))
		s.RuntimeSession = loaded.CloneWithoutHistory()
		reset := historyguard.RequestCount{Provider: "p", Model: "a/b", Generation: 2}
		saveChatRequestProgress(s, loaded.RequestProgress().With(reset))
		require.Equal(t, "0/80 req", chatSurfaceCompactTurnsStatusSegment(s).full)
	})

	child := strings.ReplaceAll(closed, loaded.ID, "child")
	failed := strings.Replace(closed, `"success":true`, `"success":false`, 1)
	require.NoError(t, os.WriteFile(path, []byte(closed+closed+checkpoint+child+failed+open), 0600))
	s.SessionManager, s.RuntimeSession = manager, nil
	require.NoError(t, logger.SetSessionID("previous"))
	require.NoError(t, restoreChatPersistenceState(s, &chatPersistenceState{loadedRuntimeSession: loaded}, &chatCommandOptions{}))
	require.Equal(t, "10/80 req", chatSurfaceCompactTurnsStatusSegment(s).full)
	require.NoError(t, os.Remove(path))
	saved, err := store.Load(ctx, loaded.ID)
	require.NoError(t, err)
	require.Equal(t, item, saved.RequestProgress().Get("p", "a/b"))
}
