package shelljob

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
)

func TestForegroundAndPromotedJobFiles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	logDir := filepath.Join(root, "background_logs")
	manager := background.NewManager(background.Config{
		StorePath: filepath.Join(root, "background.sqlite"), LogDir: logDir,
	})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	rt := NewManagerRuntime(manager)
	request := Request{SessionID: "owner", Command: "echo output-marker", WaitTimeout: 20 * time.Second}

	quick, err := Execute(ctx, rt, request)
	require.NoError(t, err)
	require.False(t, quick.Promoted)
	require.Contains(t, quick.Output, "output-marker")
	entries, err := os.ReadDir(logDir)
	require.NoError(t, err)
	require.Empty(t, entries)
	events, err := manager.ListEvents(ctx, quick.JobID, 0, 0)
	require.NoError(t, err)
	require.Empty(t, events)

	// Promotion must retain the original execution and its output source.
	request.WaitTimeout = time.Nanosecond
	promoted, err := Execute(ctx, rt, request)
	require.NoError(t, err)
	require.True(t, promoted.Promoted)
	job, timedOut, err := manager.WaitJob(ctx, promoted.JobID, 20*time.Second)
	require.NoError(t, err)
	require.False(t, timedOut)
	require.Equal(t, background.StatusCompleted, job.Status)
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(logDir)
		return err == nil && len(entries) == 1 && entries[0].Name() == job.ID+".log"
	}, 5*time.Second, 25*time.Millisecond)
	output, err := rt.ReadShell(ctx, job.ID, 0, 1024)
	require.NoError(t, err)
	require.Contains(t, output.Output, "output-marker")
	require.NoError(t, rt.ForgetShell(ctx, job.ID, request.SessionID))
	entries, err = os.ReadDir(logDir)
	require.NoError(t, err)
	require.Empty(t, entries)
}
