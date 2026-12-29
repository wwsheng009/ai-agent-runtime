// Package jobfiles defines the files owned by one background job. Both the
// running manager and offline session maintenance use the same deletion rules.
package jobfiles

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Files uses the runner's persisted metadata keys. ID and Log must come
// from the job row itself, never from user-supplied metadata.
type Files struct {
	ID        string `json:"-"`
	Log       string `json:"-"`
	Runner    string `json:"runner_path"`
	Status    string `json:"status_path"`
	Heartbeat string `json:"heartbeat_path"`
}

// RemoveRunner releases control files once the terminal state is committed.
func (f Files) RemoveRunner(root string) error {
	var heartbeatErr error
	if f.Heartbeat != f.Status {
		heartbeatErr = f.remove(root, f.Heartbeat, ".status.heartbeat")
	}
	return errors.Join(heartbeatErr,
		f.remove(root, f.Runner, ".sh", ".ps1", ".cmd"),
		f.remove(root, f.Status, ".status"))
}

// Remove also drops the output backing cursor reads and event replay.
// Retry controls left by older managers or open handles at completion.
func (f Files) Remove(root string) error {
	return errors.Join(f.RemoveRunner(root), f.remove(root, f.Log, ".log"))
}

// Stored paths may come from another manager. Only unlink regular files
// directly under our configured directory with the exact per-job name.
func (f Files) remove(root, path string, suffixes ...string) error {
	if path == "" || root == "" || f.ID == "" || filepath.Base(f.ID) != f.ID {
		return nil
	}
	dir, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	name, err := filepath.Rel(dir, abs)
	if err != nil {
		return nil // different volumes
	}
	for _, suffix := range suffixes {
		if name != f.ID+suffix {
			continue
		}
		info, err := os.Lstat(abs)
		if err == nil && info.Mode().IsRegular() {
			err = os.Remove(abs)
		}
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return nil
}
