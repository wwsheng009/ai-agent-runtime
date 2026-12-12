package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

const apiWaitLedgerTestSession = "api-wait-ledger-parent"

// newAPIWaitLedgerFixture 组装 subagent_wait 账本视图的最小 API 宿主：真实 batch store
// 上的 §6.12 挂起记录 + 指向该 turn 的运行态派生缓存（RuntimeState.SuspendedTurnID）。
// 账本读数必须来自宿主自己的控制面，所以夹具用真 store 而不是打桩。
func newAPIWaitLedgerFixture(t *testing.T, batchStatus subagentbatch.BatchStatus, suspendedTurnID string, tasks ...subagentbatch.SubagentTaskRecord) (*sessionAgentController, string) {
	t.Helper()
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")
	handler.SetSubagentBatchStore(newAPISupervisionBatchStore(t))
	handler.sessionRuntimeStore = chat.NewInMemoryRuntimeStore(16)
	handler.sessionRuntimeStoreKey = agentRuntimeMemoryStoreKey

	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		RootScopeID:     apiWaitLedgerTestSession,
		ParentSessionID: apiWaitLedgerTestSession,
		ParentTurnID:    suspendedTurnID,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          batchStatus,
		TaskCount:       len(tasks),
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	tasks = append([]subagentbatch.SubagentTaskRecord(nil), tasks...)
	for i := range tasks {
		tasks[i].BatchID = batch.BatchID
	}
	created, err := handler.getSubagentBatchStore().CreateBatch(ctx, batch, tasks)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, handler.getSubagentBatchStore().ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        suspendedTurnID,
		SessionID:     apiWaitLedgerTestSession,
		RootScopeID:   apiWaitLedgerTestSession,
		ObligationIDs: []string{batch.BatchID},
		ParkedAt:      now,
	}))
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID:       apiWaitLedgerTestSession,
		Status:          chat.SessionIdle,
		SuspendedTurnID: suspendedTurnID,
	}))
	return &sessionAgentController{handler: handler}, batch.BatchID
}

// API 与 CLI 一致：空终态批次不空等，但没有结果正文就不能证明结果消费。
func TestSessionAgentControllerWaitInspectsEmptyTerminalLedger(t *testing.T) {
	controller, batchID := newAPIWaitLedgerFixture(t, subagentbatch.BatchCompleted, "turn-parked")
	ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)

	startedAt := time.Now()
	result, err := controller.Wait(ctx, toolbroker.WaitAgentArgs{ID: "api-child", TimeoutMs: 30000})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.TimedOut, "an all-terminal ledger must not report a timeout")
	require.Contains(t, result.NextAction, "inspect:")
	require.Empty(t, result.MaterializedResultCohort())
	require.Nil(t, result.MaterializedReceipt())
	require.Len(t, result.Obligations, 1)
	require.Equal(t, batchID, result.Obligations[0].ObligationID)
	require.Equal(t, "batch", result.Obligations[0].SubjectKind)
	require.True(t, result.Obligations[0].Terminal)
	require.Equal(t, 1, result.TerminalCount)
	require.Empty(t, result.TerminalDelta, "nothing finished during a wait that never blocked")
	require.Less(t, time.Since(startedAt), 5*time.Second,
		"an all-terminal ledger must return immediately instead of blocking")
}

// TestSessionAgentControllerWaitLedgerKeepsPendingRows 钉住 I1 的拦截方向：还有非终态
// obligation 时账本必须报 pending，且附到结果上也绝不给 finalize。
func TestSessionAgentControllerWaitLedgerKeepsPendingRows(t *testing.T) {
	controller, batchID := newAPIWaitLedgerFixture(t, subagentbatch.BatchRunning, "turn-parked")
	ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)

	obligations, baseline, pending, key := controller.waitLedger(ctx)
	require.True(t, pending)
	require.Equal(t, apiWaitLedgerTestSession+"|turn-parked", key,
		"the wait budget key is session + parked turn id")
	require.Empty(t, baseline, "a running obligation is not part of the terminal baseline")
	require.Len(t, obligations, 1)
	require.Equal(t, batchID, obligations[0].ObligationID)
	require.False(t, obligations[0].Terminal)
	require.Equal(t, string(subagentbatch.BatchRunning), obligations[0].State)

	result := toolbroker.ApplyAgentWaitLedger(&toolbroker.AgentWaitResult{TimedOut: true}, obligations, baseline)
	require.NotEqual(t, "finalize", result.NextAction,
		"pending obligations must never let the parent finalize (I1)")
	require.Equal(t, 0, result.TerminalCount)
}

