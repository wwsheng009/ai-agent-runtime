package ui

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/scene"
)

func TestHistoryRecoveryResizeSwitchWritesBothSessionsOnce(t *testing.T) {
	controller := newHistoryExecutorController(t, nil)
	if !controller.Post(Resize{Width: 100, Height: 24, Generation: 1}) {
		t.Fatal("post initial geometry")
	}
	const oldRow, oldTail, newRow = "FIRST-SESSION-ROW", "FIRST-SESSION-END", "OTHER-SESSION-ROW"
	postMarkedTranscript(t, controller, []string{oldRow, oldTail}, false)
	controller.WaitIdle()
	writer := newTerminalSessionBlockingWriter()
	executor := NewTerminalSessionExecutor(controller, NewTerminalSession(writer))
	t.Cleanup(func() {
		writer.unblock()
		executor.Close()
	})
	executor.Request()
	batch := writer.waitStarted(t, 1)
	if !bytes.Contains(batch, []byte(oldRow)) || !bytes.Contains(batch, []byte(oldTail)) {
		t.Fatal("first transaction did not contain both old rows")
	}
	replacement := scrollbackGrantSnapshot(2, newRow)
	if !controller.Post(ReplaceTranscriptAction{
		Snapshot: replacement, NewDeliveryEpoch: true, ArmScrollbackReplay: true,
	}) || !controller.Post(Resize{Width: 72, Height: 24, Generation: 2}) {
		t.Fatal("post replacement while writing")
	}
	controller.WaitIdle()
	drainExecutorAllowingWrites(t, executor, controller, writer)
	assertTerminalSessionExecutorDrainedHistory(t, controller.State())

	if !controller.Post(Resize{Width: 12, Height: 24, Generation: 3}) ||
		!controller.Post(ReplaceTranscriptAction{Snapshot: replacement, ArmScrollbackReplay: true}) {
		t.Fatal("post same-session reload")
	}
	controller.WaitIdle()
	drainExecutorAllowingWrites(t, executor, controller, writer)
	state := controller.State()
	assertTerminalSessionExecutorDrainedHistory(t, state)
	raw := string(writer.joinedBytes())
	if strings.Count(raw, oldRow) != 1 || strings.Count(raw, oldTail) != 1 || strings.Count(raw, newRow) != 1 ||
		strings.Index(raw, newRow) < strings.Index(raw, oldTail) || strings.Contains(raw, "\x1b[3J") ||
		state.HistoryEffects.NextToken != 3 {
		t.Fatalf("expected two ordered writes without replay, minted %d tokens: %q", state.HistoryEffects.NextToken, raw)
	}
}

// The last fragment has no sibling left to establish a width-independent
// replay guard. The write result can arrive on either side of the resize.
func TestHistoryRecoveryResizeLastWrite(t *testing.T) {
	for _, timing := range []string{"before failure", "after settle"} {
		t.Run(timing, func(t *testing.T) {
			state := reduceUIControllerState(UIControllerState{}, Resize{Width: 100, Height: 24}, 1)
			state = reduceUIControllerState(state, ReplaceTranscriptAction{
				Snapshot: scrollbackGrantSnapshot(1, strings.Repeat("failed ", 10)),
			}, 2)
			pending := state.HistoryEffects.Pending()
			if len(pending) != 1 {
				t.Fatalf("expected one wide fragment, got %d", len(pending))
			}
			head := pending[0]
			state = reduceUIControllerState(state, BeginHistoryCommit{
				Token: head.Token, LayoutGeneration: head.LayoutGeneration,
			}, 3)
			narrow := Resize{Width: 24, Height: 24}
			if timing == "before failure" {
				state = reduceUIControllerState(state, narrow, 4)
			}
			state = reduceUIControllerState(state, HistoryCommitFailed{
				Token: head.Token, LayoutGeneration: head.LayoutGeneration,
				Err: errors.New("short write"), MayHavePartiallyWritten: true,
			}, 5)
			if state.HistoryEffects.WriteCursor != 0 || !historyCommitEntry(t, state, head.Token).Unresolved() {
				t.Fatalf("partial write left cursor %d or missed quarantine", state.HistoryEffects.WriteCursor)
			}
			state = settleSessionSwitch(state, 6)
			if !historyCommitEntry(t, state, head.Token).IsSettled() {
				t.Fatal("partial write must settle in place")
			}
			if timing == "after settle" {
				state = reduceUIControllerState(state, narrow, 8)
			}
			state = reduceUIControllerState(state, ReplaceTranscriptAction{
				Snapshot: state.Transcript.Snapshot(), ArmScrollbackReplay: true,
			}, 9)
			if got := state.HistoryEffects.NextToken; got != head.Token {
				t.Fatalf("recovery and resize requeued %d fragments", got-head.Token)
			}
		})
	}
}

