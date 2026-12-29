package memoryruntime

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Use the same completed L1 window and L2 candidate path as session-end.
func seedProgressWindow(t *testing.T, store *memorystore.Store, session, msg, text string, seq int64, at time.Time) memorystore.TurnWindow {
	t.Helper()
	ctx := context.Background()
	window, _, err := store.EnsureTurnWindowForGeneration(ctx, memorystore.TurnWindow{
		SessionID: session, SessionGeneration: 1, StartDigestSeq: seq, EndDigestSeq: seq,
		TurnCount: 1, SourceHash: "hash-" + msg, SourceRevision: seq,
	})
	require.NoError(t, err)
	window, err = store.CompleteTurnWindowForGeneration(ctx, window.ID, 1, window.SourceHash, memorystore.TurnWindowSummary{Text: text})
	require.NoError(t, err)
	r := &Runtime{Store: store, Config: Config{ProjectKey: store.ProjectKey()}}
	err = r.ensureTurnWindowCandidate(ctx, SessionRef{ID: session, SessionGeneration: 1}, window,
		[]memorystore.TurnDigest{{UserMessageID: msg, DigestSeq: seq, EnqueuedAt: at}})
	require.NoError(t, err)
	return window
}

func TestProjectBriefAndRecentHandoffAcrossSessions(t *testing.T) {
	ctx := context.Background()
	c, store, generator := newSummaryReuseConsolidator(t, "hybrid")
	c.Config.MaxConsolidationRecords = 2
	constraint, err := store.InsertCandidate(ctx, memorystore.Candidate{
		SessionID: "A", SessionGeneration: 1, Kind: "preference", Text: "Atlas must use the copper adapter.",
		SourceType: "manual", SourceMessageIDs: []string{"atlas-original"}, Confidence: 1,
	})
	require.NoError(t, err)
	first, err := c.RunForcedForSession(ctx, "session_end", "A")
	require.NoError(t, err)
	require.Contains(t, first.SummaryText, "copper")
	core, err := store.CreateCoreCandidate(ctx, memorystore.CoreMemoryCandidateOptions{
		Content: "Atlas uses copper.", SourceIDs: []string{constraint.ID},
	})
	require.NoError(t, err)
	selection, err := store.SelectForInjectV2(memorystore.InjectOptions{Query: "Atlas"})
	require.NoError(t, err)
	require.Nil(t, selection.Core, "a candidate is not an approval")
	_, err = store.ActivateCore(ctx, core.ID, "reviewer")
	require.NoError(t, err)

	for i := int64(1); i <= 6; i++ {
		seedProgressWindow(t, store, "B", fmt.Sprint(i), fmt.Sprintf("Borealis migration pending step %d", i), i, time.Now().UTC())
		next, err := c.RunForcedForSession(ctx, "session_end", "B")
		require.NoError(t, err)
		require.Equal(t, 1, next.Promoted)
		require.Equal(t, first.SummaryID, next.SummaryID)
		require.Equal(t, first.Revision, next.Revision)
	}
	require.Equal(t, 1, generator.calls)
	require.Len(t, generator.inputs[0].Records, 1)
	t.Logf("session-end runs=7 summary generations=%d revision=%d", generator.calls, first.Revision)

	manager := contextmgr.NewManager(contextmgr.DefaultBudget(), nil)
	manager.ProjectMemory = store
	build := func(goal string, previous ...string) (string, string) {
		t.Helper()
		input := contextmgr.BuildInput{SessionID: "C", Goal: goal}
		for _, text := range previous {
			input.History = append(input.History, *types.NewUserMessage(text))
		}
		input.History = append(input.History, *types.NewUserMessage(goal))
		var stable, recall string
		for _, message := range manager.Build(ctx, input).Messages {
			switch message.Metadata.GetString("context_stage", "") {
			case "project_memory":
				stable += message.Content
			case "project_memory_recall":
				recall += message.Content
			}
		}
		return stable, recall
	}
	stable, recall := build("Atlas", "Borealis")
	require.Contains(t, stable, "reviewed project core")
	require.Contains(t, stable, "copper")
	require.NotContains(t, stable, "Borealis")
	require.Empty(t, recall)
	for _, goal := range []string{"继续", "按建议继续实现", "resume", "继续处理"} {
		_, dynamic := build(goal)
		require.Empty(t, dynamic, "ambiguous continuation in a new session: %s", goal)
		_, dynamic = build(goal, "Borealis")
		require.Contains(t, dynamic, "pending step 6", goal)
	}
	for _, goal := range []string{"继续上次任务", "resume the previous task", "Borealis", "继续修复 Borealis"} {
		prefix, dynamic := build(goal)
		require.Equal(t, stable, prefix)
		require.Contains(t, dynamic, "recent handoff", goal)
		require.Contains(t, dynamic, "pending step 6", goal)
		require.Equal(t, 1, strings.Count(dynamic, "pending step"))
	}
	for _, previous := range []string{"Atlas", "继续修复 Atlas"} {
		_, recall = build("继续", "Borealis", previous)
		require.Empty(t, recall, "only the immediately preceding topic may guide a continuation")
	}
	_, recall = build("继续", "Atlas", "继续修复 Borealis")
	require.Contains(t, recall, "pending step 6")
	_, err = store.CorrectRecord(ctx, constraint.ID, "Atlas now requires ceramic.")
	require.NoError(t, err)
	stable, recall = build("copper")
	require.Contains(t, stable, "ceramic")
	require.NotContains(t, stable+recall, "copper")
	require.NotContains(t, stable+recall, constraint.ID)
}