// TestSessionAgentControllerWaitLedgerFailsOpen 钉住 plan §13.8：任一步判读取不到
// 证据都退化为空账本（旧语义），绝不凭空报账本。
func TestSessionAgentControllerWaitLedgerFailsOpen(t *testing.T) {
	controller, _ := newAPIWaitLedgerFixture(t, subagentbatch.BatchCompleted, "turn-parked")

	// 1) 未注入调用方会话（toolctx 缺失）⇒ 空账本。
	obligations, baseline, pending, key := controller.waitLedger(context.Background())
	require.Empty(t, obligations)
	require.Empty(t, baseline)
	require.False(t, pending)
	require.Empty(t, key, "an unreadable ledger must leave the wait budget disarmed")

	ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)

	// 2) 运行态派生缓存里没有挂起 turn ⇒ 空账本。
	require.NoError(t, controller.handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID: apiWaitLedgerTestSession,
		Status:    chat.SessionIdle,
	}))
	obligations, baseline, pending, key = controller.waitLedger(ctx)
	require.Empty(t, obligations)
	require.Empty(t, baseline)
	require.False(t, pending)
	require.Empty(t, key)

	// 3) 宿主没有可读的 batch 控制面 ⇒ 空账本（只读探测不得触发懒加载建库）。
	controller.handler.SetSubagentBatchStore(nil)
	require.NoError(t, controller.handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID:       apiWaitLedgerTestSession,
		Status:          chat.SessionIdle,
		SuspendedTurnID: "turn-parked",
	}))
	require.Nil(t, controller.handler.peekSubagentBatchStore())
	obligations, baseline, pending, key = controller.waitLedger(ctx)
	require.Empty(t, obligations)
	require.Empty(t, baseline)
	require.False(t, pending)
	require.Empty(t, key)
}

// TestPeekSubagentBatchStoreDoesNotLazyCreate 钉住只读探测与惰性访问器的分工：账本
// 判读走 peek（不建库），宿主自己的批量路径仍走 get（首次调用建默认库）。
func TestPeekSubagentBatchStoreDoesNotLazyCreate(t *testing.T) {
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	require.Nil(t, handler.peekSubagentBatchStore(), "the read path must not create a store")
	require.NotNil(t, handler.getSubagentBatchStore())
	require.NotNil(t, handler.peekSubagentBatchStore())
}

// TestSessionAgentControllerWaitBudgetStopsActiveWindows 钉住 API 宿主的同一判据：
// 预算耗尽后 subagent_wait 不再打开观测窗口，立即返回 next_action=suspend 且账本视图
// 完整（供模型巡检/收尾决策）。
func TestSessionAgentControllerWaitBudgetStopsActiveWindows(t *testing.T) {
	controller, batchID := newAPIWaitLedgerFixture(t, subagentbatch.BatchRunning, "turn-parked")
	ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)

	key := apiWaitLedgerTestSession + "|turn-parked"
	limit := controller.agentsConfig().MaxConsecutiveWaitWithoutProgress
	require.Equal(t, agentcontrol.DefaultMaxConsecutiveWaitWithoutProgress, limit,
		"the fixture runs on the shared defaults")
	// Spend the whole budget without pinning a specific default value: the
	// exhaustion contract is "limit consecutive no-progress waits", not "2".
	var exhausted bool
	for i := 0; i < limit; i++ {
		_, exhausted = controller.handler.waitBudget.Observe(key, false, limit)
	}
	if !exhausted {
		t.Fatalf("pre-spending %d no-progress waits must exhaust the budget (limit=%d)", limit, limit)
	}

	startedAt := time.Now()
	result, err := controller.Wait(ctx, toolbroker.WaitAgentArgs{ID: "api-child", TimeoutMs: 30000})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.WaitBudgetExhausted)
	require.False(t, result.TimedOut, "no observation window was opened, so nothing timed out")
	require.Contains(t, result.NextAction, "suspend:")
	require.Len(t, result.Obligations, 1)
	require.Equal(t, batchID, result.Obligations[0].ObligationID)
	require.Less(t, time.Since(startedAt), time.Second,
		"an exhausted wait budget must return immediately instead of blocking")
}

