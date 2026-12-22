package runtimeapi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

const (
	apiMailboxDecisionPatchedArgs = `{"command":"echo approved","nested":{"keep":true}}`
	apiMailboxDecisionAnswer      = "继续执行\n保留既有约束"
)

func callAPIMailboxSignalDecision(ctx context.Context, c *sessionAgentController, operation, target, attentionID string) (*toolbroker.AgentApprovalResult, error) {
	if operation == "answer" {
		return nil, c.AnswerQuestion(ctx, target, attentionID, apiMailboxDecisionAnswer)
	}
	return c.ResolveApproval(ctx, toolbroker.ResolveAgentApprovalArgs{
		ID: target, RequestID: attentionID, Allow: operation == "allow",
		PatchedArgs: json.RawMessage(apiMailboxDecisionPatchedArgs),
	})
}

// Seed real, readable state rather than making LoadState fail: even an ignored
// read, an expired approval repair, or a session-origin rewrite must be visible.
func preserveAPIMailboxSignalDecisionState(t *testing.T, f *apiMailboxSignalFixture, operation string) func() {
	t.Helper()
	child, err := f.storage.Load(f.ctx, "signal-child")
	require.NoError(t, err)
	child.State = chat.StateClosed
	child.SetContext(toolbroker.AgentSessionContextParentTurnID, "original-child-turn")
	child.SetContext(toolbroker.AgentSessionContextParentEpisodeID, "original-child-episode")
	child.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(7))
	require.NoError(t, f.storage.Save(f.ctx, child))
	beforeSession, err := f.storage.Load(f.ctx, child.ID)
	require.NoError(t, err)
	state := &chat.RuntimeState{
		SessionID: child.ID, Status: chat.SessionWaitingApproval,
		CurrentTurnID: "child-turn", CurrentEpisodeID: "child-episode",
		PendingApproval: &chat.ApprovalRequest{ID: "request-1", ExpiresAt: time.Now().Add(-time.Hour)},
		UpdatedAt:       time.Now().UTC(),
	}
	if operation == "answer" {
		state.Status = chat.SessionWaitingInput
		state.PendingApproval = nil
		state.PendingQuestion = &chat.UserQuestionRequest{ID: "question-1", Required: true}
	}
	require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, state))
	return func() {
		t.Helper()
		require.Zero(t, f.store.stateReads.Load(), "the sender must not inspect child runtime state")
		require.Zero(t, f.store.stateWrites.Load(), "the sender must not apply decisions or repair expired state")
		afterState, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, child.ID)
		require.NoError(t, err)
		require.Equal(t, state, afterState)
		afterSession, err := f.storage.Load(f.ctx, child.ID)
		require.NoError(t, err)
		require.Equal(t, beforeSession, afterSession, "address resolution must not rewrite child session context")
	}
}

