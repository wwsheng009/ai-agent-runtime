package commands

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

const localWaitLedgerTestSession = "parent-session"

// newLocalWaitLedgerHost 组装 subagent_wait 账本视图的最小宿主：真实 batch store 上的
// §6.12 挂起记录 + 指向该 turn 的派生缓存（RuntimeState.SuspendedTurnID）+ mailbox
// 等待所需的 EventStore。账本读数必须来自 durable 控制面，所以夹具用真 store。
func newLocalWaitLedgerHost(t *testing.T, batchStatus subagentbatch.BatchStatus, suspendedTurnID string, tasks ...subagentbatch.SubagentTaskRecord) (*localChatRuntimeHost, string) {
	t.Helper()
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	host.BaseSession = &ChatSession{RuntimeSession: &runtimechat.Session{ID: localWaitLedgerTestSession}}
	host.SubagentBatches = newTestSubagentBatchStore(t)
	host.RuntimeStore = runtimechat.NewInMemoryRuntimeStore(16)
	host.EventStore = runtimechat.NewInMemoryRuntimeStore(16)

	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		RootScopeID:     localWaitLedgerTestSession,
		ParentSessionID: localWaitLedgerTestSession,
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
	created, err := host.SubagentBatches.CreateBatch(ctx, batch, tasks)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        suspendedTurnID,
		SessionID:     localWaitLedgerTestSession,
		RootScopeID:   localWaitLedgerTestSession,
		ObligationIDs: []string{batch.BatchID},
		ParkedAt:      now,
	}))
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID:       localWaitLedgerTestSession,
		Status:          runtimechat.SessionIdle,
		SuspendedTurnID: suspendedTurnID,
	}))
	return host, batch.BatchID
}

// applyFastAgentWaitWindows 把宿主的 subagent_wait 观测窗口压到测试尺度：默认
// 边界是 [10s, 120s]（agentcontrol.MinWaitTimeoutMs），毫秒级 TimeoutMs 会被
// 钳到 10 秒——单个用例白等 10 秒，时序意图（窗口是否真的开合）也被掩盖。
// 需要更细的窗口（如 [30ms, 60ms]）时，在用例内直接覆写字段。
func applyFastAgentWaitWindows(host *localChatRuntimeHost) {
	if host == nil {
		return
	}
	host.RuntimeConfig = &runtimecfg.RuntimeConfig{Agents: runtimecfg.AgentsConfig{
		DefaultWaitTimeoutMs: 50,
		MinWaitTimeoutMs:     20,
		MaxWaitTimeoutMs:     2000,
	}}
}

// 终态空批次也应立即返回，但没有结果正文就不能签发消费凭据或建议完成。
func TestWaitAgentReturnsInspectWithoutBlockingOnEmptyTerminalLedger(t *testing.T) {
	host, batchID := newLocalWaitLedgerHost(t, subagentbatch.BatchCompleted, "turn-parked")
	registry := newLocalActorRegistry(host)

	startedAt := time.Now()
	result, err := registry.Wait(context.Background(), toolbroker.WaitAgentArgs{MailboxOnly: true, TimeoutMs: 30000})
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

// TestLocalAgentSnapshotFallsBackToBatchTaskRow 钉住 2026-09-26 真机 E2E 缺口：
// 子代理会话（subagent_<task>_<uuid>）**不落 SessionStore**——身份与结果只在批任务
// 账本行上。subagent_wait(task_id) 解析出该子会话 id 后若只看会话库，永远是
// missing/exists=false（父代理拿不到状态与输出）；必须回退到账本行投影，且终态
// 任务要落在 wait 的就绪集合里。
func TestLocalAgentSnapshotFallsBackToBatchTaskRow(t *testing.T) {
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	host.BaseSession = &ChatSession{RuntimeSession: &runtimechat.Session{ID: localWaitLedgerTestSession}}
	host.SubagentBatches = newTestSubagentBatchStore(t)
	host.RuntimeStore = runtimechat.NewInMemoryRuntimeStore(16)
	host.EventStore = runtimechat.NewInMemoryRuntimeStore(16)
	host.SessionStore = runtimechat.NewInMemoryStorage()
	registry := newLocalActorRegistry(host)

	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		RootScopeID:     localWaitLedgerTestSession,
		ParentSessionID: localWaitLedgerTestSession,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	childSessionID := "subagent_t1_0123456789abcdef"
	created, err := host.SubagentBatches.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{
		{
			TaskID:         "t1",
			BatchID:        batch.BatchID,
			OrderIndex:     1,
			UpdatedAt:      now,
			ChildSessionID: childSessionID,
			Status:         subagentbatch.TaskSucceeded,
		},
	})
	require.NoError(t, err)
	require.True(t, created)

	result, err := registry.Wait(ctx, toolbroker.WaitAgentArgs{ID: childSessionID, TimeoutMs: 5000})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Agent)
	require.True(t, result.Agent.Exists, "账本行必须被投影成存在的主体，而不是 missing")
	require.Equal(t, string(runtimechat.SessionIdle), result.Agent.Status)
	require.Equal(t, "t1", result.Agent.CurrentTaskID)
	require.Equal(t, string(subagentbatch.TaskSucceeded), result.Agent.CurrentTaskStatus)
	// Output 走 task.ResultSummary（协调器 settle 时落账），本夹具只钉投影主体
	// 与状态；摘要读取路径由账本行字段直通，无需在断言里重复存储行为。
	require.False(t, result.TimedOut)
	require.Equal(t, 1, result.ReadyCount)
	require.Equal(t, []string{childSessionID}, result.ReadyIDs)
}

