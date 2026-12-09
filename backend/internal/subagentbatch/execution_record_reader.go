package subagentbatch

import "context"

// ExecutionRecordReader is the single cross-kind read surface introduced by U1.
// Every host projection (agent list, notification, dynamic status) is expected to
// consume ExecutionRecord through this interface instead of re-deriving fields
// from each domain row. It is read-only: writes stay in each domain store's own
// CAS path (batch UpdateBatch, session runtime SaveState, team store, job store),
// so this does not create a second writer or a second table.
type ExecutionRecordReader interface {
	// LoadExecution returns the unified record for one ExecutionID, or false when
	// the owning domain has no durable row (never treated as success).
	LoadExecution(ctx context.Context, executionID string) (ExecutionRecord, bool, error)
	// ListExecutionsForParent returns every execution belonging to one parent
	// session, ordered by creation time.
	ListExecutionsForParent(ctx context.Context, parentSessionID string) ([]ExecutionRecord, error)
}

// BatchExecutionReader adapts a batch BatchStore to ExecutionRecordReader. It is
// the only batch-to-record adapter; nothing copies batch state into a second
// record table.
type BatchExecutionReader struct {
	Store BatchStore
}

// LoadExecution implements ExecutionRecordReader for batch executions.
func (r BatchExecutionReader) LoadExecution(ctx context.Context, executionID string) (ExecutionRecord, bool, error) {
	if r.Store == nil {
		return ExecutionRecord{}, false, nil
	}
	batch, err := r.Store.GetBatch(ctx, executionID)
	if err != nil {
		return ExecutionRecord{}, false, err
	}
	record, ok := ExecutionRecordFromBatch(batch)
	return record, ok, nil
}

// ListExecutionsForParent implements ExecutionRecordReader for batch executions.
func (r BatchExecutionReader) ListExecutionsForParent(ctx context.Context, parentSessionID string) ([]ExecutionRecord, error) {
	if r.Store == nil {
		return nil, nil
	}
	batches, err := r.Store.ListBatches(ctx, BatchFilter{ParentSessionID: parentSessionID})
	if err != nil {
		return nil, err
	}
	records := make([]ExecutionRecord, 0, len(batches))
	for index := range batches {
		record, ok := ExecutionRecordFromBatch(&batches[index])
		if !ok {
			continue
		}
		records = append(records, record)
	}
	return records, nil
}

// ExecutionRecordsFromViews is a convenience for hosts that already resolved an
// obligation join: it converts views to unified records for one parent turn.
func ExecutionRecordsFromViews(views []ObligationView, parentSessionID, parentTurnID, parentEpisodeID string) []ExecutionRecord {
	records := make([]ExecutionRecord, 0, len(views))
	for _, view := range views {
		records = append(records, ExecutionRecordFromView(view, parentSessionID, parentTurnID, parentEpisodeID))
	}
	return records
}
