package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionIdentityInitialDispatchBinding(t *testing.T) {
	parent := NewSession("user")
	parent.SetContext(agentcontrol.SessionContextParentSessionID, "root")
	parent.SetContext(agentcontrol.SessionContextRootSessionID, "root")
	parent.SetContext(agentcontrol.SessionContextParentTurnID, "old-root-turn")
	child := NewSession("user")
	child.SetContext(agentcontrol.SessionContextParentSessionID, parent.ID)
	child.SetContext(agentcontrol.SessionContextRootSessionID, "root")
	child.SetContext(agentcontrol.SessionContextParentTurnID, "parent-turn")
	child.SetContext(agentcontrol.SessionContextExecutionGeneration, int64(3))
	ctx := agent.WithTurnID(context.Background(), "parent-turn")
	child.BindSpawnRootTurn(ctx, parent)
	require.Empty(t, agentcontrol.ContextString(child, agentcontrol.SessionContextPendingSpawnRootTurnID))
	ctx = agent.WithSessionRunOptions(ctx, &agent.SessionRunOptions{
		Delegation: llm.DelegatedSession(parent.ID, "parent-turn", "root", "root-turn", llm.SessionContext{}),
	})
	child.BindSpawnRootTurn(agent.WithTurnID(ctx, "another-turn"), parent)
	require.Empty(t, agentcontrol.ContextString(child, agentcontrol.SessionContextPendingSpawnRootTurnID))
	child.BindSpawnRootTurn(ctx, parent)
	for name, change := range map[string]func(*team.MailMessage){
		"sender":     func(m *team.MailMessage) { m.FromAgent = "other" },
		"recipient":  func(m *team.MailMessage) { m.ToAgent = "other" },
		"turn":       func(m *team.MailMessage) { m.Metadata["origin_turn_id"] = "other-turn" },
		"generation": func(m *team.MailMessage) { m.Metadata["execution_generation"] = int64(4) },
		"follow-up":  func(m *team.MailMessage) { delete(m.Metadata, "initial_dispatch") },
	} {
		t.Run(name, func(t *testing.T) {
			mail := toolbroker.BuildSpawnAgentMailboxMessage(parent.ID, child.ID, "first", child)
			change(&mail)
			mail.Metadata["root_turn_id"] = "untrusted"
			require.Empty(t, takeMailboxDelegation(child.Clone(), "child-turn", &mail).RootTurnID)
		})
	}
	mail := toolbroker.BuildSpawnAgentMailboxMessage(parent.ID, child.ID, "first", child)
	got := takeMailboxDelegation(child, "child-turn", &mail)
	require.Equal(t, "root-turn", got.RootTurnID)
	require.Equal(t, "parent-turn", got.ParentTurnID)
	require.Empty(t, takeMailboxDelegation(child, "later", &mail).RootTurnID)
}

// Fail after the scripted responses, before another assistant row can
// incidentally flush the previous step's tool results.
type historyIdentityProvider struct{ runMetaSequenceProvider }

func (p *historyIdentityProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	if p.callCount >= len(p.responses) {
		return nil, errors.New("scripted request failure")
	}
	return p.runMetaSequenceProvider.Call(ctx, req)
}

type historyIdentitySink struct{}

func (historyIdentitySink) RecordTurnDigest(context.Context, TurnDigest) error { return nil }

func newHistoryIdentityActor(t *testing.T, store *SQLiteSessionStorage, session *Session, responses ...*llm.LLMResponse) *SessionActor {
	t.Helper()
	provider := &historyIdentityProvider{runMetaSequenceProvider{name: "history-test", responses: responses}}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: provider.Name()})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	parent := agent.NewAgentWithLLM(&agent.Config{Name: "history", Model: provider.Name(), MaxSteps: 3}, nil, runtime)
	states := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent: parent, LLMRuntime: runtime, SessionStore: store, StateStore: states, EventStore: states,
		CheckpointInterval: -1, TurnDigestSink: historyIdentitySink{},
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)
	return actor
}

