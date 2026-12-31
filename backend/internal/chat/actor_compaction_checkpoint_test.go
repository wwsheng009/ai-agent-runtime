package chat

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type compactCheckpointProvider struct {
	runMetaSequenceProvider
	requests [][]types.Message
}

func (p *compactCheckpointProvider) ResolveModelCapability(model string) (string, agentconfig.ModelCapabilitySpec, bool) {
	return model, agentconfig.ModelCapabilitySpec{AutoCompactRoundMode: "request", AutoCompactRoundLimit: 2}, true
}

func (p *compactCheckpointProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.requests = append(p.requests, req.Messages)
	return p.runMetaSequenceProvider.Call(ctx, req)
}

func (p *compactCheckpointProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	res, err := p.Call(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make(chan llm.StreamChunk, 2)
	out <- llm.StreamChunk{Type: llm.EventTypeText, Content: res.Content}
	out <- llm.StreamChunk{Type: llm.EventTypeDone, Done: true}
	close(out)
	return out, nil
}

type checkpointEcho struct{ runMetaCapturingMCPManager }

func (*checkpointEcho) CallTool(any, string, string, map[string]any) (any, error) {
	return "same evidence", nil
}

func newCompactionRun(t *testing.T, prefix ...types.Message) (*SessionActor, *compactCheckpointProvider, *Session, *SQLiteSessionStorage) {
	t.Helper()
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("checkpoint")
	for _, msg := range prefix {
		session.AddMessage(msg)
	}
	session.AddMessage(*types.NewUserMessage("initial task"))
	session.AddMessage(*types.NewAssistantMessage("raw answer not for replay"))
	session.SetContext(historyguard.RequestProgressKey, session.RequestProgress().Record("test", "m"))
	require.NoError(t, store.Save(t.Context(), session))

	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m"})
	p := &compactCheckpointProvider{runMetaSequenceProvider: runMetaSequenceProvider{name: "test"}}
	for i := 1; i <= 3; i++ {
		p.responses = append(p.responses,
			&llm.LLMResponse{Model: "m", Content: "inspect", ToolCalls: []types.ToolCall{
				{ID: fmt.Sprintf("echo-%d", i), Name: "team_echo", Args: map[string]any{"n": i}},
			}},
			&llm.LLMResponse{Model: "m", Content: fmt.Sprintf("Checkpoint number %d.", i)},
			&llm.LLMResponse{Model: "m", Content: fmt.Sprintf("answer %d", i)},
		)
	}
	require.NoError(t, rt.RegisterProvider("test", p))
	worker := agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "test", Model: "m", DefaultMaxTokens: 256}, &checkpointEcho{}, rt)
	actor := &SessionActor{
		id: session.ID, sessionStore: store, agent: worker, llmRuntime: rt,
		loopConfig: &agent.LoopReActConfig{EnableToolCalls: true},
		// No best-effort checkpoints: the semantic commit must also flush
		// the submitted user message and all outstanding tool rows.
		checkpointInterval: -1,
		persistHook: func(_ context.Context, s *Session) (*Session, error) {
			return s.CloneForMetadataUpdate(), nil
		},
	}
	return actor, p, session, store
}

func TestActorCompactionAfterClonedHistoryCheckpoint(t *testing.T) {
	// The CLI seed remains in canonical history, but the loop strips it
	// from every builder checkpoint. Projection length cannot track appends.
	a, p, session, store := newCompactionRun(t, *types.NewSystemMessage("seed"))
	ctx := t.Context()
	a.checkpointInterval = time.Nanosecond
	cfg := a.historyCheckpointLoopConfig(nil, nil, session)
	result, err := agent.NewReActLoop(a.agent, a.llmRuntime, cfg).RunWithSession(ctx, "Continue", session)
	require.NoError(t, err)
	require.Equal(t, "answer 1", result.Output)
	require.Len(t, p.requests, 3)
	loaded, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, 1, loaded.RequestProgress().Get("test", "m").Generation)
	require.True(t, types.IsCompactionMessage(loaded.History[0]))
	require.Equal(t, []string{"system:seed", "user:initial task", "assistant:raw answer not for replay",
		"user:Continue", "assistant:inspect", "tool:same evidence", "assistant:answer 1"}, rawCanonicalContents(t, store, session.ID))
	require.Equal(t, loaded.CanonicalMessageCount, session.CanonicalMessageCount)
}

