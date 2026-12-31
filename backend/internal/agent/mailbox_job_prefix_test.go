package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestMailboxJobAppendOnlyWirePrefixAndResume(t *testing.T) {
	ctx := t.Context()
	box := agentmailbox.NewMemoryStore()
	parent := agentcoord.NewParentCoordinator(box)
	var saved []byte
	loop := &ReActLoop{agent: &Agent{parentCoordinator: parent}, turnID: "one",
		config: &LoopReActConfig{PassiveMailbox: true, CommitDurableTranscript: func(_ context.Context, history []types.Message) error {
			var err error
			saved, err = json.Marshal(history)
			return err
		}}}
	const system = "fixed system"
	// An acknowledged reminder from a pre-boundary transcript was merged
	// into the preceding user turn on Anthropic and Gemini.
	_, _, err := box.Append(ctx, agentmailbox.Message{MessageID: "old", ParentSessionID: "p", TaskID: "old",
		Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted, Summary: "legacy report"})
	require.NoError(t, err)
	require.NoError(t, parent.Ack(ctx, "p", 1))
	legacy := NewSystemReminderMessage(SystemReminder{Kind: "child_mailbox", Body: "legacy report", Durable: true})
	legacy.Metadata.Set("mailbox_seq", "1")
	original := []types.Message{
		*types.NewUserMessage("run test"),
		*legacy,
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call_1", Name: "shell", Args: map[string]any{"command": "test"}}}},
		{Role: "tool", ToolCallID: "call_1", Content: "promoted: abc",
			Metadata: types.Metadata{"job_id": "job_1", "job_output_offset": 3, "promoted": true}},
	}
	builder := NewMessageBuilder(original)
	prompt := NewMessageBuilder(composeInitialHistory(original, nil, system))
	requests := [][]types.Message{prompt.Messages()}
	inject := func(expected int64) {
		t.Helper()
		seq, err := loop.injectMailbox(ctx, "p", NewBuilderIdentity(loop.turnID), builder, prompt, nil)
		require.NoError(t, err)
		require.Equal(t, expected, seq)
	}
	enqueue := func(id string, kind agentmailbox.Kind, status agentmailbox.Status) {
		t.Helper()
		_, _, err := box.Append(ctx, agentmailbox.Message{
			MessageID: id, ParentSessionID: "p", OriginTurnID: "one", TaskID: "job_1",
			ResultRef: "background_job:job_1", Summary: "private command", ResultBody: "private stdout",
			Kind: kind, Status: status, CreatedAt: time.Now(),
		})
		require.NoError(t, err)
	}
	enqueue("slow", agentmailbox.KindProgress, agentmailbox.StatusRunning)
	inject(2)
	requests = append(requests, prompt.Messages())
	require.Contains(t, prompt.history[5].Content, "offset=3")
	require.Empty(t, types.ConversationRole(prompt.history[5]))
	require.NoError(t, parent.Ack(ctx, "p", 2))
	enqueue("done", agentmailbox.KindTerminal, agentmailbox.StatusCompleted)
	inject(3)
	requests = append(requests, prompt.Messages())

	// Simulate a crash between checkpoint and successful model response.
	var restored []types.Message
	require.NoError(t, json.Unmarshal(saved, &restored))
	loop.turnID = "two"
	history := composeInitialHistory(restored, []types.Message{*types.NewUserMessage("continue")}, system)
	builder, prompt = NewMessageBuilder(history), NewMessageBuilder(history)
	inject(3)
	require.Len(t, prompt.history, 8)
	requests = append(requests, prompt.Messages())
	read := types.ToolCall{ID: "call_2", Name: "job_output", Args: map[string]any{"job_id": "job_1", "offset": 3}}
	for _, b := range []*MessageBuilder{builder, prompt} {
		b.Add(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{read}})
		b.Add(types.Message{Role: "tool", ToolCallID: read.ID, Content: `{"status":"completed","exit_code":0}`})
	}
	requests = append(requests, prompt.Messages())
	_, _, err = box.Append(ctx, agentmailbox.Message{MessageID: "child", ParentSessionID: "p", TaskID: "child",
		Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted, Summary: "child done"})
	require.NoError(t, err)
	inject(4)
	require.Len(t, prompt.history, 11)
	child := prompt.history[10]
	require.Contains(t, child.Content, "[Child mailbox]")
	require.NotContains(t, child.Content, "job_1")
	require.Empty(t, types.ConversationRole(child))
	requests = append(requests, prompt.Messages())

	// A subsequent user turn may not fold into a newly persisted child
	// reminder, even when its ack was lost. Don't retrofit the old one.
	restored = nil
	require.NoError(t, json.Unmarshal(saved, &restored))
	loop.turnID = "three"
	history = composeInitialHistory(restored, []types.Message{*types.NewUserMessage("next question")}, system)
	builder, prompt = NewMessageBuilder(history), NewMessageBuilder(history)
	inject(4)
	require.Len(t, prompt.history, 12)
	require.NotContains(t, prompt.history[2].Metadata, types.MetaMailboxAppendOnly)
	require.Equal(t, true, prompt.history[10].Metadata[types.MetaMailboxAppendOnly])
	requests = append(requests, prompt.Messages())
	require.NoError(t, parent.Ack(ctx, "p", 4))
	inject(0)
	require.Len(t, prompt.history, 12)
	checkJobWirePrefix(t, requests)
}

