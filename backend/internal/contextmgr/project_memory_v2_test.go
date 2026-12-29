package contextmgr

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type fakeProjectMemoryV2Store struct {
	selection         memorystore.Selection
	calls             int
	legacyCalls       int
	disableStageSplit bool
	lastOptions       memorystore.InjectOptions
}

func (f *fakeProjectMemoryV2Store) SelectForInject(memorystore.InjectOptions) ([]memorystore.Note, error) {
	f.legacyCalls++
	return nil, nil
}

func (f *fakeProjectMemoryV2Store) SelectForInjectV2(options memorystore.InjectOptions) (memorystore.Selection, error) {
	f.calls++
	f.lastOptions = options
	return f.selection, nil
}

func (f *fakeProjectMemoryV2Store) V2InjectionEnabled() bool      { return true }
func (f *fakeProjectMemoryV2Store) MemoryStageSplitEnabled() bool { return !f.disableStageSplit }
func (f *fakeProjectMemoryV2Store) ProjectionCurrent(_ context.Context, src memorystore.ProjectionSources) bool {
	return src.SummaryRevision == 0 || src.SummaryRevision == f.selection.Revision
}

func TestProjectMemorySkipsSelectorWhenResolvedBudgetIsExhausted(t *testing.T) {
	store := &fakeProjectMemoryV2Store{}
	manager := NewManager(DefaultBudget(), nil)
	manager.ProjectMemory = store
	input := BuildInput{
		Goal: "continue", TaskID: "task", PromptBudget: 100,
		History:     []types.Message{*types.NewUserMessage("continue")},
		CountTokens: func([]types.Message) int { return 100 },
	}
	manager.Build(context.Background(), input)
	require.Zero(t, store.calls)
	input.PromptBudget = 150
	manager.Budget.ProjectMemoryTokens = 0
	manager.Build(context.Background(), input)
	require.Zero(t, store.calls)
	require.Zero(t, store.legacyCalls)
	manager.Budget.ProjectMemoryTokens = 200
	manager.Build(context.Background(), input)
	require.Equal(t, 1, store.calls)
	require.Equal(t, 50, store.lastOptions.TokenBudget)
	require.Equal(t, "task", store.lastOptions.TaskID)
	require.Equal(t, "continue", store.lastOptions.CurrentGoal)
}

func TestMemoryRecallQueryExcludesHostPromptsAndPreservesUserText(t *testing.T) {
	reminder := `<system-reminder kind="child_mailbox">` + "\n[Child mailbox]\n" + strings.Repeat("private", 100) + "</system-reminder>"
	input := BuildInput{
		Goal: reminder + "继续检查" + reminder,
		History: []types.Message{
			*types.NewUserMessage("项目记忆"),
			*types.NewUserMessage("处理过期记录" + reminder),
			*types.NewUserMessage("处理过期记录"),
			*types.NewUserMessage(types.SupervisionPromptTag + " wake"),
			*types.NewUserMessage("<system-reminder>private</system-reminder>"),
			{Role: "user", Content: "injected", Metadata: types.Metadata{metaContextStage: "active_goal"}},
			{Role: "user", Content: "transient", Metadata: types.Metadata{types.MetadataKeyTransientPrompt: true}},
			{Role: "user", Content: "mail", Metadata: types.Metadata{"system_reminder": true}},
			{Role: "user", Content: "control", Metadata: types.Metadata{"ephemeral_instruction": true}},
			*types.NewUserMessage(reminder),
		},
	}
	require.Equal(t, "继续检查\n处理过期记录\n项目记忆", buildMemoryRecallQuery(input))
	require.Equal(t, reminder, input.History[len(input.History)-1].Content)
	input.Goal = types.SupervisionPreflightPromptHeader + " wake"
	require.Equal(t, "处理过期记录\n项目记忆", buildMemoryRecallQuery(input))
	require.Equal(t, "解释 <system-reminder> 标签", memoryRecallText("解释 <system-reminder> 标签"))
	quoted := "解释 `<system-reminder>示例</system-reminder>` 的含义"
	require.Equal(t, quoted, memoryRecallText(quoted))
	require.Empty(t, buildMemoryRecallQuery(BuildInput{Goal: reminder, History: []types.Message{*types.NewUserMessage(reminder)}}))
	require.Empty(t, memoryRecallText("[Child mailbox]\njob complete"))
}

