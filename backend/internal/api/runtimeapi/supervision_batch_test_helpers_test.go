package runtimeapi

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func newAPISupervisionBatchStore(t *testing.T) subagentbatch.BatchStore {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{})
	if err != nil {
		t.Fatalf("new supervision batch store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
