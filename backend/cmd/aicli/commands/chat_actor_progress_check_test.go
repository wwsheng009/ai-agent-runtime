package commands

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// newTestSubagentBatchStore 返回一个真实的内存 batch store：投影判定完全建立
// 在 durable 投影之上，用假 store 会让测试绕过真正的 ListBatches/ListTasks。
func newTestSubagentBatchStore(t *testing.T) subagentbatch.BatchStore {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// newDurableTestSubagentBatchStore is used by tests that exercise a durable
// receipt/capability. The nil-config SQLite store is intentionally in-memory
// and must not satisfy the production durability gate.
func newDurableTestSubagentBatchStore(t *testing.T) subagentbatch.BatchStore {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}
