package memorystore

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSelectForInjectV2UsesCJKQueryTerms(t *testing.T) {
	store, err := New(Config{Root: t.TempDir(), Mode: "on", InjectionMode: "notes"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	candidate, err := store.InsertCandidate(context.Background(), Candidate{
		SessionID: "recall-terms", Kind: "decision",
		Text:       "记忆内容抽取、保存、召回、写入必须形成闭环。",
		Confidence: 0.9, SourceHash: "recall-terms-hash", SourceRevision: 1,
	})
	require.NoError(t, err)
	_, err = store.PromoteCandidate(context.Background(), candidate.ID)
	require.NoError(t, err)

	selection, err := store.SelectForInjectV2(InjectOptions{
		Query: "继续修复缺口，先处理记忆抽取、保存、召回、写入", Limit: 5, TokenBudget: 900,
	})
	require.NoError(t, err)
	require.Greater(t, selection.CandidateCount, 0)
	require.Contains(t, selection.IDs, candidate.ID)
}

func TestRecallQueryTermsProtectEachSegment(t *testing.T) {
	terms := recallQueryTerms("记忆内容抽取，保存，召回，写入")
	require.Contains(t, terms, "保存")
	require.Contains(t, terms, "召回")
	require.Contains(t, terms, "写入")
}
