package commands

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// Parent tools accept durable instructions, independently of the recipient's
// execution state. Receiver admission/approval/lifecycle tests live in chat.

func newLocalAgentSemanticsHost(t *testing.T, v2 bool) (*localChatRuntimeHost, string) {
	t.Helper()
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(manager.Stop)
	rootSession, err := manager.Create(context.Background(), userID)
	require.NoError(t, err)
	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = teamStore.Close() })
	llmRuntime := runtimellm.NewLLMRuntime(&runtimellm.RuntimeConfig{})
	host := newLocalOrchestrationTestHost(t, manager, userID, llmRuntime, teamStore)
	host.BaseSession = &ChatSession{
		RuntimeSession: rootSession,
		SessionUserID:  userID,
		SessionManager: manager,
	}
	t.Cleanup(host.SessionHub.StopAll)
	host.supervisionConfig = supervision.Config{MessageSemanticsV2: v2}
	return host, rootSession.ID
}

func markLocalAgentBusy(t *testing.T, host *localChatRuntimeHost, sessionID string) {
	t.Helper()
	actor, err := host.SessionHub.GetOrCreate(sessionID)
	require.NoError(t, err)
	require.NoError(t, actor.UpdateStateForTest(context.Background(), func(state *runtimechat.RuntimeState) error {
		state.Status = runtimechat.SessionRunning
		state.UpdatedAt = time.Now().UTC()
		return nil
	}))
}

// Isolate trywake from actual recipient execution. In particular, accepting an
// instruction must neither inspect the runtime nor clear its approval/turn/lease.
func newLocalQueuedSemanticsFixture(t *testing.T, v2 bool, status runtimechat.SessionStatus) *mailboxSignalFixture {
	t.Helper()
	f := newMailboxSignalFixture(t)
	ctx := mailboxSignalContext()
	f.registry.Host.supervisionConfig = supervision.Config{MessageSemanticsV2: v2}
	before := &runtimechat.RuntimeState{
		SessionID: mailboxSignalChild, Status: status, CurrentTurnID: "owned-turn",
		CurrentEpisodeID: "owned-episode", UpdatedAt: time.Now().UTC().Add(-time.Minute),
	}
	if status == runtimechat.SessionWaitingApproval {
		before.PendingApproval = &runtimechat.ApprovalRequest{ID: "apr-cli-1", Reason: "recipient-owned approval"}
	}
	require.NoError(t, f.events.SaveState(ctx, before))
	lease, err := f.events.AcquireLease(ctx, runtimechat.LeaseRequest{
		SessionID: mailboxSignalChild, OwnerID: "recipient-owner", TTL: time.Minute,
	})
	require.NoError(t, err)
	store := newTestSubagentBatchStore(t)
	f.registry.Host.SubagentBatches = store
	_, err = store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "semantics-batch", RootScopeID: mailboxSignalParent, ParentSessionID: mailboxSignalParent,
		Status: subagentbatch.BatchRunning, TaskCount: 1, RunningCount: 1,
	}, []subagentbatch.SubagentTaskRecord{{TaskID: "semantics-task", ChildSessionID: mailboxSignalChild, Status: subagentbatch.TaskRunning}})
	require.NoError(t, err)
	batch, err := store.GetBatch(ctx, "semantics-batch")
	require.NoError(t, err)
	tasks, err := store.ListTasks(ctx, "semantics-batch")
	require.NoError(t, err)
	child, err := f.sessions.Load(ctx, mailboxSignalChild)
	require.NoError(t, err)
	t.Cleanup(func() {
		after, err := f.events.LoadState(ctx, mailboxSignalChild)
		require.NoError(t, err)
		require.Equal(t, before, after)
		afterLease, err := f.events.GetLease(ctx, mailboxSignalChild)
		require.NoError(t, err)
		require.Equal(t, lease, afterLease)
		afterBatch, err := store.GetBatch(ctx, "semantics-batch")
		require.NoError(t, err)
		require.Equal(t, batch, afterBatch)
		afterTasks, err := store.ListTasks(ctx, "semantics-batch")
		require.NoError(t, err)
		require.Equal(t, tasks, afterTasks)
		afterChild, err := f.sessions.Load(ctx, mailboxSignalChild)
		require.NoError(t, err)
		require.Equal(t, child, afterChild)
		f.assertNoControllerStateAccess(t)
	})
	return f
}

