//go:build windows

package background

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The original Job Object remains the primary containment mechanism. An
// adopted runner or orphan can predate this manager: assigning a new object
// would miss existing children. Pin the root before taking a process snapshot
// and use the same handles for identity checks and termination, never a second
// lookup by PID (including an external taskkill).
func terminateRecordedProcess(pid int, identity string) error {
	if pid <= 0 {
		return nil
	}
	if pid == os.Getpid() || int(uint32(pid)) != pid {
		return fmt.Errorf("invalid background process %d", pid)
	}
	root, err := openTreeMember(uint32(pid))
	if err != nil || root.handle == 0 {
		return err
	}
	defer windows.CloseHandle(root.handle)
	if identity != "" && identity != processCreationID(root.created) {
		return nil // PID reused: the recorded job is gone.
	}
	var cutoff windows.Filetime
	windows.GetSystemTimeAsFileTime(&cutoff)
	children, err := snapshotChildren()
	if err != nil {
		return fmt.Errorf("snapshot background tree %d: %w", pid, err)
	}
	return root.terminate(children, cutoff)
}

type treeMember struct {
	pid     uint32
	handle  windows.Handle
	created windows.Filetime
}

func openTreeMember(pid uint32) (treeMember, error) {
	const access = windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE
	h, err := windows.OpenProcess(access, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return treeMember{}, nil // already gone
	}
	if err != nil {
		return treeMember{}, fmt.Errorf("open background process %d: %w", pid, err)
	}
	state, err := windows.WaitForSingleObject(h, 0)
	if err != nil || state == windows.WAIT_OBJECT_0 {
		windows.CloseHandle(h)
		return treeMember{}, err
	}
	member := treeMember{pid: pid, handle: h}
	var exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &member.created, &exit, &kernel, &user); err != nil {
		windows.CloseHandle(h)
		return treeMember{}, err
	}
	return member, nil
}

func snapshotChildren() (map[uint32][]uint32, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	children := make(map[uint32][]uint32)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID != 0 && entry.ParentProcessID != 0 {
			children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return children, nil
}

// Visit descendants before their parent. A PID link is not sufficient: a
// process older than this parent belongs to a prior incarnation. A process
// born after the snapshot began may itself be a replacement; skip it too.
func (p treeMember) terminate(children map[uint32][]uint32, cutoff windows.Filetime) error {
	ids := children[p.pid]
	delete(children, p.pid)
	var failures error
	for _, id := range ids {
		if id == windows.GetCurrentProcessId() {
			return fmt.Errorf("background tree contains the current manager")
		}
		child, err := openTreeMember(id)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if child.handle == 0 {
			continue
		}
		if child.created.Nanoseconds() >= p.created.Nanoseconds() && child.created.Nanoseconds() <= cutoff.Nanoseconds() {
			failures = errors.Join(failures, child.terminate(children, cutoff))
		}
		windows.CloseHandle(child.handle)
	}
	if failures != nil {
		// Keep the root discoverable for the reaper instead of attesting a
		// successful tree cleanup merely because the root is gone.
		return failures
	}
	if err := windows.TerminateProcess(p.handle, 1); err != nil {
		// A short-lived child can already be exiting when TerminateProcess
		// returns ERROR_ACCESS_DENIED. Its handle may not be signalled yet.
		// Confirm exit on this same object before abandoning the rest of the
		// tree; never retry the PID or treat access denial itself as success.
		var waitMS uint32
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			waitMS = 100
		}
		if state, waitErr := windows.WaitForSingleObject(p.handle, waitMS); waitErr != nil || state != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("terminate background process %d: %w", p.pid, err)
		}
	}
	return nil
}
