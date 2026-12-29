package background

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func legacyDetachedJob(t *testing.T, dir string) Job {
	t.Helper()
	const id = "job_legacy"
	write := func(ext, content string) string {
		path := filepath.Join(dir, id+ext)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	return Job{
		ID: id, SessionID: "session", Kind: "shell", Command: "echo legacy",
		Status: StatusRunning, CreatedAt: time.Now().UTC(),
		LogPath: write(".log", "legacy output"),
		Metadata: map[string]interface{}{
			backgroundMetaPID:           2147483646,
			backgroundMetaRunnerPath:    write(".sh", "legacy runner"),
			backgroundMetaStatusPath:    write(".status", "7"),
			backgroundMetaHeartbeatPath: write(".status.heartbeat", "12345"),
		},
	}
}

func TestLegacyRunnerRecoveryRetainsOnlyReplayableOutput(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "jobs.db")
	store, err := NewSQLiteStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	job := legacyDetachedJob(t, dir)
	require.NoError(t, store.SaveJob(ctx, job))
	// The first owner indexed this chunk before disconnecting. On recovery
	// the tailer starts at EOF so existing events must remain readable.
	require.NoError(t, store.AppendEvent(ctx, job.ID, "output", map[string]interface{}{
		"offset": 0, "size": len("legacy output"), "chunk": "legacy output",
	}))
	require.NoError(t, store.Close())

	cfg := Config{StorePath: path, LogDir: dir}
	manager := NewManager(cfg)
	require.NoError(t, manager.Close())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, job.ID+".log", entries[0].Name())

	// A second restart must not need any of the runner files to serve
	// output cursors, the exit code, or log-backed event replay.
	reader := NewManager(cfg)
	t.Cleanup(func() { require.NoError(t, reader.Close()) })
	out, err := reader.ReadOutput(ctx, TaskOutputArgs{JobID: job.ID, Offset: 7})
	require.NoError(t, err)
	require.Equal(t, "output", out.Output)
	require.Equal(t, string(StatusCompleted), out.Status)
	require.NotNil(t, out.ExitCode)
	require.Equal(t, 7, *out.ExitCode)
	events, err := reader.ListEvents(ctx, job.ID, 0, 0)
	require.NoError(t, err)
	var chunks string
	for _, event := range events {
		if text, ok := event.Payload["chunk"].(string); ok {
			chunks += text
		}
	}
	require.Equal(t, "legacy output", chunks)
	require.NoError(t, reader.ForgetJob(ctx, job.ID, job.SessionID))
	require.NoFileExists(t, job.LogPath)
}

type failingTerminalStore struct{ Store }

func (failingTerminalStore) UpdateJob(context.Context, Job) error {
	return errors.New("disk full")
}

func TestTerminalWriteFailureKeepsRunnerEvidence(t *testing.T) {
	dir := t.TempDir()
	job := legacyDetachedJob(t, dir)
	job.Status = StatusCompleted
	managed := &managedJob{info: job}
	manager := &Manager{store: failingTerminalStore{}, logDir: dir, jobs: map[string]*managedJob{job.ID: managed}}
	manager.finishTerminalJob(managed)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 4)
}

func TestForgetRollbackPreservesEventsAndFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	manager := NewManager(Config{StorePath: filepath.Join(t.TempDir(), "jobs.db"), LogDir: dir})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	store := manager.store.(*SQLiteStore)
	job := legacyDetachedJob(t, dir)
	job.Status = StatusCompleted
	require.NoError(t, store.SaveJob(ctx, job))
	require.NoError(t, store.AppendEvent(ctx, job.ID, "completed", nil))
	_, err := store.db.ExecContext(ctx, `CREATE TRIGGER reject_delete BEFORE DELETE ON background_jobs
		BEGIN SELECT RAISE(ABORT, 'delete rejected'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, manager.ForgetJob(ctx, job.ID, job.SessionID), "delete rejected")
	events, err := manager.ListEvents(ctx, job.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 4)
	_, err = store.db.ExecContext(ctx, "DROP TRIGGER reject_delete")
	require.NoError(t, err)
	require.NoError(t, manager.ForgetJob(ctx, job.ID, job.SessionID))
	entries, err = os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestForgetRefusesUnownedFiles(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	paths := []string{
		filepath.Join(other, "job_one.log"),
		filepath.Join(dir, "job_two.sh"),
		filepath.Join(dir, "job_one.txt"),
		filepath.Join(dir, "job_one.status.heartbeat"),
	}
	for _, path := range paths[:3] {
		require.NoError(t, os.WriteFile(path, []byte("keep"), 0o600))
	}
	require.NoError(t, os.Mkdir(paths[3], 0o700))
	job := Job{ID: "job_one", Status: StatusCompleted, LogPath: paths[0],
		Metadata: map[string]interface{}{
			backgroundMetaRunnerPath: paths[1], backgroundMetaStatusPath: paths[2], backgroundMetaHeartbeatPath: paths[3],
		},
	}
	manager := &Manager{logDir: dir, jobs: map[string]*managedJob{job.ID: {info: job}}}
	require.NoError(t, manager.ForgetJob(context.Background(), job.ID, ""))
	for _, path := range paths[:3] {
		require.FileExists(t, path)
	}
	require.DirExists(t, paths[3])
}