func TestBuildProjectMemoryStableAndRecallSplit(t *testing.T) {
	store := &fakeProjectMemoryV2Store{selection: memorystore.Selection{
		Summary:  &memorystore.Summary{ID: "sum_1", Revision: 7, Text: "Stable project summary."},
		Stable:   []memorystore.Record{{ID: "mem_pinned", Kind: "decision", Text: "Keep injections append-only.", Pinned: true}},
		Recall:   []memorystore.Record{{ID: "mem_recall", Kind: "workflow", Text: "Run context tests before merging."}},
		Revision: 7,
		IDs:      []string{"mem_pinned", "mem_recall"},
	}}
	manager := NewManager(DefaultBudget(), nil)
	manager.ProjectMemory = store

	result := manager.Build(context.Background(), BuildInput{
		TraceID:            "trace-1",
		TurnID:             "turn-1",
		SessionID:          "session-1",
		Goal:               "memory injection",
		ActiveGoalGuidance: "Keep the stable prefix unchanged.",
		History: []types.Message{
			*types.NewSystemMessage("system"),
			*types.NewUserMessage("implement memory"),
		},
		CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})

	var stable, recall *types.Message
	for i := range result.Messages {
		switch result.Messages[i].Metadata.GetString("context_stage", "") {
		case "project_memory":
			stable = &result.Messages[i]
		case "project_memory_recall":
			recall = &result.Messages[i]
		}
	}
	require.NotNil(t, stable)
	require.NotNil(t, recall)
	require.Equal(t, 2, stable.Metadata.GetInt("memory_version", 0))
	require.Equal(t, "stable", stable.Metadata.GetString("memory_block_kind", ""))
	require.Equal(t, int64(7), metadataInt64(stable.Metadata, "memory_revision"))
	require.Equal(t, "recall", recall.Metadata.GetString("memory_block_kind", ""))
	require.Equal(t, "project_memory_recall", result.Messages[len(result.Messages)-1].Metadata.GetString("context_stage", ""))
	require.True(t, result.Metadata["memory_version"] == 2)
	require.Contains(t, store.lastOptions.Query, "memory injection")
	require.Contains(t, store.lastOptions.Query, "implement memory")
	require.Equal(t, "turn-1", store.lastOptions.TurnID,
		"project-memory recall trace must carry the durable turn id, not the provider trace id")
	require.Equal(t, "turn-1", stable.Metadata.GetString(metaContextTurnID, ""))
}