func TestSessionAgentControllerMailboxSignalDecisionsTransportOnly(t *testing.T) {
	for _, operation := range []string{"allow", "deny", "answer"} {
		for _, routing := range []string{"wake_failure", "no_manager"} {
			t.Run(operation+"/"+routing, func(t *testing.T) {
				f := newAPIMailboxSignalFixture(t)
				t.Cleanup(preserveAPIMailboxSignalDecisionState(t, f, operation))
				parentMailbox := agentmailbox.NewMemoryStore()
				existing, err := parentMailbox.RegisterDirectRequiredTask(f.ctx, agentmailbox.DirectExecutionKey{
					ParentSessionID: "signal-parent", OriginTurnID: "original-child-turn",
					TaskID: "signal-child", ExecutionGeneration: 7,
				})
				require.NoError(t, err)
				// Inject only the ledger; SetAgentMailboxStore would start unrelated recovery.
				f.handler.agentMailbox = parentMailbox
				if routing == "no_manager" {
					registry, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
						Path: filepath.Join(t.TempDir(), "decision-agents.sqlite"),
					})
					require.NoError(t, err)
					t.Cleanup(func() { _ = registry.Close() })
					_, err = registry.UpsertAgentControlAgent(f.ctx, agentcontrol.AgentRecord{
						AgentID: "signal-child", SessionID: "signal-child", RootSessionID: "signal-parent",
						ParentSessionID: "signal-parent", AgentPath: "/root/child", Status: agentcontrol.AgentStatusClosed,
					})
					require.NoError(t, err)
					f.handler.agentControlAgentStore = registry
					f.handler.sessionManager = nil
					f.handler.sessionHub = nil
					t.Cleanup(func() {
						if hub := f.handler.sessionHub; hub != nil {
							hub.StopAll()
						}
					})
				}

				signal, attentionKey, attentionID := toolbroker.AgentMailboxSignalApprove, "request_id", "request-1"
				if operation == "answer" {
					signal, attentionKey, attentionID = toolbroker.AgentMailboxSignalAnswer, "question_id", "question-1"
				}
				result, err := callAPIMailboxSignalDecision(f.ctx, f.controller, operation, " /root/child ", " "+attentionID+" ")
				require.NoError(t, err, "inbox wake failure cannot undo durable acceptance")
				if operation == "answer" {
					require.Nil(t, result, "AnswerQuestion only acknowledges acceptance through its nil error")
				} else {
					require.NotNil(t, result)
					require.Equal(t, "signal-child", result.SessionID)
					require.Equal(t, attentionID, result.RequestID)
					require.Equal(t, "signal_queued", result.Resolution)
					require.False(t, result.Resolved)
					require.False(t, result.Allowed, "an allow receipt must not claim a decision was applied")
					require.False(t, result.Resumed)
					status := result.Status
					require.NotNil(t, status)
					require.Equal(t, "signal-child", status.SessionID)
					require.Equal(t, "signal_queued", status.Status)
					require.Equal(t, signal, status.Signal)
					require.True(t, status.Accepted)
					require.True(t, status.Queued)
					require.True(t, status.Delivered)
					require.False(t, status.Duplicate)
					require.False(t, status.Triggered)
					require.Empty(t, status.SessionState)
					require.Empty(t, status.ExecutionStatus)
					require.Empty(t, status.PendingApprovalID)
					require.Zero(t, status.ClosedCount)
					require.Empty(t, status.ClosedSessionIDs)
					require.Contains(t, status.NextAction, "subagent_wait")
					require.Contains(t, status.NextAction, "mailbox_wake_pending")
					if routing == "no_manager" {
						require.Contains(t, status.NextAction, "session manager not configured")
					}
				}
				if routing == "no_manager" {
					require.Empty(t, f.wakes, "the fixture hub must not be used")
					require.NotNil(t, f.handler.sessionHub, "wake should try lazy hub routing despite the absent manager")
					require.Empty(t, f.handler.sessionHub.ActiveSessionIDs(10), "no recipient actor can be built without a manager")
				} else {
					require.Equal(t, []string{"signal-child"}, f.wakes)
				}
				messages, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 20)
				require.NoError(t, err)
				require.Len(t, messages, 1)
				mail := messages[0]
				require.Equal(t, "signal-parent", mail.FromAgent)
				require.Equal(t, "signal-child", mail.ToAgent)
				require.Equal(t, toolbroker.AgentMailboxSignalKind, mail.Kind)
				require.Equal(t, signal, mail.Metadata["signal"])
				require.Equal(t, attentionID, mail.Metadata[attentionKey])
				require.Equal(t, false, mail.Metadata["trigger_turn"])
				require.Equal(t, "sender-turn", mail.Metadata["origin_turn_id"])
				require.Equal(t, "sender-episode", mail.Metadata["origin_episode_id"])
				require.NotContains(t, mail.Metadata, "execution_generation")
				if operation == "answer" {
					require.Equal(t, apiMailboxDecisionAnswer, mail.Body)
					require.NotContains(t, mail.Metadata, "request_id")
					require.NotContains(t, mail.Metadata, "allow")
				} else {
					require.Empty(t, mail.Body)
					require.Equal(t, operation == "allow", mail.Metadata["allow"])
					require.NotContains(t, mail.Metadata, "question_id")
					patchedArgs, err := json.Marshal(mail.Metadata["patched_args"])
					require.NoError(t, err)
					require.JSONEq(t, apiMailboxDecisionPatchedArgs, string(patchedArgs))
				}
				required, err := parentMailbox.ListRequiredTasks(f.ctx, "signal-parent", "sender-turn")
				require.NoError(t, err)
				require.Empty(t, required, "an attention decision is not another required dispatch")
				executions, err := parentMailbox.ListDirectRequiredExecutions(f.ctx, "signal-parent", "sender-turn")
				require.NoError(t, err)
				require.Empty(t, executions)
				executions, err = parentMailbox.ListDirectRequiredExecutions(f.ctx, "signal-parent", "original-child-turn")
				require.NoError(t, err)
				require.Equal(t, []agentmailbox.DirectExecutionKey{existing}, executions, "the existing generation must remain unchanged")
				required, err = parentMailbox.ListRequiredTasks(f.ctx, "signal-parent", "original-child-turn")
				require.NoError(t, err)
				require.Equal(t, []string{"signal-child"}, required, "the original required task must not be settled by a receipt")
			})
		}
	}
}

func TestSessionAgentControllerMailboxSignalDecisionsDurableFailureNeverRoutesOrFallsBack(t *testing.T) {
	for _, operation := range []string{"allow", "deny", "answer"} {
		t.Run(operation, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			t.Cleanup(preserveAPIMailboxSignalDecisionState(t, f, operation))
			f.store.appendErr = errors.New("durable decision append failed")

			result, err := callAPIMailboxSignalDecision(f.ctx, f.controller, operation, "signal-child", "attention-1")
			require.ErrorIs(t, err, f.store.appendErr)
			require.Nil(t, result)
			require.Empty(t, f.wakes, "a failed durable append must not wake or fall back to a live actor")
			messages, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 20)
			require.NoError(t, err)
			require.Empty(t, messages)
		})
	}
}

