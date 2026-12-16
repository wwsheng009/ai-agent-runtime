package memorystore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMemoryStoreExposureDoesNotCountAsUse(t *testing.T) {
	store, err := New(Config{Root: t.TempDir(), Mode: "on"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer store.Close()
	note, err := store.Append(AppendNoteOptions{Text: "Prefer append-only memory writes."})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	result, err := store.RecordExposure(context.Background(), Exposure{
		MemoryIDs: []string{note.ID, "mem_missing"},
		SessionID: "s1", TurnID: "turn1", MessageID: "msg1",
		UseKind: UsageInjectedOnly, UsedAt: at,
	})
	if err != nil {
		t.Fatalf("RecordExposure injected_only: %v", err)
	}
	if result.Recorded != 1 || result.Skipped != 1 || result.UseCounted != 0 {
		t.Fatalf("unexpected exposure result: %+v", result)
	}
	record, err := store.GetRecord(context.Background(), note.ID)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if record.UseCount != 0 || !record.LastUsedAt.IsZero() {
		t.Fatalf("injected_only must not increment usage: %+v", record)
	}
	versions, err := store.ListRecordVersions(context.Background(), note.ID)
	if err != nil || len(versions) != 1 || versions[0].Version != record.Revision {
		t.Fatalf("injected_only must not create a record revision: versions=%+v err=%v", versions, err)
	}
	usage, err := store.ListUsage(context.Background(), UsageFilter{MemoryID: note.ID, Limit: 10})
	if err != nil || len(usage) != 1 || usage[0].UseKind != UsageInjectedOnly {
		t.Fatalf("usage = %+v, %v", usage, err)
	}
}

func TestMemoryStoreCitedIncrementsUseCount(t *testing.T) {
	store, err := New(Config{Root: t.TempDir(), Mode: "on"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer store.Close()
	note, err := store.Append(AppendNoteOptions{Text: "Run memory gates before merging."})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	at := time.Date(2026, 11, 10, 13, 0, 0, 0, time.UTC)
	result, err := store.RecordExposure(context.Background(), Exposure{
		MemoryIDs: []string{note.ID, note.ID},
		SessionID: "s1", TurnID: "turn1", UseKind: UsageCited, UsedAt: at,
	})
	if err != nil {
		t.Fatalf("RecordExposure cited: %v", err)
	}
	if result.Recorded != 1 || result.UseCounted != 1 {
		t.Fatalf("unexpected cited result: %+v", result)
	}
	record, err := store.GetRecord(context.Background(), note.ID)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if record.UseCount != 1 || !record.LastUsedAt.Equal(at) {
		t.Fatalf("cited record usage = %+v", record)
	}
	versions, err := store.ListRecordVersions(context.Background(), note.ID)
	if err != nil || len(versions) != 1 || versions[0].Version != record.Revision {
		t.Fatalf("usage telemetry must not create a record revision: versions=%+v err=%v", versions, err)
	}
	if versions[0].Record.UseCount != 0 {
		t.Fatalf("baseline snapshot's usage counters must remain historical metadata, got use_count=%d", versions[0].Record.UseCount)
	}
}

func TestMemoryStoreExposureBatchesAcrossChunks(t *testing.T) {
	store, err := New(Config{Root: t.TempDir(), Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ids := make([]string, 0, usageExposureBatchSize+7)
	for index := 0; index < usageExposureBatchSize+7; index++ {
		note, appendErr := store.Append(AppendNoteOptions{
			Text: fmt.Sprintf("Batched exposure record %03d", index),
		})
		require.NoError(t, appendErr)
		ids = append(ids, note.ID)
	}
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	result, err := store.RecordExposure(context.Background(), Exposure{
		MemoryIDs: append(append([]string{}, ids...), "mem_missing", ids[0]),
		SessionID: "session-batch", TurnID: "turn-batch", UseKind: UsageCited, UsedAt: at,
	})
	require.NoError(t, err)
	require.Equal(t, len(ids), result.Recorded)
	require.Equal(t, 1, result.Skipped)
	require.Equal(t, len(ids), result.UseCounted)
	require.True(t, result.UsedAt.Equal(at))

	usage, err := store.ListUsage(context.Background(), UsageFilter{
		SessionID: "session-batch", UseKind: UsageCited, Limit: 500,
	})
	require.NoError(t, err)
	require.Len(t, usage, len(ids))
	record, err := store.GetRecord(context.Background(), ids[len(ids)-1])
	require.NoError(t, err)
	require.Equal(t, 1, record.UseCount)
	require.True(t, record.LastUsedAt.Equal(at))
}
