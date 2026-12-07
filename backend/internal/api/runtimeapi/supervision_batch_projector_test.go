package runtimeapi

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

type apiMarkerFailureBatchStore struct {
	subagentbatch.BatchStore
	err error
}

func (s apiMarkerFailureBatchStore) MarkTurnResultsConsumedIfMatch(
	context.Context,
	string,
	string,
	string,
	time.Time,
	int,
) (bool, error) {
	return false, s.err
}

// TestAPIBatchLifecycleProjector_FailedBatchIsDurable 钉住 API 宿主对后台 batch
// 终态的对等能力（此前只有 CLI 有线）：失败 batch 必须落成 critical/unresolved
// 的生命周期通知，并留下未决 wake——即便父 actor 此刻不可运行（父忙/不存在），
// 投影也不能报错或把 wake 丢掉，否则 runtime-server 的父/leader agent 永远等不到
// "batch 结束"的汇报点。
// TestAPIBatchLifecycleProjector_CleanSuccessRecommendsClose 固定成功终态的口径：
// info/closed，推荐动作为 close（模型面提示，row 本身只允许 inspect——plan §4.1.1），
// 且不产生 critical 告警。
func TestAPIBatchLifecycleProjector_CleanSuccessRecommendsClose(t *testing.T) {
	handler, store := newAPISupervisionBudgetTestHandler(t, "api-batch-projector-done")
	ctx := context.Background()

	err := handler.apiBatchLifecycleProjector()(ctx, agent.BatchTerminalLifecycle{
		BatchID:         "batch_api_done",
		RootScopeID:     "sess_parent",
		ParentSessionID: "sess_parent",
		Status:          subagentbatch.BatchCompleted,
		EventType:       "subagent.batch.done",
		SubjectVersion:  5,
		TaskCount:       3,
		CompletedCount:  3,
	})
	require.NoError(t, err)
	// 干净成功不产生 error 徽标（成功批次由结算 wake 自动续跑，无需操作者）。
	require.Equal(t, "", handler.testGatewayState("sess_parent").Attention)

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{
		RootScopeID:     "sess_parent",
		SubjectID:       "batch_api_done",
		IncludeResolved: true,
	})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	require.Equal(t, supervision.SeverityInfo, notifications[0].Severity)
	require.Equal(t, supervision.ResolutionClosed, notifications[0].ResolutionState)
	require.Equal(t, string(supervision.ActionClose), notifications[0].RecommendedAction)

	// 与设计口径一致：成功终态是 info/closed 行，不制造 critical/action-required
	// 噪声，因此 preflight digest 不会为它注入告警行（父侧靠 progress rollup /
	// 巡查 / supervision_descendants 看到"已完成，可 close"的提示）。
	digest, err := supervision.BuildDigest(ctx, store, supervision.DigestRequest{
		RootScopeID:           "sess_parent",
		TargetParentSessionID: "sess_parent",
	})
	require.NoError(t, err)
	require.Equal(t, 0, digest.ActionRequired)
	require.NotContains(t, digest.Text, "batch_api_done")
}

