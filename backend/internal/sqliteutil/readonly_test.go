package sqliteutil

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryReadOnlyExistingAndMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "read only #中文.db")
	ctx := context.Background()
	_, err := OpenReadOnly(ctx, path)
	require.Error(t, err)
	require.NoFileExists(t, path)
	writer, err := OpenFile(path, true)
	require.NoError(t, err)
	defer writer.Close()
	_, err = writer.Exec(`CREATE TABLE example(x); INSERT INTO example VALUES(1)`)
	require.NoError(t, err)
	reader, err := OpenReadOnly(ctx, path)
	require.NoError(t, err)
	defer reader.Close()
	var n int
	require.NoError(t, reader.QueryRow(`SELECT x FROM example`).Scan(&n))
	require.Equal(t, 1, n)
	_, err = reader.Exec(`DELETE FROM example`)
	require.Error(t, err)
}
