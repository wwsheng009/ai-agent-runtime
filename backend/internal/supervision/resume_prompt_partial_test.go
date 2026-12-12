package supervision

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResumePromptPartialReportIsProgressOnly(t *testing.T) {
	rc := &ResumeContext{
		TurnID:          "turn-partial",
		ParentSessionID: "sess-partial",
		Partial:         true,
		Terminal:        false,
		TotalCount:      3,
		PendingCount:    2,
		NewlyTerminal: []ObligationRef{
			{ID: "batch-a", State: "completed"},
			{ID: "batch-b", State: "failed", Kind: "batch"},
		},
		Text: "3 个子任务：1 完成，1 失败，1 运行中。",
	}
	prompt := AutoWakePromptFor(rc)
	require.Contains(t, prompt, "进度汇报")
	require.Contains(t, prompt, "不是最终完成")
	require.Contains(t, prompt, "不要输出最终报告")
	require.Contains(t, prompt, "batch-a")
	require.Contains(t, prompt, "batch-b")
	require.Contains(t, prompt, "仍有子任务在运行")
	require.Contains(t, prompt, "继续等待")
}

func TestResumePromptPartialReasonAloneAlsoMarksProgress(t *testing.T) {
	rc := &ResumeContext{
		WakeReasons:  []string{WakeReasonPartialReport},
		PendingCount: 1,
		Text:         "progress",
	}
	prompt := AutoWakePromptFor(rc)
	require.Contains(t, prompt, "进度汇报")
	require.Contains(t, prompt, "不是最终完成")
}

func TestBuildAgentSessionResumePromptNeverClosesGateForPartial(t *testing.T) {
	rc := &ResumeContext{
		TurnID:          "turn-partial",
		ParentSessionID: "sess-partial",
		Partial:         true,
		Terminal:        true,
		TotalCount:      1,
		PendingCount:    0,
		Text:            "progress",
	}
	_, ready := BuildAgentSessionResumePrompt(context.Background(), "sess-partial", rc, nil)
	require.False(t, ready, "a progress report must not close the results-consumption gate")
}

func TestRenderNewlyTerminalIsBounded(t *testing.T) {
	refs := make([]ObligationRef, 0, 12)
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		refs = append(refs, ObligationRef{ID: id, State: "completed"})
	}
	rendered := renderNewlyTerminal(refs)
	require.True(t, strings.HasPrefix(rendered, "a (completed)"))
	require.Contains(t, rendered, "…")
	require.NotContains(t, rendered, "k (completed)")
}

func TestResumePromptRequiredJobsDirectsWholeCohortRead(t *testing.T) {
	for _, mode := range []string{"jobs_only", "mixed", "mixed_inlined", "partial", "attention"} {
		t.Run(mode, func(t *testing.T) {
			rc := &ResumeContext{
				Terminal: true, TotalCount: 1, Text: "terminal rollup",
				Obligations: []ObligationRef{{ID: "job:job-1", Kind: "background_job", Terminal: true}},
			}
			if strings.HasPrefix(mode, "mixed") {
				rc.Obligations = append(rc.Obligations,
					ObligationRef{ID: "batch-1", Kind: "batch", Terminal: true},
					ObligationRef{ID: "agent_session:child", Kind: "agent_session", Terminal: true})
				rc.TotalCount = len(rc.Obligations)
			}
			if mode == "mixed_inlined" {
				require.True(t, rc.AttachAgentSessionResults([]AgentSessionResumeResult{
					{SessionID: "child", Status: "completed", Summary: "child result"},
				}))
			} else if mode == "partial" {
				rc.Partial = true
			} else if mode == "attention" {
				rc.Attention = "results unavailable"
			}
			prompt := ResumePrompt(rc)
			if mode == "partial" || mode == "attention" {
				require.NotContains(t, prompt, "请调用一次 subagent_wait")
				return
			}
			require.Equal(t, 1, strings.Count(prompt, "请调用一次 subagent_wait"))
			require.Contains(t, prompt, "job_results")
			require.Contains(t, prompt, "不是继续等待新事件")
			require.Contains(t, prompt, "不等于整组结果已消费")
			require.NotContains(t, prompt, "请直接消费结果并继续主任务")
		})
	}
}
