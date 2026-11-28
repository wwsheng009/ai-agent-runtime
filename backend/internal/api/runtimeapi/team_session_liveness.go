package runtimeapi

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// sessionManagerLiveness adapts the runtime session manager to the Team Run
// session-liveness check used by preflight and Start.
type sessionManagerLiveness struct {
	handler *Handler
}

// SessionExists reports whether the session id still resolves to a stored
// session. A handler without a session manager cannot verify anything, so it
// reports true (unknown) instead of blocking every Start.
func (c sessionManagerLiveness) SessionExists(ctx context.Context, sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	if c.handler == nil || c.handler.sessionManager == nil {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	storage := c.handler.sessionManager.GetStorage()
	if storage == nil {
		return true
	}
	session, err := storage.Load(ctx, sessionID)
	if err != nil {
		return false
	}
	return session != nil
}

// teamRunSessionLiveness returns the checker to install on the Team store.
func (h *Handler) teamRunSessionLiveness() team.TeamRunSessionLiveness {
	if h == nil {
		return nil
	}
	return sessionManagerLiveness{handler: h}
}
