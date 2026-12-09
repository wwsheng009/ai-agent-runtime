package supervision

import (
	"sort"
	"testing"
)

// TestJoinTerminalStatusesDerivedFromTable pins that the enumeration and the
// terminal-lookup table are the same source: every enumerated status must be
// terminal, every terminal status must be enumerated, and the output is sorted
// and duplicate-free.
func TestJoinTerminalStatusesDerivedFromTable(t *testing.T) {
	listed := JoinTerminalStatuses()
	if !sort.StringsAreSorted(listed) {
		t.Fatalf("JoinTerminalStatuses must be sorted, got %v", listed)
	}
	seen := make(map[string]struct{}, len(listed))
	for _, status := range listed {
		if _, dup := seen[status]; dup {
			t.Fatalf("duplicate terminal status %q", status)
		}
		seen[status] = struct{}{}
		if !RunStatusTerminal(status) {
			t.Fatalf("enumerated status %q is not terminal per the table", status)
		}
	}
	if len(listed) != len(runTerminalStatuses) {
		t.Fatalf("enumeration length %d != table length %d", len(listed), len(runTerminalStatuses))
	}
	for status := range runTerminalStatuses {
		if _, ok := seen[status]; !ok {
			t.Fatalf("terminal status %q is in the table but missing from the enumeration", status)
		}
	}
}

// TestLiveRunStatusesAreNotTerminal is the inverse guard: no live status may be
// enumerated as terminal, which would prematurely settle a parent turn.
func TestLiveRunStatusesAreNotTerminal(t *testing.T) {
	for _, status := range []string{
		RunStatusQueued, RunStatusRunning, RunStatusWaitingApproval, RunStatusWaitingInput,
	} {
		if RunStatusTerminal(status) {
			t.Fatalf("live status %q must not be terminal", status)
		}
		for _, terminal := range JoinTerminalStatuses() {
			if terminal == status {
				t.Fatalf("live status %q must not appear in the terminal enumeration", status)
			}
		}
	}
}
