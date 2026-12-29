package memoryruntime

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

func TestParseMemoryCitationsStripsBlockAndFiltersAllowlist(t *testing.T) {
	answer := "Use append-only writes.\n<agent-memory-citation>\n<entry id=\"mem_1\" />\n<entry id=\"mem_other\" />\n</agent-memory-citation>"
	result := ParseMemoryCitations(answer, []string{"mem_1"})
	if result.CleanText != "Use append-only writes." {
		t.Fatalf("clean text = %q", result.CleanText)
	}
	if len(result.Cited) != 1 || result.Cited[0] != "mem_1" {
		t.Fatalf("cited = %#v", result.Cited)
	}
	if len(result.Invalid) != 1 || result.Invalid[0] != "mem_other" {
		t.Fatalf("invalid = %#v", result.Invalid)
	}
	if result.ParseErr != "" {
		t.Fatalf("unexpected parse error: %s", result.ParseErr)
	}
}

func TestParseMemoryCitationsUnclosedBlockIsRemoved(t *testing.T) {
	result := ParseMemoryCitations("answer\n<agent-memory-citation><entry id=\"mem_1\" />", []string{"mem_1"})
	if strings.Contains(result.CleanText, "agent-memory-citation") {
		t.Fatalf("hidden block leaked: %q", result.CleanText)
	}
	if result.ParseErr == "" {
		t.Fatal("expected parse error for unclosed block")
	}
}

func TestParseMemoryCitationsRequiresExplicitWellFormedEntries(t *testing.T) {
	for _, tc := range []struct {
		body             string
		cited, malformed bool
	}{
		{`<entry source="doc" id='known'/><entry id="known"/>`, true, false},
		{`<entry data-id="known"/><!-- <entry id="known"/> -->`, false, false},
		{`<entry source='id="known"'/>`, false, false},
		{`<entry id="known" id="other"/>`, false, true},
		{`<entry id="" id="known"/>`, false, true},
		{`<entry ID=" " id="known"/>`, false, true},
		{`<entry id="known"><agent-memory-citation></agent-memory-citation></entry>`, false, true},
		{`<wrapper><entry id="known"/></wrapper>`, false, false},
		{`<!-- </agent-memory-citation> --><![CDATA[</agent-memory-citation>]]><entry id="known"/>`, true, false},
		{`<entry id="known"/><entry id="broken"`, false, true},
	} {
		got := ParseMemoryCitations("ok<agent-memory-citation>"+tc.body+"</agent-memory-citation>", []string{"known"})
		require.Equal(t, "ok", got.CleanText)
		require.True(t, got.HasBlock)
		require.Equal(t, tc.malformed, got.ParseErr != "", tc.body)
		if tc.cited {
			require.Equal(t, []string{"known"}, got.Cited)
		} else {
			require.Empty(t, got.Cited, tc.body)
		}
	}
	require.False(t, ParseMemoryCitations("no footer", nil).HasBlock)
}

