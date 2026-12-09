package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// 2026-10-09 真机回归：subagent_spawn 轻量子会话是 agent_session: 义务，只存在于
// §6.12 挂起记录里。只按 batch 表投影会让 resume 上下文输出
// "obligations: total=0 pending=0 can_finalize=true"，在子代理仍在运行时宣告
// "所有 obligation 均已终态"（wait_feedback 唤醒 episode）。本组用例钉住修复：
// 挂起记录的 agent_session:/team: 义务必须进入 resume 账本，并且只有与
// settle/wait 完全同源的 resolver 判成终态时才算完成。

// stubAgentSessionObligationResolver maps child session id -> terminal; an
// absent id models "no durable lifecycle row" (still running / never created).
type stubAgentSessionObligationResolver map[string]bool

func (s stubAgentSessionObligationResolver) AgentSessionObligationView(_ context.Context, sessionID string) (subagentbatch.ObligationView, bool, error) {
	terminal, found := s[sessionID]
	return stubObligationViewForTerminal(terminal, found)
}

func parkedChildRecord() *subagentbatch.TurnSuspension {
	return &subagentbatch.TurnSuspension{
		TurnID:      "turn-1",
		SessionID:   "root-session-1",
		RootScopeID: "root-session-1",
		ObligationIDs: []string{
			subagentbatch.AgentSessionObligationID("child-live"),
			subagentbatch.AgentSessionObligationID("child-done"),
			subagentbatch.AgentSessionObligationID("child-missing"),
			subagentbatch.TeamObligationID("team-live"),
			subagentbatch.TeamObligationID("team-done"),
		},
	}
}

// TestBatchObligationSource_ProjectsParkedAgentSessionAndTeamObligations pins
// the fix: the parked record's child-session / team obligations join the resume
// ledger with their durable state, and a live (or unreadable) child keeps the
// join open.
// TestBatchObligationSource_UnwiredResolversNeverFinalizeParkedChild pins the
// conservative direction: without the child-session control plane the row stays
// non-terminal. A host that cannot judge a child must never be told to finalize
// over it (the same rule TurnObligationsAllTerminal applies).
// TestBatchObligationSource_SuspensionReadErrorNeverFinalizes pins the degraded
// path: an unreadable parked-record page must never produce can_finalize=true.
// The resume degrades to "unknown" (no finalize instruction) instead.
// TestResumePrompt_WaitFeedbackTriggerWording pins the trigger phrase: a
// wait-period fallback feedback wake is not a child lifecycle event, and saying
// so made the parent misread the wake as "a child finished" (2026-10-09).
// TestResumeDispatcher_BuildResumeCarriesWakeReasons pins the consumer wiring: the
// claimed wakes' reasons must reach the resume builder, otherwise the prompt
// falls back to the lifecycle trigger phrase.
func TestResumeDispatcher_BuildResumeCarriesWakeReasons(t *testing.T) {
	var got ResumeContextRequest
	consumer := &ResumeDispatcher{ResumeBuilder: func(_ context.Context, req ResumeContextRequest) *ResumeContext {
		got = req
		return &ResumeContext{Text: "resume text"}
	}}
	rc := consumer.buildResume(context.Background(), "root-session-1", "root-session-1", []WakePending{
		{WakeID: "wake-1", WakeReason: WakeReasonWaitFeedback},
		{WakeID: "wake-2", WakeReason: WakeReasonObligationSettled},
	}, nil)
	require.NotNil(t, rc)
	require.Equal(t, []string{WakeReasonWaitFeedback, WakeReasonObligationSettled}, got.WakeReasons)
}
