package supervision

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// P0-4 改动 2：read_agent_result 的有界结构化输出。
func TestBuildReadResultPayloadSections(t *testing.T) {
	record := sampleAgentResultRecord()

	full := BuildReadResultPayload(record, ReadResultArgs{SessionID: "child-1"})
	require.Equal(t, ResultSourceTaskResult, full.Source)
	require.Equal(t, "failed", full.Status)
	require.NotEmpty(t, full.Summary)
	require.Len(t, full.Findings, MaxReadResultFindings)
	require.Len(t, full.Changes, MaxReadResultChanges)
	require.Len(t, full.Errors, MaxReadResultErrors)
	require.NotNil(t, full.Usage)
	require.True(t, full.Truncated, "count caps must flag truncation")

	onlySummary := BuildReadResultPayload(record, ReadResultArgs{
		SessionID: "child-1",
		Sections:  []string{ReadResultSectionSummary},
	})
	require.NotEmpty(t, onlySummary.Summary)
	require.Empty(t, onlySummary.Findings)
	require.Empty(t, onlySummary.Changes)
	require.Empty(t, onlySummary.Errors)
	require.Nil(t, onlySummary.Usage)

	raw, err := json.Marshal(onlySummary)
	require.NoError(t, err)
	require.NotContains(t, string(raw), `"findings"`)
}

func TestBuildReadResultPayloadMaxCharsBudget(t *testing.T) {
	record := sampleAgentResultRecord()
	payload := BuildReadResultPayload(record, ReadResultArgs{
		SessionID: "child-1",
		MaxChars:  400,
	})
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	require.LessOrEqual(t, utf8.RuneCount(raw), 400, "the serialized payload must respect max_chars")
	require.True(t, payload.Truncated)
	require.NotEmpty(t, payload.Status, "the structured skeleton is never dropped")
	require.Equal(t, ResultSourceTaskResult, payload.Source)
}

func TestBuildReadResultPayloadUsageAndIdentity(t *testing.T) {
	finished := time.Date(2026, 9, 17, 11, 30, 0, 0, time.UTC)
	record := AgentResultRecord{
		Source:     ResultSourceMailbox,
		SessionID:  "child-9",
		Status:     "succeeded",
		Summary:    "done",
		Usage:      AgentResultUsage{InputTokens: 10, OutputTokens: 20, TotalTokens: 30},
		FinishedAt: &finished,
	}
	payload := BuildReadResultPayload(record, ReadResultArgs{})
	require.Equal(t, "child-9", payload.SessionID)
	require.Equal(t, ResultSourceMailbox, payload.Source)
	require.NotNil(t, payload.Usage)
	require.Equal(t, 30, payload.Usage.TotalTokens)
	require.NotNil(t, payload.FinishedAt)
	require.False(t, payload.Truncated)
}

