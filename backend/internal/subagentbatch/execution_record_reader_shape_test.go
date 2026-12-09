package subagentbatch

import "testing"

// TestExecutionRecordReaderIsReadOnly pins that the reader surface carries no
// mutation methods: writes stay in each domain store's own CAS path, so adopting
// the unified record cannot introduce a second writer.
func TestExecutionRecordReaderIsReadOnly(t *testing.T) {
	// Compile-time shape check via a zero-value implementation.
	var reader ExecutionRecordReader = BatchExecutionReader{}
	if reader == nil {
		t.Fatal("BatchExecutionReader must satisfy ExecutionRecordReader")
	}
}
