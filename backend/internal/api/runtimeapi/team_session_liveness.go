package runtimeapi

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// sessionManagerLiveness adapts the runtime session manager to the Team Run
// session-liveness check used by preflight and Start.
type sessionManagerLiveness struct {
	handler *Handler
}

// SessionLivenessAvailable reports whether this adapter can perform a real
// existence lookup. The adapter remains installed when the host has not wired
// a SessionManager yet so that a later wiring change does not require
// replacing every Team store; in that state SessionExists deliberately uses
// the non-blocking unknown fallback.
func (c sessionManagerLiveness) SessionLivenessAvailable() bool {
	return c.handler != nil &&
		c.handler.sessionManager != nil &&
		c.handler.sessionManager.GetStorage() != nil
}

// SessionExists reports whether the session id still resolves to a stored
// session. A handler without a session manager cannot verify anything, so it
// reports true (unknown) instead of blocking every Start.
func (c sessionManagerLiveness) SessionExists(ctx context.Context, sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	if !c.SessionLivenessAvailable() {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	storage := c.handler.sessionManager.GetStorage()
	if storage == nil {
		return true
	}
	// Existence checks do not need the transcript. Prefer the metadata-only
	// storage path where available, and keep preflight read-only by checking
	// expiry in memory instead of asking SessionManager.GetMetadata to delete
	// expired rows as a side effect.
	var session *chat.Session
	var err error
	if reader, ok := storage.(chat.SessionStorageMetadataReader); ok {
		session, err = reader.LoadMetadata(ctx, sessionID)
	} else {
		session, err = storage.Load(ctx, sessionID)
	}
	if err != nil {
		return false
	}
	return session != nil && !session.IsExpired()
}

// teamRunSessionLiveness returns the checker to install on the Team store.
func (h *Handler) teamRunSessionLiveness() team.TeamRunSessionLiveness {
	if h == nil {
		return nil
	}
	return sessionManagerLiveness{handler: h}
}
