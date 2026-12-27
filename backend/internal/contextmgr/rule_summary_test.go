package contextmgr

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func ruleTool(name string, args map[string]any, text string, md types.Metadata) []types.Message {
	return []types.Message{{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call", Name: name, Args: args}}}, {Role: "tool", ToolCallID: "call", Content: text, Metadata: md}}
}

func TestRuleSummaryToolEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, tool, text string
		md               types.Metadata
		want             string
	}{
		{"ok", "shell", "Exit code: 0\nTimed out: false\nOutput:\nerror in fixture", nil, "PASS"},
		{"exit", "shell", "Exit code: 2\nOutput:\nFAIL", nil, "FAIL"},
		{"metadata", "shell", "Exit code: 0", types.Metadata{"exit_code": float64(3), "success": true}, "FAIL"},
		{"job", "job_output", `{"status":"completed","exit_code":0,"timeout_requested_ms":30,"job_id":"job_a"}`, nil, "PASS"},
		{"job_nonzero", "job_output", `{"status":"completed","exit_code":2,"job_id":"job_b"}`, nil, "FAIL"},
		{"job_pending", "job_output", `{"status":"running","output":"error","job_id":"job_b"}`, nil, "PENDING"},
		{"promoted", "shell", "Command still running", types.Metadata{"timed_out": true, "promoted": true, "job_status": "running", "job_id": "job_b"}, "PENDING"},
		{"job_remote", "job_output", "done", types.Metadata{"state": "completed", "exit_code": new(2)}, "FAIL"},
		{"job_no_exit", "job_output", "truncated", types.Metadata{"status": "completed", "success": true}, ""},
		{"job_watch", "job_monitor", "scheduled", types.Metadata{"success": true, "job_id": "job_b"}, ""},
		{"nested", "shell", "truncated", types.Metadata{"tool_metadata": map[string]any{"exit_code": 2}}, "FAIL"},
		{"job_timeout", "job_output", `{"status":"timed_out","exit_code":0}`, nil, "FAIL"},
		{"tool_error", "view", "", types.Metadata{"tool_error": "file gone"}, "FAIL"},
		{"grep", "grep", "func run() error", nil, ""},
		{"view", "view", "panic: keyword timeout", nil, ""},
		{"clean", "shell", "848 passed / 0 failed / 0 errors", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := ruleTool(tc.tool, nil, tc.text, tc.md)
			for _, s := range []string{BuildRuleSummary(h, RuleSummaryOptions{}), compactMessageText(h, false)} {
				require.Equal(t, tc.want == "FAIL", strings.Contains(s, "- FAIL "), s)
				if tc.want != "" {
					require.Contains(t, s, "- "+tc.want+" ")
				} else {
					require.NotContains(t, s, "Verification results:")
				}
			}
		})
	}
	args := map[string]any{"command": "go test ./..."}
	h := append(ruleTool("shell", args, "Exit code: 2", nil), ruleTool("shell", args, "Exit code: 0", nil)...)
	s := BuildRuleSummary(h, RuleSummaryOptions{})
	require.Contains(t, s, "PASS shell: go test ./...")
	require.NotContains(t, s, "Recent tool failures")
}

func TestRuleSummaryMergesJobStatusAcrossWindows(t *testing.T) {
	h := ruleTool("shell", map[string]any{"command": "go test"}, "still running", types.Metadata{"timed_out": true, "promoted": true, "job_id": "job_a"})
	h = append(h, ruleTool("job_output", nil, `{"job_id":"job_a","status":"completed","exit_code":1}`, nil)...)
	prev := compactMessagesWithContinuation(h, true)
	require.NotNil(t, prev)
	s := BuildRuleSummary([]types.Message{*prev}, RuleSummaryOptions{})
	require.Contains(t, s, "FAIL job: job_a")
	require.NotContains(t, s, "PENDING")
	h = append([]types.Message{*prev}, ruleTool("job_output", nil, `{"job_id":"job_a","status":"completed","exit_code":0}`, nil)...)
	s = BuildRuleSummary(h, RuleSummaryOptions{})
	require.Contains(t, s, "PASS job: job_a")
	require.NotContains(t, s, "FAIL job: job_a")
}

func TestRuleSummaryMutationsAndReferences(t *testing.T) {
	h := ruleTool("view", map[string]any{"files": []any{map[string]any{"file_path": "read-only.go"}}}, "ok", nil)
	h = append(h, ruleTool("apply_patch", map[string]any{"input": "*** Begin Patch\n*** Update File: README.md\n*** End Patch"}, "ok", types.Metadata{"mutated_paths": []any{"README.md"}, "artifact_refs": []string{"art_42"}})...)
	h = append(h, ruleTool("apply_patch", map[string]any{"input": "*** Begin Patch\n*** Add File: failed.go\n*** End Patch"}, "no", types.Metadata{"tool_error": "denied"})...)
	h = append(h, ruleTool("job_output", map[string]any{"job_id": "job_ref_42"}, "ok", nil)...)
	h = append(h, *types.NewUserMessage("session_42 turn_43"))
	s := BuildRuleSummary(h, RuleSummaryOptions{})
	for _, ref := range []string{"read-only.go", "README.md", "failed.go", "art_42", "job_ref_42", "session_42", "turn_43"} {
		require.Contains(t, s, ref)
	}
	require.Contains(t, s, "Modified files:\n- README.md\nRecent tool failures")
	require.NotContains(t, BuildRuleSummary(h, RuleSummaryOptions{Handoff: true}), "README.md")
}