// TestAPIBatchLifecycleProjector_RequiresControlPlane 固定"无 durable 控制面"
// 时的失败措辞：投影是 best-effort，但绝不能静默成功（否则接线缺失会被当成
// 已投影，重演本缺口）。
func TestAPIBatchLifecycleProjector_RequiresControlPlane(t *testing.T) {
	handler := NewHandler(nil, nil, nil)
	err := handler.apiBatchLifecycleProjector()(context.Background(), agent.BatchTerminalLifecycle{
		BatchID:         "batch_api_unwired",
		RootScopeID:     "sess_parent",
		ParentSessionID: "sess_parent",
		Status:          subagentbatch.BatchFailed,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not configured")
}

// TestNewAPIAgentWiresBatchLifecycleProjector 守护接线本身（缺口就是"能力在包内、
// 宿主没接线"）：durable 控制面就绪的新 agent 必须带上终态桥；无 store 的宿主保持
// 现状（与 supervision 工具门控同口径）。
func TestNewAPIAgentWiresBatchLifecycleProjector(t *testing.T) {
	handler, _ := newAPISupervisionBudgetTestHandler(t, "api-batch-projector-wiring")
	wired := handler.newAPIAgent(&agent.Config{Name: "wiring-on", Model: "test-model"})
	require.False(t, agentBatchLifecycleProjectorIsNil(t, wired),
		"控制面就绪时必须装 batch 终态桥，否则后台 batch 终态不进 store/digest/wake")

	bare := NewHandler(skill.NewRegistry(nil), nil, nil)
	unwired := bare.newAPIAgent(&agent.Config{Name: "wiring-off", Model: "test-model"})
	require.True(t, agentBatchLifecycleProjectorIsNil(t, unwired),
		"无 durable store 的宿主必须保持既有行为（不装桥、不产生新写入）")
}

func agentBatchLifecycleProjectorIsNil(t *testing.T, apiAgent *agent.Agent) bool {
	t.Helper()
	require.NotNil(t, apiAgent)
	field := reflect.ValueOf(apiAgent).Elem().FieldByName("batchLifecycleProjector")
	require.True(t, field.IsValid(), "agent.Agent must keep the batchLifecycleProjector field for this guard")
	return field.IsNil()
}

// TestAPIBatchLifecycleProjector_ResumesParkedTurnOnCriticalTerminal 钉住 G1 修复
// （2026-09-26 审计 `docs/plan/spawn-subagent-same-turn-loop-gap-audit-20260926.md`）：
// 父 turn 已挂起（awaiting_obligations，零 goroutine 等子任务）时，critical 终态
// wake 必须按"同一 turn 的 resume episode"投递出去，而不是被 Busy() 门判成
// "父不可运行"、把 wake 滞留成 durable 行（CLI 宿主早已用 AcceptsResume()）。
// 修复前：drainSupervisedParentWake 返回 ErrWakeParentBusy → 投影按 durable 正常
// 结果静默返回，投递次数为 0，父会话永远等不到"批次失败"的汇报点。
// TestAPIBatchLifecycleProjector_CompletedBatchSchedulesSettledWake 是 CLI
// localSubagentBatchLifecycleProjector 同名用例的 API 侧对等：成功/警告终态没有
// lifecycle wake，投影器必须在 durable 账本全终态时补排一笔结算 wake，否则
// runtime-server 的父会话即使空闲也不会再起 run，永久停在 "Waiting for
// subagents"（真机 2026-10-10，CLI 侧复现）。
func TestAPIBatchLifecycleProjector_CompletedBatchSchedulesSettledWake(t *testing.T) {
	handler, store := newAPISupervisionBudgetTestHandler(t, "api-batch-projector-settled")
	handler.SetSubagentBatchStore(newAPISupervisionBatchStore(t))
	ctx := context.Background()

	batches := handler.getSubagentBatchStore()
	require.NotNil(t, batches)
	now := time.Now().UTC()
	_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch_api_settled",
		RootScopeID:     "sess_parent",
		ParentSessionID: "sess_parent",
		ParentTurnID:    "turn_api_settled",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn_api_settled",
		SessionID:     "sess_parent",
		RootScopeID:   "sess_parent",
		ObligationIDs: []string{"batch_api_settled", "task-1"},
		ResumeQueue:   []string{"batch_api_settled"},
		ParkedAt:      now,
	}))

	require.NoError(t, handler.apiBatchLifecycleProjector()(ctx, agent.BatchTerminalLifecycle{
		BatchID:         "batch_api_settled",
		RootScopeID:     "sess_parent",
		ParentSessionID: "sess_parent",
		Status:          subagentbatch.BatchCompleted,
		EventType:       "subagent.batch.completed",
		SubjectVersion:  1,
		TaskCount:       1,
		CompletedCount:  1,
	}))

	projection, ok := handler.getSubagentBatchStore().(subagentbatch.BatchStore)
	require.True(t, ok)
	state, found, err := projection.GetTurnSuspension(ctx, "sess_parent", "turn_api_settled")
	require.NoError(t, err)
	require.True(t, found)
	require.Contains(t,
		[]subagentbatch.TurnState{
			subagentbatch.TurnStateWakeReady,
			subagentbatch.TurnStateConsumed,
		},
		state.State,
		"成功批次也必须留下可投递的结算投影")

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{
		RootScopeID:     "sess_parent",
		SubjectID:       "batch_api_settled",
		IncludeResolved: true,
	})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	require.Equal(t, supervision.SeverityInfo, notifications[0].Severity)
	require.Equal(t, supervision.ResolutionClosed, notifications[0].ResolutionState)
}
