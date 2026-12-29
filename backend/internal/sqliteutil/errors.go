package sqliteutil

import (
	"errors"
	"fmt"
	"strings"

	sqlite3 "github.com/ncruces/go-sqlite3"
)

// SQLiteErrorCodes extracts the primary and extended result codes from an
// error returned by the ncruces SQLite driver. The driver preserves these
// codes through wrapped errors, so callers can distinguish IOERR_WRITE,
// IOERR_SHORT_READ, IOERR_SHMMAP, and similar failures instead of relying on
// the lossy "disk I/O error" text.
func SQLiteErrorCodes(err error) (sqlite3.ErrorCode, sqlite3.ExtendedErrorCode, bool) {
	if err == nil {
		return 0, 0, false
	}
	var primary sqlite3.ErrorCode
	var extended sqlite3.ExtendedErrorCode
	if !errors.As(err, &primary) {
		return 0, 0, false
	}
	if !errors.As(err, &extended) {
		extended = primary.ExtendedCode()
	}
	return primary, extended, true
}

func sqliteErrorCodeName(primary sqlite3.ErrorCode, extended sqlite3.ExtendedErrorCode) (string, string) {
	primaryName := map[sqlite3.ErrorCode]string{
		sqlite3.IOERR:      "IOERR",
		sqlite3.BUSY:       "BUSY",
		sqlite3.LOCKED:     "LOCKED",
		sqlite3.CORRUPT:    "CORRUPT",
		sqlite3.NOTADB:     "NOTADB",
		sqlite3.READONLY:   "READONLY",
		sqlite3.CONSTRAINT: "CONSTRAINT",
		sqlite3.FULL:       "FULL",
	}[primary]
	if primaryName == "" {
		primaryName = "UNKNOWN"
	}
	extendedName := map[sqlite3.ExtendedErrorCode]string{
		sqlite3.IOERR_READ:       "IOERR_READ",
		sqlite3.IOERR_SHORT_READ: "IOERR_SHORT_READ",
		sqlite3.IOERR_WRITE:      "IOERR_WRITE",
		sqlite3.IOERR_FSYNC:      "IOERR_FSYNC",
		sqlite3.IOERR_TRUNCATE:   "IOERR_TRUNCATE",
		sqlite3.IOERR_LOCK:       "IOERR_LOCK",
		sqlite3.IOERR_SHMOPEN:    "IOERR_SHMOPEN",
		sqlite3.IOERR_SHMSIZE:    "IOERR_SHMSIZE",
		sqlite3.IOERR_SHMLOCK:    "IOERR_SHMLOCK",
		sqlite3.IOERR_SHMMAP:     "IOERR_SHMMAP",
		sqlite3.IOERR_MMAP:       "IOERR_MMAP",
		sqlite3.IOERR_CORRUPTFS:  "IOERR_CORRUPTFS",
		sqlite3.BUSY_RECOVERY:    "BUSY_RECOVERY",
		sqlite3.BUSY_SNAPSHOT:    "BUSY_SNAPSHOT",
		sqlite3.BUSY_TIMEOUT:     "BUSY_TIMEOUT",
	}[extended]
	if extendedName == "" {
		extendedName = primaryName
	}
	return primaryName, extendedName
}

// IsIOError reports whether err carries SQLite's SQLITE_IOERR primary code.
// The text fallback keeps this useful for older/custom SQLite drivers that do
// not expose ncruces' typed result codes.
func IsIOError(err error) bool {
	if primary, _, ok := SQLiteErrorCodes(err); ok {
		return primary == sqlite3.IOERR
	}
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(fmt.Sprintf("%v", err)), "disk i/o error")
}

// DescribeError adds the SQLite primary and extended result codes to an error
// without discarding its original error chain. It is intended for operation
// boundaries where the plain driver text is otherwise insufficient to identify
// the failing VFS phase.
func DescribeError(operation string, err error) error {
	if err == nil {
		return nil
	}
	if primary, extended, ok := SQLiteErrorCodes(err); ok {
		primaryName, extendedName := sqliteErrorCodeName(primary, extended)
		return fmt.Errorf("%s: %w [sqlite_primary=%s(%d) sqlite_extended=%s(%d)]",
			operation, err, primaryName, primary, extendedName, extended)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

// IsCorruptError reports whether err indicates that SQLite cannot trust the
// database image.  Drivers and database/sql often wrap the original error, so
// inspect the SQLite primary code first and keep a message fallback for VFS
// errors that lost their code while being re-wrapped.
func IsCorruptError(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr *sqlite3.Error
	if errors.As(err, &sqliteErr) {
		switch int(sqliteErr.Code()) & 0xff {
		case int(sqlite3.CORRUPT), int(sqlite3.NOTADB):
			return true
		}
	}
	message := strings.ToLower(err.Error())
	for _, pattern := range []string{
		"database disk image is malformed",
		"file is not a database",
		"not a database",
		"database corrupt",
		"malformed database",
	} {
		if strings.Contains(message, pattern) {
			return true
		}
	}
	return false
}
