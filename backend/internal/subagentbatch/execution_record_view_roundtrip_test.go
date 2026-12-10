package subagentbatch

import (
	"testing"
	"time"
)

// The join keeps reporting ObligationView, so the record -> view adapter must be
// lossless for every field the resume path consumes, and the inverse must restore
// the same record. Otherwise hosts and the join would disagree again.
func TestExecutionRecordViewRoundTrip(t *testing.T) {
	progress := time.Date(2026, 12, 10, 1, 2, 3, 0, time.UTC)
	finished := progress.Add(time.Minute)
	cases := []ExecutionRecord{
		{
			ExecutionID: "child-1", Kind: ExecutionKindAgentSession, Status: ExecutionSucceeded,
			Summary: "child result", LastProgressAt: progress,
		},
		{
			ExecutionID: "team-1", Kind: ExecutionKindTeam, Status: ExecutionFailed,
			ErrorClass: "provider", LastProgressAt: progress, FinishedAt: &finished,
		},
		{
			ExecutionID: "job-1", Kind: ExecutionKindBackgroundJob, Status: ExecutionRunning,
			ResultRef: "artifact://1", LastProgressAt: progress,
		},
		{
			ExecutionID: "batch-1", Kind: ExecutionKindBatch, Status: ExecutionTimedOut,
		},
		{
			// Unknown status must stay unknown, never terminal.
			ExecutionID: "child-2", Kind: ExecutionKindAgentSession,
		},
	}
	for _, record := range cases {
		view := ObligationViewFromExecutionRecord(record)
		back := ExecutionRecordFromView(view, record.ParentSessionID, record.ParentTurnID, record.ParentEpisodeID)
		if back.ExecutionID != record.ExecutionID || back.Kind != record.Kind {
			t.Fatalf("identity lost: %+v -> %+v", record, back)
		}
		if back.Status != record.Status {
			t.Fatalf("status lost: %q -> %q", record.Status, back.Status)
		}
		if back.Summary != record.Summary || back.ResultRef != record.ResultRef || back.ErrorClass != record.ErrorClass {
			t.Fatalf("result evidence lost: %+v -> %+v", record, back)
		}
		if !back.LastProgressAt.Equal(record.LastProgressAt) {
			t.Fatalf("progress timestamp lost: %v -> %v", record.LastProgressAt, back.LastProgressAt)
		}
		if record.Status == "" {
			if view.State != ObligationUnknown || view.Terminal {
				t.Fatalf("unknown status must not become terminal: %+v", view)
			}
		}
	}
}

// The adapter must reproduce the documented obligation ids so the join keeps
// identifying obligations the same way the turn record does.
func TestExecutionObligationIDRoundTripsThroughIdentity(t *testing.T) {
	for _, kind := range []ExecutionKind{
		ExecutionKindBatch, ExecutionKindAgentSession, ExecutionKindTeam, ExecutionKindBackgroundJob,
	} {
		id := ExecutionObligationID(kind, "key-1")
		identity, ok := ExecutionIdentityFromObligation(id)
		if !ok {
			t.Fatalf("kind %q produced an undecodable obligation id %q", kind, id)
		}
		if identity.Kind != kind || identity.DomainRecordID != "key-1" {
			t.Fatalf("kind %q round trip = %+v", kind, identity)
		}
		if got := ObligationKindForExecution(kind); got == "" {
			t.Fatalf("kind %q has no obligation kind", kind)
		}
	}
}
