package toolbroker

import "testing"

func TestSpawnAgentPermissionReadOnlyInheritsParentMode(t *testing.T) {
	for _, mode := range []string{"", "default", "accept_edits", "dont_ask", "plan", "bypass_permissions"} {
		child := ResolveSpawnAgentPermissionPolicy(SpawnAgentArgs{ReadOnly: true}, mode)
		if child.PermissionMode != mode || !child.ReadOnly {
			t.Errorf("parent %q: got mode %q, read_only=%t", mode, child.PermissionMode, child.ReadOnly)
		}
	}
	child := ResolveSpawnAgentPermissionPolicy(SpawnAgentArgs{ReadOnly: true, PermissionMode: "plan"}, "bypass_permissions")
	if child.PermissionMode != "plan" {
		t.Errorf("explicit plan changed to %q", child.PermissionMode)
	}
}