func TestHandoffMemoryAuditFollowup(t *testing.T) {
	ctx := context.Background()
	c, store, _ := newSummaryReuseConsolidator(t, "hybrid")
	const audit = "需要观察最近的 ai memory 的运行情况，当前已经是最新的程序"
	const wrong = "当前任务：审查并修订 Codex 会话身份与 Runtime 对齐方案文档。最新要求：运行测试。ai-agent-runtime main"
	seedProgressWindow(t, store, "docs", "doc", wrong, 1, time.Now())
	_, err := c.RunForcedForSession(ctx, "session_end", "docs")
	require.NoError(t, err)
	manager := contextmgr.NewManager(contextmgr.DefaultBudget(), nil)
	manager.ProjectMemory = store
	build := func(session, goal string, previous ...string) string {
		t.Helper()
		in := contextmgr.BuildInput{SessionID: session, Goal: goal}
		for _, text := range append(previous, goal) {
			in.History = append(in.History, *types.NewUserMessage(text))
		}
		for _, msg := range manager.Build(ctx, in).Messages {
			if msg.Metadata.GetString("context_stage", "") == "project_memory_recall" {
				return msg.Content
			}
		}
		return ""
	}
	for _, query := range []string{audit, "当前最新运行情况", "继续处理", "code", "AI", "身份验证缓存"} {
		t.Run(query, func(t *testing.T) {
			require.Empty(t, build("new", query))
		})
	}
	t.Run("followup", func(t *testing.T) {
		require.Empty(t, build("new", "继续处理", "Codex", audit))
	})
	require.Contains(t, build("docs", "继续处理"), "Codex")
	require.Contains(t, build("new", "会话身份对齐"), "Codex")

	seedProgressWindow(t, store, "audit", "mem", "Memory 召回质量待复核", 1, time.Now().Add(-time.Hour))
	_, err = c.RunForcedForSession(ctx, "session_end", "audit")
	require.NoError(t, err)
	for _, dynamic := range []string{build("new", audit), build("new", "继续处理", audit)} {
		require.Contains(t, dynamic, "召回质量")
		require.NotContains(t, dynamic, "Codex")
	}
}

