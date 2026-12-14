package commands

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func prepareLocalExplicitWorkspaceParent(t *testing.T, host *localChatRuntimeHost, parentSession *runtimechat.Session, parentWorkspace, mode string, roots []string) {
	t.Helper()
	ctx := context.Background()
	if parentSession.Metadata.Context == nil {
		parentSession.Metadata.Context = map[string]interface{}{}
	}
	sessionmeta.Set(parentSession.Metadata.Context, sessionmeta.WorkspacePath, parentWorkspace)
	parentSession.SetContext(chatAllowedRootsContextKey, roots)
	parentSession.SetContext(toolbroker.AgentSessionContextPermissionMode, mode)
	require.NoError(t, host.SessionStore.Save(ctx, parentSession))
	// Keep the target outside the OS temp exemption: test directories live under
	// the system temp root, where the directory gate is intentionally silent.
	host.ActorRegistry.bindingExternalDirTempRoots = []string{t.TempDir()}
}

func TestLocalActorRegistrySpawn_BindsExplicitWorkspaceFromParentAdmission(t *testing.T) {
	ctx := context.Background()
	host, rootSession, _ := newLocalWorkspaceInheritanceHost(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	prepareLocalExplicitWorkspaceParent(t, host, rootSession, parentWorkspace, "dont_ask", []string{sibling})

	_, err := host.ActorRegistry.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:            "explicit-ws-child",
		WorkspacePath: sibling,
	})
	require.NoError(t, err)

	child, err := host.SessionStore.Load(ctx, "explicit-ws-child")
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(sibling), sessionmeta.String(child.Metadata.Context, sessionmeta.WorkspacePath))
	require.Equal(t, filepath.Clean(sibling), runtimehost.ExtractSessionContext(child).WorkspacePath,
		"a reloaded child must still resolve to the explicit binding")
	require.Equal(t, parentWorkspace, agentcontrol.ContextString(child, toolbroker.AgentSessionContextParentWorkspacePath))
	raw, _ := child.GetContext(chatAllowedRootsContextKey)
	require.Empty(t, normalizePersistedAllowedRoots(raw),
		"an explicit binding must not copy the parent's directory admissions")
}

func TestLocalActorRegistrySpawn_BypassAdmitsExplicitWorkspace(t *testing.T) {
	ctx := context.Background()
	host, rootSession, _ := newLocalWorkspaceInheritanceHost(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	prepareLocalExplicitWorkspaceParent(t, host, rootSession, parentWorkspace, "bypass_permissions", nil)

	_, err := host.ActorRegistry.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:            "explicit-bypass-child",
		WorkspacePath: sibling,
	})
	require.NoError(t, err)

	child, err := host.SessionStore.Load(ctx, "explicit-bypass-child")
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(sibling), sessionmeta.String(child.Metadata.Context, sessionmeta.WorkspacePath))
	raw, _ := child.GetContext(chatAllowedRootsContextKey)
	roots := normalizePersistedAllowedRoots(raw)
	require.Len(t, roots, 1)
	require.Equal(t, filepath.Clean(sibling), filepath.Clean(roots[0]),
		"bypass must record the new binding on the child, not on the parent")
	parentRaw, _ := rootSession.GetContext(chatAllowedRootsContextKey)
	require.Empty(t, normalizePersistedAllowedRoots(parentRaw))
}

func TestLocalActorRegistrySpawn_RejectsUnauthorizedExplicitWorkspace(t *testing.T) {
	ctx := context.Background()
	host, rootSession, _ := newLocalWorkspaceInheritanceHost(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	prepareLocalExplicitWorkspaceParent(t, host, rootSession, parentWorkspace, "dont_ask", nil)

	_, err := host.ActorRegistry.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:            "denied-ws-child",
		WorkspacePath: sibling,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not authorized")
	require.Contains(t, err.Error(), "stage=external_dir")

	_, loadErr := host.SessionStore.Load(ctx, "denied-ws-child")
	require.Error(t, loadErr, "a rejected binding must not leave a persisted child session")
}

func TestLocalActorRegistrySpawn_RejectsExplicitWorkspaceWithWorktree(t *testing.T) {
	ctx := context.Background()
	host, rootSession, _ := newLocalWorkspaceInheritanceHost(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	prepareLocalExplicitWorkspaceParent(t, host, rootSession, parentWorkspace, "bypass_permissions", nil)

	_, err := host.ActorRegistry.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:            "worktree-ws-child",
		WorkspacePath: sibling,
		Isolation:     "worktree",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot be combined with isolation=worktree")

	_, loadErr := host.SessionStore.Load(ctx, "worktree-ws-child")
	require.Error(t, loadErr)
}

func TestLocalActorStatusCarriesWorkspaceAndPolicy(t *testing.T) {
	ctx := context.Background()
	host, rootSession, _ := newLocalWorkspaceInheritanceHost(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	prepareLocalExplicitWorkspaceParent(t, host, rootSession, parentWorkspace, "bypass_permissions", nil)

	_, err := host.ActorRegistry.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:            "status-ws-child",
		WorkspacePath: sibling,
	})
	require.NoError(t, err)

	status, err := host.ActorRegistry.agentSnapshot(ctx, "status-ws-child")
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(sibling), status.WorkspacePath)
	require.Equal(t, "bypass", status.ExternalDirectoryPolicy)
	require.Equal(t, "workspace", status.EffectiveSandbox)
}