func TestActorMailboxCheckpointAdvancesCompactionSourceOnlyToOwnCommit(t *testing.T) {
	a, _, session, store := newCompactionRun(t, *types.NewSystemMessage("seed"))
	ctx := t.Context()
	cfg := a.historyCheckpointLoopConfig(nil, nil, session)
	reminder := agent.NewSystemReminderMessage(agent.SystemReminder{Kind: "child_mailbox", Body: "report", Durable: true})
	reminder.Metadata.Set("mailbox_seq", "1")
	messages := append(session.GetMessages()[1:], *reminder)
	require.NoError(t, cfg.CommitDurableTranscript(ctx, messages))
	require.Equal(t, 4, session.CanonicalMessageCount)
	require.Len(t, session.GetMessages(), 3)

	require.NoError(t, store.AddMessage(ctx, session.ID, *types.NewUserMessage("external append")))
	summary := types.NewUserMessage("summary")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	snapshot := session.CompactionSnapshot(agent.CompactionCheckpoint{
		Before: session.GetMessages(), History: []types.Message{*summary}, Epoch: 1,
	})
	require.Equal(t, 4, snapshot.CanonicalMessageCount)
	require.Equal(t, 5, canonicalRowCount(t, store, session.ID))
}

func TestActorCompactionCheckpointSurvivesSQLiteReload(t *testing.T) {
	a, p, session, store := newCompactionRun(t)
	ctx := t.Context()
	want := []string{"user:initial task", "assistant:raw answer not for replay"}
	for i := 1; i <= 3; i++ {
		session.SetContext(historyguard.RequestProgressKey, session.RequestProgress().Record("other", "model"))
		cfg := a.historyCheckpointLoopConfig(nil, nil, session)
		result, err := agent.NewReActLoop(a.agent, a.llmRuntime, cfg).RunWithSession(ctx, "Continue", session)
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("answer %d", i), result.Output)
		require.Len(t, p.requests, 3*i)
		if i > 1 {
			// First model call of a fresh loop, after a real store reload.
			first := fmt.Sprint(p.requests[3*(i-1)])
			require.Contains(t, first, fmt.Sprintf("Checkpoint number %d.", i-1))
			require.NotContains(t, first, "raw answer not for replay")
		}
		want = append(want, "user:Continue", "assistant:inspect", "tool:same evidence")
		require.Equal(t, want, rawCanonicalContents(t, store, session.ID))
		saved, err := store.Load(ctx, session.ID)
		require.NoError(t, err)
		require.Equal(t, i, contextIntValue(saved.Metadata.Context, agent.PromptCacheEpochSessionContextKey))
		count := saved.RequestProgress().Get("test", "m")
		require.Equal(t, i, count.Generation)
		require.Zero(t, count.Count)
		require.Empty(t, saved.RequestProgress().Models)
		require.True(t, types.IsCompactionMessage(saved.History[0]))
		require.Equal(t, "user", saved.History[0].Role)
		require.Contains(t, saved.History[0].Content, fmt.Sprintf("Checkpoint number %d.", i))
		require.Equal(t, fmt.Sprintf("echo-%d", i), saved.LastMessage().ToolCallID)
		require.Equal(t, types.MessageID(*saved.LastMessage()), saved.History[0].Metadata.GetString("replacement_tail_message_id", ""))
		var canonicalIDs, retainedIDs, inputIDs []string
		collect := func(ids *[]string, msg types.Message) {
			if msg.Role == "tool" {
				*ids = append(*ids, types.MessageID(msg))
			}
		}
		require.NoError(t, store.StreamMessages(ctx, session.ID, func(_ int, msg types.Message) error {
			if msg.Content == "Continue" {
				inputIDs = append(inputIDs, types.MessageID(msg))
			}
			collect(&canonicalIDs, msg)
			return nil
		}))
		require.Len(t, inputIDs, i)
		for _, msg := range saved.History {
			require.NotContains(t, inputIDs, types.MessageID(msg))
			require.NotEqual(t, "Continue", msg.Content)
			collect(&retainedIDs, msg)
		}
		require.ElementsMatch(t, canonicalIDs, retainedIDs, "identical tool outputs need distinct IDs")

		require.NoError(t, a.persistSession(ctx, session))
		session, err = store.Load(ctx, session.ID)
		require.NoError(t, err)
		receipt := session.RequestProgress().Get("test", "m")
		require.Equal(t, 1, receipt.Count)
		// Compare the restored receipt with the actual provider input, not
		// the reloaded projection, which already contains the new answer.
		sent := historyguard.SentWindow{Known: true}
		for _, msg := range p.requests[len(p.requests)-1] {
			switch msg.Role {
			case "user":
				require.True(t, types.IsCompactionMessage(msg))
				sent.Users++
			case "assistant":
				sent.Assistants++
				if types.ConversationRole(msg) == "assistant" {
					sent.ModelOutputs++
				}
			}
		}
		require.Equal(t, 1, sent.Users)
		require.Equal(t, sent, receipt.Sent)
		require.Equal(t, 1, strings.Count(fmt.Sprint(session.History), "Checkpoint number"))
		require.Equal(t, result.Output, session.LastMessage().Content)
		want = append(want, "assistant:"+result.Output)
		require.Equal(t, want, rawCanonicalContents(t, store, session.ID))
		requireNoDuplicateCanonicalIdentities(t, store, session.ID)
	}
}

