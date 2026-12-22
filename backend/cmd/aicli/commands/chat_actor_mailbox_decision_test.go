package commands

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func TestLocalActorRegistryMailboxSignalDecisionsTransportOnly(t *testing.T) {
	for _, operation := range []string{"allow", "deny", "answer"} {
		for _, routing := range []string{"wake_failure", "no_hub"} {
			t.Run(operation+"/"+routing, func(t *testing.T) {
				f := newMailboxSignalFixture(t)
				ctx := mailboxSignalContext()
				if routing == "no_hub" {
					f.registry.Host.SessionHub = nil
				}
				parentMailbox := agentmailbox.NewMemoryStore()
				existing, err := parentMailbox.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
					ParentSessionID: mailboxSignalParent, OriginTurnID: "original-child-turn",
					TaskID: mailboxSignalChild, ExecutionGeneration: 1,
				})
				require.NoError(t, err)
				f.registry.Host.AgentMailbox = parentMailbox
				patchedArgs := json.RawMessage(`{"command":"echo approved","nested":{"keep":true}}`)
				answer := "继续执行\n保留既有约束"
				signal := toolbroker.AgentMailboxSignalApprove
				if operation == "answer" {
					signal = toolbroker.AgentMailboxSignalAnswer
					require.NoError(t, f.registry.AnswerQuestion(ctx, " /root/child ", " question-1 ", answer))
				} else {
					result, err := f.registry.ResolveApproval(ctx, toolbroker.ResolveAgentApprovalArgs{
						ID: " /root/child ", RequestID: " request-1 ",
						Allow: operation == "allow", PatchedArgs: patchedArgs,
					})
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, mailboxSignalChild, result.SessionID)
					require.Equal(t, "request-1", result.RequestID)
					require.Equal(t, "signal_queued", result.Resolution)
					require.False(t, result.Resolved)
					require.False(t, result.Allowed, "the receipt must not claim an allowed decision was applied")
					require.False(t, result.Resumed)
					requireMailboxSignalReceipt(t, result.Status, signal)
					require.False(t, result.Status.Duplicate)
					require.Contains(t, result.Status.NextAction, "mailbox_wake_pending")
				}
				if routing == "no_hub" {
					require.Zero(t, f.wakes)
				} else {
					require.Equal(t, 1, f.wakes, "only route after the durable append; actor creation may fail")
				}
				messages, err := f.events.ListAgentControlMailbox(ctx, mailboxSignalChild, 0, 128)
				require.NoError(t, err)
				require.Len(t, messages, 1)
				mail := messages[0]
				require.Equal(t, mailboxSignalParent, mail.FromAgent)
				require.Equal(t, mailboxSignalChild, mail.ToAgent)
				require.Equal(t, toolbroker.AgentMailboxSignalKind, mail.Kind)
				require.Equal(t, signal, mail.Metadata["signal"])
				require.Equal(t, false, mail.Metadata["trigger_turn"])
				require.Equal(t, "origin-turn", mail.Metadata["origin_turn_id"])
				require.Equal(t, "origin-episode", mail.Metadata["origin_episode_id"])
				require.NotContains(t, mail.Metadata, "execution_generation")
				if operation == "answer" {
					require.Equal(t, "question-1", mail.Metadata["question_id"])
					require.Equal(t, answer, mail.Body)
				} else {
					require.Equal(t, "request-1", mail.Metadata["request_id"])
					require.Equal(t, operation == "allow", mail.Metadata["allow"])
					encodedArgs, err := json.Marshal(mail.Metadata["patched_args"])
					require.NoError(t, err)
					require.JSONEq(t, string(patchedArgs), string(encodedArgs))
					require.Empty(t, mail.Body)
				}
				required, err := parentMailbox.ListRequiredTasks(ctx, mailboxSignalParent, "origin-turn")
				require.NoError(t, err)
				require.Empty(t, required, "an attention decision must not register a new required dispatch")
				executions, err := parentMailbox.ListDirectRequiredExecutions(ctx, mailboxSignalParent, "original-child-turn")
				require.NoError(t, err)
				require.Equal(t, []agentmailbox.DirectExecutionKey{existing}, executions)
				f.assertNoControllerStateAccess(t)
			})
		}
	}
}

