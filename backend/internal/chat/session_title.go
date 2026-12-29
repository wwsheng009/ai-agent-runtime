package chat

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

const sessionTitleSourceGenerated = "generated"

func protectedSessionTitle(source string) bool {
	return source == sessionTitleSourceManual || source == sessionTitleSourceGenerated
}

// A generation result is a conditional title-only change, never a save of
// the actor's (possibly stale) history, summary or activity timestamps.
type titleTarget struct {
	id, userID, provisional string
	created                 time.Time
	generation              int64
}

type generatedTitleStore interface {
	setGeneratedTitle(context.Context, titleTarget, string) (bool, error)
}

func provisionalTitle(m SessionMetadata) bool {
	return m.TitleSource == sessionTitleSourceDerived || (m.TitleSource == "" && strings.TrimSpace(m.Title) == "")
}

func firstTitlePrompt(s *Session, turnID string) bool {
	if !provisionalTitle(s.Metadata) || s.CanonicalMessageCount > len(s.History) || len(s.visibleHistory()) != len(s.History) {
		return false
	}
	for _, key := range []string{"agent_parent_session_id", ContextForkParentSessionID, ContextCompactParentSessionID, ContextCompactBoundary} {
		if value, ok := s.GetContext(key); ok && value != nil && value != "" {
			return false
		}
	}
	// CLI may already have persisted this exact user turn. Count usable
	// user rows rather than relying on appendPrompt or total message count.
	for i, msg := range s.History {
		if msg.Role != "user" || strings.TrimSpace(msg.Content) == "" || isContextManagementArtifact(msg) || shouldIgnoreDerivedTitleContent(msg.Content) {
			continue
		}
		return i == len(s.History)-1 && types.TurnID(msg) == turnID
	}
	return false
}

func (a *SessionActor) withSessionTitle(ctx context.Context, s *Session, cmd SubmitPrompt, turnID, prompt string) context.Context {
	store, ok := a.sessionStore.(generatedTitleStore)
	if !ok || cmd.TriggerTurnAuto || cmd.mailboxInstruction != nil || !firstTitlePrompt(s, turnID) {
		return ctx
	}
	if meta := cmd.RunMeta; meta != nil {
		if meta.Team != nil {
			return ctx
		}
		switch meta.Source {
		case "", "cli", "web", "frontend", "agent_chat", "api":
		default:
			return ctx
		}
	}
	target := newTitleTarget(s)
	return llm.WithSessionTitle(ctx, s.ID, prompt, func(ctx context.Context, title string) {
		if shouldIgnoreDerivedTitleContent(title) {
			return
		}
		if changed, err := store.setGeneratedTitle(ctx, target, title); err == nil && changed {
			a.notifySessionTitleUpdated()
		}
	})
}

func newTitleTarget(s *Session) titleTarget {
	return titleTarget{id: s.ID, userID: s.UserID, provisional: s.Metadata.Title, created: s.CreatedAt, generation: max(1, s.SessionGeneration)}
}

func (t titleTarget) apply(s *Session, title string) bool {
	if s == nil || !provisionalTitle(s.Metadata) || s.Metadata.Title != t.provisional || !s.CreatedAt.Equal(t.created) ||
		s.UserID != t.userID || max(1, s.SessionGeneration) != t.generation {
		return false
	}
	s.Metadata.Title, s.Metadata.TitleSource = title, sessionTitleSourceGenerated
	return true
}

// A chat checkpoint written after the title request must not undo either a
// generated title or a concurrent manual rename. Explicit renames still win.
func preserveStoredTitle(incoming *SessionMetadata, stored SessionMetadata) {
	if incoming.TitleSource != sessionTitleSourceManual && protectedSessionTitle(stored.TitleSource) {
		incoming.Title, incoming.TitleSource = stored.Title, stored.TitleSource
	}
}

func (s *InMemoryStorage) setGeneratedTitle(ctx context.Context, t titleTarget, title string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return t.apply(s.sessions[t.id], title), nil
}

func (s *FileStorage) setGeneratedTitle(ctx context.Context, t titleTarget, title string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	current, err := s.readSessionLocked(t.id)
	if err != nil || !t.apply(current, title) {
		return false, err
	}
	err = s.writeSessionLocked(current)
	return err == nil, err
}

func (s *SQLiteSessionStorage) setGeneratedTitle(ctx context.Context, t titleTarget, title string) (bool, error) {
	// The dedicated preview columns are authoritative on read. Match both
	// source and value: even a rename to the provisional text must win.
	result, err := s.db.ExecContext(ctx, `UPDATE sessions SET title = ?, title_source = ?
		WHERE id = ? AND user_id = ? AND created_at = ? AND session_generation = ?
		AND purge_state = 'active' AND title = ? AND (title_source = 'derived' OR (title_source = '' AND title = ''))`,
		title, sessionTitleSourceGenerated, t.id, t.userID, t.created.UTC().Format(time.RFC3339Nano), t.generation, t.provisional)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *lazySessionStorage) setGeneratedTitle(ctx context.Context, t titleTarget, title string) (bool, error) {
	store, err := s.ensure(ctx)
	if err != nil {
		return false, err
	}
	if writer, ok := store.(generatedTitleStore); ok {
		return writer.setGeneratedTitle(ctx, t, title)
	}
	return false, nil
}
