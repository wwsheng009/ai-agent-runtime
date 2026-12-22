package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	chat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// TestSessionAgentControllerListMergesBatchLedgerRows 锁定 2026-10-14 缺口：
// HTTP 宿主的 subagent_list 必须与本地宿主同口径，把 subagent_spawn_batch 的批任务
// 账本行并入列表（运行中恒可见；终态遵循 include_closed；未绑定任务以 task id
// 兜底可见），否则批量派发场景下列表恒为空、与 subagent_spawn 的列表行为不一致。
func TestSessionAgentControllerListMergesBatchLedgerRows(t *testing.T) {
	ctx := context.Background()
	const parentSessionID = "api-list-batch-parent"
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")
	handler.SetSessionManager(chat.NewSessionManager(chat.NewInMemoryStorage(), nil))
	handler.SetSubagentBatchStore(newAPISupervisionBatchStore(t))
	controller := &sessionAgentController{handler: handler}

	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		RootScopeID:     parentSessionID,
		ParentSessionID: parentSessionID,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       3,
		RunningCount:    1,
		HeartbeatAt:     now,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	created, err := handler.getSubagentBatchStore().CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{
		{
			TaskID:         "verify-wechat-media-protocol",
			BatchID:        batch.BatchID,
			OrderIndex:     1,
			UpdatedAt:      now,
			Version:        1,
			ChildSessionID: "subagent_verify-wechat-media-protocol_10eb",
			Status:         subagentbatch.TaskRunning,
			TaskType:       "verify",
			TaskSubject:    "核对媒体协议",
		},
		{
			TaskID:         "done-task",
			BatchID:        batch.BatchID,
			OrderIndex:     2,
			UpdatedAt:      now,
			Version:        1,
			ChildSessionID: "subagent_done-task_cafe",
			Status:         subagentbatch.TaskSucceeded,
			TaskType:       "explore",
			TaskSubject:    "done",
		},
		{
			// 派发前失败的任务没有 child session：默认（不含终态）不可见，
			// include_closed=true 时必须以 task id 兜底可见（失败观测）。
			TaskID:     "pre-dispatch-failed",
			BatchID:    batch.BatchID,
			OrderIndex: 3,
			UpdatedAt:  now,
			Version:    1,
			Status:     subagentbatch.TaskFailed,
			ErrorClass: "policy",
			ErrorCode:  "single_writer",
			TaskType:   "implement",
		},
	})
	require.NoError(t, err)
	require.True(t, created)

	// 默认口径：只列运行中的账本行，终态行不出现（与注册表来源的 closed 过滤同口径）。
	list, err := controller.List(ctx, parentSessionID, toolbroker.ListAgentsArgs{})
	require.NoError(t, err)
	require.Equal(t, 1, list.Count)
	require.Equal(t, "subagent_verify-wechat-media-protocol_10eb", list.Agents[0].SessionID)
	require.Equal(t, string(chat.SessionRunning), list.Agents[0].Status)
	require.Equal(t, "subagent", list.Agents[0].AgentType)
	require.Equal(t, parentSessionID, list.Agents[0].ParentSessionID)
	require.Equal(t, "verify-wechat-media-protocol", list.Agents[0].CurrentTaskID)
	require.Equal(t, string(subagentbatch.TaskRunning), list.Agents[0].CurrentTaskStatus)
	require.Equal(t, batch.BatchID, list.Agents[0].BatchID)
	require.NotNil(t, list.Agents[0].Messageable)
	require.False(t, *list.Agents[0].Messageable)

	// include_closed=true：终态行补齐；未绑定的失败任务以 task id 兜底可见。
	list, err = controller.List(ctx, parentSessionID, toolbroker.ListAgentsArgs{IncludeClosed: true})
	require.NoError(t, err)
	require.Equal(t, 3, list.Count)
	byID := map[string]toolbroker.AgentStatusResult{}
	for _, agent := range list.Agents {
		byID[agent.SessionID] = agent
	}
	require.Equal(t, string(chat.SessionIdle), byID["subagent_done-task_cafe"].Status)
	require.Equal(t, "pre-dispatch-failed", byID["pre-dispatch-failed"].SessionID)
	require.Equal(t, string(chat.SessionStopped), byID["pre-dispatch-failed"].Status)
	require.Contains(t, byID["pre-dispatch-failed"].Error, "single_writer")
	require.Equal(t, batch.BatchID, byID["pre-dispatch-failed"].BatchID)
	require.NotNil(t, byID["pre-dispatch-failed"].Messageable)
	require.False(t, *byID["pre-dispatch-failed"].Messageable)

	// path_prefix 收窄到子树时账本行不参与过滤命中（无 agent 路径，不合成）。
	list, err = controller.List(ctx, parentSessionID, toolbroker.ListAgentsArgs{PathPrefix: "/root/subagent_verify-wechat-media-protocol_10eb"})
	require.NoError(t, err)
	require.Equal(t, 0, list.Count)
}

