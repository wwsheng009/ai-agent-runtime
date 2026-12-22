package commands

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimeserver "github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func newLocalSupervisionTestHost(t *testing.T) *localChatRuntimeHost {
	t.Helper()
	plane, err := runtimeserver.BuildSupervisionControlPlane(t.TempDir(), supervision.Config{}, runtimeserver.SupervisionRuntimeHooks{})
	require.NoError(t, err)
	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	host := &localChatRuntimeHost{
		Supervision:       plane,
		supervisionConfig: supervision.DefaultConfig(),
		TeamStore:         teamStore,
	}
	t.Cleanup(func() {
		_ = plane.Close()
		_ = teamStore.Close()
	})
	// Some tests exercise the local wake dispatcher without constructing the
	// full production host. Stop it before the stores are closed so a queued
	// asynchronous drain cannot race the fixture cleanup.
	t.Cleanup(host.Close)
	return host
}

func TestResolveLocalChatSupervisionDataDir(t *testing.T) {
	session := &ChatSession{SessionDir: t.TempDir()}
	require.Equal(t, filepath.Join(session.SessionDir, "runtime", "supervision"), resolveLocalChatSupervisionDataDir(session, nil))

	ephemeral := &ChatSession{Ephemeral: true}
	require.NotEmpty(t, resolveLocalChatSupervisionDataDir(ephemeral, nil))
}

func TestLocalAgentResultReaderReturnsNoResultObservation(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	controller := newLocalAgentResultReader(host)
	require.NotNil(t, controller)

	result, err := controller.ReadAgentResult(context.Background(), "parent-session", toolbroker.ReadAgentResultArgs{SessionID: "child-1"})
	require.NoError(t, err)
	require.Equal(t, supervision.ResultSourceNone, result.Source)
}

func TestLocalAgentResultReaderRejectsBatchID(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	host.SubagentBatches = newTestSubagentBatchStore(t)
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch-inspect-local",
		RootScopeID:     "parent-session",
		ParentSessionID: "parent-session",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		HeartbeatAt:     now,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	created, err := host.SubagentBatches.CreateBatch(context.Background(), batch, []subagentbatch.SubagentTaskRecord{{
		TaskID:         "task-1",
		BatchID:        batch.BatchID,
		ChildSessionID: "child-1",
		Status:         subagentbatch.TaskRunning,
		OrderIndex:     1,
		UpdatedAt:      now,
		Version:        1,
	}})
	require.NoError(t, err)
	require.True(t, created)

	controller := newLocalAgentResultReader(host)
	require.NotNil(t, controller)
	for _, args := range []toolbroker.ReadAgentResultArgs{
		{SessionID: batch.BatchID},
		{TaskID: batch.BatchID},
	} {
		_, err := controller.ReadAgentResult(context.Background(), "parent-session", args)
		require.ErrorIs(t, err, toolbroker.ErrAgentBatchIDNotSession)
	}
}