func TestHistoryRecoveryResizeAfterUnwrittenSessionSwitch(t *testing.T) {
	for _, reset := range []bool{false, true} {
		name := "replace"
		if reset {
			name = "clear then replace"
		}
		t.Run(name, func(t *testing.T) {
			state := reduceUIControllerState(UIControllerState{}, Resize{Width: 100, Height: 24}, 1)
			state = reduceUIControllerState(state, ReplaceTranscriptAction{
				Snapshot: scrollbackGrantSnapshot(1, strings.Repeat("first ", 12)),
			}, 2)
			if reset {
				state = reduceUIControllerState(state, ReplaceTranscriptAction{
					Snapshot: &scene.Snapshot{}, NewDeliveryEpoch: true,
				}, 3)
			}
			state = reduceUIControllerState(state, ReplaceTranscriptAction{
				Snapshot:         scrollbackGrantSnapshot(2, strings.Repeat("other ", 12)),
				NewDeliveryEpoch: !reset, ArmScrollbackReplay: true,
			}, 4)
			pending := state.HistoryEffects.Pending()
			if len(pending) != 1 || len(pending[0].Lines) == 0 || !strings.Contains(renderLineText(pending[0].Lines[0]), "other") {
				t.Fatalf("new session did not get its own payload: %+v", pending)
			}
			state = deliverHistoryToken(state, pending[0].Token, 5)
			state = reduceUIControllerState(state, Resize{Width: 24, Height: 24}, 7)
			state = reduceUIControllerState(state, ReplaceTranscriptAction{
				Snapshot: state.Transcript.Snapshot(), ArmScrollbackReplay: true,
			}, 8)
			if n := historyPendingCount(state); n != 0 {
				t.Fatalf("resized session replayed %d fragments", n)
			}
		})
	}
}

// A claim can already be inside the writer. Its result belongs to the old
// session, even if the replacement has the same cell ID and source range.
func TestHistoryRecoveryResizeDuringClaimedSessionSwitch(t *testing.T) {
	for _, result := range []string{"ack", "defer"} {
		t.Run(result, func(t *testing.T) {
			state := reduceUIControllerState(UIControllerState{}, Resize{Width: 100, Height: 24}, 1)
			original := scrollbackGrantSnapshot(1, "first session")
			original.Cells = append(original.Cells, &scene.TranscriptCell{
				ID: 2, Revision: 1, Kind: scene.KindAssistant, Source: "unwritten tail", Phase: scene.CellCommitted,
			})
			state = reduceUIControllerState(state, ReplaceTranscriptAction{Snapshot: original}, 2)
			head := queuedHistoryTokenForCell(t, state, 1)
			tail := queuedHistoryTokenForCell(t, state, 2)
			gen := state.Geometry.Generation
			state = reduceUIControllerState(state, BeginHistoryCommit{Token: head, LayoutGeneration: gen}, 3)
			state = reduceUIControllerState(state, ReplaceTranscriptAction{
				Snapshot: scrollbackGrantSnapshot(2, "other session"), NewDeliveryEpoch: true, ArmScrollbackReplay: true,
			}, 4)
			state = reduceUIControllerState(state, Resize{Width: 80, Height: 24}, 5)
			if state.HistoryEffects.WriteCursor != head || state.HistoryEffects.NextToken != tail {
				t.Fatal("new session bypassed the outstanding write")
			}
			if result == "ack" {
				state = reduceUIControllerState(state, HistoryCommitAcknowledged{
					Token: head, LayoutGeneration: gen, Frame: 1,
				}, 6)
			} else {
				state = reduceUIControllerState(state, HistoryCommitDeferred{Token: head, LayoutGeneration: gen}, 6)
			}
			old := historyCommitEntry(t, state, head)
			if (result == "ack" && old.State != HistoryCommitDelivered) || (result == "defer" && !old.MayRemint) {
				t.Fatalf("old claim settled incorrectly: %+v", old)
			}
			if entry := historyCommitEntry(t, state, tail); !entry.MayRemint || entry.Unresolved() {
				t.Fatalf("unwritten tail did not cancel cleanly: %+v", entry)
			}
			pending := state.HistoryEffects.Pending()
			if len(pending) != 1 || len(pending[0].Lines) == 0 || pending[0].Token <= tail || pending[0].LayoutGeneration != state.Geometry.Generation ||
				!strings.Contains(renderLineText(pending[0].Lines[0]), "other session") {
				t.Fatalf("expected only the new session after %s: %+v", result, pending)
			}
		})
	}
}
