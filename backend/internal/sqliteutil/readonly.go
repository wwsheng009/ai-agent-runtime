package sqliteutil

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
)

// OpenReadOnly opens an existing SQLite file without the usual write-side
// setup (directory creation, journal mode changes, migrations or import).
func OpenReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// The Go VFS expects file:C:/... on Windows, not file:///C:/...
	u := url.URL{Path: filepath.ToSlash(absolute)}
	db, err := sql.Open("sqlite3", "file:"+u.EscapedPath()+"?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(1000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}
