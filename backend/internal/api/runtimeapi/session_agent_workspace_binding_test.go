package runtimeapi

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func seedExplicitWorkspaceParent(t *testing.T, ctx context.Context, handler *Handler, workspace, mode string, roots []string) *chat.Session {
	t.Helper()
	parent := seedParentWorkspace(t, ctx, handler, workspace)
	parent.SetContext(chat.AllowedRootsContextKey, roots)
	parent.SetContext(toolbroker.AgentSessionContextPermissionMode, mode)
	require.NoError(t, handler.sessionManager.Update(ctx, parent))
	return parent
}

func newExplicitWorkspaceController(t *testing.T, handler *Handler) *sessionAgentController {
	t.Helper()
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	// Keep the target outside the OS temp exemption: test directories live under
	// the system temp root, where the directory gate is intentionally silent.
	controller.bindingExternalDirTempRoots = []string{t.TempDir()}
	return controller
}

func TestSessionAgentControllerSpawn_BindsExplicitWorkspaceFromParentAdmission(t *testing.T) {
	ctx := context.Background()
	handler := newSpawnWorkspaceInheritanceHandler(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	parent := seedExplicitWorkspaceParent(t, ctx, handler, parentWorkspace, "dont_ask", []string{sibling})

	controller := newExplicitWorkspaceController(t, handler)
	childID := "explicit-ws-api-child"
	result, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:            childID,
		WorkspacePath: sibling,
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	child, err := handler.sessionManager.GetStorage().Load(ctx, childID)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(sibling), sessionmeta.String(child.Metadata.Context, sessionmeta.WorkspacePath))
	assert.Equal(t, filepath.Clean(sibling), runtimehost.ExtractSessionContext(child).WorkspacePath,
		"a reloaded child must still resolve to the explicit binding")
	assert.Equal(t, parentWorkspace, agentcontrol.ContextString(child, toolbroker.AgentSessionContextParentWorkspacePath))
	assert.Equal(t, filepath.Clean(sibling), result.WorkspacePath)
	raw, _ := child.GetContext(chat.AllowedRootsContextKey)
	assert.Empty(t, chat.SessionAllowedRoots(child), "parent admissions must not be copied to the child: %#v", raw)
}

func TestSessionAgentControllerSpawn_BypassAdmitsExplicitWorkspace(t *testing.T) {
	ctx := context.Background()
	handler := newSpawnWorkspaceInheritanceHandler(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	parent := seedExplicitWorkspaceParent(t, ctx, handler, parentWorkspace, "bypass_permissions", nil)

	controller := newExplicitWorkspaceController(t, handler)
	childID := "explicit-bypass-api-child"
	_, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:            childID,
		WorkspacePath: sibling,
	})
	require.NoError(t, err)

	child, err := handler.sessionManager.GetStorage().Load(ctx, childID)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(sibling), sessionmeta.String(child.Metadata.Context, sessionmeta.WorkspacePath))
	roots := chat.SessionAllowedRoots(child)
	require.Len(t, roots, 1)
	assert.Equal(t, filepath.Clean(sibling), filepath.Clean(roots[0]),
		"bypass must record the new binding on the child, not on the parent")
	assert.Empty(t, chat.SessionAllowedRoots(parent))
}

func TestSessionAgentControllerSpawn_RejectsUnauthorizedExplicitWorkspace(t *testing.T) {
	ctx := context.Background()
	handler := newSpawnWorkspaceInheritanceHandler(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	parent := seedExplicitWorkspaceParent(t, ctx, handler, parentWorkspace, "dont_ask", nil)

	controller := newExplicitWorkspaceController(t, handler)
	childID := "denied-ws-api-child"
	_, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:            childID,
		WorkspacePath: sibling,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not authorized")
	assert.Contains(t, err.Error(), "stage=external_dir")

	_, loadErr := handler.sessionManager.GetStorage().Load(ctx, childID)
	assert.Error(t, loadErr, "a rejected binding must not leave a persisted child session")
}

func TestSessionAgentControllerSpawn_RejectsExplicitWorkspaceWithWorktree(t *testing.T) {
	ctx := context.Background()
	handler := newSpawnWorkspaceInheritanceHandler(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	parent := seedExplicitWorkspaceParent(t, ctx, handler, parentWorkspace, "bypass_permissions", nil)

	controller := newExplicitWorkspaceController(t, handler)
	childID := "worktree-ws-api-child"
	_, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:            childID,
		WorkspacePath: sibling,
		Isolation:     "worktree",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be combined with isolation=worktree")

	_, loadErr := handler.sessionManager.GetStorage().Load(ctx, childID)
	assert.Error(t, loadErr)
}

func TestSessionAgentSnapshotCarriesWorkspaceAndPolicy(t *testing.T) {
	ctx := context.Background()
	handler := newSpawnWorkspaceInheritanceHandler(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	parent := seedExplicitWorkspaceParent(t, ctx, handler, parentWorkspace, "bypass_permissions", nil)
	controller := newExplicitWorkspaceController(t, handler)

	childID := "status-ws-api-child"
	_, err := controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:            childID,
		WorkspacePath: sibling,
	})
	require.NoError(t, err)

	status, err := controller.snapshotWithTerminalRead(ctx, childID, false)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(sibling), status.WorkspacePath)
	assert.Equal(t, "bypass", status.ExternalDirectoryPolicy)
	assert.Equal(t, "workspace", status.EffectiveSandbox)
}

func TestSessionAgentSpawnUsesLiveParentPolicy(t *testing.T) {
	ctx := context.Background()
	handler := newSpawnWorkspaceInheritanceHandler(t)

	parentWorkspace, sibling := t.TempDir(), t.TempDir()
	parent := seedExplicitWorkspaceParent(t, ctx, handler, parentWorkspace, "bypass_permissions", nil)

	livePolicy := runtimepolicy.NewToolExecutionPolicy(nil, false)
	livePolicy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled: true, AllowedPaths: []string{parentWorkspace},
	})
	apiAgent := agent.NewAgent(&agent.Config{Name: "live-parent-policy", Model: "test-model"}, nil)
	apiAgent.SetToolExecutionPolicy(livePolicy)
	actor, err := chat.NewSessionActor(parent.ID, chat.SessionActorConfig{
		Agent:        apiAgent,
		SessionStore: handler.sessionManager.GetStorage(),
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	handler.sessionHub = chat.NewSessionHub(func(string) (*chat.SessionActor, error) {
		return actor, nil
	})
	t.Cleanup(handler.sessionHub.StopAll)
	_, err = handler.sessionHub.GetOrCreate(parent.ID)
	require.NoError(t, err)

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	_, err = controller.Spawn(ctx, parent.ID, toolbroker.SpawnAgentArgs{
		ID:            "live-policy-api-child",
		WorkspacePath: sibling,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stage=policy")
	assert.Contains(t, err.Error(), "retryable=false")
}