func checkJobWirePrefix(t *testing.T, requests [][]types.Message) {
	for _, tc := range []struct {
		protocol, field, role string
		builder               adapter.ProtocolAdapter
	}{
		{"codex", "input", "developer", &adapter.CodexAdapter{}},
		{"anthropic", "messages", "user", &adapter.AnthropicAdapter{}},
		{"gemini", "contents", "user", &adapter.GeminiAdapter{}},
		{"openai", "messages", "user", &adapter.OpenAIAdapter{}},
	} {
		check := func(t *testing.T, canonical bool) {
			var prefix, layout []byte
			for i, messages := range requests {
				cfg := adapter.RequestConfig{Model: "test", MaxTokens: 1024}
				if canonical {
					cfg = (llm.RequestView{History: messages, Protocol: tc.protocol, Model: cfg.Model, MaxTokens: cfg.MaxTokens}).Project()
					require.NoError(t, cfg.ProjectionError)
				} else {
					cfg.Messages = llm.RuntimeMessagesToProtocolMessages(messages, tc.protocol)
				}
				body := tc.builder.BuildRequest(cfg)
				encoded, err := llm.MarshalProtocolRequestBody(tc.protocol, body)
				require.NoError(t, err)
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(encoded, &fields))
				items := fields[tc.field]
				require.Contains(t, string(items), "promoted: abc")
				require.Equal(t, 1, bytes.Count(items, []byte("legacy report")))
				if i == 0 && (tc.protocol == "anthropic" || tc.protocol == "gemini") {
					var rows []json.RawMessage
					require.NoError(t, json.Unmarshal(items, &rows))
					require.NotEmpty(t, rows)
					require.Contains(t, string(rows[0]), "run test")
					require.Contains(t, string(rows[0]), "legacy report")
				}
				require.Equal(t, min(2, i), bytes.Count(items, []byte("[Background job]")))
				if i >= 5 {
					require.Equal(t, 1, bytes.Count(items, []byte("[Child mailbox]")))
				}
				for _, key := range []string{"private", "mailbox_seq", types.MetaMailboxAppendOnly, types.MetaInstructionSource, adapter.AppendOnlyMessageKey} {
					require.NotContains(t, string(encoded), key)
				}
				if i > 0 {
					require.True(t, bytes.HasPrefix(items, prefix), "step %d changed input prefix: %s -> %s", i, prefix, items)
					require.Equal(t, byte(','), items[len(prefix)])
					if i <= 2 {
						require.Contains(t, string(items[len(prefix):]), `"role":"`+tc.role+`"`)
					}
				}
				prefix = items[:len(items)-1] // only the array terminator may move
				delete(fields, tc.field)
				other, err := json.Marshal(fields)
				require.NoError(t, err)
				if i > 0 {
					require.Equal(t, layout, other)
				}
				layout = other
			}
		}
		t.Run(tc.protocol+"/cli", func(t *testing.T) { check(t, false) })
		t.Run(tc.protocol+"/canonical", func(t *testing.T) { check(t, true) })
	}
}
