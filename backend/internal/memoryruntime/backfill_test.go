package memoryruntime

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestLegacyBackfillPreviewAndApply(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	source := &fakeSource{
		sessions: []SessionRef{
			{ID: "legacy-a", WorkspacePath: "/workspace", LastActivityAt: now.Add(-time.Hour)},
			{ID: "legacy-b", WorkspacePath: "/workspace", LastActivityAt: now.Add(-time.Hour)},
		},
		transcripts: map[string]Transcript{
			"legacy-a": validTranscript("legacy-a", "hash-a"),
			"legacy-b": validTranscript("legacy-b", "hash-b"),
		},
	}
	extractor := &fakeExtractor{result: ExtractionResult{Candidates: []Candidate{{
		Kind: "decision", Text: "Legacy sessions can be explicitly backfilled.",
		Confidence: 0.9, SourceMessageIDs: []string{"msg-2"},
	}}}}
	runtime, store := newRuntimeForTest(t, "on", source, extractor)

	preview, err := runtime.BackfillLegacySessions(ctx, LegacyBackfillOptions{Limit: 10})
	require.NoError(t, err)
	require.False(t, preview.Apply)
	require.Equal(t, 2, preview.Examined)
	require.Equal(t, 2, preview.Eligible)
	require.Zero(t, preview.Processed)
	require.Zero(t, extractor.calls)
	candidates, err := store.ListRecords(ctx, memorystore.RecordFilter{
		Status: memorystore.StatusCandidate, Limit: 10,
	})
	require.NoError(t, err)
	require.Zero(t, candidates.Count)

	applied, err := runtime.BackfillLegacySessions(ctx, LegacyBackfillOptions{Limit: 10, Apply: true})
	require.NoError(t, err)
	require.True(t, applied.Apply)
	require.Equal(t, 2, applied.Eligible)
	require.Equal(t, 2, applied.Processed)
	require.Equal(t, 1, applied.Candidates, "identical memory text is deduplicated across sessions")
	require.Equal(t, 2, extractor.calls)
	candidates, err = store.ListRecords(ctx, memorystore.RecordFilter{
		Status: memorystore.StatusCandidate, Limit: 10,
	})
	require.NoError(t, err)
	require.Equal(t, 1, candidates.Count)
}

func TestLegacyBackfillSkipsCaptureBackedSessions(t *testing.T) {
	ctx := context.Background()
	source := &fakeSource{
		sessions: []SessionRef{{
			ID: "capture-backed", WorkspacePath: "/workspace",
			LastActivityAt: time.Now().UTC().Add(-time.Hour), SessionGeneration: 1,
		}},
		transcripts: map[string]Transcript{
			"capture-backed": validTranscript("capture-backed", "hash-capture"),
		},
	}
	extractor := &fakeExtractor{result: ExtractionResult{Candidates: []Candidate{{
		Kind: "decision", Text: "should not run", Confidence: 0.9,
		SourceMessageIDs: []string{"msg-2"},
	}}}}
	runtime, store := newRuntimeForTest(t, "on", source, extractor)
	_, err := store.MaterializeTurnCapture(ctx, memorystore.TurnCapture{
		ID: "receipt-capture-backed", ProjectKey: store.ProjectKey(),
		SessionID: "capture-backed", SessionGeneration: 1, TurnID: "turn-1",
		MessageSeqStart: 1, MessageSeqEnd: 2, CanonicalRevision: 2,
		RangeHash: "range-hash",
	})
	require.NoError(t, err)

	result, err := runtime.BackfillLegacySessions(ctx, LegacyBackfillOptions{Limit: 10, Apply: true})
	require.NoError(t, err)
	require.Equal(t, 1, result.CaptureBacked)
	require.Zero(t, result.Eligible)
	require.Zero(t, extractor.calls)
}