func TestLocalActorRegistryMailboxSignalDecisionsDurableFailureNeverRoutesOrFallsBack(t *testing.T) {
	for _, operation := range []string{"allow", "deny", "answer"} {
		t.Run(operation, func(t *testing.T) {
			f := newMailboxSignalFixture(t)
			writeErr := errors.New("durable decision append failed")
			f.registry.Host.EventStore = mailboxSignalFailingEvents{EventStore: f.events, err: writeErr}
			ctx := mailboxSignalContext()
			var err error
			if operation == "answer" {
				err = f.registry.AnswerQuestion(ctx, mailboxSignalChild, "question-1", "continue")
			} else {
				result, callErr := f.registry.ResolveApproval(ctx, toolbroker.ResolveAgentApprovalArgs{
					SessionID: mailboxSignalChild, RequestID: "request-1", Allow: operation == "allow",
				})
				require.Nil(t, result)
				err = callErr
			}
			require.ErrorIs(t, err, writeErr)
			require.Zero(t, f.wakes)
			messages, err := f.events.ListAgentControlMailbox(ctx, mailboxSignalChild, 0, 128)
			require.NoError(t, err)
			require.Empty(t, messages)
			f.assertNoControllerStateAccess(t)
		})
	}
}

func TestLocalActorRegistryMailboxSignalDecisionsRejectInvalidOrForeignTargets(t *testing.T) {
	for _, operation := range []string{"approve", "answer"} {
		for _, tc := range []struct {
			name, caller, target, attentionID string
		}{
			{"missing_target", mailboxSignalParent, "", "attention-1"},
			{"missing_attention", mailboxSignalParent, mailboxSignalChild, ""},
			{"unknown_target", mailboxSignalParent, "unknown-child", "attention-1"},
			{"foreign_caller", "foreign-root", mailboxSignalChild, "attention-1"},
		} {
			t.Run(operation+"/"+tc.name, func(t *testing.T) {
				f := newMailboxSignalFixture(t)
				ctx := toolctx.WithSessionID(mailboxSignalContext(), tc.caller)
				if operation == "answer" {
					require.Error(t, f.registry.AnswerQuestion(ctx, tc.target, tc.attentionID, "continue"))
				} else {
					result, err := f.registry.ResolveApproval(ctx, toolbroker.ResolveAgentApprovalArgs{
						ID: tc.target, RequestID: tc.attentionID, Allow: true,
					})
					require.Error(t, err)
					require.Nil(t, result)
				}
				require.Zero(t, f.wakes)
				messages, err := f.events.ListAgentControlMailbox(ctx, mailboxSignalChild, 0, 128)
				require.NoError(t, err)
				require.Empty(t, messages)
				f.assertNoControllerStateAccess(t)
			})
		}
	}
}

func TestLocalActorRegistryMailboxSignalDecisionsKeepSynchronousPathWithoutToolIdentity(t *testing.T) {
	for _, operation := range []string{"approve", "answer"} {
		for _, identity := range []string{"absent", "blank"} {
			t.Run(operation+"/"+identity, func(t *testing.T) {
				ctx := context.Background()
				if identity == "blank" {
					ctx = toolctx.WithSessionID(ctx, "  ")
				}
				storage := runtimechat.NewInMemoryStorage()
				require.NoError(t, storage.Save(ctx, &runtimechat.Session{ID: mailboxSignalChild, State: runtimechat.StateActive}))
				events := runtimechat.NewInMemoryRuntimeStore(128)
				actorErr := errors.New("synchronous actor construction reached")
				actorCalls := 0
				hub := runtimechat.NewSessionHub(func(id string) (*runtimechat.SessionActor, error) {
					require.Equal(t, mailboxSignalChild, id)
					actorCalls++
					return nil, actorErr
				})
				t.Cleanup(hub.StopAll)
				registry := newLocalActorRegistry(&localChatRuntimeHost{
					SessionStore: storage, EventStore: events, SessionHub: hub,
				})
				if operation == "answer" {
					require.ErrorIs(t, registry.AnswerQuestion(ctx, mailboxSignalChild, "question-1", "continue"), actorErr)
				} else {
					result, err := registry.ResolveApproval(ctx, toolbroker.ResolveAgentApprovalArgs{
						ID: mailboxSignalChild, RequestID: "request-1", Allow: true,
					})
					require.ErrorIs(t, err, actorErr)
					require.Nil(t, result)
				}
				require.Equal(t, 1, actorCalls)
				messages, err := events.ListAgentControlMailbox(ctx, mailboxSignalChild, 0, 128)
				require.NoError(t, err)
				require.Empty(t, messages, "human/admin calls must not be rerouted to the mailbox")
			})
		}
	}
}
