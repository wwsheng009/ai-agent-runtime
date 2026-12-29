package memorystore

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

const maxV2IORecoveryAttempts = 1

// withV2IORetry reopens a stale SQLite handle once after SQLITE_IOERR. This is
// deliberately scoped to an idempotent operation boundary: the extraction
// commit checks the durable output receipt before writing, so retrying after an
// uncertain statement/commit result cannot create a second output.
func (s *Store) withV2IORetry(
	ctx context.Context,
	fn func(*sql.DB) (int, error),
) (int, error) {
	s.v2IORecoveryMu.Lock()
	defer s.v2IORecoveryMu.Unlock()
	for attempt := 0; ; attempt++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		db, err := s.ensureV2()
		if err != nil {
			return 0, err
		}
		result, err := fn(db)
		if err == nil {
			return result, nil
		}
		if !sqliteutil.IsIOError(err) || attempt >= maxV2IORecoveryAttempts {
			return 0, err
		}
		if resetErr := s.resetV2IfCurrent(db); resetErr != nil {
			return 0, fmt.Errorf("memorystore: reset v2 database after I/O error: %w", resetErr)
		}
	}
}

// resetV2IfCurrent drops only the handle that failed. A concurrent operation
// may already have replaced it; in that case closing the newer handle would
// make a healthy operation fail, so the reset is a no-op.
func (s *Store) resetV2IfCurrent(db *sql.DB) error {
	if s == nil || db == nil {
		return nil
	}
	s.v2Mu.Lock()
	if s.closed {
		s.v2Mu.Unlock()
		return errMemoryClosed
	}
	if s.db != db {
		s.v2Mu.Unlock()
		return nil
	}
	s.db = nil
	s.v2Err = nil
	s.ftsEnabled = false
	s.ftsErr = nil
	s.v2Mu.Unlock()
	return db.Close()
}