func TestBuildProjectMemoryRecallTraceAndUsageShareDurableTurnID(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := memorystore.New(memorystore.Config{
		Root: dir, Mode: "on", StorePath: filepath.Join(dir, "memory.db"),
		InjectionMode: "hybrid", RecallTraceEnabled: true, RecallTraceSampleRate: 1,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	note, err := store.Append(memorystore.AppendNoteOptions{
		Text: "trace turn link durable identity", Kind: "fact",
	})
	require.NoError(t, err)

	manager := NewManager(DefaultBudget(), nil)
	manager.ProjectMemory = store
	manager.Build(ctx, BuildInput{
		TraceID: "trace-link", TurnID: "turn-link", SessionID: "session-link",
		Goal: "trace turn link durable identity",
		History: []types.Message{
			*types.NewSystemMessage("system"),
			*types.NewUserMessage("trace turn link durable identity"),
		},
		CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})

	traces, err := store.ListRecallTraces(ctx, "session-link", 10)
	require.NoError(t, err)
	require.Len(t, traces, 1)
	require.Equal(t, "turn-link", traces[0].TurnID)

	_, err = store.RecordAnswerExposure(ctx, memorystore.AnswerExposureInput{
		Answer: "ok", SessionID: "session-link", TurnID: "turn-link",
		MessageID: "message-link", InjectedIDs: []string{note.ID},
	})
	require.NoError(t, err)
	usage, err := store.ListUsage(ctx, memorystore.UsageFilter{
		SessionID: "session-link", TurnID: "turn-link",
	})
	require.NoError(t, err)
	require.Len(t, usage, 1)
	require.Equal(t, note.ID, usage[0].MemoryID)
	require.Equal(t, "turn-link", usage[0].TurnID)
}

func TestBuildProjectMemoryCorePrecedesSummaryAndKeepsCoreIDSeparate(t *testing.T) {
	store := &fakeProjectMemoryV2Store{selection: memorystore.Selection{
		Core: &memorystore.CoreMemory{
			ID: "core_1", Version: 3, Content: "Keep the project memory boundary stable.",
			SourceIDs: []string{"mem_evidence"},
		},
		Summary: &memorystore.Summary{
			ID: "sum_1", Revision: 4, Text: "Project summary follows core.",
			RecordIDs: []string{"mem_summary_source"},
		},
		Stable: []memorystore.Record{{
			ID: "mem_pinned", Kind: "decision", Text: "Preserve pinned decisions.", Pinned: true,
		}},
		IDs: []string{"core_1", "mem_summary_source", "mem_pinned"},
	}}
	manager := NewManager(DefaultBudget(), nil)
	manager.ProjectMemory = store

	result := manager.Build(context.Background(), BuildInput{
		TraceID: "turn-core", SessionID: "session-core", Goal: "continue memory work",
		History:     []types.Message{*types.NewSystemMessage("system"), *types.NewUserMessage("continue")},
		CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})
	var stable *types.Message
	for i := range result.Messages {
		if result.Messages[i].Metadata.GetString("context_stage", "") == "project_memory" {
			stable = &result.Messages[i]
			break
		}
	}
	require.NotNil(t, stable)
	coreAt := strings.Index(stable.Content, "[reviewed project core v3]")
	summaryAt := strings.Index(stable.Content, "Project summary follows core.")
	pinnedAt := strings.Index(stable.Content, "Preserve pinned decisions.")
	require.NotEqual(t, -1, coreAt)
	require.Less(t, coreAt, summaryAt)
	require.Less(t, summaryAt, pinnedAt)
	require.Contains(t, stable.Content, "(id=core_1)")
	require.NotContains(t, stable.Content, "mem_evidence")
	require.Equal(t, "core_1", stable.Metadata.GetString("project_core_id", ""))
	require.Equal(t, true, result.Metadata["project_core_injected"])
	require.Equal(t, "core_1", result.Metadata["project_core_id"])
	require.Equal(t, 2, stable.Metadata.GetInt("project_memory_count", 0))
	require.Equal(t, []string{"mem_summary_source", "mem_pinned"},
		metadataStrings(stable.Metadata, "memory_ids"),
		"the synthetic core id must not enter the memory_entries citation/usage id set")
	require.Equal(t, []string{"mem_evidence"},
		metadataStrings(stable.Metadata, "project_core_source_ids"))
}

func TestBuildProjectMemoryGroupInjectedOncePerTurn(t *testing.T) {
	store := &fakeProjectMemoryV2Store{selection: memorystore.Selection{
		Stable: []memorystore.Record{{ID: "mem_stable", Kind: "decision", Text: "stable"}},
		IDs:    []string{"mem_stable"},
	}}
	manager := NewManager(DefaultBudget(), nil)
	manager.ProjectMemory = store
	history := []types.Message{
		*types.NewSystemMessage("system"),
		*types.NewUserMessage("implement memory"),
	}
	first := manager.Build(context.Background(), BuildInput{
		TraceID: "turn-1", SessionID: "session-1", Goal: "memory", History: history,
		CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})
	require.Equal(t, 1, store.calls)
	second := manager.Build(context.Background(), BuildInput{
		TraceID: "turn-1", SessionID: "session-1", Goal: "memory",
		History:     first.Messages,
		CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})
	require.Equal(t, 1, store.calls, "same turn must reuse the first memory plan")
	require.Len(t, second.Messages, len(first.Messages), "no second memory group should be appended")
}

func TestBuildProjectMemoryRebuildsAcrossTurnsAndResume(t *testing.T) {
	store := &fakeProjectMemoryV2Store{selection: memorystore.Selection{
		Stable: []memorystore.Record{{ID: "mem_old", Kind: "decision", Text: "old turn projection"}},
		IDs:    []string{"mem_old"},
	}}
	manager := NewManager(DefaultBudget(), nil)
	manager.ProjectMemory = store
	base := []types.Message{
		*types.NewSystemMessage("system"),
		*types.NewUserMessage("continue the project"),
	}

	first := manager.Build(context.Background(), BuildInput{
		TurnID: "turn-old", SessionID: "session-rebuild", Goal: "continue the project",
		History: base, CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})
	require.Equal(t, 1, store.calls)
	require.Contains(t, projectMemoryStageContents(first.Messages), "old turn projection")

	store.selection = memorystore.Selection{
		Stable: []memorystore.Record{{ID: "mem_new", Kind: "decision", Text: "new turn projection"}},
		IDs:    []string{"mem_new"},
	}
	next := manager.Build(context.Background(), BuildInput{
		TurnID: "turn-new", SessionID: "session-rebuild", Goal: "continue the project",
		History: first.Messages, CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})
	require.Equal(t, 2, store.calls, "a new logical turn must select a fresh projection")
	require.NotContains(t, projectMemoryStageContents(next.Messages), "old turn projection")
	require.Equal(t, 1, countProjectMemoryProjections(next.Messages))

	// A JSON-restored history cannot carry the in-process source proof. Resume
	// must rebuild rather than trusting a serialized memory_sources map.
	raw, err := json.Marshal(first.Messages)
	require.NoError(t, err)
	var restored []types.Message
	require.NoError(t, json.Unmarshal(raw, &restored))
	resumed := manager.Build(context.Background(), BuildInput{
		TurnID: "turn-old", SessionID: "session-rebuild", Goal: "continue the project",
		History: restored, CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})
	require.Equal(t, 3, store.calls, "resume must revalidate and rebuild the projection")
	require.NotContains(t, projectMemoryStageContents(resumed.Messages), "old turn projection")
	require.Contains(t, projectMemoryStageContents(resumed.Messages), "new turn projection")
	require.Equal(t, 1, countProjectMemoryProjections(resumed.Messages))
}

func projectMemoryStageContents(messages []types.Message) string {
	var out strings.Builder
	for _, message := range messages {
		if types.IsProjectMemoryProjection(message) {
			out.WriteString(message.Content)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func countProjectMemoryProjections(messages []types.Message) int {
	count := 0
	for _, message := range messages {
		if types.IsProjectMemoryProjection(message) {
			count++
		}
	}
	return count
}

func TestBuildProjectMemoryWithoutStageSplitMergesRecall(t *testing.T) {
	store := &fakeProjectMemoryV2Store{
		disableStageSplit: true,
		selection: memorystore.Selection{
			Stable: []memorystore.Record{{ID: "mem_pinned", Kind: "decision", Text: "stable", Pinned: true}},
			Recall: []memorystore.Record{{ID: "mem_recall", Kind: "workflow", Text: "query specific"}},
			IDs:    []string{"mem_pinned", "mem_recall"},
		},
	}
	manager := NewManager(DefaultBudget(), nil)
	manager.ProjectMemory = store
	result := manager.Build(context.Background(), BuildInput{
		TraceID: "turn-1", SessionID: "session-1", Goal: "query specific",
		History: []types.Message{
			*types.NewSystemMessage("system"),
			*types.NewUserMessage("implement memory"),
		},
		CountTokens: func(messages []types.Message) int { return len(messages) * 20 },
	})
	require.Equal(t, 1, store.calls)
	for _, message := range result.Messages {
		require.NotEqual(t, "project_memory_recall", message.Metadata.GetString("context_stage", ""))
	}
	var stable *types.Message
	for i := range result.Messages {
		if result.Messages[i].Metadata.GetString("context_stage", "") == "project_memory" {
			stable = &result.Messages[i]
		}
	}
	require.NotNil(t, stable)
	require.Contains(t, stable.Content, "query specific")
	require.NotEqual(t, true, result.Metadata["project_memory_recall_injected"])
}
