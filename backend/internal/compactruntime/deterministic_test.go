package compactruntime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestDeterministicMergeAndHandoff(t *testing.T) {
	for _, mode := range []string{ModeDeterministic, ModeSummary} {
		t.Run(mode, func(t *testing.T) {
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{})
			h := []types.Message{*types.NewUserMessage("核查压缩流程，不要提交代码。")}
			for i := 0; i < 6; i++ {
				h = append(h, *types.NewUserMessage(fmt.Sprintf("场景%d%s", i, strings.Repeat("测试文本", 75))))
			}
			h = append(h, *types.NewAssistantMessage("决定：采用离线方案。\n下一步：验证断点恢复。"))
			for i := 0; i < 16; i++ {
				h = append(h, *types.NewUserMessage("继续"), *types.NewAssistantMessage("继续检查"))
			}
			for i := 0; i < 4; i++ {
				r, _, err := New(nil, nil).MaybeCompact(context.Background(), Request{Mode: mode, Force: true, History: h, CountTokens: rt.CountMessagesTokens})
				require.NoError(t, err)
				require.NotNil(t, r)
				summary := requireCompactionMessage(t, r.ReplacementHistory).Content
				require.Equal(t, 1, strings.Count(summary, localSummaryHeading))
				require.Equal(t, 1, strings.Count(summary, "\n- 继续\n"))
				for _, text := range []string{summary, TextHandoff(r.ReplacementHistory)} {
					require.Contains(t, text, "核查压缩流程")
					require.Contains(t, text, "采用离线方案")
					require.Contains(t, text, "验证断点恢复")
				}
				h = append(r.ReplacementHistory, *types.NewUserMessage("继续"))
			}
		})
	}
}

func TestDeterministicFiltersControlRowsAndSummarizesUser(t *testing.T) {
	const mail = "<system-reminder kind=\"child_mailbox\">\n[Child mailbox]\nINTERNAL\n</system-reminder>"
	prompt := strings.Repeat("参考材料", 160) + "用户目标在尾部"
	h := []types.Message{*types.NewUserMessage(prompt)}
	for i := 0; i < 4; i++ {
		id := fmt.Sprint(i)
		h = append(h, types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id, Name: "view"}}}, *types.NewToolMessage(id, "ok"))
	}
	h = append(h, *types.NewUserMessage(mail), *types.NewUserMessage("[supervision] INTERNAL"), *types.NewUserMessage("[Child mailbox]\nINTERNAL"), types.Message{Role: "user", Content: "INTERNAL", Metadata: types.Metadata{"transient_prompt": true}})
	for _, phase := range []string{PhasePreTurn, PhaseMidTurn} {
		r, _, err := New(llm.NewLLMRuntime(&llm.RuntimeConfig{}), nil).MaybeCompact(context.Background(), Request{Mode: ModeDeterministic, Force: true, History: h, Phase: phase, ReplacementTokenLimit: 8192})
		require.NoError(t, err)
		require.NotNil(t, r)
		require.Contains(t, requireCompactionMessage(t, r.ReplacementHistory).Content, "参考材料")
		for _, m := range r.ReplacementHistory {
			require.NotContains(t, m.Content, "INTERNAL")
			require.NotEqual(t, prompt, m.Content)
		}
	}
	for _, s := range []string{mail + "\n真实目标", "真实目标\n" + mail} {
		text := TextHandoff([]types.Message{*types.NewUserMessage(s)})
		require.Contains(t, text, "真实目标")
		require.NotContains(t, text, "INTERNAL")
	}
	parts := types.Message{Role: "user", ContentParts: []types.ContentPart{{Type: types.ContentPartText, Text: mail}}}
	require.False(t, isRealCompactionUserMessage(parts))
	parts.ContentParts = append(parts.ContentParts, types.ContentPart{Type: types.ContentPartText, Text: "真实目标"})
	require.True(t, isRealCompactionUserMessage(parts))
	require.Contains(t, TextHandoff([]types.Message{parts}), "真实目标")
	require.NotContains(t, TextHandoff([]types.Message{parts}), "INTERNAL")
	old := buildCompactionMessage(localSummaryHeading+"\nFallback summary generated locally\nFallback reason: INTERNAL\nPrior compacted context:\n- "+localSummaryHeading+" INTERNAL\nCurrent goal / recent user requests:\n- 原始目标\nTool outcomes:\n- INTERNAL", "", 0, 1, PhasePreTurn)
	s := buildDeterministicCompactSummary([]types.Message{*old}, "")
	require.NotContains(t, s, "INTERNAL")
	require.Contains(t, s, "原始目标")
}