func requireLocalQueuedMailbox(t *testing.T, f *mailboxSignalFixture, bodies []string, triggers []bool) {
	t.Helper()
	messages, err := f.events.ListAgentControlMailbox(mailboxSignalContext(), mailboxSignalChild, 0, 128)
	require.NoError(t, err)
	require.Len(t, messages, len(bodies))
	require.Equal(t, len(bodies), f.wakes, "every durable instruction must attempt inbox routing")
	for i, mail := range messages {
		require.NotEmpty(t, mail.ID)
		require.Equal(t, mailboxSignalParent, mail.FromAgent)
		require.Equal(t, mailboxSignalChild, mail.ToAgent)
		require.Equal(t, bodies[i], mail.Body)
		require.Equal(t, mailboxSignalParent, mail.Metadata["from_session_id"])
		require.Equal(t, mailboxSignalChild, mail.Metadata["target_session_id"])
		require.Equal(t, "origin-turn", mail.Metadata["origin_turn_id"])
		require.Equal(t, "origin-episode", mail.Metadata["origin_episode_id"])
		require.Equal(t, triggers[i], mail.Metadata["trigger_turn"])
		kind, messageType, action := toolbroker.AgentMailboxMessageKind, toolbroker.AgentMailboxMessageType, toolbroker.AgentMailboxMessageAction
		if triggers[i] {
			kind, messageType, action = toolbroker.AgentMailboxFollowupKind, toolbroker.AgentMailboxFollowupMessageType, toolbroker.AgentMailboxFollowupAction
		}
		require.Equal(t, kind, mail.Kind)
		require.Equal(t, messageType, mail.Metadata["message_type"])
		require.Equal(t, action, mail.Metadata["control_action"])
		require.Equal(t, runtimechat.MailboxDeliveryStatusQueued, mail.Metadata["mailbox_delivery_status"])
	}
}

func TestLocalActorRegistryV2SendInputBusyQueuesInsteadOfError(t *testing.T) {
	f := newLocalQueuedSemanticsFixture(t, true, runtimechat.SessionRunning)
	ctx := mailboxSignalContext()
	result, err := f.registry.SendInput(ctx, toolbroker.SendAgentInputArgs{
		ID:      mailboxSignalChild,
		Message: "queued cli input",
	})
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, result, "")
	require.Equal(t, mailboxSignalChild, result.SessionID)
	require.Contains(t, result.NextAction, "mailbox_wake_pending")
	requireLocalQueuedMailbox(t, f, []string{"queued cli input"}, []bool{true})

	// Delivery audit belongs to the initiating parent; child events contain
	// only the durable instruction, not a claim about child execution.
	events, err := f.events.ListEvents(ctx, mailboxSignalParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	audit := events[0]
	require.Equal(t, runtimechat.EventMailboxDelivery, audit.Type)
	require.Equal(t, runtimechat.MailboxDeliveryStatusQueued, audit.Payload["mailbox_delivery_status"])
	require.Equal(t, toolbroker.ToolSubagentInput, audit.Payload["tool"])
	require.Equal(t, mailboxSignalChild, audit.Payload["target_session_id"])
	childEvents, err := f.events.ListEvents(ctx, mailboxSignalChild, 0, 10)
	require.NoError(t, err)
	require.Len(t, childEvents, 1)
	require.Equal(t, runtimechat.EventMailboxReceived, childEvents[0].Type)
	for _, event := range childEvents {
		require.NotEqual(t, runtimechat.EventMailboxDelivery, event.Type)
	}
}

func TestLocalActorRegistryV2SendInputApprovalWaitQueuesWithoutInspection(t *testing.T) {
	f := newLocalQueuedSemanticsFixture(t, true, runtimechat.SessionWaitingApproval)
	result, err := f.registry.SendInput(mailboxSignalContext(), toolbroker.SendAgentInputArgs{
		ID:      mailboxSignalChild,
		Message: "steer while blocked on approval",
	})
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, result, "")
	require.NotContains(t, result.NextAction, "approval_first")
	require.NotContains(t, result.NextAction, "apr-cli-1", "a transport receipt must not inspect pending approval")
	require.False(t, result.PendingApproval)
	require.Empty(t, result.PendingApprovalID)
	requireLocalQueuedMailbox(t, f, []string{"steer while blocked on approval"}, []bool{true})
}

func TestLocalActorRegistryWaitEndsOnCallerSteerInterrupt(t *testing.T) {
	host, rootSessionID := newLocalAgentSemanticsHost(t, true)
	registry := host.ActorRegistry
	_, err := registry.Spawn(context.Background(), rootSessionID, toolbroker.SpawnAgentArgs{ID: "cli-steer-wait-child"})
	require.NoError(t, err)
	markLocalAgentBusy(t, host, "cli-steer-wait-child")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resultCh := make(chan *toolbroker.AgentWaitResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, waitErr := registry.Wait(ctx, toolbroker.WaitAgentArgs{ID: "cli-steer-wait-child", TimeoutMs: 30000})
		if waitErr != nil {
			errCh <- waitErr
			return
		}
		resultCh <- result
	}()

	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case waitErr := <-errCh:
		t.Fatalf("AC-P2-7e: steer 打断后等待段应返回可读结果而不是硬失败: %v", waitErr)
	case result := <-resultCh:
		require.NotNil(t, result)
		assert.True(t, result.Interrupted, "AC-P2-7e: 调用方被 steer/打断 ⇒ 等待段立即结束")
		assert.False(t, result.TimedOut, "被打断的等待不得谎报为观测窗口超时")
		assert.True(t, result.ExecutionContinues, "子代理继续运行，不被取消")
		assert.Contains(t, result.NextAction, "steer_pending")
	case <-time.After(10 * time.Second):
		t.Fatal("AC-P2-7e: steer 打断后等待段必须立即返回")
	}
}

