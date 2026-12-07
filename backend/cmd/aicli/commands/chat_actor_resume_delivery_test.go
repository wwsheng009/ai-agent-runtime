package commands

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type localMarkerFailureBatchStore struct {
	subagentbatch.BatchStore
	err error
}

func (s localMarkerFailureBatchStore) MarkTurnResultsConsumedIfMatch(
	context.Context,
	string,
	string,
	string,
	time.Time,
	int,
) (bool, error) {
	return false, s.err
}

// TestLocalHostWiresResumeDelivery 守护 G2 的宿主接线（缺口就是"能力在包内、
// 宿主没接线"）：控制面就绪的 CLI 宿主必须给 wake consumer 装上 DeliverResume，
// 否则 resume 上下文永远到不了父 turn 的 prompt，resume 只能退回 legacy
// AutoWakePrompt（只在 digest 里"去看摘要"，不带 rollup / I1 判据）。
func TestLocalHostWiresResumeDelivery(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	host.ActorRegistry = newLocalActorRegistry(host)
	host.wireLocalSupervisionResumeDispatcher()
	require.NotNil(t, host.supervisionWake, "控制面就绪时必须装配 wake consumer")
	require.NotNil(t, host.supervisionWake.DeliverResume,
		"G2：宿主必须接 DeliverResume，否则 ResumePrompt 永远投不出去")
	require.NotNil(t, host.supervisionWake.Deliver,
		"legacy Deliver 必须保留（未接线 resume 的宿主/降级路径仍走它）")
	require.NotNil(t, host.supervisionWake.Announce,
		"G3：宿主必须接 Announce，否则挂起 → 恢复在 UI/审计面没有闭环信号")
}

func TestLocalHostMarksTurnResultsConsumed(t *testing.T) {
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	host.SubagentBatches = newDurableTestSubagentBatchStore(t)
	const (
		parentSessionID = "parent-results-consumed"
		turnID          = "turn-results-consumed"
		episodeID       = "episode-results-consumed"
	)
	parkedAt := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     episodeID,
		SessionID:     parentSessionID,
		RootScopeID:   parentSessionID,
		ObligationIDs: []string{"batch-results-consumed"},
		ParkedAt:      parkedAt,
	}))

	record, ok, err := host.SubagentBatches.GetTurnSuspension(ctx, parentSessionID, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, record)
	require.NotEmpty(t, record.SettlementIdentity())
	require.NoError(t, host.markLocalTurnResultsConsumed(
		ctx,
		parentSessionID,
		turnID,
		episodeID,
		record.SettlementIdentity(),
	))

	record, ok, err = host.SubagentBatches.GetTurnSuspension(ctx, parentSessionID, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, record.ResultsConsumed)
}

func TestLocalHostMarkerFailureIsReturnedWithoutClosingGate(t *testing.T) {
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	baseStore := newDurableTestSubagentBatchStore(t)
	markerErr := errors.New("marker write failed")
	host.SubagentBatches = localMarkerFailureBatchStore{BatchStore: baseStore, err: markerErr}
	const (
		parentSessionID = "parent-marker-failure"
		turnID          = "turn-marker-failure"
		episodeID       = "episode-marker-failure"
	)
	parkedAt := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, baseStore.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     episodeID,
		SessionID:     parentSessionID,
		RootScopeID:   parentSessionID,
		ObligationIDs: []string{"batch-marker-failure"},
		ParkedAt:      parkedAt,
	}))

	record, ok, err := baseStore.GetTurnSuspension(ctx, parentSessionID, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, record)
	err = host.markLocalTurnResultsConsumed(
		ctx,
		parentSessionID,
		turnID,
		episodeID,
		record.SettlementIdentity(),
	)
	require.ErrorIs(t, err, markerErr)

	record, ok, err = baseStore.GetTurnSuspension(ctx, parentSessionID, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, record.ResultsConsumed, "a failed marker write must keep the durable gate open")
}