// TestSessionAgentControllerWaitCreditsProgressCompletedDuringWait 与 CLI 宿主同口径：
// 预读快照里仍是 running 的 obligation 在本等待段内完成时，段末复读必须把它记为
// terminal_delta 的进展并清零预算，而不是记一次"无进展"。
func TestSessionAgentControllerWaitCreditsProgressCompletedDuringWait(t *testing.T) {
	controller, batchID := newAPIWaitLedgerFixture(t, subagentbatch.BatchRunning, "turn-parked",
		subagentbatch.SubagentTaskRecord{TaskID: "result", Status: subagentbatch.TaskRunning})
	require.NoError(t, controller.handler.getSubagentBatchStore().RecordTaskResult(context.Background(), batchID, "result", -1,
		subagentbatch.TaskSucceeded, &subagentbatch.TaskResult{Success: true, Summary: "complete result"}))
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agents.DefaultWaitTimeoutMs = 80
	cfg.Agents.MinWaitTimeoutMs = 40
	cfg.Agents.MaxWaitTimeoutMs = 120
	cfg.Agents.MaxConsecutiveWaitWithoutProgress = 1
	controller.handler.SetRuntimeConfig(cfg, "")
	ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)

	go func() {
		time.Sleep(30 * time.Millisecond)
		store := controller.handler.peekSubagentBatchStore()
		if store == nil {
			return
		}
		current, err := store.GetBatch(context.Background(), batchID)
		if err != nil || current == nil {
			return
		}
		_, _ = store.UpdateBatch(context.Background(), batchID, current.Version, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
	}()

	result, err := controller.Wait(ctx, toolbroker.WaitAgentArgs{
		// The API mailbox wait observes an explicit mailbox; use the caller's own
		// (the ledger is keyed by the caller session, not by the waited target).
		SessionID:   apiWaitLedgerTestSession,
		MailboxOnly: true,
		TimeoutMs:   80,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.WaitBudgetExhausted,
		"progress completed during the wait must not be billed as a no-progress window")
	require.Contains(t, result.TerminalDelta, batchID,
		"terminal_delta must report the obligation that finished during this wait segment")
	require.Equal(t, toolbroker.ContinueParentWorkNextAction, result.NextAction)
	require.Equal(t, []string{batchID}, result.MaterializedResultCohort())
	require.True(t, result.Obligations[0].Terminal)
}

// TestSessionAgentControllerWaitBudgetSharedWithTeamWait 与 CLI 宿主同口径：
// team_wait 的 broker 直连路径通过 WaitSegmentBudget 读写同一把预算键/计数器。
func TestSessionAgentControllerWaitBudgetSharedWithTeamWait(t *testing.T) {
	controller, _ := newAPIWaitLedgerFixture(t, subagentbatch.BatchRunning, "turn-parked")
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agents.MaxConsecutiveWaitWithoutProgress = 2
	controller.handler.SetRuntimeConfig(cfg, "")
	ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)

	consecutive, limit, active, exhausted := controller.BudgetVerdict(ctx)
	require.True(t, active, "a parked turn owns a wait budget key before any wait")
	require.Equal(t, 2, limit)
	require.Equal(t, 0, consecutive)
	require.False(t, exhausted)

	controller.handler.waitBudget.Observe(apiWaitLedgerTestSession+"|turn-parked", false, limit)
	consecutive, _, _, exhausted = controller.BudgetVerdict(ctx)
	require.Equal(t, 1, consecutive)
	require.False(t, exhausted)

	consecutive, _, active, exhausted = controller.ObserveWaitSegment(ctx, false)
	require.True(t, active)
	require.Equal(t, 2, consecutive)
	require.True(t, exhausted, "both wait tools draw from one consecutive no-progress counter")

	_, _, _, exhausted = controller.ObserveWaitSegment(ctx, true)
	require.False(t, exhausted)
	consecutive, _, _, exhausted = controller.BudgetVerdict(ctx)
	require.Equal(t, 0, consecutive)
	require.False(t, exhausted)
}

// TestSessionAgentControllerWaitBudgetKeyWithoutBatchSuspension 钉住 team-only
// 挂起：batch 账本为空（subagent_wait fail-open 旧语义），team_wait 仍拿到预算键。
func TestSessionAgentControllerWaitBudgetKeyWithoutBatchSuspension(t *testing.T) {
	controller, _ := newAPIWaitLedgerFixture(t, subagentbatch.BatchRunning, "turn-parked")
	ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)
	require.NoError(t, controller.handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID:       apiWaitLedgerTestSession,
		Status:          chat.SessionIdle,
		SuspendedTurnID: "turn-team-only",
	}))

	_, _, _, ledgerKey := controller.waitLedger(ctx)
	require.Empty(t, ledgerKey, "without a batch suspension row the subagent_wait ledger stays empty")

	key, _ := controller.waitBudgetKey(ctx)
	require.Equal(t, apiWaitLedgerTestSession+"|turn-team-only", key)
	_, _, active, _ := controller.BudgetVerdict(ctx)
	require.True(t, active, "a turn parked on team obligations still owns a wait budget")
}