func TestNormalizeReadResultSectionsRejectsUnknown(t *testing.T) {
	sections, err := NormalizeReadResultSections([]string{"Summary", "usage", "summary"})
	require.NoError(t, err)
	require.Equal(t, []string{ReadResultSectionSummary, ReadResultSectionUsage}, sections)

	_, err = NormalizeReadResultSections([]string{"everything"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported section")

	all, err := NormalizeReadResultSections(nil)
	require.NoError(t, err)
	require.Nil(t, all)
}

func TestNoResultRecordedPayloadIsActionable(t *testing.T) {
	payload := NoResultRecordedPayload(" child-1 ", " task-1 ")
	require.Equal(t, ResultSourceNone, payload.Source)
	require.Equal(t, "no_result_recorded", payload.ErrorCode)
	require.Equal(t, "child-1", payload.SessionID)
	require.Equal(t, "task-1", payload.TaskID)
	require.Contains(t, payload.NextAction, "subagent_events")
	require.Contains(t, payload.NextAction, "subagent_wait")

	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"source":"none"`)
	require.Contains(t, string(raw), `"error_code":"no_result_recorded"`)
}

func TestBuildReadResultPayloadPendingBindingIsNotFailureGuidance(t *testing.T) {
	record := AgentResultRecord{
		Source:    ResultSourceTaskResult,
		SessionID: "child-1",
		TaskID:    "task-1",
		Status:    ReadResultStatusPendingBinding,
		Summary:   "task task-1 is running; its child session binding/result is not durable yet",
	}

	payload := BuildReadResultPayload(record, ReadResultArgs{})

	require.Equal(t, ReadResultStatusPendingBinding, payload.Status)
	require.Equal(t, ReadResultStatusPendingBinding, payload.ErrorCode)
	require.Empty(t, payload.FailureKind)
	require.Contains(t, payload.NextAction, "still in flight")
	require.NotContains(t, payload.NextAction, "reported failure")
	require.NotContains(t, payload.NextAction, "already produced a deliverable")
	require.False(t, payload.ResultAvailable)
	require.False(t, payload.DoNotRetry)
}

func TestResultBounds(t *testing.T) {
	summary, truncated := BoundResultSummary(strings.Repeat("s", MaxSnapshotResultSummaryRunes+5), false)
	require.True(t, truncated)
	require.Equal(t, MaxSnapshotResultSummaryRunes, len([]rune(summary)))

	summary, truncated = BoundResultSummary("short", false)
	require.False(t, truncated)
	require.Equal(t, "short", summary)

	refs := BoundArtifactRefs([]string{"", "a", "a", strings.Repeat("b", MaxSnapshotArtifactRefChars+1), "c", "d"})
	require.Len(t, refs, MaxSnapshotResultArtifactRefs)
	require.Equal(t, "a", refs[0])
	require.Equal(t, MaxSnapshotArtifactRefChars, len([]rune(refs[1])))

	require.Equal(t, DefaultReadResultMaxChars, ReadResultMaxChars(0))
	require.Equal(t, MinReadResultMaxChars, ReadResultMaxChars(1))
	require.Equal(t, MaxReadResultMaxChars, ReadResultMaxChars(1_000_000))
	require.Equal(t, 1234, ReadResultMaxChars(1234))
}

// 默认视图必须按 max_chars 预算分页，而不是按快照行的 512-rune 上限：
// 一次 12k-rune 的交付物读取不应看起来“只有 512 rune 可用”。
func TestBuildReadResultPayloadDefaultSummaryPageUsesMaxChars(t *testing.T) {
	summary := strings.Repeat("x", 9000)
	record := AgentResultRecord{
		Source:    ResultSourceTaskResult,
		SessionID: "child-1",
		TaskID:    "task-1",
		Status:    "succeeded",
		Summary:   summary,
	}
	payload := BuildReadResultPayload(record, ReadResultArgs{
		SessionID: "child-1",
		Sections:  []string{ReadResultSectionSummary},
	})
	require.NotNil(t, payload.EOF)
	require.False(t, *payload.EOF)
	require.True(t, payload.Truncated)
	require.Equal(t, DefaultReadResultMaxChars, payload.Limit)
	require.Greater(t, len([]rune(payload.Summary)), MaxSnapshotResultSummaryRunes,
		"the default page must not be capped at the per-snapshot-row bound")
	require.Equal(t, 9000, payload.TotalRunes)
	// next_offset must name the exact rune the returned page ends at: the
	// serialized payload budget may trim the requested page, and a stale
	// page boundary would make the next page skip text.
	require.Equal(t, len([]rune(payload.Summary)), payload.NextOffset)

	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	require.LessOrEqual(t, utf8.RuneCount(raw), DefaultReadResultMaxChars,
		"the default page still respects the max_chars budget")

	next := BuildReadResultPayload(record, ReadResultArgs{
		SessionID: "child-1",
		Sections:  []string{ReadResultSectionSummary},
		Offset:    payload.NextOffset,
		Limit:     2000,
	})
	require.Equal(t, payload.NextOffset, next.Offset)
	require.Len(t, []rune(next.Summary), 2000)
	require.Equal(t, payload.NextOffset+2000, next.NextOffset)
	require.False(t, *next.EOF)

	// Two adjacent pages must reconstruct the summary head without a gap.
	combined := payload.Summary + next.Summary
	require.Equal(t, strings.Repeat("x", payload.NextOffset+2000), combined)
}

// sampleAgentResultRecord produces a record that exceeds every count cap so
// the truncation flags are exercised deterministically.
func sampleAgentResultRecord() AgentResultRecord {
	finished := time.Date(2026, 9, 17, 11, 0, 0, 0, time.UTC)
	record := AgentResultRecord{
		Source:     ResultSourceTaskResult,
		TaskID:     "task-1",
		SessionID:  "child-1",
		Status:     "failed",
		Summary:    strings.Repeat("summary ", 80),
		Usage:      AgentResultUsage{TotalTokens: 42, ToolCalls: 3},
		FinishedAt: &finished,
	}
	for i := 0; i < MaxReadResultFindings+2; i++ {
		record.Findings = append(record.Findings, "finding summary")
	}
	for i := 0; i < MaxReadResultChanges+2; i++ {
		record.Changes = append(record.Changes, AgentResultChange{
			Path:         "backend/internal/x.go",
			Summary:      "change",
			Status:       "applied",
			ArtifactRefs: []string{"artifact://change"},
		})
	}
	for i := 0; i < MaxReadResultArtifacts+2; i++ {
		record.Artifacts = append(record.Artifacts, "artifact://ref")
	}
	for i := 0; i < MaxReadResultErrors+2; i++ {
		record.Errors = append(record.Errors, AgentResultError{Code: "TOOL_TIMEOUT", Message: "timed out", Retryable: true})
	}
	return record
}

// F3：失败任务必须能按类别读——父代理据此区分"被中断/超时/工具失败/供应商失败"，
// 而不是把一切都读成同一个 failed。分类保持保守：无法归类记 unknown。
func TestClassifyReadResultFailure(t *testing.T) {
	cases := []struct {
		name   string
		record AgentResultRecord
		want   ReadResultFailureKind
	}{
		{name: "success", record: AgentResultRecord{Success: true, Status: "completed"}, want: ""},
		{name: "canceled run", record: AgentResultRecord{Status: "failed", Errors: []AgentResultError{{Message: "context canceled"}}}, want: ReadResultFailureCanceled},
		{name: "stopped status", record: AgentResultRecord{Status: "stopped"}, want: ReadResultFailureCanceled},
		{name: "timeout", record: AgentResultRecord{Status: "failed", Errors: []AgentResultError{{Message: "execution deadline exceeded"}}}, want: ReadResultFailureTimeout},
		{name: "tool error", record: AgentResultRecord{Status: "failed", Errors: []AgentResultError{{Code: "TOOL_PATH_NOT_FOUND", Message: "path not found: /nope"}}}, want: ReadResultFailureToolError},
		{name: "policy refusal", record: AgentResultRecord{Status: "failed", Errors: []AgentResultError{{Message: "policy: read-only mode refused compound shell command"}}}, want: ReadResultFailurePolicyRefused},
		{name: "provider error", record: AgentResultRecord{Status: "failed", Errors: []AgentResultError{{Message: "provider unavailable"}}}, want: ReadResultFailureProviderError},
		{name: "bare failure", record: AgentResultRecord{Status: "failed"}, want: ReadResultFailureFailed},
		{name: "unrecognized", record: AgentResultRecord{Status: "weird"}, want: ReadResultFailureUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ClassifyReadResultFailure(tc.record))
		})
	}
}

// F3 接线：payload 必须带上 failure_kind；成功记录保持为空（omitempty）。
func TestBuildReadResultPayloadCarriesFailureKind(t *testing.T) {
	payload := BuildReadResultPayload(AgentResultRecord{
		Success: false,
		Status:  "failed",
		Errors:  []AgentResultError{{Code: "TOOL_PATH_NOT_FOUND", Message: "path not found: /nope"}},
	}, ReadResultArgs{})
	require.Equal(t, ReadResultFailureToolError, payload.FailureKind)

	ok := BuildReadResultPayload(AgentResultRecord{Success: true, Status: "completed", Summary: "done"}, ReadResultArgs{})
	require.Empty(t, ok.FailureKind)
}
