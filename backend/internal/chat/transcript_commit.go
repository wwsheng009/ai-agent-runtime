package chat

import (
	"context"
	"errors"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// A successful metadata-only Update (remote session proxy) or in-memory
// replacement is not a durable transcript commit. The proof needs an
// independent read of the canonical bytes, not a prompt or a page preview.
type durableTranscriptStore interface {
	SupportsDurableTranscript() bool
	transcriptTail(context.Context, string, int) ([]types.Message, error)
}

func persistentTranscriptPath(dsn string) bool {
	path, ok := sqliteutil.FilePathFromDSN(dsn)
	return ok && !sqliteutil.IsMemoryDSN(dsn) && !sqliteutil.IsMemoryDSN(path)
}

func (s *SQLiteSessionStorage) SupportsDurableTranscript() bool {
	return s != nil && s.db != nil && persistentTranscriptPath(s.cfg.Path)
}

func (s *SQLiteSessionStorage) transcriptTail(ctx context.Context, id string, n int) ([]types.Message, error) {
	// A URI can disguise an in-memory database (e.g. escaped mode=memory).
	// Verify the actual main database, not just the configured path.
	var file string
	if err := s.db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return nil, err
	}
	if strings.TrimSpace(file) == "" {
		return nil, errors.New("chat: transcript database has no persistent backing file")
	}
	return s.loadCanonicalTailMessages(ctx, s.db, id, n)
}

func transcriptTarget(ctx context.Context, store SessionStorage) (durableTranscriptStore, error) {
	if lazy, ok := store.(*lazySessionStorage); ok {
		if lazy == nil || !persistentTranscriptPath(lazy.cfg.Path) {
			return nil, errors.New("chat: no persistent transcript path")
		}
		// Use the same cancellable open lock as Update. A concurrent reader
		// must not make an otherwise durable target appear non-persistent.
		openCtx, cancel := context.WithTimeout(ctx, lazy.cfg.BusyTimeout)
		defer cancel()
		inner, err := lazy.ensure(openCtx)
		if err != nil {
			return nil, err
		}
		store = inner
	}
	target, ok := store.(durableTranscriptStore)
	if !ok || !target.SupportsDurableTranscript() {
		return nil, errors.New("chat: no durable transcript reader")
	}
	return target, nil
}

func (s *FileStorage) SupportsDurableTranscript() bool {
	return s != nil && strings.TrimSpace(s.dir) != ""
}

func (s *FileStorage) transcriptTail(ctx context.Context, id string, n int) ([]types.Message, error) {
	session, err := s.Load(ctx, id)
	if err != nil {
		return nil, err
	}
	return session.History[max(0, len(session.History)-n):], nil
}

// PrepareTranscriptCommit freezes the expected tail after host filtering and
// identity assignment, BEFORE Update can change the supplied session. Run the
// returned check only after a successful write, before acknowledging the read.
func PrepareTranscriptCommit(ctx context.Context, store SessionStorage, session *Session, original []types.Message) (func(context.Context) error, error) {
	if session == nil || !session.HistoryLoaded ||
		strings.TrimSpace(session.ID) == "" || len(original) == 0 || len(session.visibleHistory()) == 0 {
		return nil, errors.New("chat: durable transcript commit requires a persistent history target and nonempty history")
	}
	target, err := transcriptTarget(ctx, store)
	if err != nil {
		return nil, err
	}
	prepared := session.visibleHistory()
	first := len(prepared) - 1
	j := first
	for i := len(original) - 1; i >= 0 && original[i].Role != "assistant"; i-- {
		if original[i].Role != "tool" {
			continue
		}
		for j >= 0 && prepared[j].Role != "tool" && prepared[j].Role != "assistant" {
			j--
		}
		id := types.MessageID(original[i])
		if j < 0 || prepared[j].Role != "tool" || prepared[j].ToolCallID != original[i].ToolCallID ||
			prepared[j].Content != original[i].Content || (id != "" && types.MessageID(prepared[j]) != id) {
			return nil, errors.New("chat: tool result changed before durable transcript commit")
		}
		first = j
		j--
	}
	type entry struct{ id, role, call, body string }
	key := func(m types.Message) entry { return entry{types.MessageID(m), m.Role, m.ToolCallID, m.Content} }
	want := make([]entry, len(prepared)-first)
	for i, msg := range prepared[first:] {
		want[i] = key(msg)
		if want[i].id == "" {
			return nil, errors.New("chat: missing message identity before durable transcript commit")
		}
	}
	sessionID := session.ID
	return func(ctx context.Context) error {
		rows, err := target.transcriptTail(ctx, sessionID, len(want))
		if err != nil {
			return err
		}
		for i, expected := range want {
			if i >= len(rows) || key(rows[i]) != expected {
				return errors.New("chat: canonical history did not commit the expected transcript tail")
			}
		}
		return nil
	}, nil
}
