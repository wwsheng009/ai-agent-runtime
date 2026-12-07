package runtimeapi

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	gatewayagent "github.com/wwsheng009/ai-agent-runtime/internal/gateway/agent"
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
func TestAPIBatchLifecycleProjector_FailedBatchIsDurable(t *testing.T) {
	handler, store := newAPISupervisionBudgetTestHandler(t, "api-batch-projector-failed")
	ctx := context.Background()

	err := handler.apiBatchLifecycleProjector()(ctx, agent.BatchTerminalLifecycle{
		BatchID:         "batch_api_failed",
		RootScopeID:     "sess_parent",
		ParentSessionID: "sess_parent",
		Status:          subagentbatch.BatchFailed,
		EventType:       "subagent.batch.failed",
		SubjectVersion:  3,
		TaskCount:       3,
		CompletedCount:  1,
		FailedCount:     2,
		Error:           "task task_2 failed",
	})
	require.NoError(t, err, "父不可运行是 durable 控制面的正常结果，投影本身不得报错")

	notifications, err := store.ListNotifications(ctx, supervision.NotificationFilter{
		RootScopeID: "sess_parent",
		SubjectID:   "batch_api_failed",
	})
	require.NoError(t, err)
	require.Len(t, notifications, 1)
	require.Equal(t, supervision.SeverityCritical, notifications[0].Severity)
	require.Equal(t, supervision.ResolutionUnresolved, notifications[0].ResolutionState)
	require.Equal(t, supervision.SubjectAgentRun, notifications[0].SubjectKind)
	require.Contains(t, notifications[0].Reason, "batch_api_failed")
	require.Contains(t, notifications[0].Reason, "task task_2 failed")

	// 子代理终态失败在网关侧立刻可见（docs/gateway/08-notifications.md §3 的失败
	// 行）：error 徽标 + 高优先通知，不必等父会话恢复后的回合结果。
	require.Equal(t, gatewayagent.AttentionError, handler.testGatewayState("sess_parent").Attention)

	wakes, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           "sess_parent",
		TargetParentSessionID: "sess_parent",
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	require.NotEmpty(t, wakes, "critical 终态的 wake 必须保持 durable 待投递")

	// 真正的价值断言：父会话下一轮 preflight 的 digest 必须带上这条行，否则
	// "投影成功"只等于写库，模型仍然看不到。
	digest, err := supervision.BuildDigest(ctx, store, supervision.DigestRequest{
		RootScopeID:           "sess_parent",
		TargetParentSessionID: "sess_parent",
	})
	require.NoError(t, err)
	require.Equal(t, 1, digest.ActionRequired)
	require.Contains(t, digest.Text, "batch_api_failed")
}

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
func TestAPIBatchLifecycleProjector_ResumesParkedTurnOnCriticalTerminal(t *testing.T) {
	handler, store := newAPISupervisionBudgetTestHandler(t, "api-batch-parked-resume")
	ctx := context.Background()
	const (
		parentSession = "sess_parked"
		parkedTurnID  = "turn_parked"
		batchID       = "batch_api_parked"
	)

	// §6.12 挂起记录的唯一事实来源是 durable batch 控制面（actor 的 turnSuspended
	// 回查它；缺了它 parked 状态会自愈成"未挂起"）。
	batchStore, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "api-batch-parked-resume.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batchStore.Close() })
	handler.SetSubagentBatchStore(batchStore)
	now := time.Now().UTC()
	created, err := handler.getSubagentBatchStore().CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         batchID,
		RootScopeID:     parentSession,
		ParentSessionID: parentSession,
		ParentTurnID:    parkedTurnID,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchFailed,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, handler.getSubagentBatchStore().ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        parkedTurnID,
		EpisodeID:     "ep_api_parked",
		SessionID:     parentSession,
		RootScopeID:   parentSession,
		ObligationIDs: []string{batchID},
		ParkedAt:      now,
	}))

	// 真实 actor + 挂起态：Busy()==true（不接受并发新 turn）但
	// AcceptsResume()==true（接受同一 turn 的 resume episode）。
	runtimeStore := chat.NewInMemoryRuntimeStore(16)
	require.NoError(t, runtimeStore.SaveState(ctx, &chat.RuntimeState{
		SessionID:          parentSession,
		Status:             chat.SessionIdle,
		SuspendedTurnID:    parkedTurnID,
		SuspendedEpisodeID: "ep_api_parked",
		TurnPhase:          chat.ParentTurnPhaseParked,
	}))
	handler.sessionRuntimeStore = runtimeStore
	apiAgent := handler.newAPIAgent(&agent.Config{Name: "api-parked-agent", Model: "test-model", MaxSteps: 3})
	require.NotNil(t, apiAgent)
	t.Cleanup(func() { _ = apiAgent.Close() })
	actor, err := chat.NewSessionActor(parentSession, chat.SessionActorConfig{
		Agent:      apiAgent,
		StateStore: runtimeStore,
		EventStore: runtimeStore,
	})
	require.NoError(t, err)
	handler.sessionHub = chat.NewSessionHub(func(string) (*chat.SessionActor, error) { return actor, nil })
	t.Cleanup(handler.sessionHub.StopAll)
	_, err = handler.sessionHub.GetOrCreate(parentSession)
	require.NoError(t, err)
	require.NoError(t, actor.UpdateStateForTest(ctx, func(state *chat.RuntimeState) error {
		state.Status = chat.SessionIdle
		state.SuspendedTurnID = parkedTurnID
		state.SuspendedEpisodeID = "ep_api_parked"
		state.TurnPhase = chat.ParentTurnPhaseParked
		return nil
	}))
	summary, ok := actor.StateSummary()
	require.True(t, ok)
	require.True(t, summary.Busy(), "precondition: 挂起 turn 不得接受并发新 turn")
	require.True(t, summary.AcceptsResume(), "precondition: 挂起 turn 必须接受 resume episode")

	// 只替换"提示词落到会话上"的提交口（被测的是 admission 门与 prompt 选择，
	// 不是 agent 执行）；Runnable / Deliver / DeliverResume 全部保留生产闭包。
	consumer := handler.supervisionWakeConsumer(handler.getSupervisionWakeScheduler())
	require.NotNil(t, consumer)
	require.NotNil(t, consumer.DeliverResume,
		"G2：API 宿主必须接 DeliverResume，否则 resume 上下文永远到不了父 turn 的 prompt")
	prompts := make(chan string, 4)
	handler.supervisionWakeSubmit = func(_ context.Context, _, prompt string) (bool, error) {
		prompts <- prompt
		return true, nil
	}
	// G3：投递成功的 resume 必须在宿主总线上播报一次 turn.resumed（挂起 → 恢复的
	// 可观测闭环）；投递失败路径见 supervision 包的单测（不播报）。
	resumed := make(chan runtimeevents.Event, 4)
	handler.getRuntimeEventBus().Subscribe(runtimeevents.EventTurnResumed, func(event runtimeevents.Event) {
		resumed <- event
	})

	err = handler.apiBatchLifecycleProjector()(ctx, agent.BatchTerminalLifecycle{
		BatchID:         batchID,
		RootScopeID:     parentSession,
		ParentSessionID: parentSession,
		Status:          subagentbatch.BatchFailed,
		EventType:       "subagent.batch.failed",
		SubjectVersion:  2,
		TaskCount:       1,
		FailedCount:     1,
		Error:           "child failed",
	})
	require.NoError(t, err)
	// Batch terminal projection runs on the child actor's lifecycle stack and
	// must return after durably enqueueing the parent wake. Observe completion
	// through the dispatch boundary instead of requiring that callback to block
	// until parent admission finishes.
	var prompt string
	select {
	case prompt = <-prompts:
	case <-time.After(5 * time.Second):
		t.Fatal("parked 父会话没有收到 critical 终态的同一 turn resume")
	}
	// G2 / AC-P3-1c：投递的 prompt 必须携带同一 turn 的账本判据与 rollup，
	// 而不是只有"去看摘要"的 legacy 提示。
	require.Contains(t, prompt, "[supervision] resume")
	// The turn anchor is carried structurally; the prompt speaks business.
	require.Contains(t, prompt, "请消费结果并继续主任务")
	require.NotContains(t, prompt, "请直接产出终局报告")
	require.NotContains(t, prompt, "可以直接收尾")
	require.Contains(t, prompt, batchID)
	var resumedEvent runtimeevents.Event
	select {
	case resumedEvent = <-resumed:
	case <-time.After(5 * time.Second):
		t.Fatal("投递成功的 resume 没有播报 turn.resumed")
	}
	require.Equal(t, parentSession, resumedEvent.SessionID)
	require.Equal(t, parkedTurnID, resumedEvent.Payload["turn_id"])
	require.Equal(t, supervision.ResumeTriggerTerminal, resumedEvent.Payload["trigger"])
	require.Equal(t, 0, resumedEvent.Payload["pending_count"])
	require.Equal(t, "failed", resumedEvent.Payload["status"])
	require.Equal(t, true, resumedEvent.Payload["terminal"])
	require.Eventually(t, func() bool {
		pending, err := store.ListWakePending(ctx, supervision.WakeFilter{
			RootScopeID:           parentSession,
			TargetParentSessionID: parentSession,
			UnclaimedOnly:         true,
		})
		return err == nil && len(pending) == 0
	}, 5*time.Second, 10*time.Millisecond, "投递成功后 wake 必须离开 pending（认领 + release）")
	require.Len(t, prompts, 0, "一次终态 wake 不得重复提交父 turn")
	require.Len(t, resumed, 0, "一次终态 wake 不得重复播报 turn.resumed")
	settled, ok, err := handler.getSubagentBatchStore().GetTurnSuspension(ctx, parentSession, parkedTurnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, settled.ResultsConsumed,
		"the terminal resume prompt already contains the result summaries; the durable gate must close")

	pending, err := store.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           parentSession,
		TargetParentSessionID: parentSession,
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	require.Empty(t, pending, "投递成功后 wake 必须离开 pending（认领 + release）")
}

