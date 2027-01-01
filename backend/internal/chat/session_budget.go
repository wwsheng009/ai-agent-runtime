package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

func WithBudgetOwner(ctx context.Context, storage SessionStorage, id string) context.Context {
	store, _ := storage.(historyguard.BudgetStore)
	return historyguard.WithBudgetStore(ctx, store, id)
}
func (s *InMemoryStorage) BudgetData(ctx context.Context, id string, update func([]byte) ([]byte, error)) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if update == nil {
		return s.budgets[id], nil
	}
	if s.budgets == nil {
		s.budgets = map[string][]byte{}
	}
	data, err := update(s.budgets[id])
	if err == nil {
		s.budgets[id] = data
	}
	return data, err
}
func SessionMonitor(ctx context.Context, storage SessionStorage, id string) (*historyguard.SessionMonitor, error) {
	store, _ := storage.(historyguard.BudgetStore)
	return historyguard.ReadMonitor(ctx, store, id)
}

func checkpointBudget(raw []byte, session *Session) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	progress := session.RequestProgress()
	thread := llm.HandoffSession(llm.SessionContext{ThreadID: session.ID}, session.ID, session.visibleHistory()).ThreadID
	return historyguard.AdvanceBudget(raw, progress, thread)
}

func (s *InMemoryStorage) checkpointBudgetLocked(session *Session) error {
	raw := s.budgets[session.ID]
	current := s.sessions[session.ID]
	if len(raw) == 0 || current == nil {
		return nil
	}
	checkpoint := session.HistoryReplaced && session.writeSource != nil
	if err := checkBudgetWindow(current, session, checkpoint); err != nil {
		return err
	}
	if checkpoint {
		next, err := checkpointBudget(raw, session)
		if err != nil {
			return err
		}
		s.budgets[session.ID] = next
	}
	return nil
}

func checkBudgetWindow(current, candidate *Session, checkpoint bool) error {
	want := current.RequestProgress().WindowID
	if checkpoint {
		want++
	}
	if candidate.RequestProgress().WindowID != want {
		return fmt.Errorf("%w: stale session checkpoint", historyguard.ErrBudgetBlocked)
	}
	return nil
}

func checkpointBudgetTx(ctx context.Context, tx *sql.Tx, session *Session) error {
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='session_upstream_budget'`).Scan(&exists); err != nil || exists == 0 {
		return err
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT data FROM session_upstream_budget WHERE session_id=?`, session.ID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	next, err := checkpointBudget(raw, session)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE session_upstream_budget SET data=? WHERE session_id=?`, next, session.ID)
	return err
}
func (s *lazySessionStorage) BudgetData(ctx context.Context, id string, update func([]byte) ([]byte, error)) ([]byte, error) {
	if update == nil && !s.shouldOpenForMaintenance() {
		return nil, nil
	}
	store, err := s.ensure(ctx)
	if err != nil {
		return nil, err
	}
	if bs, ok := store.(historyguard.BudgetStore); ok {
		return bs.BudgetData(ctx, id, update)
	}
	return nil, errors.New("session storage does not support upstream budgets")
}

// Optional extension shared by both projection formats. Never run DDL from a
// status query. Acquire the writer before reading; stale metadata saves cannot
// overwrite the reservations made in this transaction.
func (s *SQLiteSessionStorage) BudgetData(ctx context.Context, id string, update func([]byte) ([]byte, error)) ([]byte, error) {
	const query = `SELECT data FROM session_upstream_budget WHERE session_id=?`
	var raw []byte
	if update == nil {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='session_upstream_budget'`).Scan(&n); err != nil || n == 0 {
			return nil, err
		}
		err := s.db.QueryRowContext(ctx, query, id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return raw, err
	}
	tx, err := s.db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS session_upstream_budget (session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE, data BLOB NOT NULL)`); err != nil {
		return nil, err
	}
	if err = tx.QueryRowContext(ctx, query, id).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	next, err := update(raw)
	if err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO session_upstream_budget(session_id,data) SELECT id,? FROM sessions WHERE id=? AND purge_state='active' ON CONFLICT(session_id) DO UPDATE SET data=excluded.data`, next, id)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return nil, ErrSessionNotFound
	}
	return next, tx.Commit()
}

func (s *FileStorage) budgetPath(id string) string {
	return filepath.Join(s.dir, fmt.Sprintf("%x.budget", sha256.Sum256([]byte(id))))
}

func (s *FileStorage) saveBudgetCheckpoint(session *Session, checkpoint bool) error {
	path := s.budgetPath(session.ID)
	if !checkpoint {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return s.writeSessionLocked(session)
		}
	}
	unlock, locked := agentconfig.LockFileWriteChecked(path)
	defer unlock()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(raw) > 0 {
		if !locked {
			return errors.New("cannot lock session budget")
		}
		current, err := s.readSessionLocked(session.ID)
		if err != nil {
			return err
		}
		if err := checkBudgetWindow(current, session, checkpoint); err != nil {
			return err
		}
		if _, err := checkpointBudget(raw, session); err != nil {
			return err
		}
	}
	return s.writeSessionLocked(session)
}
func (s *FileStorage) BudgetData(ctx context.Context, id string, update func([]byte) ([]byte, error)) ([]byte, error) {
	path := s.budgetPath(id)
	if update != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		unlock, locked := agentconfig.LockFileWriteChecked(path)
		defer unlock()
		if !locked {
			return nil, errors.New("cannot lock session budget")
		}
	} else {
		s.mu.RLock()
		defer s.mu.RUnlock()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	// The atomically renamed session file is the commit record. Recover the
	// transition from that file on reads as well as the next sidecar write.
	if len(raw) > 0 || update != nil {
		session, err := s.readSessionLocked(id)
		if err != nil {
			return nil, err
		}
		raw, err = checkpointBudget(raw, session)
		if err != nil {
			return nil, err
		}
	}
	if update == nil {
		return raw, nil
	}
	next, err := update(raw)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(s.dir, ".budget-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(next); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	return next, os.Rename(f.Name(), path)
}
