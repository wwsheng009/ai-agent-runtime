package commands

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestLocalSubagentBatchStartupReplayDoesNotEmitHistoricalEvents(t *testing.T) {
	store := newTestSubagentBatchStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-historical-replay",
		ParentSessionID: "parent-replay",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       1,
		CompletedCount:  1,
		CreatedAt:       now,
		UpdatedAt:       now,
		FinishedAt:      &now,
		HeartbeatAt:     now,
		Version:         1,
	}, []subagentbatch.SubagentTaskRecord{{
		TaskID: "task-replay", BatchID: "batch-historical-replay",
		Status: subagentbatch.TaskSucceeded, OrderIndex: 0, UpdatedAt: now, Version: 1,
	}})
	require.NoError(t, err)
	require.True(t, created)

	bus := runtimeevents.NewBusWithRetention(64)
	host := &localChatRuntimeHost{
		BaseSession: &ChatSession{RuntimeSession: &runtimechat.Session{ID: "parent-replay"}},
		EventBus:    bus,
	}
	var emitted []string
	unsubscribe := bus.SubscribeCancelable("", func(event runtimeevents.Event) {
		if strings.HasPrefix(event.Type, "subagent.batch.") {
			emitted = append(emitted, event.Type)
		}
	})
	defer unsubscribe()

	// Empty parentSessionID exercises the host fallback; replay must use the
	// current session and must not publish historical terminal events as new.
	localSubagentBatchStartupReplay(ctx, host, store, "", 10)
	require.Empty(t, emitted)
}