func TestAPIResumeMarkerFailureSchedulesMarkerOnlyRetry(t *testing.T) {
	handler, supervisionStore := newAPISupervisionBudgetTestHandler(t, "api-resume-marker-failure")
	ctx := context.Background()
	const (
		parentSession = "sess_marker_failure"
		turnID        = "turn_marker_failure"
		rootScope     = "sess_marker_failure"
	)
	baseBatchStore, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "api-resume-marker-failure.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = baseBatchStore.Close() })
	require.True(t, baseBatchStore.IsDurable())
	store := apiMarkerFailureBatchStore{
		BatchStore: baseBatchStore,
		err:        errors.New("marker write failed"),
	}
	handler.SetSubagentBatchStore(store)
	parked := &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     "ep_marker_failure",
		SessionID:     parentSession,
		RootScopeID:   rootScope,
		ObligationIDs: []string{"batch-marker-failure"},
		ParkedAt:      time.Now().UTC(),
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, parked))
	_, err = supervision.ProjectLifecycle(ctx, supervisionStore, handler.getSupervisionWakeScheduler(), supervision.LifecycleProjection{
		RootScopeID:           rootScope,
		TargetParentSessionID: parentSession,
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "batch-marker-failure",
		EventType:             "subagent.batch.failed",
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionTerminated,
		Reason:                "batch failed",
		ResolutionState:       supervision.ResolutionUnresolved,
		TurnID:                turnID,
	})
	require.NoError(t, err)

	deliveries := 0
	handler.supervisionWakeSubmit = func(context.Context, string, string) (bool, error) {
		deliveries++
		return true, nil
	}
	consumer := handler.supervisionWakeConsumer(handler.getSupervisionWakeScheduler())
	require.NotNil(t, consumer)
	consumer.Admission = nil
	consumer.Runnable = func(context.Context, string, string, string) bool { return true }
	consumer.ResumeBuilder = func(_ context.Context, req supervision.ResumeContextRequest) *supervision.ResumeContext {
		return &supervision.ResumeContext{
			TurnID:             req.TurnID,
			ParentSessionID:    req.ParentSessionID,
			RootScopeID:        req.RootScopeID,
			EpisodeID:          parked.EpisodeID,
			SettlementIdentity: parked.SettlementIdentity(),
			ParkedAt:           parked.ParkedAt,
			TotalCount:         1,
			PendingCount:       0,
			Terminal:           true,
			Obligations: []supervision.ObligationRef{
				{
					ID:       "batch-marker-failure",
					Kind:     "batch",
					Terminal: true,
					State:    supervision.ObligationStateCompleted,
				},
			},
			Text: "terminal batch results are available",
		}
	}

	err = consumer.MaybeWakeParent(ctx, parentSession, "", rootScope)
	require.ErrorContains(t, err, "marker write failed")
	require.Equal(t, 1, deliveries, "the prompt receipt succeeded before marker persistence failed")

	pending, err := supervisionStore.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           rootScope,
		TargetParentSessionID: parentSession,
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	require.Len(t, pending, 1, "accepted prompt must not be resubmitted; only the marker repair remains pending")
	require.True(t, supervision.IsResultsConsumptionRetryWake(pending[0].WakeReason))
	require.Equal(t,
		supervision.ResultsConsumptionRetryWakeReason(turnID, parked.EpisodeID, parked.SettlementIdentity()),
		pending[0].WakeReason,
	)
	require.Equal(t, turnID, pending[0].ParentTurnID)
	record, ok, err := baseBatchStore.GetTurnSuspension(ctx, parentSession, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, record.ResultsConsumed, "failed durable receipt must keep the synthesis gate closed")

}