// TestLocalTurnResumedEventPayload 钉住 G3 的 CLI 播报面：supervision 的
// host-neutral 播报必须被翻成宿主总线上的 turn.resumed（A+D 契约），
// 且键名与 supervision.EventPayload 的契约一致（前端/审计按同一份键消费）。
func TestLocalTurnResumedEventPayload(t *testing.T) {
	bus := runtimeevents.NewBus()
	var resumed []runtimeevents.Event
	bus.Subscribe(runtimeevents.EventTurnResumed, func(event runtimeevents.Event) {
		resumed = append(resumed, event)
	})
	store := runtimechat.NewInMemoryRuntimeStore(8)
	host := &localChatRuntimeHost{EventBus: bus, EventStore: store}

	host.publishLocalTurnResumed(supervision.ResumeAnnouncement{
		TurnID:          "turn-resume-1",
		ParentSessionID: "sess-resume-1",
		RootScopeID:     "sess-resume-1",
		Trigger:         supervision.ResumeTriggerTerminal,
		WakeReasons:     []string{supervision.WakeReasonLifecycleFailed},
		WakeIDs:         []string{"wake-1"},
		PendingCount:    0,
		Status:          "failed",
		Terminal:        true,
		Summary:         "batch_resume_terminal 失败",
	})

	require.Len(t, resumed, 1)
	event := resumed[0]
	require.Equal(t, runtimeevents.EventTurnResumed, event.Type)
	require.Equal(t, "sess-resume-1", event.SessionID)
	require.Equal(t, "turn-resume-1", event.Payload["turn_id"])
	require.Equal(t, supervision.ResumeTriggerTerminal, event.Payload["trigger"])
	require.Equal(t, "started", event.Payload["phase"])
	require.Equal(t, 0, event.Payload["pending_count"])
	require.Equal(t, true, event.Payload["terminal"])
	require.Equal(t, []string{"lifecycle_failed"}, event.Payload["wake_reasons"])
	require.Equal(t, "batch_resume_terminal 失败", event.Payload["summary"])
	require.NotZero(t, event.Payload["seq"], "wake-start turn.resumed must carry a durable seq")
	persisted, err := store.ListEvents(context.Background(), "sess-resume-1", 0, 0)
	require.NoError(t, err)
	require.Len(t, persisted, 1)
	require.Equal(t, runtimeevents.EventTurnResumed, persisted[0].Type)
	require.Equal(t, "started", persisted[0].Payload["phase"])

	// 空宿主/空总线是 no-op（best-effort 观察者不得 panic 或污染投递路径）。
	(&localChatRuntimeHost{}).publishLocalTurnResumed(supervision.ResumeAnnouncement{})
}