// TestWaitAgentKeepsPendingLedgerAndNeverFinalizes 钉住 I1 的拦截方向：还有非终态
// obligation 时等待照旧进行（不提前返回），且结果必须带账本、绝不给 finalize。
func TestWaitAgentKeepsPendingLedgerAndNeverFinalizes(t *testing.T) {
	host, batchID := newLocalWaitLedgerHost(t, subagentbatch.BatchRunning, "turn-parked")
	applyFastAgentWaitWindows(host)
	registry := newLocalActorRegistry(host)

	result, err := registry.Wait(context.Background(), toolbroker.WaitAgentArgs{MailboxOnly: true, TimeoutMs: 40})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.TimedOut, "a pending obligation keeps the legacy observation window")
	require.Len(t, result.Obligations, 1)
	require.Equal(t, batchID, result.Obligations[0].ObligationID)
	require.False(t, result.Obligations[0].Terminal)
	require.Equal(t, string(subagentbatch.BatchRunning), result.Obligations[0].State)
	require.NotEqual(t, "finalize", result.NextAction,
		"pending obligations must never let the parent finalize (I1)")
}

// TestWaitAgentWithoutParkedTurnKeepsLegacySemantics 钉住 fail-open：没有挂起 turn
// 时账本为空，等待结果不新增账本字段（plan §13.8：按"未挂起"处理）。
func TestWaitAgentWithoutParkedTurnKeepsLegacySemantics(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	applyFastAgentWaitWindows(host)
	host.BaseSession = &ChatSession{RuntimeSession: &runtimechat.Session{ID: localWaitLedgerTestSession}}
	host.SubagentBatches = newTestSubagentBatchStore(t)
	host.RuntimeStore = runtimechat.NewInMemoryRuntimeStore(16)
	host.EventStore = runtimechat.NewInMemoryRuntimeStore(16)
	registry := newLocalActorRegistry(host)

	result, err := registry.Wait(context.Background(), toolbroker.WaitAgentArgs{MailboxOnly: true, TimeoutMs: 40})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.TimedOut)
	require.Empty(t, result.Obligations)
	require.Equal(t, 0, result.TerminalCount)
}