// TestSessionAgentControllerRejectsMessagingBatchTaskTargets 锁定 2026-10-14
// 批任务子会话尚未物化时，subagent_send / subagent_followup / subagent_input
// 必须给出可行动拒绝（而非为 followup/input 起一次重复运行、或为它建会话行）。
// 真实会话物化后则由统一会话路径放行（见 executor 集成测试）。
// 未绑定子会话的 target、未绑定终态 task id 与原始 batch id 都必须命中拒绝。
func TestSessionAgentControllerRejectsMessagingBatchTaskTargets(t *testing.T) {
	ctx := context.Background()
	const parentSessionID = "api-msg-batch-parent"
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	handler.SetSessionManager(sessionManager)
	handler.SetSubagentBatchStore(newAPISupervisionBatchStore(t))
	controller := &sessionAgentController{handler: handler}

	const childSessionID = "subagent_guard-child_abc"
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		RootScopeID:     parentSessionID,
		ParentSessionID: parentSessionID,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       2,
		RunningCount:    1,
		HeartbeatAt:     now,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	created, err := handler.getSubagentBatchStore().CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{
		{
			TaskID:         "guard-task",
			BatchID:        batch.BatchID,
			OrderIndex:     1,
			UpdatedAt:      now,
			Version:        1,
			ChildSessionID: childSessionID,
			Status:         subagentbatch.TaskRunning,
		},
		{
			TaskID:     "failed-unbound",
			BatchID:    batch.BatchID,
			OrderIndex: 2,
			UpdatedAt:  now,
			Version:    1,
			Status:     subagentbatch.TaskFailed,
			ErrorClass: "policy",
			ErrorCode:  "single_writer",
		},
	})
	require.NoError(t, err)
	require.True(t, created)

	msgCtx := toolctx.WithSessionID(ctx, parentSessionID)
	for _, target := range []string{childSessionID, "guard-task", "failed-unbound"} {
		_, sendErr := controller.SendMessage(msgCtx, parentSessionID, toolbroker.AgentMessageArgs{Target: target, Message: "steer"})
		require.ErrorIs(t, sendErr, toolbroker.ErrAgentBatchTaskNotMessageable, "target %q", target)
		require.Contains(t, sendErr.Error(), "next_action=wait")
	}
	_, batchSendErr := controller.SendMessage(msgCtx, parentSessionID, toolbroker.AgentMessageArgs{Target: batch.BatchID, Message: "steer"})
	require.ErrorIs(t, batchSendErr, toolbroker.ErrAgentBatchIDNotSession)
	require.Contains(t, batchSendErr.Error(), "use_task_or_child_id")
	_, followupErr := controller.FollowupTask(msgCtx, parentSessionID, toolbroker.AgentMessageArgs{Target: childSessionID, Message: "go"})
	require.ErrorIs(t, followupErr, toolbroker.ErrAgentBatchTaskNotMessageable)
	_, inputErr := controller.SendInput(msgCtx, toolbroker.SendAgentInputArgs{ID: childSessionID, Message: "steer"})
	require.ErrorIs(t, inputErr, toolbroker.ErrAgentBatchTaskNotMessageable)
	_, batchInputErr := controller.SendInput(msgCtx, toolbroker.SendAgentInputArgs{ID: batch.BatchID, Message: "steer"})
	require.ErrorIs(t, batchInputErr, toolbroker.ErrAgentBatchIDNotSession)

	// Session-only tools must reject batch workers before actor/session creation.
	for _, target := range []string{childSessionID, "failed-unbound"} {
		_, resumeErr := controller.Resume(msgCtx, target)
		require.ErrorIs(t, resumeErr, toolbroker.ErrAgentBatchTaskNotMessageable, "resume target %q", target)
		_, approvalErr := controller.ResolveApproval(msgCtx, toolbroker.ResolveAgentApprovalArgs{ID: target, RequestID: "req-1", Allow: true})
		require.ErrorIs(t, approvalErr, toolbroker.ErrAgentBatchTaskNotMessageable, "approve target %q", target)
		require.ErrorIs(t, controller.AnswerQuestion(msgCtx, target, "q-1", "yes"), toolbroker.ErrAgentBatchTaskNotMessageable, "answer target %q", target)
		_, applyErr := controller.ApplyWorktree(msgCtx, toolbroker.ApplyAgentWorktreeArgs{ID: target})
		require.ErrorIs(t, applyErr, toolbroker.ErrAgentBatchTaskNotMessageable, "apply target %q", target)
		_, discardErr := controller.DiscardWorktree(msgCtx, toolbroker.DiscardAgentWorktreeArgs{ID: target})
		require.ErrorIs(t, discardErr, toolbroker.ErrAgentBatchTaskNotMessageable, "discard target %q", target)
	}
	_, eventsErr := controller.ReadEvents(msgCtx, toolbroker.ReadAgentEventsArgs{ID: batch.BatchID})
	require.ErrorIs(t, eventsErr, toolbroker.ErrAgentBatchIDNotSession)

	// 拒绝先行：不得为批任务子会话建出会话行。
	for _, id := range []string{childSessionID, "failed-unbound", batch.BatchID} {
		_, loadErr := sessionManager.Get(ctx, id)
		require.ErrorIs(t, loadErr, chat.ErrSessionNotFound, "target %q", id)
	}
}