func TestRuleSummaryLatestTasksAndGoal(t *testing.T) {
	stage := func(name, body string) types.Message {
		return types.Message{Role: "assistant", Content: body, Metadata: types.Metadata{"context_stage": name}}
	}
	h := []types.Message{stage("active_goal", "obsolete"), stage("active_goal", "current"), stage("todo_state", "Current todos:\n- [ ] verify"), stage("todo_state", "Current todos:\n- [x] verify"), *types.NewAssistantMessage("下一步：跑回归测试")}
	s := BuildRuleSummary(h, RuleSummaryOptions{})
	require.Contains(t, s, "current")
	require.NotContains(t, s, "obsolete")
	require.NotContains(t, s, "[ ] verify")
	require.Contains(t, s, "Completed work:\n- [task] verify")
	h = append(h, ruleTool("todos", nil, "旧列表", types.Metadata{"todos": []any{map[string]any{"content": "跑回归测试", "status": "completed"}, map[string]any{"content": "上线", "status": "pending"}, map[string]any{"content": "核对文档", "status": "in_progress"}}})...)
	s = BuildRuleSummary(h, RuleSummaryOptions{})
	require.NotContains(t, s, "Remaining work:")
	require.NotContains(t, s, "下一步：跑回归测试")
	require.Contains(t, s, "Completed work:\n- [task] 跑回归测试")
	require.Contains(t, s, "Active tasks:\n- 核对文档")
	require.Contains(t, s, "Pending tasks:\n- 上线")
	prev := stage("compaction", s)
	h = append([]types.Message{prev}, ruleTool("todos", nil, "cleared", types.Metadata{"todos": []any{}})...)
	s = BuildRuleSummary(h, RuleSummaryOptions{})
	require.NotContains(t, s, "Pending tasks:")
	require.NotContains(t, s, "Active tasks:")
}

func TestRuleSummaryLegacyTaskHintsAndInvalidSnapshots(t *testing.T) {
	h := []types.Message{
		{Role: "user", Metadata: types.Metadata{"context_stage": "compaction"}, Content: compactionHeading(false) + "\nRemaining work:\n- - Current todos:\n- - [x] verify\n- Remaining work:\n- - [ ] test\nAssistant progress:\n- Next step: test"},
		{Role: "assistant", Metadata: types.Metadata{"context_stage": "todo_state"}, Content: "Current todos:\n- [x] test"},
		*types.NewAssistantMessage("Next step: test"),
	}
	h = append(h, ruleTool("todos", nil, "", types.Metadata{"todos": []any{}, "success": false})...)
	h = append(h, ruleTool("todos", nil, "", types.Metadata{"todos": []any{map[string]any{"status": "invalid"}}})...)
	s := BuildRuleSummary(h, RuleSummaryOptions{})
	require.Contains(t, s, "Completed work:\n- [task] test")
	require.NotContains(t, s, "Next step: test")
	require.NotContains(t, s, "Remaining work:")
}

func TestRuleSummaryImportsLegacyCompactionWithoutMetadata(t *testing.T) {
	legacy := types.Message{
		Role:    "user",
		Content: types.CompactionSummaryHeading + "\nCurrent goal / recent user requests:\n- inspect the provider\nAssistant progress:\n- found the request path",
	}
	require.True(t, transcriptHasCompactionBoundary([]types.Message{legacy}))
	require.False(t, ledgerHarvestableMessage(legacy))
	quote := *types.NewUserMessage("Explain this marker: " + types.CompactionSummaryHeading)
	require.False(t, transcriptHasCompactionBoundary([]types.Message{quote}))
	require.True(t, ledgerHarvestableMessage(quote))
	summary := BuildRuleSummary([]types.Message{legacy, *types.NewUserMessage("continue the investigation")}, RuleSummaryOptions{})
	require.Contains(t, summary, "Original objective:\n- inspect the provider")
	require.Contains(t, summary, "Assistant progress:\n- found the request path")
	require.Contains(t, summary, "continue the investigation")
	require.Equal(t, 1, strings.Count(summary, types.CompactionSummaryHeading))
}

func TestRuleSummaryImportsContinuedLegacyCompactionAndBoundsLongInput(t *testing.T) {
	legacy := types.Message{
		Role:    "assistant",
		Content: strings.ToUpper(types.CompactionSummaryContinuedHeading) + "\nCurrent goal / recent user requests:\n- inspect the continued handoff\nPrior compacted context:\n- " + strings.Repeat("x", 100000),
	}
	summary := BuildRuleSummary([]types.Message{legacy, *types.NewUserMessage("continue from the handoff")}, RuleSummaryOptions{})
	require.Contains(t, summary, "Original objective:\n- inspect the continued handoff")
	require.Contains(t, summary, "Prior compacted context:\n- xxx")
	require.Contains(t, summary, "continue from the handoff")
	require.Less(t, len(summary), 12000, "legacy input must be bounded before it is re-rendered")
	require.NotContains(t, summary, strings.Repeat("x", 1000))
}
