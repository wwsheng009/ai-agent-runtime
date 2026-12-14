package commands

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestSkillCatalogVisibilityOptionsUsesSessionBinding(t *testing.T) {
	workspace, admitted := t.TempDir(), t.TempDir()
	session := &ChatSession{RuntimeSession: runtimechat.NewSession("user")}
	session.RuntimeSession.SetContext(sessionmeta.WorkspacePath, workspace)
	session.RuntimeSession.SetContext(toolbroker.AgentSessionContextPermissionMode, "bypass_permissions")
	session.RuntimeSession.SetContext(chatAllowedRootsContextKey, []string{admitted})
	session.ToolPolicy = runtimepolicy.NewToolExecutionPolicy(nil, false)

	opts := skillCatalogVisibilityOptions(session)
	require.Equal(t, workspace, opts.WorkspaceRoot)
	require.Equal(t, "bypass_permissions", opts.PermissionMode)
	require.Equal(t, []string{admitted}, opts.AllowedRoots)
	require.NotNil(t, opts.ToolAllowed)
	require.True(t, opts.ToolAllowed("view"))
	require.Nil(t, opts.StaticSandboxAllows, "a policy without sandbox layers must not invent one")
}

func TestSkillCatalogVisibilityOptionsDeniesViewWhenPolicyDoes(t *testing.T) {
	session := &ChatSession{RuntimeSession: runtimechat.NewSession("user")}
	policy := runtimepolicy.NewToolExecutionPolicy(nil, false)
	policy.DeniedTools = map[string]bool{"view": true}
	session.ToolPolicy = policy

	opts := skillCatalogVisibilityOptions(session)
	require.NotNil(t, opts.ToolAllowed)
	require.False(t, opts.ToolAllowed("view"))
}

func TestSkillCatalogVisibilityOptionsWithoutSession(t *testing.T) {
	opts := skillCatalogVisibilityOptions(nil)
	require.Equal(t, "default", opts.PermissionMode)
	require.Empty(t, opts.WorkspaceRoot)
}

func TestChatSessionToolPolicyPrefersLiveActor(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	session := runtimechat.NewSession("policy-test-user")
	require.NoError(t, store.Save(ctx, session))

	livePolicy := runtimepolicy.NewToolExecutionPolicy(nil, true)
	apiAgent := agent.NewAgent(&agent.Config{Name: "live-policy", Model: "test-model"}, nil)
	apiAgent.SetToolExecutionPolicy(livePolicy)
	actor, err := runtimechat.NewSessionActor(session.ID, runtimechat.SessionActorConfig{
		Agent:        apiAgent,
		SessionStore: store,
	})
	require.NoError(t, err)

	hub := runtimechat.NewSessionHub(func(string) (*runtimechat.SessionActor, error) {
		return actor, nil
	})
	t.Cleanup(hub.StopAll)
	_, err = hub.GetOrCreate(session.ID)
	require.NoError(t, err)

	chatSession := &ChatSession{
		RuntimeSession:   session,
		ToolPolicy:       runtimepolicy.NewToolExecutionPolicy(nil, false),
		LocalRuntimeHost: &localChatRuntimeHost{SessionHub: hub},
	}
	require.Same(t, livePolicy, chatSessionToolPolicy(chatSession),
		"host preflight must use the main agent's live policy, not the session fallback")
}