// TestWaitAgentWaitBudgetEnforcesSuspendAfterNoProgress 钉住 §16.2/§16.3 的新判据：
// 连续 agents.maxConsecutiveWaitWithoutProgress 次无进展等待后，宿主不再打开新的
// 活动等待窗口，立即返回 next_action=suspend（账本视图照旧，I1 继续兜底收尾）。
func TestWaitAgentWaitBudgetEnforcesSuspendAfterNoProgress(t *testing.T) {
	host, batchID := newLocalWaitLedgerHost(t, subagentbatch.BatchRunning, "turn-parked")
	// 用 [30ms, 60ms] 的观测窗口把"等待段"压到测试可承受的尺度；预算仍取默认 2。
	host.RuntimeConfig = &runtimecfg.RuntimeConfig{Agents: runtimecfg.AgentsConfig{
		DefaultWaitTimeoutMs:              30,
		MinWaitTimeoutMs:                  30,
		MaxWaitTimeoutMs:                  60,
		MaxConsecutiveWaitWithoutProgress: 2,
	}}
	registry := newLocalActorRegistry(host)
	ctx := context.Background()

	// 第 1 次无进展等待：正常开窗（超时返回），预算计 1。
	first, err := registry.Wait(ctx, toolbroker.WaitAgentArgs{MailboxOnly: true, TimeoutMs: 30})
	require.NoError(t, err)
	require.False(t, first.WaitBudgetExhausted, "the first no-progress wait still opens a window")
	require.True(t, first.TimedOut)

	// 第 2 次无进展等待：达到上限，结果携带挂起判据（账本不丢）。
	second, err := registry.Wait(ctx, toolbroker.WaitAgentArgs{MailboxOnly: true, TimeoutMs: 30})
	require.NoError(t, err)
	require.True(t, second.WaitBudgetExhausted)
	require.Contains(t, second.NextAction, "suspend:")
	require.Len(t, second.Obligations, 1)
	require.Equal(t, batchID, second.Obligations[0].ObligationID)

	// 第 3 次：预算已耗尽 ⇒ 不再开窗，立即返回且不谎报超时。
	startedAt := time.Now()
	third, err := registry.Wait(ctx, toolbroker.WaitAgentArgs{MailboxOnly: true, TimeoutMs: 30})
	require.NoError(t, err)
	require.True(t, third.WaitBudgetExhausted)
	require.False(t, third.TimedOut, "no observation window was opened, so nothing timed out")
	require.Contains(t, third.NextAction, "suspend:")
	require.Less(t, time.Since(startedAt), 500*time.Millisecond,
		"an exhausted wait budget must return immediately instead of blocking")
}

// TestWaitAgentCreditsProgressCompletedDuringWait 钉住 §16.2 的"进展"口径：
// 预读快照里仍是 running 的 obligation 在本等待段内完成时，段末复读必须把它
// 记为 terminal_delta 的进展并清零预算，而不是记一次"无进展"。
func TestWaitAgentCreditsProgressCompletedDuringWait(t *testing.T) {
	host, batchID := newLocalWaitLedgerHost(t, subagentbatch.BatchRunning, "turn-parked",
		subagentbatch.SubagentTaskRecord{TaskID: "result", Status: subagentbatch.TaskRunning})
	require.NoError(t, host.SubagentBatches.RecordTaskResult(context.Background(), batchID, "result", -1,
		subagentbatch.TaskSucceeded, &subagentbatch.TaskResult{Success: true, Summary: "complete result"}))
	host.RuntimeConfig = &runtimecfg.RuntimeConfig{Agents: runtimecfg.AgentsConfig{
		DefaultWaitTimeoutMs:              80,
		MinWaitTimeoutMs:                  40,
		MaxWaitTimeoutMs:                  120,
		MaxConsecutiveWaitWithoutProgress: 1,
	}}
	registry := newLocalActorRegistry(host)

	// 观测窗口内把 batch 推到终态：只有段末复读才能看到这段进展。
	go func() {
		time.Sleep(30 * time.Millisecond)
		current, err := host.SubagentBatches.GetBatch(context.Background(), batchID)
		if err != nil || current == nil {
			return
		}
		_, _ = host.SubagentBatches.UpdateBatch(context.Background(), batchID, current.Version, func(b *subagentbatch.SubagentBatch) {
			b.Status = subagentbatch.BatchCompleted
		})
	}()

	result, err := registry.Wait(context.Background(), toolbroker.WaitAgentArgs{MailboxOnly: true, TimeoutMs: 80})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.WaitBudgetExhausted,
		"progress completed during the wait must not be billed as a no-progress window")
	require.Contains(t, result.TerminalDelta, batchID,
		"terminal_delta must report the obligation that finished during this wait segment")
	require.Equal(t, toolbroker.ContinueParentWorkNextAction, result.NextAction,
		"the refreshed ledger releases waiting, not the parent's remaining work")
	require.Equal(t, []string{batchID}, result.MaterializedResultCohort())
	require.True(t, result.Obligations[0].Terminal)
}