func TestAPIResumeWithoutAcceptanceReceiptKeepsWakeAndMarkerClosed(t *testing.T) {
	handler, supervisionStore := newAPISupervisionBudgetTestHandler(t, "api-resume-unconfirmed-receipt")
	ctx := context.Background()
	const (
		parentSession = "sess_unconfirmed_receipt"
		turnID        = "turn_unconfirmed_receipt"
		rootScope     = "sess_unconfirmed_receipt"
	)
	batchStore, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "api-resume-unconfirmed-receipt.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batchStore.Close() })
	require.True(t, batchStore.IsDurable())
	handler.SetSubagentBatchStore(batchStore)
	require.NoError(t, batchStore.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		SessionID:     parentSession,
		RootScopeID:   rootScope,
		ObligationIDs: []string{"batch-unconfirmed-receipt"},
		ParkedAt:      time.Now().UTC(),
	}))
	_, err = supervision.ProjectLifecycle(ctx, supervisionStore, handler.getSupervisionWakeScheduler(), supervision.LifecycleProjection{
		RootScopeID:           rootScope,
		TargetParentSessionID: parentSession,
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "batch-unconfirmed-receipt",
		EventType:             "subagent.batch.failed",
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionTerminated,
		Reason:                "batch failed",
		ResolutionState:       supervision.ResolutionUnresolved,
		TurnID:                turnID,
	})
	require.NoError(t, err)

	submissions := 0
	handler.supervisionWakeSubmit = func(context.Context, string, string) (bool, error) {
		submissions++
		return false, nil
	}
	var resumed []runtimeevents.Event
	handler.getRuntimeEventBus().Subscribe(runtimeevents.EventTurnResumed, func(event runtimeevents.Event) {
		resumed = append(resumed, event)
	})
	consumer := handler.supervisionWakeConsumer(handler.getSupervisionWakeScheduler())
	require.NotNil(t, consumer)
	consumer.Admission = nil
	consumer.Runnable = func(context.Context, string, string, string) bool { return true }
	consumer.ResumeBuilder = func(_ context.Context, req supervision.ResumeContextRequest) *supervision.ResumeContext {
		return &supervision.ResumeContext{
			TurnID:          req.TurnID,
			ParentSessionID: req.ParentSessionID,
			RootScopeID:     req.RootScopeID,
			TotalCount:      1,
			PendingCount:    0,
			Terminal:        true,
			Text:            "terminal batch results are available",
		}
	}

	err = consumer.MaybeWakeParent(ctx, parentSession, "", rootScope)
	require.ErrorContains(t, err, "did not return a durable acceptance receipt")
	require.Equal(t, 1, submissions)
	require.Empty(t, resumed, "an unconfirmed submission must not announce turn.resumed")

	record, ok, err := batchStore.GetTurnSuspension(ctx, parentSession, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, record.ResultsConsumed, "without an acceptance receipt, the synthesis gate must remain closed")

	pending, err := supervisionStore.ListWakePending(ctx, supervision.WakeFilter{
		RootScopeID:           rootScope,
		TargetParentSessionID: parentSession,
		UnclaimedOnly:         true,
	})
	require.NoError(t, err)
	require.Len(t, pending, 1, "the original wake must be released for retry")
	require.False(t, supervision.IsResultsConsumptionRetryWake(pending[0].WakeReason),
		"marker-only repair is valid only after prompt acceptance")
}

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

	projection, ok := handler.getSubagentBatchStore().(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)
	state, found, err := projection.GetParkedTurnState(ctx, "sess_parent", "turn_api_settled")
	require.NoError(t, err)
	require.True(t, found)
	require.Contains(t,
		[]subagentbatch.ParkedTurnState{
			subagentbatch.ParkedTurnStateWakeReady,
			subagentbatch.ParkedTurnStateConsumed,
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
