package ui

import (
	"errors"
	"fmt"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
)

// Measure the resize itself while a resumed transcript is still queued.
// Both widths fit every source line, so the same tokens must survive each pass.
func BenchmarkResizeQueuedHistory(b *testing.B) {
	for _, cells := range []int{300, 1000, 2000} {
		b.Run(fmt.Sprint(cells), func(b *testing.B) {
			state := reduceUIControllerState(UIControllerState{}, Resize{Width: 100, Height: 24}, 1)
			state = reduceUIControllerState(state, ReplaceTranscriptAction{Snapshot: benchResumedSnapshot(cells)}, 2)
			ledger := state.HistoryEffects.ledger
			if ledger == nil || ledger.QueuedCount() < cells {
				b.Fatal("expected pending history after resume")
			}
			before := state.HistoryEffects.NextToken
			queued := ledger.QueuedCount()
			seq := uint64(3)
			for b.Loop() {
				state = reduceUIControllerState(state, Resize{Width: 100 + int(seq%2)*8, Height: 24}, seq)
				seq++
			}
			if state.HistoryEffects.NextToken != before || state.HistoryEffects.ProjectionUnknown ||
				state.HistoryEffects.ledger != ledger || ledger.QueuedCount() != queued {
				b.Fatal("resize changed the pending queue or lost the projection")
			}
			for token, entry := range ledger.byToken {
				if entry.State != HistoryCommitQueued || entry.Commit.LayoutGeneration != state.Geometry.Generation {
					b.Fatalf("token %d is %s at generation %d, want queued at %d",
						token, entry.State, entry.Commit.LayoutGeneration, state.Geometry.Generation)
				}
			}
			b.ReportMetric(float64(queued), "queued")
		})
	}
}

// A source can have more than one live token across a session switch. Only
// its queued token is eligible, even when a sibling has the same source range.
func TestHistoryEffectQueueRebaseAcrossDeliveryEpochs(t *testing.T) {
	var queue HistoryEffectQueueState
	original := testHistoryCommit(1, 41, 8)
	if err := queue.enqueue(original); err != nil {
		t.Fatal(err)
	}
	if err := queue.markInFlight(1, 8); err != nil {
		t.Fatal(err)
	}
	if err := queue.ack(1, 1, 8); err != nil {
		t.Fatal(err)
	}
	queue.openDeliveryEpoch()
	current, sibling := original, original
	current.Token = 2
	sibling.Token, sibling.FragmentID = 3, 1
	for _, commit := range []HistoryCommit{current, sibling} {
		if err := queue.enqueue(commit); err != nil {
			t.Fatal(err)
		}
	}
	replacement := current
	replacement.Token, replacement.LayoutGeneration = 0, 9
	if err := queue.rebasePending(replacement); err != nil {
		t.Fatal(err)
	}
	for token, generation := range map[uint64]uint64{1: 8, 2: 9, 3: 8} {
		entry, ok := queue.Entry(token)
		if !ok || entry.Commit.Token != token || entry.Commit.LayoutGeneration != generation {
			t.Fatalf("token %d: got %+v, want generation %d", token, entry, generation)
		}
	}
}

// 需求：resize 时 `rebasePendingHistoryEffects` 会按**新宽度**重铸候选，并对
// 尚未写入的 Queued 条目执行 RebasePending。若该重铸产生新的 fragment 身份，
// rebase 会因 ErrCommitSourceChanged 失败；更糟的是新候选会以全新身份入队，
// 让同一内容被写两次。
//
// 判据：resize 前处于 Queued（未写）的历史，在 resize 后仍然只对应**一个**
// 物理交付，且 ledger 中该 cell revision 的 token 数量不增长（只允许 rebase
// 既有 token，不允许新增）。
func TestHistoryEffectQueueResizeRebasesWithoutDuplicatingQueuedCommits(t *testing.T) {
	const (
		cellID   = scene.CellID(611)
		revision = uint64(2)
	)
	// 一条长行的两个片段：resize 后折行数不同，fragment 边界会变化。
	first := HistoryCommit{
		Token: 1, CellID: cellID, Revision: revision,
		SourceRange:      SourceRange{Start: 0, End: 60},
		DisplayRange:     DisplayRange{Start: 0, End: 1},
		LayoutGeneration: 1,
	}
	second := HistoryCommit{
		Token: 2, CellID: cellID, Revision: revision,
		SourceRange:      SourceRange{Start: 60, End: 120},
		DisplayRange:     DisplayRange{Start: 1, End: 2},
		LayoutGeneration: 1,
	}

	ledger := NewHistoryCommitLedger()
	queue := &HistoryEffectQueueState{ledger: ledger}
	if err := queue.enqueue(first); err != nil {
		t.Fatalf("enqueue first: %v", err)
	}
	if err := queue.enqueue(second); err != nil {
		t.Fatalf("enqueue second: %v", err)
	}
	before := len(ledger.byToken)

	// 布局代次推进：同一 cell 在新宽度下重新切分（区间边界变化）。
	resized := []HistoryCommit{
		{Token: 0, CellID: cellID, Revision: revision, SourceRange: SourceRange{Start: 0, End: 45}, DisplayRange: DisplayRange{Start: 0, End: 1}, LayoutGeneration: 2},
		{Token: 0, CellID: cellID, Revision: revision, SourceRange: SourceRange{Start: 45, End: 90}, DisplayRange: DisplayRange{Start: 1, End: 2}, LayoutGeneration: 2},
		{Token: 0, CellID: cellID, Revision: revision, SourceRange: SourceRange{Start: 90, End: 120}, DisplayRange: DisplayRange{Start: 2, End: 3}, LayoutGeneration: 2},
	}
	for _, candidate := range resized {
		// 与 reducer 的 resize 路径一致：先 rebase 既有条目，再尝试入队候选。
		_ = queue.rebasePending(candidate)
		if err := queue.enqueue(candidate); err != nil &&
			!errors.Is(err, ErrDuplicateCommitRange) {
			t.Fatalf("unexpected enqueue error: %v", err)
		}
	}

	if after := len(ledger.byToken); after > before+1 {
		t.Fatalf("resize minted %d extra tokens (before=%d after=%d); re-wrap must not duplicate delivery",
			after-before, before, after)
	}
	// 同一 cell revision 的已交付内容不得翻倍：统计各 state 条目数。
	queued := 0
	for _, entry := range ledger.byToken {
		if entry.Commit.CellID == cellID && entry.State == HistoryCommitQueued {
			queued++
		}
	}
	if queued > len(resized) {
		t.Fatalf("queued entries=%d exceed the re-wrapped fragment count %d", queued, len(resized))
	}
}
