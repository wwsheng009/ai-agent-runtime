package supervision

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
)

// TestClassifyBackgroundJobEventPinsTheManagerVocabulary 钉住两侧的事件词表：
// supervision 用纯字符串常量保持包依赖干净，必须与 manager 真正发的事件名一致。
func TestClassifyBackgroundJobEventPinsTheManagerVocabulary(t *testing.T) {
	require.Equal(t, background.MonitorCheckEventType, BackgroundJobMonitorCheckEventType)

	for name, tc := range map[string]struct {
		eventType string
		family    string
	}{
		"completed":      {"completed", BackgroundJobFamilyTerminal},
		"failed":         {"failed", BackgroundJobFamilyTerminal},
		"timed out":      {"timed_out", BackgroundJobFamilyTerminal},
		"monitor check":  {background.MonitorCheckEventType, BackgroundJobFamilyMonitor},
		"monitor spaced": {"  MONITOR_CHECK ", BackgroundJobFamilyMonitor},
		"output":         {"output", BackgroundJobFamilyNone},
		"running":        {"running", BackgroundJobFamilyNone},
		"empty":          {"", BackgroundJobFamilyNone},
	} {
		require.Equal(t, tc.family, ClassifyBackgroundJobEvent(tc.eventType), name)
	}
}

func TestProjectBackgroundJobMonitorValidatesIdentity(t *testing.T) {
	store := newTestStore(t, "job-monitor-invalid")
	ctx := context.Background()
	scheduler := NewWakeScheduler(store, WakeSchedulerConfig{})

	for name, in := range map[string]BackgroundJobMonitorInput{
		"missing job":    {RootScopeID: "root-1", TargetParentSessionID: "parent-1"},
		"missing target": {RootScopeID: "root-1", JobID: "job-1"},
		"missing root":   {TargetParentSessionID: "parent-1", JobID: "job-1"},
	} {
		_, err := ProjectBackgroundJobMonitor(ctx, store, scheduler, in)
		require.Error(t, err, name)
	}

	_, err := ProjectBackgroundJobMonitor(ctx, nil, scheduler, BackgroundJobMonitorInput{
		RootScopeID: "root-1", TargetParentSessionID: "parent-1", JobID: "job-1",
	})
	require.Error(t, err)

	rows, err := store.ListNotifications(ctx, NotificationFilter{RootScopeID: "root-1"})
	require.NoError(t, err)
	require.Empty(t, rows, "an invalid identity must not persist anything")
}
