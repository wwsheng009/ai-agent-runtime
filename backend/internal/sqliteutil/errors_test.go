package sqliteutil

import (
	"errors"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3"
)

func TestIsCorruptError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "malformed image", err: errors.New("load artifact: sqlite3: database disk image is malformed"), want: true},
		{name: "not database", err: errors.New("file is not a database"), want: true},
		{name: "locked", err: errors.New("database is locked"), want: false},
		{name: "other", err: errors.New("constraint failed"), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsCorruptError(tc.err); got != tc.want {
				t.Fatalf("IsCorruptError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestSQLiteErrorCodesAndIOClassification(t *testing.T) {
	primary, extended, ok := SQLiteErrorCodes(sqlite3.IOERR_SHORT_READ)
	if !ok {
		t.Fatal("expected typed SQLite result code")
	}
	if primary != sqlite3.IOERR {
		t.Fatalf("primary = %v, want IOERR", primary)
	}
	if extended != sqlite3.IOERR_SHORT_READ {
		t.Fatalf("extended = %v, want IOERR_SHORT_READ", extended)
	}
	if !IsIOError(sqlite3.IOERR_SHORT_READ) {
		t.Fatal("IOERR_SHORT_READ must classify as an I/O error")
	}
	if IsIOError(sqlite3.BUSY) {
		t.Fatal("BUSY must not classify as an I/O error")
	}
	if !IsIOError(errors.New("sqlite3: disk I/O error")) {
		t.Fatal("legacy text I/O error must retain the fallback classification")
	}
}

func TestDescribeErrorKeepsCauseAndCodes(t *testing.T) {
	err := DescribeError("insert record", sqlite3.IOERR_WRITE)
	if err == nil || !errors.Is(err, sqlite3.IOERR_WRITE) {
		t.Fatalf("DescribeError lost the SQLite cause: %v", err)
	}
	if got := err.Error(); got == "" ||
		!containsAll(got, "insert record", "sqlite_primary=IOERR(10)", "sqlite_extended=IOERR_WRITE(778)") {
		t.Fatalf("DescribeError = %q", got)
	}
}

func containsAll(value string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(value, part) {
			return false
		}
	}
	return true
}
