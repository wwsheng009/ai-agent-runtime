package memoryruntime

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestRecoverPendingPhase1ProcessesMatchingPendingJob(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	source := &fakeSource{
		sessions: []SessionRef{{
			ID: "s1", WorkspacePath: "/workspace",
			State: "active", LastActivityAt: now.Add(-2 * time.Hour),
		}},
		transcripts: map[string]Transcript{"s1": validTranscript("s1", "hash-a")},
	}
	extractor := &fakeExtractor{result: ExtractionResult{Candidates: []Candidate{{
		Kind: "decision", Text: "recover stranded phase1 jobs",
		Confidence: 0.9, SourceMessageIDs: []string{"msg-2"},
	}}}}
	runtime, store := newRuntimeForTest(t, "on", source, extractor)

	_, err := store.EnsureJob(context.Background(), memorystore.MemoryJob{
		Kind: "phase1_extract", JobKey: "session:s1:hash-a",
		ProjectKey: store.ProjectKey(), MaxAttempts: 3,
	})
	require.NoError(t, err)

	result, err := runtime.RecoverPendingPhase1(context.Background(), TriggerStartup)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Processed)
	require.Equal(t, 1, extractor.calls)

	page, err := store.ListRecords(context.Background(), memorystore.RecordFilter{
		Status: memorystore.StatusCandidate, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
}

func TestRecoverPendingPhase1RespectsIdleGate(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	source := &fakeSource{
		sessions: []SessionRef{{
			ID: "s1", WorkspacePath: "/workspace",
			State: "active", LastActivityAt: now.Add(-10 * time.Minute),
		}},
		transcripts: map[string]Transcript{"s1": validTranscript("s1", "hash-a")},
	}
	extractor := &fakeExtractor{}
	runtime, store := newRuntimeForTest(t, "on", source, extractor)

	_, err := store.EnsureJob(context.Background(), memorystore.MemoryJob{
		Kind: "phase1_extract", JobKey: "session:s1:hash-a",
		ProjectKey: store.ProjectKey(), MaxAttempts: 3,
	})
	require.NoError(t, err)

	result, err := runtime.RecoverPendingPhase1(context.Background(), TriggerStartup)
	require.NoError(t, err)
	require.EqualValues(t, 0, result.Processed)
	require.Equal(t, 0, extractor.calls)
}

func TestRecoverPendingPhase1CancelsStaleBaseJob(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	source := &fakeSource{
		sessions: []SessionRef{{
			ID: "s1", WorkspacePath: "/workspace",
			State: "active", LastActivityAt: now.Add(-2 * time.Hour),
		}},
		transcripts: map[string]Transcript{"s1": validTranscript("s1", "hash-b")},
	}
	extractor := &fakeExtractor{result: ExtractionResult{Candidates: []Candidate{{
		Kind: "decision", Text: "new transcript hash wins",
		Confidence: 0.9, SourceMessageIDs: []string{"msg-2"},
	}}}}
	runtime, store := newRuntimeForTest(t, "on", source, extractor)

	_, err := store.EnsureJob(context.Background(), memorystore.MemoryJob{
		Kind: "phase1_extract", JobKey: "session:s1:hash-a",
		ProjectKey: store.ProjectKey(), MaxAttempts: 3,
	})
	require.NoError(t, err)

	result, err := runtime.RecoverPendingPhase1(context.Background(), TriggerStartup)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Processed)
	require.Equal(t, 1, extractor.calls)

	jobs, err := store.ListJobs(context.Background(), 10)
	require.NoError(t, err)
	statuses := make(map[string]memorystore.JobStatus)
	for _, job := range jobs {
		statuses[job.JobKey] = job.Status
	}
	require.Equal(t, memorystore.JobStatusCancelled, statuses["session:s1:hash-a"])
	require.Equal(t, memorystore.JobStatusSucceeded, statuses["session:s1:hash-b"])
}

func TestRecoverPendingPhase1CancelsLegacyJobsForCaptureBackedSession(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	source := &fakeSource{
		sessions: []SessionRef{
			{
				ID: "capture-backed", WorkspacePath: "/workspace",
				State: "active", LastActivityAt: now.Add(-2 * time.Hour), SessionGeneration: 1,
			},
			{
				ID: "legacy-session", WorkspacePath: "/workspace",
				State: "active", LastActivityAt: now.Add(-2 * time.Hour),
			},
		},
		transcripts: map[string]Transcript{
			"capture-backed": validTranscript("capture-backed", "hash-capture"),
			"legacy-session": validTranscript("legacy-session", "hash-legacy"),
		},
	}
	extractor := &fakeExtractor{}
	runtime, store := newRuntimeForTest(t, "on", source, extractor)
	ctx := context.Background()

	_, err := store.MaterializeTurnCapture(ctx, memorystore.TurnCapture{
		ID: "receipt-capture-backed", ProjectKey: store.ProjectKey(),
		SessionID: "capture-backed", SessionGeneration: 1, TurnID: "turn-1",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 2,
		RangeHash: "range-hash",
	})
	require.NoError(t, err)

	for _, job := range []memorystore.MemoryJob{
		{Kind: "phase1_extract", JobKey: "session:capture-backed:hash-capture", ProjectKey: store.ProjectKey(), MaxAttempts: 3},
		{Kind: "phase1_extract", JobKey: "session:capture-backed:window:1-2:hash-capture", ProjectKey: store.ProjectKey(), MaxAttempts: 3},
		{Kind: "phase1_extract", JobKey: "session:legacy-session:hash-legacy", ProjectKey: store.ProjectKey(), MaxAttempts: 3},
	} {
		_, err := store.EnsureJob(ctx, job)
		require.NoError(t, err)
	}

	result, err := runtime.RecoverPendingPhase1(ctx, TriggerStartup)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Processed, "only the non-capture session should be processed")
	require.Equal(t, 1, extractor.calls, "only the non-capture session should be extracted")

	jobs, err := store.ListJobs(ctx, 10)
	require.NoError(t, err)
	statuses := make(map[string]memorystore.JobStatus)
	for _, job := range jobs {
		statuses[job.JobKey] = job.Status
	}
	require.Equal(t, memorystore.JobStatusCancelled, statuses["session:capture-backed:hash-capture"])
	require.Equal(t, memorystore.JobStatusCancelled, statuses["session:capture-backed:window:1-2:hash-capture"])
	require.Equal(t, memorystore.JobStatusSucceeded, statuses["session:legacy-session:hash-legacy"])
}

func TestPhase1JobSessionID(t *testing.T) {
	cases := map[string]string{
		"session:s1:hash-a":                                     "s1",
		"session:s1:window:1-20:hash-a":                         "s1",
		"session:s1:byte-pages-v1:1-20:source-hash:0:page-hash": "s1",
		"project:pk:202611170000":                               "",
		"":                                                      "",
	}
	for key, want := range cases {
		require.Equal(t, want, phase1JobSessionID(key), "job key %q", key)
	}
}