func TestHandoffNeverRestatesCorrectedOrForgottenEvidence(t *testing.T) {
	ctx := context.Background()
	for _, action := range []string{"correct", "forget"} {
		t.Run(action, func(t *testing.T) {
			c, store, _ := newSummaryReuseConsolidator(t, "hybrid")
			fact, err := store.InsertCandidate(ctx, memorystore.Candidate{
				SessionID: "A", SessionGeneration: 1, SourceMessageIDs: []string{"same-message"},
				Kind: "decision", Text: "Orchid uses obsolete transport.", Confidence: 1,
			})
			require.NoError(t, err)
			seedProgressWindow(t, store, "A", "same-message", "Orchid: finish obsolete transport rollout.", 1, time.Now())
			_, err = c.RunForcedForSession(ctx, "session_end", "A")
			require.NoError(t, err)
			core, err := store.CreateCoreCandidate(ctx, memorystore.CoreMemoryCandidateOptions{
				Content: "Use obsolete transport.", SourceIDs: []string{fact.ID},
			})
			require.NoError(t, err)
			_, err = store.ActivateCore(ctx, core.ID, "reviewer")
			require.NoError(t, err)
			for _, query := range []string{"Orchid", "continue previous task"} {
				selection, err := store.SelectForInjectV2(memorystore.InjectOptions{Query: query, SessionID: "C"})
				require.NoError(t, err)
				require.NotNil(t, selection.Core)
				require.NotNil(t, selection.Summary)
				require.Empty(t, selection.Recall, "shared evidence must not also appear in a window")
			}
			if action == "correct" {
				_, err = store.CorrectRecord(ctx, fact.ID, "Switch to a new transport.")
			} else {
				err = store.DeleteRecord(ctx, fact.ID)
			}
			require.NoError(t, err)
			for _, query := range []string{"Orchid", "continue previous task"} {
				selection, err := store.SelectForInjectV2(memorystore.InjectOptions{Query: query, SessionID: "C"})
				require.NoError(t, err)
				require.Nil(t, selection.Core)
				require.Nil(t, selection.Summary)
				require.Empty(t, selection.Recall)
				require.NotContains(t, selection.IDs, fact.ID)
				for _, item := range selection.Stable {
					require.NotContains(t, item.Text, "obsolete")
				}
			}
		})
	}
}

func TestHandoffWindowExpiresAndInvalidates(t *testing.T) {
	ctx := context.Background()
	c, store, generator := newSummaryReuseConsolidator(t, "hybrid")
	at := time.Now().UTC().Add(-time.Hour)
	window := seedProgressWindow(t, store, "current", "pending", "Lighthouse deployment is pending", 1, at)
	seedProgressWindow(t, store, "delayed", "earlier", "Harbor installation in progress", 1, at.Add(-time.Hour))
	seedProgressWindow(t, store, "old", "delayed", "Ancient sprint retro", 2, at.AddDate(0, 0, -8))
	_, err := c.RunForcedForSession(ctx, "session_end", "current")
	require.NoError(t, err)
	require.Zero(t, generator.calls)
	selectAt := func(query string, now time.Time) []memorystore.Record {
		t.Helper()
		selection, err := store.SelectForInjectV2(memorystore.InjectOptions{Query: query, Now: now})
		require.NoError(t, err)
		require.Nil(t, selection.Summary)
		require.Empty(t, selection.Stable)
		return selection.Recall
	}
	recent := selectAt("继续上次任务", time.Now())
	require.Len(t, recent, 1)
	require.Equal(t, "current", recent[0].SourceSessionID, "rank by evidence time, not rollup time")
	require.Empty(t, selectAt("Ancient", time.Now()), "late rollup must not refresh the TTL")
	require.Len(t, selectAt("Lighthouse", at.Add(7*24*time.Hour-time.Second)), 1)
	require.Empty(t, selectAt("Lighthouse", at.Add(7*24*time.Hour)))
	_, err = store.CompleteTurnWindowForGeneration(ctx, window.ID, 1, window.SourceHash, memorystore.TurnWindowSummary{Text: "Changed"})
	require.NoError(t, err)
	require.Empty(t, selectAt("Lighthouse", time.Now()), "old L2 mirror no longer matches L1")
	recent = selectAt("继续上次任务", time.Now())
	require.Len(t, recent, 1)
	require.Equal(t, "delayed", recent[0].SourceSessionID, "fall back to the next valid source")
}