// TestLocalActorRegistryWaitBudgetSharedWithTeamWait 钉住 plan §16.3"两者共享实现"：
// team_wait 走 broker 直连路径，但预算键/计数器与 subagent_wait 完全同一把（宿主通过
// toolbroker.WaitSegmentBudget 注入），任一等待的进展都会清零同一个计数器。
func TestLocalActorRegistryWaitBudgetSharedWithTeamWait(t *testing.T) {
	host, _ := newLocalWaitLedgerHost(t, subagentbatch.BatchRunning, "turn-parked")
	host.RuntimeConfig = &runtimecfg.RuntimeConfig{Agents: runtimecfg.AgentsConfig{
		MaxConsecutiveWaitWithoutProgress: 2,
	}}
	registry := newLocalActorRegistry(host)
	ctx := context.Background()

	consecutive, limit, active, exhausted := registry.BudgetVerdict(ctx)
	require.True(t, active, "a parked turn owns a wait budget key before any wait")
	require.Equal(t, 2, limit)
	require.Equal(t, 0, consecutive)
	require.False(t, exhausted)

	// subagent_wait 记一次无进展 → 同一计数器对 team_wait 立即可见。
	registry.localWaitBudget.Observe(localWaitLedgerTestSession+"|turn-parked", false, limit)
	consecutive, _, _, exhausted = registry.BudgetVerdict(ctx)
	require.Equal(t, 1, consecutive)
	require.False(t, exhausted)

	// team_wait 再记一次无进展 → 触发耗尽判据（同一预算）。
	consecutive, _, active, exhausted = registry.ObserveWaitSegment(ctx, false)
	require.True(t, active)
	require.Equal(t, 2, consecutive)
	require.True(t, exhausted, "both wait tools draw from one consecutive no-progress counter")

	// 任一等待看到进展即清零。
	_, _, _, exhausted = registry.ObserveWaitSegment(ctx, true)
	require.False(t, exhausted)
	consecutive, _, _, exhausted = registry.BudgetVerdict(ctx)
	require.Equal(t, 0, consecutive)
	require.False(t, exhausted)
}

// TestLocalActorRegistryWaitBudgetKeyWithoutBatchSuspension 钉住 team-only 挂起：
// 挂起 turn 上没有 batch 义务记录时，subagent_wait 账本照旧为空（fail-open 旧语义），
// 但 team_wait 仍必须拿到预算键，否则团队等待永远不会被预算设防。
func TestLocalActorRegistryWaitBudgetKeyWithoutBatchSuspension(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	host.BaseSession = &ChatSession{RuntimeSession: &runtimechat.Session{ID: localWaitLedgerTestSession}}
	host.SubagentBatches = newTestSubagentBatchStore(t)
	host.RuntimeStore = runtimechat.NewInMemoryRuntimeStore(16)
	host.EventStore = runtimechat.NewInMemoryRuntimeStore(16)
	ctx := context.Background()
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID:       localWaitLedgerTestSession,
		Status:          runtimechat.SessionIdle,
		SuspendedTurnID: "turn-team-only",
	}))
	registry := newLocalActorRegistry(host)

	obligations, _, _, ledgerKey := registry.localWaitLedger(ctx)
	require.Empty(t, obligations)
	require.Empty(t, ledgerKey, "without a batch suspension row the subagent_wait ledger stays empty")

	key, _ := registry.localWaitBudgetKey(ctx)
	require.Equal(t, localWaitLedgerTestSession+"|turn-team-only", key)
	_, _, active, _ := registry.BudgetVerdict(ctx)
	require.True(t, active, "a turn parked on team obligations still owns a wait budget")
}
