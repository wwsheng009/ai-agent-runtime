package commands

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func newOwnershipSession(t *testing.T, id, launchInstance string) *runtimechat.Session {
	t.Helper()
	session := runtimechat.NewSession("ownership-user")
	session.ID = id
	if launchInstance != "" {
		sessionmeta.Set(session.Metadata.Context, sessionmeta.LaunchInstance, launchInstance, sessionmeta.LegacyAICLILaunchInstance)
	}
	return session
}

// A standalone session launched by another terminal must never be
// materialized (and leased) by this process: doing so is exactly the
// "one pid owns two session ids" bug.
func TestCheckSessionActorOwnershipRejectsForeignLaunchedSession(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	foreign := newOwnershipSession(t, "session-foreign", "999999@1")
	require.NoError(t, store.Save(ctx, foreign))

	host := &localChatRuntimeHost{SessionStore: store}
	err := host.checkSessionActorOwnership(ctx, store, "session-foreign", "session-base", false)
	var owned *sessionOwnedByAnotherInstanceError
	require.ErrorAs(t, err, &owned)
	require.Equal(t, "session-foreign", owned.SessionID)
	require.Equal(t, "999999@1", owned.Instance)
}

// The base session of this process is always allowed.
func TestCheckSessionActorOwnershipAllowsBaseSession(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	base := newOwnershipSession(t, "session-base", "999999@1")
	require.NoError(t, store.Save(ctx, base))

	host := &localChatRuntimeHost{SessionStore: store}
	require.NoError(t, host.checkSessionActorOwnership(ctx, store, "session-base", "session-base", true))
}

// Child sessions of this host's own tree are allowed even though their launch
// instance does not match (they are spawned programmatically).
func TestCheckSessionActorOwnershipAllowsChildOfBase(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	child := newOwnershipSession(t, "session-child", "999999@1")
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, "session-base")
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, "session-base")
	require.NoError(t, store.Save(ctx, child))

	host := &localChatRuntimeHost{SessionStore: store}
	require.NoError(t, host.checkSessionActorOwnership(ctx, store, "session-child", "session-base", false))
}

// Sessions without a launch_instance (connector-derived, team-created, legacy
// rows) carry no independent terminal owner and stay allowed.
func TestCheckSessionActorOwnershipAllowsInternalSessionWithoutLaunchInstance(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	internal := newOwnershipSession(t, "conn-wechat-chat", "")
	require.NoError(t, store.Save(ctx, internal))

	host := &localChatRuntimeHost{SessionStore: store}
	require.NoError(t, host.checkSessionActorOwnership(ctx, store, "conn-wechat-chat", "session-base", false))
}

// A session whose launch_instance is this very process is allowed.
func TestCheckSessionActorOwnershipAllowsCurrentInstance(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	current := newOwnershipSession(t, "session-current", launchProcessInstanceID())
	require.NoError(t, store.Save(ctx, current))

	host := &localChatRuntimeHost{SessionStore: store}
	require.NoError(t, host.checkSessionActorOwnership(ctx, store, "session-current", "session-base", false))
}

// A session owned by another instance must be rejected before any lease is
// acquired: buildSessionActor returns the ownership error and the lease store
// sees no acquisition.
func TestBuildSessionActorRejectsForeignSessionBeforeLease(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	foreign := newOwnershipSession(t, "session-foreign", "999999@1")
	require.NoError(t, store.Save(ctx, foreign))

	base := &ChatSession{RuntimeSession: &runtimechat.Session{ID: "session-base"}}
	leaseStore := runtimechat.NewInMemoryRuntimeStore(8)
	host := &localChatRuntimeHost{SessionStore: store, LeaseStore: leaseStore}

	_, err := host.buildSessionActor("session-foreign", base, store, nil, "")
	var owned *sessionOwnedByAnotherInstanceError
	require.ErrorAs(t, err, &owned)

	lease, leaseErr := leaseStore.GetLease(ctx, "session-foreign")
	require.NoError(t, leaseErr)
	require.Nil(t, lease, "ownership rejection must not acquire a session lease")
}