func TestLocalActorRegistryWaitEndsOnQueuedUserInput(t *testing.T) {
	host, rootSessionID := newLocalAgentSemanticsHost(t, true)
	ctx := context.Background()
	registry := host.ActorRegistry
	_, err := registry.Spawn(ctx, rootSessionID, toolbroker.SpawnAgentArgs{ID: "cli-steer-queue-child"})
	require.NoError(t, err)
	markLocalAgentBusy(t, host, "cli-steer-queue-child")
	host.BaseSession.InputQueue = newChatInputQueue(nil)
	host.BaseSession.InputQueue.routeLine(chatQueuedInput{Text: "steer while waiting", Source: "test"})

	result, err := registry.Wait(ctx, toolbroker.WaitAgentArgs{ID: "cli-steer-queue-child", TimeoutMs: 30000})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Interrupted, "AC-P2-7e: 用户新输入（steer）必须立即结束等待段")
	assert.False(t, result.TimedOut, "被 steer 结束的等待不得谎报为观测窗口超时")
	assert.Contains(t, result.NextAction, "steer_pending")
}

func TestLocalActorRegistryV1SendInputBusyQueuesWithoutLegacyStateAccess(t *testing.T) {
	f := newLocalQueuedSemanticsFixture(t, false, runtimechat.SessionRunning)
	ctx := mailboxSignalContext()
	result, err := f.registry.SendInput(ctx, toolbroker.SendAgentInputArgs{
		ID:      mailboxSignalChild,
		Message: "queued with v2 disabled",
	})
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, result, "")
	requireLocalQueuedMailbox(t, f, []string{"queued with v2 disabled"}, []bool{true})
	events, err := f.events.ListEvents(ctx, mailboxSignalParent, 0, 10)
	require.NoError(t, err)
	require.Empty(t, events, "disabling v2 changes the optional parent audit, not durable acceptance")
}

func TestLocalActorRegistryV2TerminalTargetQueuesForRecipientWithoutRevival(t *testing.T) {
	// A genuinely terminal recipient, not a close-request receipt pretending
	// that the child has already closed. Only its runtime may reject/accept work.
	f := newLocalQueuedSemanticsFixture(t, true, runtimechat.SessionStopped)
	ctx := mailboxSignalContext()
	sent, err := f.registry.SendMessage(ctx, mailboxSignalParent, toolbroker.AgentMessageArgs{
		Target:  mailboxSignalChild,
		Message: "late message",
	})
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, sent.Status, "")
	followup, err := f.registry.FollowupTask(ctx, mailboxSignalParent, toolbroker.AgentMessageArgs{
		Target:  mailboxSignalChild,
		Message: "late followup",
	})
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, followup.Status, "")
	input, err := f.registry.SendInput(ctx, toolbroker.SendAgentInputArgs{
		ID:      mailboxSignalChild,
		Message: "late input",
	})
	require.NoError(t, err)
	requireMailboxSignalReceipt(t, input, "")
	requireLocalQueuedMailbox(t, f, []string{"late message", "late followup", "late input"}, []bool{false, true, true})

	events, err := f.events.ListEvents(ctx, mailboxSignalParent, 0, 20)
	require.NoError(t, err)
	require.Len(t, events, 3)
	for i, tool := range []string{toolbroker.ToolSubagentSend, toolbroker.ToolSubagentFollowup, toolbroker.ToolSubagentInput} {
		require.Equal(t, runtimechat.EventMailboxDelivery, events[i].Type)
		require.Equal(t, tool, events[i].Payload["tool"])
		require.Equal(t, mailboxSignalChild, events[i].Payload["target_session_id"])
		require.Equal(t, runtimechat.MailboxDeliveryStatusQueued, events[i].Payload["mailbox_delivery_status"])
	}
}

func TestLocalActorRegistryV2FollowupBusyReportsQueued(t *testing.T) {
	f := newLocalQueuedSemanticsFixture(t, true, runtimechat.SessionRunning)
	result, err := f.registry.FollowupTask(mailboxSignalContext(), mailboxSignalParent, toolbroker.AgentMessageArgs{
		Target:  mailboxSignalChild,
		Message: "queued cli followup",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Delivered)
	assert.True(t, result.Queued)
	assert.False(t, result.Triggered)
	require.Equal(t, mailboxSignalChild, result.TargetSessionID)
	requireMailboxSignalReceipt(t, result.Status, "")
	requireLocalQueuedMailbox(t, f, []string{"queued cli followup"}, []bool{true})
}