// TestLocalSupervisionSourcesBuildResumeContextWithVerdict 钉住 G2 的数据面：
// 宿主把 durable batch 账本接成 wake scheduler 的 obligation source 后，同一 turn
// 的 resume 上下文必须给出 pending_count（I1 收尾判据）、终态 rollup 与 turn 锚点，
// 而不是 pending=-1 / status=unknown 的降级上下文（AC-P3-1c 的输入面）。
func TestLocalSupervisionSourcesBuildResumeContextWithVerdict(t *testing.T) {
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	host.SubagentBatches = newTestSubagentBatchStore(t)

	const parentSessionID = "resume-parent"
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch_resume_terminal",
		RootScopeID:     parentSessionID,
		ParentSessionID: parentSessionID,
		ParentTurnID:    "turn_parked",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchFailed,
		TaskCount:       1,
		FailedCount:     1,
		FinishedAt:      &now,
		HeartbeatAt:     now,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	created, err := host.SubagentBatches.CreateBatch(ctx, batch, nil)
	require.NoError(t, err)
	require.True(t, created)

	// 接线前：没有账本投影 ⇒ 必须显式降级（pending 未知），而不是假装账本为空。
	degraded := host.Supervision.Wakes.BuildResumeContext(ctx, supervision.ResumeContextRequest{
		ParentSessionID: parentSessionID,
		RootScopeID:     parentSessionID,
	})
	require.NotNil(t, degraded)
	require.Equal(t, -1, degraded.PendingCount, "未接线时必须如实报告 unknown")
	require.Equal(t, "unknown", degraded.Status)

	host.wireLocalSupervisionSources()

	resume := host.Supervision.Wakes.BuildResumeContext(ctx, supervision.ResumeContextRequest{
		ParentSessionID: parentSessionID,
		RootScopeID:     parentSessionID,
	})
	require.Equal(t, 0, resume.PendingCount, "全终态账本 ⇒ pending_count=0（I1 放行收尾）")
	require.True(t, resume.Terminal)
	require.Equal(t, "turn_parked", resume.TurnID, "resume 必须锚定挂起 turn（I3）")
	require.Contains(t, resume.Text, "batch_resume_terminal")

	prompt := supervision.AutoWakePromptFor(resume)
	require.Contains(t, prompt, "[supervision] resume", "投递的 prompt 必须是 resume 文本，不是 legacy 提示")
	// The turn anchor is carried on the resume payload; the prompt itself speaks
	// business so the model never parses control-plane fields.
	require.Equal(t, "turn_parked", resume.TurnID)
	require.Contains(t, prompt, "请消费结果并继续主任务")
	require.NotContains(t, prompt, "请直接产出终局报告")
	require.NotContains(t, prompt, "可以直接收尾")
	require.Contains(t, prompt, "batch_resume_terminal")
}

// TestLocalSupervisionSourcesParkedChildKeepsJoinOpen 是 2026-10-09 真机回归：
// subagent_spawn 轻量子会话是 agent_session: 义务，只存在于 §6.12 挂起记录里，不在
// batch 表里。只按批次投影时 resume 上下文会输出
// "obligations: total=0 pending=0 can_finalize=true"，在子代理仍在运行时宣告
// "所有 obligation 均已终态"（wait_feedback 唤醒 episode 的真实故障）。本用例钉住
// 宿主接线后的正确判读：运行中的子会话压住 I1，提示词不得给出收尾指令。
func TestLocalSupervisionSourcesParkedChildKeepsJoinOpen(t *testing.T) {
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	host.SubagentBatches = newTestSubagentBatchStore(t)

	const parentSessionID = "resume-parent"
	const turnID = "turn_parked"
	const childID = "l5-2-batch-b"

	// 派发方挂起 turn 时写入的记录：子会话义务，没有对应 batch 行。
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		SessionID:     parentSessionID,
		RootScopeID:   parentSessionID,
		ObligationIDs: []string{subagentbatch.AgentSessionObligationID(childID)},
		ParkedAt:      time.Now().UTC(),
	}))

	host.wireLocalSupervisionSources()

	resume := host.Supervision.Wakes.BuildResumeContext(ctx, supervision.ResumeContextRequest{
		ParentSessionID: parentSessionID,
		RootScopeID:     parentSessionID,
		TurnID:          turnID,
		WakeReasons:     []string{supervision.WakeReasonWaitFeedback},
	})
	require.NotNil(t, resume)
	require.Equal(t, 1, resume.TotalCount, "挂起记录里的子会话义务必须进入 resume 账本")
	require.Equal(t, 1, resume.PendingCount, "运行中的 subagent_spawn 子会话必须压住 I1 判据")
	require.False(t, resume.Terminal)
	require.Equal(t, turnID, resume.TurnID, "I3：resume 必须锚定挂起 turn")

	prompt := supervision.AutoWakePromptFor(resume)
	require.Contains(t, prompt, "等待期兜底反馈（无新进度）触发**同一 turn 续跑**",
		"wait_feedback 不是子任务生命周期事件，触发词必须如实")
	require.Contains(t, prompt, "暂时不能收尾")
	require.NotContains(t, prompt, "请直接产出终局报告")
	require.Contains(t, prompt, "agent_session:"+childID)
}