func TestActorCompactionAcrossPreTurnToolsAndManual(t *testing.T) {
	ctx := t.Context()
	a, p, session, store := newCompactionRun(t)
	p.responses = []*llm.LLMResponse{
		{Model: "m", Content: "Pre-turn checkpoint."},
		{Model: "m", Content: "inspect", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "team_echo"}}},
		{Model: "m", Content: "verify", ToolCalls: []types.ToolCall{{ID: "call-2", Name: "team_echo"}}},
		{Model: "m", Content: "Tool checkpoint."},
		{Model: "m", Content: "done"},
		{Model: "m", Content: "Manual checkpoint."},
	}
	reload := func(generation int, summary string) *Session {
		t.Helper()
		s, err := store.Load(ctx, session.ID)
		require.NoError(t, err)
		progress := s.RequestProgress()
		require.Equal(t, generation, progress.WindowID)
		require.Equal(t, generation, RequestSession(ctx, s).Epoch)
		require.Empty(t, progress.Models)
		history := s.GetMessages()
		window := historyguard.IndexWindow(history)
		// Each replacement contains one user-role summary in addition to the retained dialogue.
		require.Equal(t, progress.RetainedTurns+1, window.Users+window.Assistants)
		require.False(t, progress.LimitReached(history, progress.Get("test", "m"), "turn", 1))
		var checkpoints []string
		for _, msg := range history {
			if types.IsCompactionMessage(msg) {
				checkpoints = append(checkpoints, msg.Content)
			}
		}
		require.Len(t, checkpoints, 1)
		require.Contains(t, checkpoints[0], summary)
		_, err = historyguard.IndexToolExchanges(history)
		require.NoError(t, err)
		requireNoDuplicateCanonicalIdentities(t, store, s.ID)
		return s
	}
	seedOther := func() {
		session.SetContext(historyguard.RequestProgressKey, session.RequestProgress().Record("other", "model"))
		require.NoError(t, a.persistSession(ctx, session))
	}

	session.SetContext(historyguard.RequestProgressKey, session.RequestProgress().Record("test", "m"))
	seedOther()
	require.NoError(t, a.maybeAutoCompactSession(ctx, session, "turn", nil, false))
	require.Len(t, p.requests, 1)
	session = reload(1, "Pre-turn checkpoint.")

	seedOther()
	cfg := a.historyCheckpointLoopConfig(nil, nil, session)
	result, err := agent.NewReActLoop(a.agent, a.llmRuntime, cfg).RunWithSession(ctx, "Continue", session)
	require.NoError(t, err)
	require.Equal(t, "done", result.Output)
	require.Len(t, p.requests, 5)
	// The semantic checkpoint is durable before the final reply is flushed.
	saved := reload(2, "Tool checkpoint.")
	require.Equal(t, "call-2", saved.LastMessage().ToolCallID)
	require.Equal(t, 1, session.RequestProgress().Get("test", "m").AssistantRequests)

	seedOther()
	manual, status, err := a.runManualCompact(ctx, session, "summary")
	require.NoError(t, err)
	require.NotNil(t, manual, status.Reason)
	require.Len(t, p.requests, 6)
	reload(3, "Manual checkpoint.")
	require.Equal(t, []string{
		"user:initial task", "assistant:raw answer not for replay", "user:Continue",
		"assistant:inspect", "tool:same evidence", "assistant:verify", "tool:same evidence", "assistant:done",
	}, rawCanonicalContents(t, store, session.ID))
}

func TestActorCompactionCheckpointRollsBackOnProjectionFailure(t *testing.T) {
	a, p, session, store := newCompactionRun(t)
	_, err := store.db.Exec(`CREATE TRIGGER reject_compact BEFORE INSERT ON session_prompt_messages
		BEGIN SELECT RAISE(ABORT, 'projection rejected'); END`)
	require.NoError(t, err)
	cfg := a.historyCheckpointLoopConfig(nil, nil, session)
	_, err = agent.NewReActLoop(a.agent, a.llmRuntime, cfg).RunWithSession(t.Context(), "Continue", session)
	require.ErrorContains(t, err, "projection rejected")
	require.Len(t, p.requests, 2, "never request a continuation on a failed checkpoint")
	require.Equal(t, 2, session.RequestProgress().Get("test", "m").Count)
	require.Zero(t, session.RequestProgress().Get("test", "m").Generation)
	require.Zero(t, contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey))
	require.Equal(t, "initial task", session.History[0].Content)
	require.Equal(t, "tool", session.LastMessage().Role)
	loaded, err := store.Load(t.Context(), session.ID)
	require.NoError(t, err)
	require.Len(t, loaded.History, 2)
	require.Equal(t, 1, loaded.RequestProgress().Get("test", "m").Count)
	require.Equal(t, []string{"user:initial task", "assistant:raw answer not for replay"}, rawCanonicalContents(t, store, session.ID))
}
