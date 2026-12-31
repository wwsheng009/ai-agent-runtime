package commands

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRuntimeHTTPRetentionKeepsLockedFilesInBudget(t *testing.T) {
	root := t.TempDir()
	cutoff := time.Now().Add(-httpLogRetention)
	path := seedHTTPLog(t, root, "locked", "completed", cutoff.Add(-time.Hour))
	name, err := syscall.UTF16PtrFromString(path)
	require.NoError(t, err)
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	require.NoError(t, err)
	defer syscall.CloseHandle(h)

	u := httpLogUsage{dirs: make(map[string]httpDirUsage)}
	require.NoError(t, u.scan(root, "", cutoff))
	require.Equal(t, 1, u.dirs[filepath.Dir(path)].files)
	require.Positive(t, u.bytes)
}