func TestDeterministicDoesNotReplaySupersededTodos(t *testing.T) {
	for _, phase := range []string{PhasePreTurn, PhaseMidTurn} {
		h := []types.Message{
			*types.NewUserMessage("核查压缩流程"),
			{Role: "assistant", Content: "Current todos:\n- [ ] verify", Metadata: types.Metadata{"context_stage": "todo_state"}},
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "t", Name: "todos"}}},
			{Role: "tool", ToolCallID: "t", Content: "ok", Metadata: types.Metadata{"tool_metadata": map[string]any{"todos": []any{map[string]any{"content": "verify", "status": "completed"}}}}},
		}
		for i := 0; i < 12; i++ {
			h = append(h, *types.NewAssistantMessage("推进其他工作"))
		}
		for i := 0; i < 2; i++ {
			r, _, err := New(llm.NewLLMRuntime(&llm.RuntimeConfig{}), nil).MaybeCompact(context.Background(), Request{Mode: ModeDeterministic, Force: true, Phase: phase, History: h})
			require.NoError(t, err)
			require.NotNil(t, r)
			h = r.ReplacementHistory
			s := requireCompactionMessage(t, h).Content
			require.Contains(t, s, "Completed work:\n- [task] verify")
			require.NotContains(t, s, "Pending tasks:")
			for _, m := range h {
				require.NotContains(t, m.Content, "[ ] verify")
			}
		}
	}
}

func TestDeterministicReplacementBudgets(t *testing.T) {
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{})
	h := []types.Message{*types.NewSystemMessage("固定系统消息"), *types.NewUserMessage("核查压缩流程")}
	for i := 0; i < 30; i++ {
		h = append(h, *types.NewUserMessage(fmt.Sprintf("请求%d 必须验证压缩。%s", i, strings.Repeat("示例内容", 75))), *types.NewAssistantMessage(fmt.Sprintf("进展%d %s", i, strings.Repeat("正在检查", 75))))
	}
	h = append(h, *types.NewUserMessage("继续"))
	for _, phase := range []string{PhasePreTurn, PhaseMidTurn} {
		for _, mode := range []string{ModeDeterministic, ModeSummary} {
			for _, limit := range []int{1024, 4096} {
				req := Request{History: h, Force: true, Mode: mode, Phase: phase, ReplacementTokenLimit: limit, CountTokens: rt.CountMessagesTokens}
				r, status, err := New(nil, nil).MaybeCompact(context.Background(), req)
				require.NoError(t, err)
				require.NotNil(t, r, status.Reason)
				require.LessOrEqual(t, r.TokenAfter, limit)
				require.Equal(t, rt.CountMessagesTokens(r.ReplacementHistory), r.TokenAfter)
				require.Equal(t, h[0].Content, r.ReplacementHistory[0].Content)
				require.Contains(t, requireCompactionMessage(t, r.ReplacementHistory).Content, "核查压缩流程")
			}
		}
	}
	store, err := artifact.NewStore(nil)
	require.NoError(t, err)
	req := Request{History: h, SessionID: "budget-test", Force: true, Mode: ModeDeterministic, ReplacementTokenLimit: 5}
	r, status, err := New(rt, &contextmgr.Manager{Ledger: store}).MaybeCompact(context.Background(), req)
	require.NoError(t, err)
	require.Nil(t, r)
	require.Equal(t, "replacement_budget_exceeded", status.Reason)
	checkpoints, err := store.ListCheckpoints(context.Background(), req.SessionID, 10, 0)
	require.NoError(t, err)
	require.Empty(t, checkpoints)
}

func TestDeterministicCheckpointSourceAndIdentity(t *testing.T) {
	store, err := artifact.NewStore(nil)
	require.NoError(t, err)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	provider := &compactTestProvider{name: "p", responseContent: "provider checkpoint"}
	require.NoError(t, rt.RegisterProvider("p", provider))
	c := New(rt, &contextmgr.Manager{Ledger: store})
	compact := func(mode, cmd string) types.Message {
		h := []types.Message{*types.NewUserMessage("核查测试"), {Role: "assistant", ToolCalls: []types.ToolCall{{ID: "a", Name: "shell", Args: map[string]any{"command": cmd}}}}, *types.NewToolMessage("a", "ok")}
		r, _, err := c.MaybeCompact(context.Background(), Request{Provider: "p", Model: "m", SessionID: "cache-test", Force: true, Mode: mode, History: h})
		require.NoError(t, err)
		require.NotNil(t, r)
		r.PublishCommitted()
		return requireCompactionMessage(t, r.ReplacementHistory)
	}
	require.Equal(t, ModeDeterministic, compact(ModeDeterministic, "test alpha").Metadata["summary_source"])
	require.Zero(t, provider.streamCount)
	require.Equal(t, "provider", compact(ModeSummary, "test alpha").Metadata["summary_source"])
	require.Equal(t, 1, provider.streamCount)
	require.Equal(t, "provider", compact(ModeSummary, "test alpha").Metadata["summary_source"])
	require.Equal(t, 1, provider.streamCount)
	compact(ModeSummary, "test beta")
	require.Equal(t, 2, provider.streamCount)
}
