package commands

import (
	"context"
	"fmt"
	"strings"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
)

// sessionOwnedByAnotherInstanceError reports that a durable session was
// launched by a different, independent aicli instance (terminal/process) and
// therefore must not be materialized as an actor in this process.
//
// Background: the session lease table is keyed by session_id, and the lease
// owner embeds os.Getpid(). Any code path that calls
// SessionHub.GetOrCreate(sessionID) — connector dispatch, supervision replay,
// team mailbox delivery, agent approval routing — could therefore acquire the
// lease of a session that belongs to another terminal, leaving that terminal
// permanently blocked ("session ... is already owned by aicli-actor:...").
// The launch_instance recorded in session metadata is the authoritative
// per-session instance identity; this gate keeps a process from silently
// taking over another instance's session.
type sessionOwnedByAnotherInstanceError struct {
	SessionID string
	Instance  string
}

func (e *sessionOwnedByAnotherInstanceError) Error() string {
	if e == nil {
		return "session belongs to another aicli instance"
	}
	instance := strings.TrimSpace(e.Instance)
	if instance == "" {
		instance = "unknown"
	}
	return fmt.Sprintf(
		"session %s belongs to another aicli instance (%s); resume or finish it in that terminal, or stop that instance before retrying",
		strings.TrimSpace(e.SessionID), instance)
}

// checkSessionActorOwnership gates actor construction for non-base sessions:
//
//   - the base session of this process is always allowed;
//   - child sessions of this process's base session tree are allowed (a CLI
//     host owns the whole subagent tree it spawned);
//   - sessions without a launch_instance (connector-derived sessions, team
//     auto-created sessions, legacy rows) are allowed — they have no
//     independent terminal owner;
//   - sessions whose launch_instance is this very process are allowed;
//   - any other session is rejected before a lease can be acquired.
//
// Reads prefer the metadata-only storage path so a gate check never
// deserializes a large transcript.
func (h *localChatRuntimeHost) checkSessionActorOwnership(ctx context.Context, store runtimechat.SessionStorage, sessionID, baseSessionID string, isBaseSession bool) error {
	if isBaseSession || h == nil || store == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	baseSessionID = strings.TrimSpace(baseSessionID)
	if sessionID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	session, err := loadLocalSessionMetadataForOwnership(ctx, store, sessionID)
	if err != nil || session == nil {
		// Missing/unreadable rows are not ownership conflicts: the actor
		// factory's own durable-row checks (and ensureSession auto-create)
		// keep their existing semantics.
		return nil
	}

	// 1) Child sessions that belong to this host's base session tree.
	if parentID := localChildParentSessionID(session); parentID != "" {
		rootID := localChildRootSessionID(session, parentID)
		if baseSessionID != "" &&
			(strings.EqualFold(parentID, baseSessionID) || strings.EqualFold(rootID, baseSessionID)) {
			return nil
		}
	}

	// 2) Sessions launched by an independent terminal instance.
	instance := strings.TrimSpace(sessionmeta.String(session.Metadata.Context, sessionmeta.LaunchInstance))
	if instance == "" {
		return nil
	}
	if localSessionLaunchInstanceIsCurrent(instance) {
		return nil
	}
	return &sessionOwnedByAnotherInstanceError{SessionID: sessionID, Instance: instance}
}

func loadLocalSessionMetadataForOwnership(ctx context.Context, store runtimechat.SessionStorage, sessionID string) (*runtimechat.Session, error) {
	if reader, ok := store.(runtimechat.SessionStorageMetadataReader); ok {
		return reader.LoadMetadata(ctx, sessionID)
	}
	return store.Load(ctx, sessionID)
}

// localSessionLaunchInstanceIsCurrent reports whether a recorded
// launch_instance (the "pid@started-nanos" form written by launch_invocation)
// belongs to this very process. The full instance string is compared instead
// of only the PID so a reused Windows PID cannot be mistaken for the previous
// owner.
func localSessionLaunchInstanceIsCurrent(instance string) bool {
	instance = strings.TrimSpace(instance)
	if instance == "" {
		return true
	}
	current := strings.TrimSpace(launchProcessInstanceID())
	return current != "" && strings.EqualFold(current, instance)
}