func TestParseMemoryCitationsRejectsMalformedEnvelope(t *testing.T) {
	for _, tc := range []struct{ name, block string }{
		{"invalid attribute", `<agent-memory-citation broken><entry id="known"/></agent-memory-citation>`},
		{"nested footer", `<agent-memory-citation><agent-memory-citation></agent-memory-citation><entry id="known"/></agent-memory-citation>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseMemoryCitations("before"+tc.block+"after", []string{"known"})
			require.Equal(t, "beforeafter", got.CleanText)
			require.NotEmpty(t, got.ParseErr)
			require.Empty(t, got.Cited)
		})
	}
}

func TestRecordAnswerExposureFallbackDoesNotCountUse(t *testing.T) {
	store, err := memorystore.New(memorystore.Config{Root: t.TempDir(), Mode: "on"})
	if err != nil {
		t.Fatalf("memorystore.New: %v", err)
	}
	defer store.Close()
	note, err := store.Append(memorystore.AppendNoteOptions{Text: "Use the memory gate."})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	result, err := RecordAnswerExposure(context.Background(), store, AnswerExposureInput{
		Answer:      "K 中文<agent-memory-citation><entry id=\"" + note.ID + "\" /></agent-memory-citation><agent-memory-citation>",
		SessionID:   "s1",
		TurnID:      "turn1",
		InjectedIDs: []string{note.ID},
	})
	if err != nil {
		t.Fatalf("RecordAnswerExposure: %v", err)
	}
	if result.ParseErr == "" {
		t.Fatal("expected parse failure")
	}
	require.Equal(t, "K 中文", result.CleanText)
	require.Empty(t, result.Cited)
	record, err := store.GetRecord(context.Background(), note.ID)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if record.UseCount != 0 {
		t.Fatalf("parse failure must not increase use_count: %+v", record)
	}
	usage, err := store.ListUsage(context.Background(), memorystore.UsageFilter{MemoryID: note.ID, Limit: 10})
	if err != nil || len(usage) != 1 || usage[0].UseKind != memorystore.UsageInjectedOnly {
		t.Fatalf("usage = %+v, %v", usage, err)
	}
}

func TestRecordAnswerExposureCitedVsInjectedOnly(t *testing.T) {
	store, err := memorystore.New(memorystore.Config{Root: t.TempDir(), Mode: "on"})
	if err != nil {
		t.Fatalf("memorystore.New: %v", err)
	}
	defer store.Close()
	cited, err := store.Append(memorystore.AppendNoteOptions{Text: "Use append-only writes."})
	if err != nil {
		t.Fatalf("Append cited: %v", err)
	}
	uncited, err := store.Append(memorystore.AppendNoteOptions{Text: "Run tests before merging."})
	if err != nil {
		t.Fatalf("Append uncited: %v", err)
	}
	result, err := RecordAnswerExposure(context.Background(), store, AnswerExposureInput{
		Answer:      "answer\n<agent-memory-citation><entry id=\"" + cited.ID + "\" /></agent-memory-citation>",
		SessionID:   "s1",
		InjectedIDs: []string{cited.ID, uncited.ID},
	})
	if err != nil {
		t.Fatalf("RecordAnswerExposure: %v", err)
	}
	if len(result.Cited) != 1 || result.Cited[0] != cited.ID {
		t.Fatalf("cited = %#v", result.Cited)
	}
	citedRecord, err := store.GetRecord(context.Background(), cited.ID)
	if err != nil || citedRecord.UseCount != 1 {
		t.Fatalf("cited usage = %+v, %v", citedRecord, err)
	}
	uncitedRecord, err := store.GetRecord(context.Background(), uncited.ID)
	if err != nil || uncitedRecord.UseCount != 0 {
		t.Fatalf("uncited usage = %+v, %v", uncitedRecord, err)
	}
}

func TestRecordAnswerExposureAcceptsReadIDsWithoutDoubleCounting(t *testing.T) {
	store, err := memorystore.New(memorystore.Config{Root: t.TempDir(), Mode: "on"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	readRecord, err := store.Append(memorystore.AppendNoteOptions{Text: "Read through memory_read."})
	require.NoError(t, err)

	result, err := RecordAnswerExposure(context.Background(), store, AnswerExposureInput{
		Answer:            "answer\n<agent-memory-citation><entry id=\"" + readRecord.ID + "\" /></agent-memory-citation>",
		SessionID:         "s1",
		ReadIDs:           []string{readRecord.ID},
		ReadUsageRecorded: true,
	})
	require.NoError(t, err)
	require.Equal(t, []string{readRecord.ID}, result.Cited)

	updated, err := store.GetRecord(context.Background(), readRecord.ID)
	require.NoError(t, err)
	require.Equal(t, 1, updated.UseCount, "cited usage counts once; read usage was already recorded by the tool")
	usage, err := store.ListUsage(context.Background(), memorystore.UsageFilter{MemoryID: readRecord.ID, Limit: 10})
	require.NoError(t, err)
	require.Len(t, usage, 1)
	require.Equal(t, memorystore.UsageCited, usage[0].UseKind)
}

func TestRecordAnswerExposureRoutesCoreCitationsToCoreLedger(t *testing.T) {
	ctx := context.Background()
	store, err := memorystore.New(memorystore.Config{
		Root: t.TempDir(), Mode: "on", ProjectKey: "citation-core",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	source, err := store.Append(memorystore.AppendNoteOptions{
		Text: "A source record for the reviewed Core.",
	})
	require.NoError(t, err)
	candidate, err := store.CreateCoreCandidate(ctx, memorystore.CoreMemoryCandidateOptions{
		Content:   "Core citations have a dedicated usage ledger.",
		SourceIDs: []string{source.ID},
	})
	require.NoError(t, err)
	core, err := store.ActivateCore(ctx, candidate.ID, "admin:citation-test")
	require.NoError(t, err)

	citedRecord, err := store.Append(memorystore.AppendNoteOptions{
		Text: "The ordinary memory entry can be cited.",
	})
	require.NoError(t, err)
	uncitedRecord, err := store.Append(memorystore.AppendNoteOptions{
		Text: "The ordinary memory entry can remain uncited.",
	})
	require.NoError(t, err)
	answer := "Answer\n<agent-memory-citation>" +
		"<entry id=\"" + citedRecord.ID + "\" />" +
		"<entry id=\"" + core.ID + "\" />" +
		"</agent-memory-citation>"
	result, err := RecordAnswerExposure(ctx, store, AnswerExposureInput{
		Answer: answer, SessionID: "session-citation", TurnID: "turn-citation",
		InjectedIDs:     []string{citedRecord.ID, uncitedRecord.ID},
		CoreInjectedIDs: []string{core.ID},
	})
	require.NoError(t, err)
	require.Empty(t, result.Invalid)
	require.ElementsMatch(t, []string{citedRecord.ID, core.ID}, result.Cited)

	ordinaryCited, err := store.GetRecord(ctx, citedRecord.ID)
	require.NoError(t, err)
	require.Equal(t, 1, ordinaryCited.UseCount)
	ordinaryUncited, err := store.GetRecord(ctx, uncitedRecord.ID)
	require.NoError(t, err)
	require.Zero(t, ordinaryUncited.UseCount)
	ordinaryRows, err := store.ListUsage(ctx, memorystore.UsageFilter{
		MemoryID: citedRecord.ID, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, ordinaryRows, 1)
	require.Equal(t, memorystore.UsageCited, ordinaryRows[0].UseKind)

	coreRows, err := store.ListCoreUsage(ctx, memorystore.CoreUsageFilter{
		CoreID: core.ID, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, coreRows, 1)
	require.Equal(t, memorystore.UsageCited, coreRows[0].UseKind)

	ordinaryCoreRows, err := store.ListUsage(ctx, memorystore.UsageFilter{
		MemoryID: core.ID, Limit: 10,
	})
	require.NoError(t, err)
	require.Empty(t, ordinaryCoreRows)

	_, err = RecordAnswerExposure(ctx, store, AnswerExposureInput{
		Answer:    "Answer\n<agent-memory-citation><entry id=\"" + core.ID + "\" />",
		SessionID: "session-citation", TurnID: "turn-malformed",
		CoreInjectedIDs: []string{core.ID},
	})
	require.NoError(t, err)
	coreRows, err = store.ListCoreUsage(ctx, memorystore.CoreUsageFilter{
		CoreID: core.ID, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, coreRows, 2)
	require.Equal(t, memorystore.UsageInjectedOnly, coreRows[0].UseKind)
}
