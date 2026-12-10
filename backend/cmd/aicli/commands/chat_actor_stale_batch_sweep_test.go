package commands

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// TestSweepStaleSubagentBatchesOrphansAbandonedBatch pins the periodic recovery
// that startup passes cannot provide. The live incident: a background batch
// whose process died mid-task kept status=running with three running task rows
// and no deadline. The parked parent turn therefore joined a "running" batch
// forever — the agent list showed every child finished while the session stayed
// on "Waiting for subagents" — because the only scanners were the startup
// passes, which had already run before the row went stale.
func TestSweepStaleSubagentBatchesOrphansAbandonedBatch(t *testing.T) {
	store := newDurableTestSubagentBatchStore(t)
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(64)
	host := &localChatRuntimeHost{
		SubagentBatches: store,
		EventStore:      runtimeStore,
		EventBus:        runtimeevents.NewBus(),
	}
	ctx := context.Background()
	now := time.Now().UTC()

	abandoned := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		RootScopeID:     "root-parent",
		ParentSessionID: "parent-abandoned",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		CreatedAt:       now.Add(-3 * time.Hour),
		UpdatedAt:       now.Add(-2 * time.Hour),
		HeartbeatAt:     now.Add(-2 * time.Hour),
		Version:         1,
	}
	fresh := &subagentbatch.SubagentBatch{
		BatchID:         subagentbatch.NewID("batch"),
		RootScopeID:     "root-parent",
		ParentSessionID: "parent-fresh",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		Version:         1,
	}
	for _, batch := range []*subagentbatch.SubagentBatch{abandoned, fresh} {
		// CreateBatch stamps created_at/updated_at/heartbeat_at with the current
		// time, so the intended heartbeat has to be captured first.
		wantHeartbeat := batch.HeartbeatAt
		created, err := store.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{{
			TaskID:  batch.BatchID + "-task",
			BatchID: batch.BatchID,
			Status:  subagentbatch.TaskRunning,
			Role:    "researcher",
			// No child suspension: nothing can resume this task, which is what
			// separates an abandoned worker from a parked-but-resumable one.
			UpdatedAt: wantHeartbeat,
			Version:   1,
		}})
		require.NoError(t, err)
		require.True(t, created)
		// CreateBatch stamps a fresh heartbeat. Age the abandoned row the way a
		// dead worker leaves it, and keep the fresh row heartbeating.
		_, err = store.UpdateBatch(ctx, batch.BatchID, -1, func(current *subagentbatch.SubagentBatch) {
			current.HeartbeatAt = wantHeartbeat
		})
		require.NoError(t, err)
	}

	changed, err := host.sweepStaleSubagentBatches(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, changed, "only the abandoned batch may be reclaimed")

	got, err := store.GetBatch(ctx, abandoned.BatchID)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.True(t, got.Status.Terminal(), "abandoned batch must become terminal, got %s", got.Status)

	live, err := store.GetBatch(ctx, fresh.BatchID)
	require.NoError(t, err)
	require.NotNil(t, live)
	require.Equal(t, subagentbatch.BatchRunning, live.Status, "a heartbeating batch must be left alone")
}