func TestSessionAgentControllerMailboxSignalDecisionsRejectInvalidOrForeignTargets(t *testing.T) {
	for _, operation := range []string{"allow", "deny", "answer"} {
		for _, tc := range []struct {
			name, caller, target, attentionID string
		}{
			{"missing_target", "signal-parent", "", "attention-1"},
			{"blank_target", "signal-parent", " \t ", "attention-1"},
			{"missing_attention", "signal-parent", "signal-child", ""},
			{"blank_attention", "signal-parent", "signal-child", " \t "},
			{"unknown_target", "signal-parent", "unknown-child", "attention-1"},
			{"unknown_path", "signal-parent", "/root/missing", "attention-1"},
			{"foreign_target", "signal-parent", "foreign-child", "attention-1"},
			{"foreign_path", "signal-parent", "/root/foreign", "attention-1"},
			{"foreign_caller", "foreign-parent", "signal-child", "attention-1"},
		} {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				f := newAPIMailboxSignalFixture(t)
				t.Cleanup(preserveAPIMailboxSignalDecisionState(t, f, operation))
				f.addSession(t, "foreign-parent", "", "/foreign", "foreign-parent")
				f.addSession(t, "foreign-child", "foreign-parent", "/root/foreign", "foreign-parent")
				ctx := toolctx.WithSessionID(f.ctx, tc.caller)

				result, err := callAPIMailboxSignalDecision(ctx, f.controller, operation, tc.target, tc.attentionID)
				require.Error(t, err)
				require.Nil(t, result)
				require.Empty(t, f.wakes)
				for _, id := range []string{"signal-child", "foreign-child", "unknown-child"} {
					messages, err := f.store.ListAgentControlMailbox(f.ctx, id, 0, 20)
					require.NoError(t, err)
					require.Empty(t, messages, "rejected decisions must not be durably accepted for %s", id)
				}
			})
		}
	}
}

func TestSessionAgentControllerMailboxSignalDecisionsKeepSynchronousPathWithoutToolIdentity(t *testing.T) {
	for _, operation := range []string{"allow", "deny", "answer"} {
		for _, identity := range []string{"absent", "blank"} {
			t.Run(operation+"/"+identity, func(t *testing.T) {
				f := newAPIMailboxSignalFixture(t)
				ctx := context.Background()
				if identity == "blank" {
					ctx = toolctx.WithSessionID(ctx, " \t ")
				}
				actorErr := errors.New("synchronous actor construction reached")
				actorCalls := 0
				hub := chat.NewSessionHub(func(id string) (*chat.SessionActor, error) {
					require.Equal(t, "signal-child", id)
					actorCalls++
					return nil, actorErr
				})
				t.Cleanup(hub.StopAll)
				f.handler.sessionHub = hub

				result, err := callAPIMailboxSignalDecision(ctx, f.controller, operation, "signal-child", "attention-1")
				require.ErrorIs(t, err, actorErr)
				require.Nil(t, result)
				require.Equal(t, 1, actorCalls, "human/admin entry points must still synchronously reach the actor factory")
				require.Empty(t, f.wakes)
				messages, err := f.store.ListAgentControlMailbox(ctx, "signal-child", 0, 20)
				require.NoError(t, err)
				require.Empty(t, messages, "a human/admin decision must not be rerouted to the model mailbox branch")
			})
		}
	}
}

func TestSessionAgentControllerMailboxSignalDecisionsPreserveCurrentTurnGeneration(t *testing.T) {
	for _, operation := range []string{"allow", "deny", "answer"} {
		t.Run(operation, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			t.Cleanup(preserveAPIMailboxSignalDecisionState(t, f, operation))
			parentMailbox := agentmailbox.NewMemoryStore()
			existing, err := parentMailbox.RegisterDirectRequiredTask(f.ctx, agentmailbox.DirectExecutionKey{
				ParentSessionID: "signal-parent", OriginTurnID: "sender-turn",
				TaskID: "signal-child", ExecutionGeneration: 7,
			})
			require.NoError(t, err)
			f.handler.agentMailbox = parentMailbox

			_, err = callAPIMailboxSignalDecision(f.ctx, f.controller, operation, "signal-child", "attention-1")
			require.NoError(t, err)
			required, err := parentMailbox.ListRequiredTasks(f.ctx, "signal-parent", "sender-turn")
			require.NoError(t, err)
			require.Equal(t, []string{"signal-child"}, required)
			executions, err := parentMailbox.ListDirectRequiredExecutions(f.ctx, "signal-parent", "sender-turn")
			require.NoError(t, err)
			require.Equal(t, []agentmailbox.DirectExecutionKey{existing}, executions, "a decision must neither replace nor increment an existing generation")
			messages, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 20)
			require.NoError(t, err)
			require.Len(t, messages, 1)
			require.NotContains(t, messages[0].Metadata, "execution_generation")
			require.Equal(t, []string{"signal-child"}, f.wakes)
		})
	}
}
