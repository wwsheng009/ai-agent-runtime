package runtimeapi

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type sessionLivenessErrorStorage struct {
	chat.SessionStorage
	err error
}

func (s sessionLivenessErrorStorage) Load(context.Context, string) (*chat.Session, error) {
	return nil, s.err
}

func TestSessionManagerLivenessUnknownWithoutQueryableStorage(t *testing.T) {
	ctx := context.Background()
	handler := &Handler{}
	checker := sessionManagerLiveness{handler: handler}

	require.False(t, checker.SessionLivenessAvailable())
	require.True(t, checker.SessionExists(ctx, "session-unknown"),
		"missing runtime wiring is unknown and must not block every Run")

	// A manager without storage is still not a queryable session source.
	handler.sessionManager = &chat.SessionManager{}
	require.False(t, checker.SessionLivenessAvailable())
	require.True(t, checker.SessionExists(ctx, "session-unknown"))
}

func TestSessionManagerLivenessUsesStorageAndFailsClosedOnReadError(t *testing.T) {
	ctx := context.Background()
	handler := &Handler{}
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(manager.Stop)
	handler.sessionManager = manager
	checker := sessionManagerLiveness{handler: handler}

	session, err := manager.Create(ctx, "session-liveness-user")
	require.NoError(t, err)
	require.True(t, checker.SessionLivenessAvailable())
	require.True(t, checker.SessionExists(ctx, session.ID))
	require.False(t, checker.SessionExists(ctx, "session-does-not-exist"))

	errorManager := chat.NewSessionManager(sessionLivenessErrorStorage{
		SessionStorage: chat.NewInMemoryStorage(),
		err:            errors.New("session storage unavailable"),
	}, nil)
	t.Cleanup(errorManager.Stop)
	handler.sessionManager = errorManager
	require.True(t, checker.SessionLivenessAvailable())
	require.False(t, checker.SessionExists(ctx, "session-read-error"),
		"an actual storage error must fail closed for the preflight blocker")
}

func TestTeamRunSessionLivenessCapabilityRequiresQueryableStorage(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		Path: filepath.Join(t.TempDir(), "team-session-liveness-capability.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	require.Equal(t, "unsupported",
		teamRunCapabilities(store)["worker_session_liveness"],
		"the checker is installed, but no SessionManager/storage is queryable")

	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(manager.Stop)
	handler.SetSessionManager(manager)
	require.Equal(t, "supported",
		teamRunCapabilities(store)["worker_session_liveness"])
}
