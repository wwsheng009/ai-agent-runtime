package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

var errMailboxTranscriptCommit = errors.New("chat: mailbox transcript commit failed")

// A successful metadata-only Update (remote session proxy) or in-memory
// replacement is not a durable transcript commit. The proof needs an
// independent read of the canonical bytes, not a prompt or a page preview.
type durableTranscriptStore interface {
	SupportsDurableTranscript() bool
	transcriptTail(context.Context, string, int) ([]types.Message, error)
	transcriptContains(context.Context, string, types.Message) (bool, error)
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

func (s *SQLiteSessionStorage) transcriptContains(ctx context.Context, id string, expected types.Message) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("chat: no durable transcript reader")
	}
	if id = strings.TrimSpace(id); id == "" {
		return false, errors.New("chat: transcript session id is empty")
	}
	// identity_hash is indexed and is the same identity the canonical writer
	// uses. It intentionally covers role+content rather than the message id, so
	// decode the matching rows and prove the mailbox identity as well.
	hash := canonicalMessageIdentityHash(expected)
	rows, err := s.db.QueryContext(ctx, `
		SELECT payload_json, artifact_path, byte_count, sha256
		FROM session_messages
		WHERE session_id = ? AND identity_hash = ?
	`, id, hash)
	if err != nil {
		return false, fmt.Errorf("query canonical transcript message: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var inline []byte
		var artifact sql.NullString
		var byteCount int
		var digest string
		if err := rows.Scan(&inline, &artifact, &byteCount, &digest); err != nil {
			return false, fmt.Errorf("scan canonical transcript message: %w", err)
		}
		payload, err := s.readCanonicalPayload(inline, artifact, byteCount, digest)
		if err != nil {
			return false, err
		}
		var stored types.Message
		if err := json.Unmarshal(payload, &stored); err != nil {
			return false, fmt.Errorf("decode canonical transcript message: %w", err)
		}
		if canonicalMailboxReminderEqual(stored, expected) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	// Pre-v2 rows can have a NULL identity_hash. Fall back to the bounded tail
	// for those; a mailbox reminder is appended at the delivery boundary, so it
	// is necessarily near the tail.
	const legacyProofWindow = 1024
	tail, err := s.transcriptTail(ctx, id, legacyProofWindow)
	if err != nil {
		return false, err
	}
	for i := len(tail) - 1; i >= 0; i-- {
		if canonicalMailboxReminderEqual(tail[i], expected) {
			return true, nil
		}
	}
	return false, nil
}

func (s *FileStorage) transcriptContains(ctx context.Context, id string, expected types.Message) (bool, error) {
	session, err := s.Load(ctx, id)
	if err != nil {
		return false, err
	}
	for i := len(session.History) - 1; i >= 0; i-- {
		if canonicalMailboxReminderEqual(session.History[i], expected) {
			return true, nil
		}
	}
	return false, nil
}

// canonicalMailboxReminderEqual proves a delivered mailbox page is durable in
// the canonical transcript. A reminder's message_id is per-injection:
// compaction can drop an unacknowledged reminder and the next delivery attempt
// renders the same mailbox_seq/body with a fresh message_id, while the
// append-only canonical transcript keeps the original row. The durable identity
// of a mailbox page is mailbox_seq plus its substance, not the transient
// message_id.
func canonicalMailboxReminderEqual(stored, expected types.Message) bool {
	if canonicalMessageSubstanceOf(stored) != canonicalMessageSubstanceOf(expected) {
		return false
	}
	seq := strings.TrimSpace(expected.Metadata.GetString("mailbox_seq", ""))
	return seq != "" && strings.TrimSpace(stored.Metadata.GetString("mailbox_seq", "")) == seq
}

func mailboxTranscriptMessageEqual(stored, expected types.Message) bool {
	if !transcriptCommitMessageEqual(stored, expected) {
		return false
	}
	if id := types.MessageID(expected); id != "" && types.MessageID(stored) != id {
		return false
	}
	return stored.Metadata.GetString("mailbox_seq", "") == expected.Metadata.GetString("mailbox_seq", "")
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
	// A mailbox acknowledgement is an assertion about the reminders delivered
	// from the child mailbox, not about the whole prompt projection having the
	// canonical transcript's newest row. Recomputing the canonical writer's
	// append-start heuristics here made the proof disagree with the writer for
	// stale windows, compaction projections, and duplicate prompt identities:
	// the reminder was durable, but the cursor stayed behind and the parent
	// turn was forced into attention_required. Prove the exact reminders the
	// builder contains instead.
	originalMailbox := mailboxReminderMessages(original)
	mailboxMessages := mailboxReminderMessages(prepared)
	for _, expected := range originalMailbox {
		if !mailboxReminderListContains(mailboxMessages, expected) {
			return nil, errors.New("chat: mailbox reminder changed before durable transcript commit")
		}
	}
	if len(mailboxMessages) > 0 {
		type expectedMailboxMessage struct {
			msg types.Message
		}
		want := make([]expectedMailboxMessage, 0, len(mailboxMessages))
		for _, message := range mailboxMessages {
			seqText := strings.TrimSpace(message.Metadata.GetString("mailbox_seq", ""))
			seq, err := strconv.ParseInt(seqText, 10, 64)
			if err != nil || seq <= 0 {
				return nil, errors.New("chat: mailbox reminder has an invalid sequence before durable transcript commit")
			}
			if types.MessageID(message) == "" {
				return nil, errors.New("chat: missing message identity before durable transcript commit")
			}
			want = append(want, expectedMailboxMessage{msg: message})
		}
		sessionID := session.ID
		return func(ctx context.Context) error {
			for _, expected := range want {
				found, err := target.transcriptContains(ctx, sessionID, expected.msg)
				if err != nil {
					return err
				}
				if !found {
					return errors.New("chat: canonical history did not commit the expected transcript tail")
				}
			}
			return nil
		}, nil
	}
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
	// The caller may hold a bounded or stale prompt window (for example a
	// session loaded before an earlier mailbox/assistant append). Deriving the
	// expected tail from that whole window and comparing it to the canonical
	// tail fails even when the genuinely new suffix committed correctly. Anchor
	// the incoming history against the canonical transcript read before Update
	// and verify only the suffix that this commit is expected to append.
	canonicalTail, err := target.transcriptTail(ctx, session.ID, len(prepared)+1)
	if err != nil {
		return nil, err
	}
	expected, err := expectedTranscriptAppend(prepared, canonicalTail)
	if err != nil {
		return nil, err
	}
	if len(expected) < len(prepared)-first {
		expected = prepared[first:]
	}
	type entry struct{ id, role, call, body, mailboxSeq string }
	key := func(msg types.Message) entry {
		return entry{types.MessageID(msg), msg.Role, msg.ToolCallID, msg.Content, msg.Metadata.GetString("mailbox_seq", "")}
	}
	want := make([]entry, len(expected))
	for i, msg := range expected {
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

func mailboxReminderMessages(messages []types.Message) []types.Message {
	out := make([]types.Message, 0, 2)
	for _, message := range messages {
		if strings.TrimSpace(message.Metadata.GetString("mailbox_seq", "")) == "" {
			continue
		}
		out = append(out, *message.Clone())
	}
	return out
}

func mailboxReminderListContains(messages []types.Message, expected types.Message) bool {
	for _, message := range messages {
		if mailboxTranscriptMessageEqual(message, expected) {
			return true
		}
	}
	return false
}

// expectedTranscriptAppend returns the trailing messages that are not yet
// represented in the canonical transcript. The alignment rules are the same
// ones the SQLite writer uses, so a stale prompt window can still prove the
// new suffix without claiming that messages which are already canonical were
// appended by this write.
func expectedTranscriptAppend(prepared, canonicalTail []types.Message) ([]types.Message, error) {
	if len(prepared) == 0 {
		return nil, nil
	}
	if len(canonicalTail) == 0 {
		return prepared, nil
	}
	if start, anchored := identityAlignedAppendStart(prepared, canonicalTail); anchored {
		return prepared[start:], nil
	}
	// A fresh session may contain only the configured system seed while the
	// durable history starts at the first user turn: every prepared row is new.
	for _, message := range canonicalTail {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "system") {
			return nil, errors.New("chat: transcript cannot be aligned with canonical history before durable commit")
		}
	}
	return prepared, nil
}
