package supervision

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestTurnResumeContextCarriesSettledBatchResults pins the fix for the parked
// turn that never settled: the settlement resume must carry the turn's own
// obligation rows so BuildAgentSessionResumePrompt can declare the results ready
// and the host can record the results-consumption receipt. Without it the turn
// re-parks at every run end ("Waiting for subagents · N done", forever).
func TestTurnResumeContextCarriesSettledBatchResults(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "turn-resume-context-batch")
	now := time.Now().UTC().Add(-2 * time.Minute)
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch-resume-1",
		ParentSessionID: "sess-resume",
		ParentTurnID:    "turn-resume",
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       2,
		CompletedCount:  2,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		Version:         1,
	}
	tasks := []subagentbatch.SubagentTaskRecord{
		{TaskID: "task-a", BatchID: batch.BatchID, Status: subagentbatch.TaskSucceeded, OrderIndex: 0, UpdatedAt: now, Version: 1},
		{TaskID: "task-b", BatchID: batch.BatchID, Status: subagentbatch.TaskSucceeded, OrderIndex: 1, UpdatedAt: now, Version: 1},
	}
	created, err := store.CreateBatch(ctx, batch, tasks)
	require.NoError(t, err)
	require.True(t, created)

	record := &subagentbatch.TurnSuspension{
		SessionID:     "sess-resume",
		TurnID:        "turn-resume",
		RootScopeID:   "sess-resume",
		EpisodeID:     "ep-resume",
		ObligationIDs: []string{batch.BatchID},
		ParkedAt:      now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))

	views, err := subagentbatch.JoinObligationViews(ctx, store, record, subagentbatch.ObligationResolvers{})
	require.NoError(t, err)
	verdict := subagentbatch.VerdictFromObligationViews(views)
	require.True(t, verdict.AllTerminal(true))

	resume := NewTurnResumeContext(ctx, store, record, views, verdict, false, nil)
	require.True(t, resume.Terminal, "settlement resume must be terminal")
	require.Equal(t, 1, resume.TotalCount)
	require.Equal(t, 0, resume.PendingCount)
	require.Len(t, resume.Obligations, 1, "the resume must carry the turn's own obligation row")
	require.Equal(t, 2, resume.Obligations[0].Total)
	require.Equal(t, 2, resume.Obligations[0].Completed)
	require.Contains(t, resume.Text, "已全部结束")
	require.Contains(t, resume.Text, "完成 2")
	require.NotEmpty(t, resume.SettlementIdentity)

	prompt, ready := BuildAgentSessionResumePrompt(ctx, "sess-resume", resume, nil)
	require.True(t, ready, "a settled batch cohort must be able to close the results receipt")
	require.Contains(t, prompt, "已全部结束")
}

// TestTurnResumeContextLongDetailListStillReady guards the bound that used to
// re-open the gate: a batch with more tasks/artifacts than the display budget
// must still be reported as a complete, receipt-ready segment.
func TestTurnResumeContextLongDetailListStillReady(t *testing.T) {
	ctx := context.Background()
	store := newAdmissionBatchStore(t, "turn-resume-context-long")
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch-long",
		ParentSessionID: "sess-long",
		ParentTurnID:    "turn-long",
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       40,
		CompletedCount:  40,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		Version:         1,
	}
	tasks := make([]subagentbatch.SubagentTaskRecord, 0, 40)
	for index := 0; index < 40; index++ {
		tasks = append(tasks, subagentbatch.SubagentTaskRecord{
			TaskID:      fmt.Sprintf("task-%02d", index),
			BatchID:     batch.BatchID,
			Status:      subagentbatch.TaskSucceeded,
			ArtifactRef: fmt.Sprintf("artifact-%02d.md", index),
			OrderIndex:  index,
			UpdatedAt:   now,
			Version:     1,
		})
	}
	created, err := store.CreateBatch(ctx, batch, tasks)
	require.NoError(t, err)
	require.True(t, created)
	record := &subagentbatch.TurnSuspension{
		SessionID:     "sess-long",
		TurnID:        "turn-long",
		RootScopeID:   "sess-long",
		EpisodeID:     "ep-long",
		ObligationIDs: []string{batch.BatchID},
		ParkedAt:      now,
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	views, err := subagentbatch.JoinObligationViews(ctx, store, record, subagentbatch.ObligationResolvers{})
	require.NoError(t, err)
	verdict := subagentbatch.VerdictFromObligationViews(views)

	resume := NewTurnResumeContext(ctx, store, record, views, verdict, false, nil)
	require.False(t, resume.Truncated, "an incomplete ledger is the only truncation that blocks the receipt")
	require.Equal(t, 40, resume.Obligations[0].Total)
	require.LessOrEqual(t, len(resume.ArtifactRefs), DefaultConfig().DigestMaxItems)
	_, ready := BuildAgentSessionResumePrompt(ctx, "sess-long", resume, nil)
	require.True(t, ready)
	require.True(t, strings.Contains(resume.Text, "只列了最近的一部分"),
		"a cut detail list must still say so in the prompt text")
}