func TestActorResendAfterFailedTurnPreservesBothCanonicalRanges(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("retry-user")
	const prompt = "继续处理"
	const requested = "turn_prepared"
	user := types.NewUserMessage(prompt)
	StampMessageTurnID(user, requested)
	session.AddMessage(*user)
	require.NoError(t, store.Save(ctx, session))
	actor := newHistoryIdentityActor(t, store, session)

	// Even if a stale CLI requests the finalized ID again and hasn't
	// pre-written a new row, admission must never re-key the old one.
	var selected string
	opt := SubmitPromptOption{TurnIDSelected: func(id string) { selected = id }}
	for i := 0; i < 2; i++ {
		_, err := actor.SubmitPrompt(agent.WithTurnID(ctx, requested), prompt, nil, opt)
		require.ErrorContains(t, err, "scripted request failure")
		require.NotErrorIs(t, err, ErrCanonicalRangeMissing)
		require.Equal(t, selected, actor.State().FinalizedTurnID)
		require.Equal(t, ParentTurnPhaseFinalized, actor.State().TurnPhase)
	}
	require.NotEqual(t, requested, selected)
	messages, err := store.loadCanonicalMessagesReadOnly(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Equal(t, requested, types.TurnID(messages[0]))
	require.Equal(t, selected, types.TurnID(messages[1]))
	require.NotEqual(t, types.MessageID(messages[0]), types.MessageID(messages[1]))
	receipts, err := store.ListTurnCaptureReceiptsForSession(ctx, session.ID, 10)
	require.NoError(t, err)
	require.Len(t, receipts, 2)
	for _, receipt := range receipts {
		require.Equal(t, receipt.MessageSeqStart, receipt.MessageSeqEnd)
		require.Equal(t, types.TurnID(messages[receipt.MessageSeqStart-1]), receipt.TurnID)
		require.NoError(t, store.ValidateTurnCaptureReceipt(ctx, receipt))
	}
}

func TestPendingQuestionKeepsModelCallAcrossCheckpoints(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fail  bool
		batch bool
	}{{name: "completed"}, {name: "next_request_failed", fail: true}, {name: "batch", batch: true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			store := newTestSQLiteSessionStorage(t, nil)
			session := NewSession("question-user")
			require.NoError(t, store.Save(ctx, session))
			responses := []*llm.LLMResponse{{
				Model:          "history-test",
				ReasoningBlock: &types.ReasoningBlock{Summary: "question summary"},
				ToolCalls: []types.ToolCall{{
					ID: "call_question", Name: toolbroker.ToolAskUserQuestion,
					Args: map[string]interface{}{"prompt": "Confirm?", "required": true},
				}},
			}}
			if tc.batch {
				responses[0].ToolCalls = append(responses[0].ToolCalls, types.ToolCall{
					ID: "call_second", Name: toolbroker.ToolAskUserQuestion,
					Args: map[string]interface{}{"prompt": "Confirm again?", "required": true},
				})
			}
			if !tc.fail {
				responses = append(responses, &llm.LLMResponse{Model: "history-test", Content: "done"})
			}
			actor := newHistoryIdentityActor(t, store, session, responses...)
			done := make(chan error, 1)
			go func() {
				_, err := actor.SubmitPrompt(ctx, "start", nil)
				done <- err
			}()
			require.Eventually(t, func() bool {
				return actor.State().PendingQuestion != nil
			}, 5*time.Second, 10*time.Millisecond)
			pending, err := store.loadCanonicalMessagesReadOnly(ctx, session.ID)
			require.NoError(t, err)
			require.NotEmpty(t, pending)
			call := pending[len(pending)-1]
			require.Len(t, call.ToolCalls, len(responses[0].ToolCalls))
			require.NotEmpty(t, types.MessageID(call))
			firstID := actor.State().PendingQuestion.ID
			require.NoError(t, actor.AnswerQuestion(ctx, firstID, "yes"))
			if tc.batch {
				require.Eventually(t, func() bool {
					q := actor.State().PendingQuestion
					return q != nil && q.ID != firstID
				}, 5*time.Second, 10*time.Millisecond)
				require.NoError(t, actor.AnswerQuestion(ctx, actor.State().PendingQuestion.ID, "yes"))
			}
			if tc.fail {
				require.ErrorContains(t, <-done, "scripted request failure")
			} else {
				require.NoError(t, <-done)
			}

			canonical, err := store.loadCanonicalMessagesReadOnly(ctx, session.ID)
			require.NoError(t, err)
			projection, err := store.loadPromptMessages(ctx, session.ID)
			require.NoError(t, err)
			for _, messages := range [][]types.Message{canonical, projection} {
				var calls, results int
				for _, m := range messages {
					calls += len(m.ToolCalls)
					if m.ToolCallID == "call_question" {
						results++
					}
				}
				require.Equal(t, len(call.ToolCalls), calls, "model call and pending call must be the same row")
				require.Equal(t, 1, results, "the answer must survive the next request failing")
				require.NoError(t, (&adapter.CodexAdapter{}).ValidateRequest(adapter.RequestConfig{
					Messages: llm.RuntimeMessagesToProtocolMessages(messages, "codex"),
				}))
				index := len(pending) - 1
				require.Greater(t, len(messages), index+1)
				require.Equal(t, types.MessageID(call), types.MessageID(messages[index]))
				require.NotNil(t, types.GetReasoningBlock(messages[index].Metadata))
				require.Equal(t, "question summary", types.GetReasoningBlock(messages[index].Metadata).Summary)
				require.Equal(t, "call_question", messages[index+1].ToolCallID)
			}
		})
	}
}