// TestTerminalAgentSessionResumeIncludesChildResult reproduces the parked-turn
// loop: the terminal resume prompt must carry a result packet itself, because a
// resumed model is not guaranteed to call subagent_wait before returning.
func TestTerminalAgentSessionResumeIncludesChildResult(t *testing.T) {
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	host.SubagentBatches = newDurableTestSubagentBatchStore(t)
	host.SessionStore = runtimechat.NewInMemoryStorage()

	const (
		parentSessionID = "resume-terminal-agent-parent"
		turnID          = "turn-terminal-agent"
		episodeID       = "episode-terminal-agent"
		childID         = "child-terminal-agent"
		childOutput     = "child's verified result must reach the resumed parent"
	)
	child := runtimechat.NewSession("test")
	child.ID = childID
	child.AddMessage(runtimetypes.Message{Role: "assistant", Content: childOutput})
	require.NoError(t, host.SessionStore.Save(ctx, child))

	parkedAt := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        turnID,
		EpisodeID:     episodeID,
		SessionID:     parentSessionID,
		RootScopeID:   parentSessionID,
		ObligationIDs: []string{subagentbatch.AgentSessionObligationID(childID)},
		ParkedAt:      parkedAt,
	}))
	_, err := supervision.ProjectAgentCompletion(ctx, host.Supervision.Store, nil,
		parentSessionID, parentSessionID, childID, "idle", "session_end")
	require.NoError(t, err)

	host.ActorRegistry = newLocalActorRegistry(host)
	host.wireLocalSupervisionSources()
	record, found, err := host.SubagentBatches.GetTurnSuspension(ctx, parentSessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	resume := host.Supervision.Wakes.BuildResumeContext(ctx, supervision.ResumeContextRequest{
		ParentSessionID:    parentSessionID,
		RootScopeID:        parentSessionID,
		TurnID:             turnID,
		ParentEpisodeID:    episodeID,
		SettlementIdentity: record.SettlementIdentity(),
	})
	resume.ParkedAt = record.ParkedAt
	resume.SettlementEpoch = record.SettlementEpoch
	require.True(t, resume.Terminal)
	require.Zero(t, resume.PendingCount)
	require.True(t, resume.HasAgentSessionObligations())

	prompt, resultsReady := host.localSupervisionResumePrompt(ctx, parentSessionID, resume)
	require.True(t, resultsReady, "a terminal resume with an exact child result must be result-bearing")
	require.Contains(t, prompt, childOutput,
		"the recovery prompt must deliver the child result even when the parent model never calls subagent_wait")
	require.Contains(t, prompt, "[AgentSessionResultPacket]")
	require.NotContains(t, prompt, "请调用 subagent_wait 读取结果")

	// A stale/expired result identity is never upgraded from the currently
	// parked row, and must not be allowed to consume the result gate.
	stale := *resume
	stale.SettlementIdentity = "expired-settlement-identity"
	stalePrompt, staleReady := host.localSupervisionResumePrompt(ctx, parentSessionID, &stale)
	require.False(t, staleReady)
	require.NotContains(t, stalePrompt, childOutput)
	require.Contains(t, stalePrompt, "请调用 subagent_wait 读取结果")
	require.NoError(t, host.markLocalTurnResultsConsumed(
		ctx, parentSessionID, stale.TurnID, stale.EpisodeID, stale.SettlementIdentity,
	))
	record, found, err = host.SubagentBatches.GetTurnSuspension(ctx, parentSessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, record.ResultsConsumed, "a stale receipt must not close the current result gate")

	require.NoError(t, host.markLocalTurnResultsConsumed(
		ctx, parentSessionID, resume.TurnID, resume.EpisodeID, resume.SettlementIdentity,
	))
	record, found, err = host.SubagentBatches.GetTurnSuspension(ctx, parentSessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, record.ResultsConsumed, "the accepted result-bearing resume closes only its exact synthesis gate")
}
