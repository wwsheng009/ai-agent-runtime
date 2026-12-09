package subagentbatch

import (
	"context"
	"testing"
	"time"
)

// TestBatchExecutionReaderExposesOneRecordPerBatch pins that the new reader is a
// projection over the batch store only: same identities, correct parent scoping,
// and no extra rows for other sessions.
func TestBatchExecutionReaderExposesOneRecordPerBatch(t *testing.T) {
	ctx := context.Background()
	store := newJoinTestStore(t, "reader-records")
	seedJoinBatch(t, store, "batch-a", "sess-reader", BatchRunning)
	seedJoinBatch(t, store, "batch-b", "sess-reader", BatchFailed)
	seedJoinBatch(t, store, "batch-c", "sess-other", BatchCompleted)

	reader := BatchExecutionReader{Store: store}

	record, ok, err := reader.LoadExecution(ctx, "batch-b")
	if err != nil || !ok {
		t.Fatalf("LoadExecution(batch-b) ok=%v err=%v", ok, err)
	}
	if record.ExecutionID != "batch-b" || record.Kind != ExecutionKindBatch {
		t.Fatalf("record identity = %q/%q", record.ExecutionID, record.Kind)
	}
	if record.Status != ExecutionFailed {
		t.Fatalf("status = %q, want failed", record.Status)
	}

	if _, ok, err := reader.LoadExecution(ctx, "batch-missing"); err != nil || ok {
		t.Fatalf("missing batch must return ok=false, got ok=%v err=%v", ok, err)
	}

	records, err := reader.ListExecutionsForParent(ctx, "sess-reader")
	if err != nil {
		t.Fatalf("ListExecutionsForParent: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2 (other session excluded)", len(records))
	}
	for _, rec := range records {
		if rec.ParentSessionID != "sess-reader" {
			t.Fatalf("record %q leaked other parent %q", rec.ExecutionID, rec.ParentSessionID)
		}
		if rec.Kind != ExecutionKindBatch || rec.ExecutionID == "" {
			t.Fatalf("record %+v has bad identity", rec)
		}
	}
}

// TestExecutionRecordsFromViewsPreservesParentLink pins the view->record bridge
// keeps the parent turn/episode identity a host passes in.
func TestExecutionRecordsFromViewsPreservesParentLink(t *testing.T) {
	views := []ObligationView{
		{ID: AgentSessionObligationID("child-1"), Kind: ObligationKindAgentSession, State: ObligationRunning},
		{ID: TeamObligationID("team-1"), Kind: ObligationKindTeam, State: ObligationSucceeded, Terminal: true, Summary: "team result", UpdatedAt: time.Now().UTC()},
	}
	records := ExecutionRecordsFromViews(views, "sess-x", "turn-x", "ep-x")
	if len(records) != 2 {
		t.Fatalf("records = %d", len(records))
	}
	for _, rec := range records {
		if rec.ParentSessionID != "sess-x" || rec.ParentTurnID != "turn-x" || rec.ParentEpisodeID != "ep-x" {
			t.Fatalf("parent link lost: %+v", rec)
		}
	}
	if records[0].ExecutionID != "child-1" || records[0].Kind != ExecutionKindAgentSession ||
		records[1].ExecutionID != "team-1" || records[1].Kind != ExecutionKindTeam {
		t.Fatalf("execution identities must use domain primary keys: %+v", records)
	}
	if records[1].Status != ExecutionSucceeded || records[1].Disposition != ResultDispositionAvailable {
		t.Fatalf("succeeded team record = %+v", records[1])
	}
	for _, record := range records {
		if !record.CreatedAt.IsZero() || record.StartedAt != nil || record.FinishedAt != nil {
			t.Fatalf("view observation must not fabricate lifecycle timestamps: %+v", record)
		}
	}
}
