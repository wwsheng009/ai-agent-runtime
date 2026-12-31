package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReadInteractiveLine_HandlesArrowKeysAndEditing(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("ab\x1b[DZ\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "aZb" {
		t.Fatalf("expected edited line aZb, got %q", line)
	}
}

func TestDecodeInteractiveKeyMarksLoneCarriageReturnEnter(t *testing.T) {
	decoded, ok := decodeInteractiveKey([]byte{'\r'})
	if !ok {
		t.Fatal("expected lone carriage return to decode")
	}
	if decoded.key.kind != editorKeyEnter {
		t.Fatalf("expected enter key, got %#v", decoded.key)
	}
	if !decoded.key.fromCarriageReturn {
		t.Fatal("expected lone carriage return enter to be marked")
	}
	if decoded.consumed != 1 {
		t.Fatalf("expected one byte consumed, got %d", decoded.consumed)
	}

	decoded, ok = decodeInteractiveKey([]byte{'\r', '\n'})
	if !ok {
		t.Fatal("expected CRLF to decode")
	}
	if decoded.key.kind != editorKeyEnter {
		t.Fatalf("expected enter key for CRLF, got %#v", decoded.key)
	}
	if decoded.key.fromCarriageReturn {
		t.Fatal("expected CRLF enter not to request trailing LF drain")
	}
	if decoded.consumed != 2 {
		t.Fatalf("expected CRLF to consume two bytes, got %d", decoded.consumed)
	}
}

func TestDecodeInteractiveKey_ModifiedEnterInsertsNewline(t *testing.T) {
	sequences := [][]byte{
		[]byte("\x1b[13;2u"),
		[]byte("\x1b[13;2:1u"),
		[]byte("\x1b[13;2~"),
		[]byte("\x1b[27;2;13~"),
		[]byte("\x1b[13;5u"),
		[]byte("\x1b[27;5;13~"),
	}
	for _, sequence := range sequences {
		decoded, ok := decodeInteractiveKey(sequence)
		if !ok || decoded.key.kind != editorKeyInsertNewline {
			t.Fatalf("expected modified enter for %q, got key=%#v ok=%t", sequence, decoded.key, ok)
		}
	}
}

func TestDecodeInteractiveKey_IgnoresCtrlOAndAltEnterChords(t *testing.T) {
	for _, sequence := range []string{
		"\x0f", "\x1b[111;5u", "\x1b[27;5;111~",
		"\x1b\r", "\x1b\n", "\x1b\r\n",
		"\x1b[13;3u", "\x1b[13;3:1u", "\x1b[13;3~", "\x1b[27;3;13~",
		"\x1b[13;4u", "\x1b[13;4:1u", "\x1b[13;4~", "\x1b[27;4;13~",
		"\x1b[13;7u", "\x1b[13;7:1u", "\x1b[13;7~", "\x1b[27;7;13~",
	} {
		decoded, ok := decodeInteractiveKey([]byte(sequence + "x"))
		if !ok || decoded.key.kind != editorKeyIgnore || decoded.key.chord != "" || decoded.consumed != len(sequence) {
			t.Fatalf("expected to ignore exactly %q, got %+v ok=%t", sequence, decoded, ok)
		}
	}
}

func TestDecodeInteractiveKey_CtrlGSteers(t *testing.T) {
	decoded, ok := decodeInteractiveKey([]byte{7})
	if !ok || decoded.key.kind != editorKeySteer || decoded.key.chord != "ctrl+g" {
		t.Fatalf("expected Ctrl+G steer, got key=%#v ok=%t", decoded.key, ok)
	}
}

func TestReadInteractiveLine_CtrlGSteersOnlyWhenBusyCaptureOptsIn(t *testing.T) {
	line, err := readInteractiveLineWithHooks(strings.NewReader("follow-up\x07"), io.Discard, UserPromptText(0), nil, nil,
		&LineEditorHooks{SteerOnShortcut: true}, false, false)
	if !errors.Is(err, ErrInteractiveInputSteerRequested) || line != "follow-up" {
		t.Fatalf("busy chat: line=%q, err=%v", line, err)
	}
	// Text in the same read after a submit key is treated as a plain paste.
	ready := io.MultiReader(strings.NewReader("ready\x07"), strings.NewReader("second\n"))
	line, err = readInteractiveLineWithHooks(ready, io.Discard, UserPromptText(0), nil, nil,
		&LineEditorHooks{SubmitOnSteer: true}, false, false)
	if err != nil || line != "ready" {
		t.Fatalf("ready chat: line=%q, err=%v", line, err)
	}
	line, err = readInteractiveLineWithHooks(strings.NewReader("first\x07second\n"), io.Discard, UserPromptText(0), nil, nil,
		&LineEditorHooks{}, false, false)
	if err != nil || line != "first\nsecond" {
		t.Fatalf("non-chat: line=%q, err=%v", line, err)
	}
}

func TestReadInteractiveLine_CtrlOAndAltEnterChordsLeaveDraftUnchanged(t *testing.T) {
	for _, hooks := range []*LineEditorHooks{{SubmitOnSteer: true}, {SteerOnShortcut: true}} {
		for _, sequence := range []string{
			"\x0f", "\x1b[200~\x0f\x1b[201~",
			"\x1b\r", "\x1b\n", "\x1b\r\n", "\x1b[13;3u",
			"\x1b[13;4u", "\x1b[27;4;13~", "\x1b[13;4:1u\x1b[13;4:2u\x1b[13;4:3u",
			"\x1b[13;7u", "\x1b[27;7;13~", "\x1b[13;7:1u\x1b[13;7:2u\x1b[13;7:3u",
		} {
			input := io.MultiReader(strings.NewReader("first"+sequence), strings.NewReader("second\n"))
			line, err := readInteractiveLineWithHooks(input, io.Discard, UserPromptText(0), nil, nil, hooks, false, false)
			if err != nil || line != "firstsecond" {
				t.Fatalf("busy=%t sequence=%q: line=%q err=%v", hooks.SteerOnShortcut, sequence, line, err)
			}
		}
	}
}

func TestReadInteractiveLine_PasteAndKeyReleaseDoNotSteer(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLineWithHooks(strings.NewReader("\x1b[200~a\x07b\x1b[13;4uc\x1b[201~\x1b[13;4:2u\x1b[13;7:3u\n"), &output, UserPromptText(0), nil, nil,
		&LineEditorHooks{SteerOnShortcut: true}, false, false)
	if err != nil || line != "a\nbc" {
		t.Fatalf("pasted modified Enter: line=%q, err=%v", line, err)
	}
}

func TestReadInteractiveLine_ModifiedEnterBuildsMultilineDraft(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("first\x1b[13;2usecond\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		&LineEditorHooks{MaxVisibleRows: ChatComposerMaxVisibleRows},
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected multiline draft, got %q", line)
	}
}

func TestReadInteractiveLine_ResolvesVisibleRowsDuringEditing(t *testing.T) {
	var output bytes.Buffer
	resolved := 0
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("one\x1b[13;2utwo\x1b[13;2uthree\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		&LineEditorHooks{
			MaxVisibleRows: 6,
			ResolveMaxVisibleRows: func() int {
				resolved++
				return 2
			},
		},
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "one\ntwo\nthree" {
		t.Fatalf("expected multiline draft, got %q", line)
	}
	if resolved < 2 {
		t.Fatalf("expected visible-row resolver to run throughout editing, calls=%d", resolved)
	}
}

func TestReadInteractiveLine_UsesAtomicTerminalWriteHook(t *testing.T) {
	var output bytes.Buffer
	handled := 0
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("draft\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		&LineEditorHooks{
			OnBeforeTerminalWrite: func(LineEditorSnapshot, LineEditorRenderSnapshot) string {
				t.Fatal("expected atomic writer to bypass cursor-prefix fallback")
				return ""
			},
			OnTerminalWrite: func(_ LineEditorSnapshot, _ LineEditorRenderSnapshot, writer io.Writer, text string) bool {
				if writer != &output || text == "" {
					t.Fatalf("unexpected atomic write writer=%T text=%q", writer, text)
				}
				handled++
				return true
			},
		},
		false,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "draft" || handled == 0 || output.Len() != 0 {
		t.Fatalf("expected all editor writes to use the atomic hook, line=%q handled=%d output=%q", line, handled, output.String())
	}
}

func TestReadInteractiveLine_UpMovesInsideMultilineDraftBeforeHistory(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("\x1b[AX\n"),
		&output,
		UserPromptText(0),
		[]string{"history"},
		nil,
		&LineEditorHooks{
			InitialText:    "first\nsecond",
			InitialCursor:  len([]rune("first\nsecond")),
			MaxVisibleRows: ChatComposerMaxVisibleRows,
		},
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "firstX\nsecond" {
		t.Fatalf("expected Up to edit the previous draft line, got %q", line)
	}
}

func TestReadInteractiveLine_RedrawsCachedInitialDraftBeforeSubmit(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		&LineEditorHooks{
			InitialText:       "cached paste",
			InitialCursor:     len([]rune("cached paste")),
			RedrawInitialText: true,
		},
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "cached paste" {
		t.Fatalf("expected cached draft to submit unchanged, got %q", line)
	}
	if !strings.Contains(output.String(), "cached paste") {
		t.Fatalf("expected cached draft to be repainted without another editing key, got %q", output.String())
	}
}

func TestDecodeInteractiveKey_CtrlVRequestsClipboardPaste(t *testing.T) {
	decoded, ok := decodeInteractiveKey([]byte{22})
	if !ok {
		t.Fatal("expected ctrl+v to decode")
	}
	if decoded.key.kind != editorKeyPasteClipboard {
		t.Fatalf("expected clipboard paste key, got %#v", decoded.key)
	}
	if decoded.consumed != 1 {
		t.Fatalf("expected ctrl+v to consume one byte, got %d", decoded.consumed)
	}
}

func TestNextInteractiveKeyCancelableReadDoesNotBlockWhenReadinessUnsupported(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	oldWait := waitForInteractiveInputReady
	waitForInteractiveInputReady = func(int, time.Duration) (bool, error) {
		return false, errInteractiveInputReadinessUnsupported
	}
	defer func() {
		waitForInteractiveInputReady = oldWait
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	result := make(chan error, 1)
	pending := make([]byte, 0, 16)
	go func() {
		_, _, err := nextInteractiveKey(ctx, reader, &pending, reader)
		result <- err
	}()

	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context deadline, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("cancelable read blocked after unsupported readiness")
	}
}

func TestNextInteractiveKeyConsumesSpecialKeyBeforeReadiness(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	oldConsume := consumeSpecialInteractiveKey
	oldWait := waitForInteractiveInputReady
	consumeSpecialInteractiveKey = func(int) (editorKey, bool, error) {
		return editorKey{kind: editorKeyPasteClipboard, fromConsoleCtrlV: true}, true, nil
	}
	waitForInteractiveInputReady = func(int, time.Duration) (bool, error) {
		t.Fatal("special key should be consumed before readiness polling")
		return false, nil
	}
	t.Cleanup(func() {
		consumeSpecialInteractiveKey = oldConsume
		waitForInteractiveInputReady = oldWait
	})

	pending := make([]byte, 0, 16)
	key, ok, err := nextInteractiveKey(context.Background(), reader, &pending, reader)
	if err != nil {
		t.Fatalf("nextInteractiveKey returned error: %v", err)
	}
	if !ok || key.kind != editorKeyPasteClipboard || !key.fromConsoleCtrlV {
		t.Fatalf("expected console Ctrl+V paste key, got key=%#v ok=%v", key, ok)
	}
}

func TestSupportsCancelableInteractiveInputReadReflectsReadinessProbe(t *testing.T) {
	oldWait := waitForInteractiveInputReady
	waitForInteractiveInputReady = func(int, time.Duration) (bool, error) {
		return false, errInteractiveInputReadinessUnsupported
	}
	defer func() {
		waitForInteractiveInputReady = oldWait
	}()

	if SupportsCancelableInteractiveInputRead() {
		t.Fatal("expected unsupported readiness probe to disable cancelable interactive input")
	}
}

func TestInteractiveInputCarryoverRoundTripsBytes(t *testing.T) {
	_ = takeInteractiveInputCarryover()
	defer takeInteractiveInputCarryover()

	storeInteractiveInputCarryover([]byte("next"))
	storeInteractiveInputCarryover([]byte("-line"))

	got := takeInteractiveInputCarryover()
	if string(got) != "next-line" {
		t.Fatalf("expected carryover bytes to round-trip, got %q", string(got))
	}
	if leftover := takeInteractiveInputCarryover(); len(leftover) != 0 {
		t.Fatalf("expected carryover to be empty after take, got %q", string(leftover))
	}
}

func TestReadInteractiveLine_CtrlUClearsCurrentLine(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello\x15world\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "world" {
		t.Fatalf("expected ctrl+u to clear current line before new input, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlWDeletesPreviousWord(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x17\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello" {
		t.Fatalf("expected ctrl+w to delete the previous word, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlKDeletesSuffixFromCursor(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x1b[D\x1b[D\x1b[D\x0b\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello wo" {
		t.Fatalf("expected ctrl+k to delete text from cursor to line end, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlLRedrawsCurrentLine(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("abc\x0c\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "abc" {
		t.Fatalf("expected ctrl+l to keep current input unchanged, got %q", line)
	}
	rendered := output.String()
	// 重绘会输出 `\x1b[K` 清除输入区。初始输入产生一次重绘，Ctrl+L 触发
	// 另外一次，因此应不少于 2 个 `\x1b[K`。
	if count := strings.Count(rendered, "\x1b[K"); count < 2 {
		t.Fatalf("expected ctrl+l to trigger an additional redraw, got %d clears in %q", count, rendered)
	}
}

func TestReadInteractiveLine_CtrlYYanksLastKilledText(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x17\x19\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello world" {
		t.Fatalf("expected ctrl+y to restore the last killed text, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlTTransposesLastTwoCharacters(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("abc\x14\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "acb" {
		t.Fatalf("expected ctrl+t to transpose the last two characters, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlTTranscriptHookPreservesDraft(t *testing.T) {
	var output bytes.Buffer
	var snapshot LineEditorSnapshot
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("abc\x14"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		&LineEditorHooks{OnTranscriptRequested: func(value LineEditorSnapshot) bool {
			snapshot = value
			return true
		}},
		true,
		false,
	)
	if !errors.Is(err, ErrInteractiveInputTranscriptRequested) {
		t.Fatalf("error = %v, want transcript request", err)
	}
	if line != "" || snapshot.Text != "abc" || snapshot.Cursor != 3 {
		t.Fatalf("draft was not preserved: line=%q snapshot=%#v", line, snapshot)
	}
}

func TestReadInteractiveLine_CtrlRSearchesHistoryAndCyclesBackward(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("alpha\x12\x12\n"),
		&output,
		UserPromptText(0),
		[]string{"first alpha", "beta", "second alpha"},
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "first alpha" {
		t.Fatalf("expected ctrl+r to cycle backward through matching history, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlPNavigateHistory(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("draft\x10\x0e\n"),
		&output,
		UserPromptText(0),
		[]string{"first", "second"},
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "draft" {
		t.Fatalf("expected ctrl+p/ctrl+n to navigate history and restore the draft, got %q", line)
	}
}

func TestReadInteractiveLine_AltBMovesBackwardByWord(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x1bbX\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello Xworld" {
		t.Fatalf("expected alt+b to move backward by word, got %q", line)
	}
}

func TestReadInteractiveLine_AltBackspaceDeletesPreviousWord(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x1b\x7fX\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "helloX" {
		t.Fatalf("expected alt+backspace to delete the previous word, got %q", line)
	}
}

func TestDecodeEscapeInteractiveKey_AltDDeletesForwardWord(t *testing.T) {
	decoded, ok := decodeEscapeInteractiveKey([]byte{27, 'd'})
	if !ok {
		t.Fatal("expected alt+d to decode as an interactive key")
	}
	if decoded.key.kind != editorKeyDeleteForwardWord {
		t.Fatalf("expected alt+d to map to delete-forward-word, got %#v", decoded.key.kind)
	}
	if decoded.consumed != 2 {
		t.Fatalf("expected alt+d to consume 2 bytes, got %d", decoded.consumed)
	}
}

func TestDecodeEscapeInteractiveKey_FocusChange(t *testing.T) {
	gained, ok := decodeEscapeInteractiveKey([]byte{0x1b, '[', 'I'})
	if !ok {
		t.Fatal("expected CSI I to decode")
	}
	if gained.key.kind != editorKeyFocusGained || gained.consumed != 3 {
		t.Fatalf("unexpected focus-gained decode: %+v", gained)
	}

	lost, ok := decodeEscapeInteractiveKey([]byte{0x1b, '[', 'O'})
	if !ok {
		t.Fatal("expected CSI O to decode")
	}
	if lost.key.kind != editorKeyFocusLost || lost.consumed != 3 {
		t.Fatalf("unexpected focus-lost decode: %+v", lost)
	}
}

func TestReadInteractiveLine_FocusChangeUpdatesTerminalFocus(t *testing.T) {
	t.Cleanup(ResetTerminalFocusForTest)
	SetTerminalFocused(true)

	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("\x1b[Ohi\x1b[I\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hi" {
		t.Fatalf("expected focus sequences to be ignored as input, got %q", line)
	}
	if !TerminalFocused() {
		t.Fatal("expected terminal focus to end focused after CSI I")
	}
}

func TestReadInteractiveLine_CtrlDeleteDeletesForwardWord(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x1b[D\x1b[D\x1b[D\x1b[D\x1b[D\x1b[3;5~X\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello X" {
		t.Fatalf("expected ctrl+delete to delete the word after the cursor, got %q", line)
	}
}

func TestReadInteractiveLine_AltDeleteDeletesForwardWord(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x1b[D\x1b[D\x1b[D\x1b[D\x1b[D\x1b[3;3~X\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello X" {
		t.Fatalf("expected alt+delete to delete the word after the cursor, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlArrowMovesByWord(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("hello world\x1b[1;5D\x1b[1;5CX\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello worldX" {
		t.Fatalf("expected ctrl+arrow word movement to preserve the word boundary, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlGAbortsReverseSearchAndRestoresDraft(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("alpha\x12\x12\x07\n"),
		&output,
		UserPromptText(0),
		[]string{"first alpha", "beta", "second alpha"},
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "alpha" {
		t.Fatalf("expected ctrl+g to abort reverse search and restore the draft, got %q", line)
	}
}

func TestFindReverseHistoryMatch_ReturnsMostRecentMatch(t *testing.T) {
	history := []string{"alpha", "beta alpha", "gamma alpha", "delta"}
	idx, match, ok := findReverseHistoryMatch(history, "alpha", len(history))
	if !ok {
		t.Fatal("expected a history match")
	}
	if idx != 2 || match != "gamma alpha" {
		t.Fatalf("unexpected match idx=%d match=%q", idx, match)
	}
}

func TestFindReverseHistoryMatch_ContinuesSearchingBackward(t *testing.T) {
	history := []string{"alpha", "beta alpha", "gamma alpha", "delta"}
	idx, match, ok := findReverseHistoryMatch(history, "alpha", 2)
	if !ok {
		t.Fatal("expected a history match")
	}
	if idx != 1 || match != "beta alpha" {
		t.Fatalf("unexpected match idx=%d match=%q", idx, match)
	}
}

func TestReadInteractiveLine_RestoresDraftAfterHistoryNavigation(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("draft\x1b[A\x1b[B\n"),
		&output,
		UserPromptText(0),
		[]string{"first", "second"},
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "draft" {
		t.Fatalf("expected draft to be restored after history navigation, got %q", line)
	}
}

func TestReadInteractiveLine_HistoryUpSkipsSlashCommands(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("\x1b[A\x1b[A\r\n"),
		&output,
		UserPromptText(0),
		[]string{"/help", "hello", "/model gpt-5", "world", "/clear"},
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "hello" {
		t.Fatalf("expected Up to skip slash commands and recall \"hello\", got %q", line)
	}
}

func TestReadInteractiveLine_HistoryDownSkipsSlashCommandsAndRestoresDraft(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("draft\x1b[A\x1b[A\x1b[B\x1b[B\r\n"),
		&output,
		UserPromptText(0),
		[]string{"first", "/help", "second"},
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "draft" {
		t.Fatalf("expected Down to skip slash commands and restore the draft, got %q", line)
	}
}

func TestReadInteractiveLine_SlashOnlyHistoryKeepsCurrentInputOnUp(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("draft\x1b[A\r\n"),
		&output,
		UserPromptText(0),
		[]string{"/help", "/exit"},
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "draft" {
		t.Fatalf("expected Up to keep the current input when history only holds slash commands, got %q", line)
	}
}

func TestNavigableHistorySkipsSlashCommands(t *testing.T) {
	t.Parallel()

	history := []string{"/help", "alpha", "/model gpt-5", "beta", "/clear"}

	if idx, ok := previousNavigableHistory(history, len(history)); !ok || idx != 3 {
		t.Fatalf("expected Up from the draft to land on \"beta\" (3), got idx=%d ok=%v", idx, ok)
	}
	if idx, ok := previousNavigableHistory(history, 3); !ok || idx != 1 {
		t.Fatalf("expected Up to skip the slash command and land on \"alpha\" (1), got idx=%d ok=%v", idx, ok)
	}
	if idx, ok := previousNavigableHistory(history, 1); ok {
		t.Fatalf("expected no navigable entry before the first prompt, got idx=%d", idx)
	}
	if idx, ok := nextNavigableHistory(history, 1); !ok || idx != 3 {
		t.Fatalf("expected Down to skip the slash command and land on \"beta\" (3), got idx=%d ok=%v", idx, ok)
	}
	if idx, ok := nextNavigableHistory(history, 3); ok {
		t.Fatalf("expected Down from the last prompt to fall back to the draft, got idx=%d", idx)
	}
	if idx, ok := nextNavigableHistory(history, len(history)); ok {
		t.Fatalf("expected Down at the draft position to stay on the draft, got idx=%d", idx)
	}
}

func TestInputBoxAddToHistoryTrimsSkipsAdjacentDuplicatesAndLimitsSize(t *testing.T) {
	ib := NewInputBox(nil)

	ib.AddToHistory("  first  ")
	ib.AddToHistory("first")
	ib.AddToHistory("")
	ib.AddToHistory("second")

	if got := ib.GetHistorySize(); got != 2 {
		t.Fatalf("expected adjacent duplicate and empty history entries to be skipped, got size %d history=%#v", got, ib.GetHistory())
	}
	if first, ok := ib.GetHistoryAt(0); !ok || first != "first" {
		t.Fatalf("expected first trimmed history entry, got %q ok=%v", first, ok)
	}
	if second, ok := ib.GetHistoryAt(1); !ok || second != "second" {
		t.Fatalf("expected second history entry, got %q ok=%v", second, ok)
	}

	for i := 0; i < defaultInputHistoryLimit+5; i++ {
		ib.AddToHistory(fmt.Sprintf("item-%03d", i))
	}
	if got := ib.GetHistorySize(); got != defaultInputHistoryLimit {
		t.Fatalf("expected history to be capped at %d, got %d", defaultInputHistoryLimit, got)
	}
	oldest, ok := ib.GetHistoryAt(0)
	if !ok || oldest != "item-005" {
		t.Fatalf("expected oldest retained entry item-005, got %q ok=%v", oldest, ok)
	}
	if newest, ok := ib.GetHistoryAt(ib.GetHistorySize() - 1); !ok || newest != "item-204" {
		t.Fatalf("expected the newest retained entry to be item-204, got %q ok=%v", newest, ok)
	}
}

func TestReadInteractiveLine_HandlesBracketedPasteAsAtomicMultiLineInput(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("\x1b[200~first\nsecond\x1b[201~\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected pasted multiline input to stay intact, got %q", line)
	}
}

func TestEditorPasteBoundary(t *testing.T) {
	// The default reader consumes 64 bytes. Split a Chinese rune and then
	// exercise each possible split in the six-byte closing delimiter.
	for size := 53; size <= 60; size++ {
		body := strings.Repeat("a", size-6) + "中文"
		input := "\x1b[200~" + body + "\x1b[201~\r"
		got, err := readInteractiveLine(strings.NewReader(input), io.Discard, "> ", nil, nil)
		if err != nil || got != body {
			t.Errorf("size=%d: got %q, err=%v", size, got, err)
		}
	}
}

func TestEditorPasteSplitCRLF(t *testing.T) {
	for _, rest := range []string{"\n乙", "\n\n乙", "\r\n乙", "乙"} {
		reader := &chunkedReader{chunks: [][]byte{
			[]byte("\x1b[200~甲\r"), []byte(rest + "\x1b[201~\r"),
		}}
		got, err := readInteractiveLine(reader, io.Discard, "> ", nil, nil)
		if want := NormalizePastedText("甲\r" + rest); err != nil || got != want {
			t.Errorf("rest=%q: got %q, want %q, err=%v", rest, got, want, err)
		}
	}
}

func TestReadInteractiveLine_CtrlDIsNotStreamEOF(t *testing.T) {
	for _, input := range []string{"甲\x04乙\r", "甲乙\x02"} {
		got, err := readInteractiveLine(strings.NewReader(input), io.Discard, "> ", nil, nil)
		if err != nil || got != "甲乙" {
			t.Errorf("input=%q: got %q, err=%v", input, got, err)
		}
	}
}

func TestEditorPasteIgnoresShortcutBytes(t *testing.T) {
	input := "\x1b[200~甲\x03乙\x04丙\x1b[201~\r"
	got, err := readInteractiveLine(strings.NewReader(input), io.Discard, "> ", nil, nil)
	if err != nil || got != "甲乙丙" {
		t.Fatalf("control bytes in a paste ran editor shortcuts: %q, %v", got, err)
	}
}

func TestEditorPasteClosedStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var last LineEditorSnapshot
	h := &LineEditorHooks{OnChange: func(s LineEditorSnapshot) { last = s }}
	line, err := ReadInteractiveLineContextWithPromptHooks(ctx, strings.NewReader("\x1b[200~未完成"), io.Discard, "> ", h)
	if !errors.Is(err, io.EOF) || line != "" || last.Text != "未完成" || last.PasteActive {
		t.Fatalf("want a parked draft, no submission or spin: line=%q err=%v last=%+v", line, err, last)
	}
}

// A prompt can take over while the terminal read returns the last paste
// chunk. Neither drop the bytes already read nor run keys after the marker.
type pasteHandoffReader struct {
	cancel context.CancelFunc
	tail   string
}

func (r pasteHandoffReader) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, r.tail), context.Canceled
}

func TestEditorPastePromptHandoff(t *testing.T) {
	for _, tail := range []string{"", "\n乙\x03\x04\x1b[201~y\r"} {
		ctx, cancel := context.WithCancel(t.Context())
		input := io.MultiReader(strings.NewReader("前\x1b[200~甲\r"), pasteHandoffReader{cancel, tail})
		var last LineEditorSnapshot
		h := &LineEditorHooks{OnChange: func(s LineEditorSnapshot) { last = s }}
		line, err := ReadInteractiveLineContextWithPromptHooks(ctx, input, io.Discard, "> ", h)
		cancel()
		want := "前甲\n"
		if tail != "" {
			want += "乙"
		}
		if !errors.Is(err, context.Canceled) || line != "" || last.PasteActive || last.Text != want {
			t.Errorf("handoff: line=%q err=%v draft=%q active=%t; want %q", line, err, last.Text, last.PasteActive, want)
		}
	}
}

func TestReadInteractiveLine_ClosedPipe(t *testing.T) {
	for _, input := range []string{"甲乙\x02", "\x1b[200~甲乙", "甲乙\n", "甲乙\r"} {
		t.Run(input, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if _, err := w.WriteString(input); err != nil {
				w.Close()
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var last LineEditorSnapshot
			h := &LineEditorHooks{OnChange: func(s LineEditorSnapshot) { last = s }}
			line, err := ReadInteractiveLineContextWithPromptHooks(ctx, r, io.Discard, "> ", h)
			if strings.HasSuffix(input, "\n") || strings.HasSuffix(input, "\r") {
				if err != nil || line != "甲乙" {
					t.Fatalf("lost final Enter: line=%q err=%v", line, err)
				}
			} else if !errors.Is(err, io.EOF) || line != "" || last.Text != "甲乙" || last.PasteActive {
				t.Fatalf("expected a parked draft: line=%q err=%v last=%+v", line, err, last)
			}
		})
	}
}

func TestReadInteractiveLine_DisplaysBracketedPasteAfterIdleBeforeEndMarker(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	const pasted = "paste that must become visible"
	output := &notifyingBuffer{
		notify: make(chan struct{}),
		match:  pasted,
	}
	done := make(chan struct{})
	var (
		line    string
		readErr error
	)
	go func() {
		line, readErr = readInteractiveLineWithOptions(reader, output, UserPromptText(0), nil, nil, true, false)
		close(done)
	}()

	if _, err := writer.WriteString("\x1b[200~" + pasted); err != nil {
		t.Fatalf("write paste body: %v", err)
	}
	select {
	case <-output.notify:
	case <-time.After(500 * time.Millisecond):
		_ = writer.Close()
		<-done
		t.Fatalf("expected an idle bracketed paste to render before another key, output=%q", output.String())
	}

	if _, err := writer.WriteString("\x1b[201~\n"); err != nil {
		t.Fatalf("write paste terminator: %v", err)
	}
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for bracketed paste submission")
	}
	if readErr != nil {
		t.Fatalf("readInteractiveLineWithOptions: %v", readErr)
	}
	if line != pasted {
		t.Fatalf("expected pasted text to remain intact, got %q", line)
	}
}

func TestReadInteractiveLineBracketedPasteSplitEndMarkerRendersWithoutExtraKey(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	const pasted = "split terminator paste"
	output := &notifyingBuffer{
		notify: make(chan struct{}),
		match:  pasted,
	}
	done := make(chan struct{})
	var (
		line    string
		readErr error
	)
	go func() {
		line, readErr = readInteractiveLineWithOptions(reader, output, UserPromptText(0), nil, nil, true, false)
		close(done)
	}()

	// 括号粘贴结束标记 \x1b[201~ 被读块截断为 \x1b[20，剩余字节永远
	// 不会到达。回归验证：缓冲的粘贴文本必须无需额外按键即可回显，
	// 而不是滞留在 pasteBuffer 里等下一次按键触发 flush。
	if _, err := writer.WriteString("\x1b[200~" + pasted + "\x1b[20"); err != nil {
		t.Fatalf("write split bracketed paste: %v", err)
	}
	select {
	case <-output.notify:
	case <-time.After(2 * time.Second):
		_ = writer.Close()
		<-done
		t.Fatalf("split bracketed paste end marker never rendered, output=%q", output.String())
	}

	// 粘贴模式必须已随残缺结束标记退出：随后的 Enter 直接提交，
	// 而不是被当作粘贴内容里的换行插入。
	if _, err := writer.WriteString("\n"); err != nil {
		t.Fatalf("write submit after dropped terminator: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for submit after dropped paste terminator")
	}
	if readErr != nil {
		t.Fatalf("readInteractiveLineWithOptions: %v", readErr)
	}
	if line != pasted {
		t.Fatalf("expected pasted text to submit intact, got %q", line)
	}
}

func TestInteractiveInputViewportFollowsCursorWithinBoundedHeight(t *testing.T) {
	line := []rune("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight")
	viewport := calculateInteractiveInputViewport(
		line,
		len(line),
		DisplayWidth(UserPromptText(0)),
		80,
		ChatComposerMaxVisibleRows,
		0,
	)
	if viewport.total != 8 || viewport.rows != ChatComposerMaxVisibleRows {
		t.Fatalf("unexpected viewport dimensions: %#v", viewport)
	}
	if viewport.startRow != 2 || viewport.cursor.row != 5 {
		t.Fatalf("expected cursor-following viewport rows 2..7, got %#v", viewport)
	}
	rendered := renderInteractiveInputViewport(UserPromptText(0), line, 80, viewport.startRow, viewport.rows)
	if strings.Contains(rendered, "one") || !strings.HasPrefix(rendered, "three\r\nfour") || !strings.HasSuffix(rendered, "eight") {
		t.Fatalf("unexpected viewport rendering %q", rendered)
	}
}

func TestInteractiveInputCursorAtVisualRowPreservesColumn(t *testing.T) {
	line := []rune("short\nconsiderably longer")
	cursor, ok := interactiveInputCursorAtVisualRow(line, DisplayWidth(UserPromptText(0)), 80, 0, 12)
	if !ok || cursor != len([]rune("short")) {
		t.Fatalf("expected nearest cursor at end of short first line, cursor=%d ok=%t", cursor, ok)
	}
}

func TestInteractiveInputViewportKeepsWideRuneWrapAndCursorAligned(t *testing.T) {
	prompt := ">>>"
	line := []rune("你a")
	position := interactiveInputVisualPosition(line, len(line), DisplayWidth(prompt), 4)
	rows := interactiveInputVisualRows(prompt, line, 4)
	if position.row != 1 || position.col != 3 {
		t.Fatalf("expected wide rune to wrap before the last narrow column, got %#v", position)
	}
	if len(rows) != position.row+1 || rows[0] != prompt || rows[1] != "你a" {
		t.Fatalf("expected rendered rows to match cursor wrapping, rows=%q position=%#v", rows, position)
	}
}

func TestReadInteractiveLine_CtrlVInsertsClipboardText(t *testing.T) {
	oldClipboard := readInteractiveClipboardText
	readInteractiveClipboardText = func() (string, error) {
		return "first\r\nsecond", nil
	}
	t.Cleanup(func() {
		readInteractiveClipboardText = oldClipboard
	})

	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("\x16\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected ctrl+v to insert normalized clipboard text, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlVReportsPasteInactiveAfterRender(t *testing.T) {
	oldClipboard := readInteractiveClipboardText
	readInteractiveClipboardText = func() (string, error) {
		return "first\r\nsecond", nil
	}
	t.Cleanup(func() {
		readInteractiveClipboardText = oldClipboard
	})

	var output bytes.Buffer
	var snapshots []LineEditorSnapshot
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("\x16\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		&LineEditorHooks{
			OnChange: func(snapshot LineEditorSnapshot) {
				snapshots = append(snapshots, snapshot)
			},
		},
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected ctrl+v to insert normalized clipboard text, got %q", line)
	}

	sawPasteActive := false
	sawPasteInactive := false
	for _, snapshot := range snapshots {
		if snapshot.Text != "first\nsecond" {
			continue
		}
		if snapshot.PasteActive {
			sawPasteActive = true
		} else {
			sawPasteInactive = true
		}
	}
	if !sawPasteActive {
		t.Fatalf("expected ctrl+v insertion to publish a paste-active snapshot, got %#v", snapshots)
	}
	if !sawPasteInactive {
		t.Fatalf("expected ctrl+v insertion to publish a paste-inactive snapshot after render, got %#v", snapshots)
	}
}

func TestReadInteractiveLine_RendersMultilinePasteWithCarriageReturns(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("\x1b[200~first\nsecond\x1b[201~\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected pasted multiline input to stay intact, got %q", line)
	}
	rendered := output.String()
	if !strings.Contains(rendered, "first\r\nsecond") {
		t.Fatalf("expected redraw to render multiline input with CRLF, got %q", rendered)
	}
	if strings.Contains(rendered, "first\nsecond") {
		t.Fatalf("expected redraw not to use bare LF for multiline input, got %q", rendered)
	}
}

func TestReadInteractiveLine_OnChangeReceivesRealMultilineInput(t *testing.T) {
	var output bytes.Buffer
	var changes []string
	line, err := readInteractiveLine(
		strings.NewReader("\x1b[200~first\nsecond\x1b[201~\n"),
		&output,
		UserPromptText(0),
		nil,
		func(text string) {
			changes = append(changes, text)
		},
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected pasted multiline input to stay intact, got %q", line)
	}
	for _, change := range changes {
		if change == "first\nsecond" {
			return
		}
	}
	t.Fatalf("expected onChange to receive real newline-preserving input, got %#v", changes)
}

func TestReadInteractiveLine_BuffersBracketedPasteIntoSingleRedraw(t *testing.T) {
	var output bytes.Buffer
	prompt := UserPromptText(0)
	output.WriteString(prompt)
	output.WriteString(cursorSaveSequence)

	longInput := "\x1b[200~" + strings.Repeat("a", 96) + "\x1b[201~\n"
	line, err := readInteractiveLine(
		strings.NewReader(longInput),
		&output,
		prompt,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	expectedLine := strings.TrimSuffix(strings.TrimRight(longInput, "\r\n"), "\x1b[201~")
	expectedLine = strings.TrimPrefix(expectedLine, "\x1b[200~")
	if line != expectedLine {
		t.Fatalf("unexpected line: %q", line)
	}

	rendered := output.String()
	if count := strings.Count(rendered, prompt); count != 1 {
		t.Fatalf("expected prompt to be rendered once, got %d in %q", count, rendered)
	}
	pastedBody := strings.Repeat("a", 96)
	if count := strings.Count(rendered, pastedBody); count != 1 {
		t.Fatalf("expected one bounded redraw after buffered paste, got %d content renders in %q", count, rendered)
	}
	if strings.Contains(rendered, cursorRestoreSequence) {
		t.Fatalf("expected redraw to avoid absolute \\x1b[u restore, got %q", rendered)
	}
}

func TestReadInteractiveLine_MultiLinePasteRendersBodyOnce(t *testing.T) {
	var output bytes.Buffer
	prompt := UserPromptText(0)
	output.WriteString(prompt)

	body := "line-01\nline-02\nline-03\nline-04\nline-05\nline-06\nline-07\nline-08\nline-09\nline-10\nline-11\nline-12"
	pastedInput := "\x1b[200~" + body + "\x1b[201~\n"
	line, err := readInteractiveLine(
		strings.NewReader(pastedInput),
		&output,
		prompt,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != body {
		t.Fatalf("expected pasted multiline input to stay intact, got %q", line)
	}

	rendered := output.String()
	rerenderedBody := strings.ReplaceAll(body, "\n", "\r\n")
	if count := strings.Count(rendered, rerenderedBody); count != 1 {
		t.Fatalf("expected multi-line paste body to be rendered once, got %d in %q", count, rendered)
	}
	if strings.Contains(rendered, cursorRestoreSequence) {
		t.Fatalf("expected redraw to use relative cursor motion, got absolute \\x1b[u in %q", rendered)
	}
}

func TestReadInteractiveLine_LargeBracketedPasteUsesPlaceholderButSubmitsFullText(t *testing.T) {
	var output bytes.Buffer
	prompt := UserPromptText(0)
	output.WriteString(prompt)
	output.WriteString(cursorSaveSequence)

	large := strings.Repeat("a", LargePasteCharThreshold+1)
	line, err := readInteractiveLine(
		strings.NewReader("\x1b[200~"+large+"\x1b[201~\n"),
		&output,
		prompt,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != large {
		t.Fatalf("expected submitted text to expand large paste, len=%d", len(line))
	}

	rendered := output.String()
	if !strings.Contains(rendered, "[已粘贴 1001 字符 / 1 行]") {
		t.Fatalf("expected visible placeholder for large paste, got %q", rendered)
	}
	if strings.Contains(rendered, large) {
		t.Fatalf("expected rendered input to avoid full large paste")
	}
}

func TestEditorFoldedPasteSurvivesHistory(t *testing.T) {
	large := strings.Repeat("测", LargePasteCharThreshold+1)
	for _, keys := range []string{"\x1b[A\x1b[B", "\x12\x07"} {
		input := "\x1b[200~" + large + "\x1b[201~" + keys + "\r"
		got, err := readInteractiveLine(strings.NewReader(input), io.Discard, "> ", []string{"old"}, nil)
		if err != nil || got != large {
			t.Errorf("history keys %q: got %d bytes, want %d; err=%v", keys, len(got), len(large), err)
		}
	}
}

func TestReadInteractiveLine_LargePastePlaceholderTracksThroughTypedPrefix(t *testing.T) {
	var output bytes.Buffer
	large := strings.Repeat("a", LargePasteCharThreshold+1)
	placeholder := "[已粘贴 1001 字符 / 1 行]"
	input := "\x1b[200~" + large + "\x1b[201~\x01" + placeholder + " \n"

	line, err := readInteractiveLine(
		strings.NewReader(input),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	want := placeholder + " " + large
	if line != want {
		t.Fatalf("expected large paste to expand at tracked placeholder after typed prefix:\nwant len=%d\n got len=%d", len(want), len(line))
	}
}

func TestReadInteractiveLine_BuffersRapidPlainInputIntoSingleRedraw(t *testing.T) {
	var output bytes.Buffer
	prompt := UserPromptText(0)
	output.WriteString(prompt)
	output.WriteString(cursorSaveSequence)

	longInput := strings.Repeat("a", 96) + "\n"
	line, err := readInteractiveLineWithOptions(
		strings.NewReader(longInput),
		&output,
		prompt,
		nil,
		nil,
		true,
		true,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != strings.Repeat("a", 96) {
		t.Fatalf("unexpected line: %q", line)
	}

	rendered := output.String()
	if count := strings.Count(rendered, prompt); count != 1 {
		t.Fatalf("expected prompt to be rendered once, got %d in %q", count, rendered)
	}
	pastedBody := strings.Repeat("a", 96)
	if count := strings.Count(rendered, pastedBody); count != 1 {
		t.Fatalf("expected one bounded redraw after buffered plain input, got %d content renders in %q", count, rendered)
	}
	if strings.Contains(rendered, cursorRestoreSequence) {
		t.Fatalf("expected redraw to avoid absolute \\x1b[u restore, got %q", rendered)
	}
}

func TestDefaultPasteBurstHoldFirstRunePlatformPolicy(t *testing.T) {
	got := defaultPasteBurstHoldFirstRune()
	if got {
		t.Fatalf("expected %s to echo the first rune without hold-first mode", runtime.GOOS)
	}
}

func TestReadInteractiveLine_ComposerNoHoldEchoesFirstRuneImmediately(t *testing.T) {
	readerR, readerW := io.Pipe()
	defer func() {
		_ = readerR.Close()
		_ = readerW.Close()
	}()

	output := &notifyingBuffer{
		notify: make(chan struct{}),
		match:  "x",
	}

	done := make(chan struct{})
	var (
		line string
		err  error
	)
	go func() {
		line, err = readInteractiveLineWithOptions(readerR, output, UserPromptText(0), nil, nil, true, false)
		close(done)
	}()

	if _, err := readerW.Write([]byte("x")); err != nil {
		t.Fatalf("write first rune: %v", err)
	}

	select {
	case <-output.notify:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for first rune to echo in no-hold composer")
	}

	if _, err := readerW.Write([]byte("\n")); err != nil {
		t.Fatalf("write newline: %v", err)
	}
	if err := readerW.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for no-hold composer to finish")
	}

	if err != nil {
		t.Fatalf("readInteractiveLineWithOptions: %v", err)
	}
	if line != "x" {
		t.Fatalf("expected no-hold composer line to submit x, got %q", line)
	}
}

func TestReadInteractiveLine_ComposerNoHoldKeepsLongPlainPasteVisible(t *testing.T) {
	readerR, readerW := io.Pipe()
	defer func() {
		_ = readerR.Close()
		_ = readerW.Close()
	}()

	pasted := "plain paste text that should stay visible"
	output := &notifyingBuffer{
		notify: make(chan struct{}),
		match:  pasted,
	}

	done := make(chan struct{})
	var (
		line string
		err  error
	)
	go func() {
		line, err = readInteractiveLineWithOptions(readerR, output, UserPromptText(0), nil, nil, true, false)
		close(done)
	}()

	if _, err := readerW.Write([]byte(pasted)); err != nil {
		t.Fatalf("write plain paste: %v", err)
	}

	select {
	case <-output.notify:
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("timed out waiting for no-hold composer to render full plain paste; output=%q", output.String())
	}

	if _, err := readerW.Write([]byte("\n")); err != nil {
		t.Fatalf("write newline: %v", err)
	}
	if err := readerW.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for no-hold composer to finish")
	}

	if err != nil {
		t.Fatalf("readInteractiveLineWithOptions: %v", err)
	}
	if line != pasted {
		t.Fatalf("expected no-hold composer line to submit pasted text, got %q", line)
	}
}

func TestReadInteractiveLine_ComposerNoHoldReportsPlainPasteWindow(t *testing.T) {
	readerR, readerW := io.Pipe()
	defer func() {
		_ = readerR.Close()
		_ = readerW.Close()
	}()

	oldInterval := pasteBurstCharInterval
	oldIdle := pasteBurstActiveIdleTimeout
	pasteBurstCharInterval = 50 * time.Millisecond
	pasteBurstActiveIdleTimeout = 40 * time.Millisecond
	t.Cleanup(func() {
		pasteBurstCharInterval = oldInterval
		pasteBurstActiveIdleTimeout = oldIdle
	})

	var mu sync.Mutex
	var snapshots []LineEditorSnapshot
	done := make(chan struct{})
	var (
		line string
		err  error
	)
	go func() {
		line, err = readInteractiveLineWithHooks(
			readerR,
			io.Discard,
			UserPromptText(0),
			nil,
			nil,
			&LineEditorHooks{
				OnChange: func(snapshot LineEditorSnapshot) {
					mu.Lock()
					snapshots = append(snapshots, snapshot)
					mu.Unlock()
				},
			},
			true,
			false,
		)
		close(done)
	}()

	pasted := "/model --provider=openai"
	if _, err := readerW.Write([]byte(pasted)); err != nil {
		t.Fatalf("write plain paste: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if _, err := readerW.Write([]byte("\n")); err != nil {
		t.Fatalf("write newline: %v", err)
	}
	if err := readerW.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("timed out waiting for no-hold composer to finish")
	}
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != pasted {
		t.Fatalf("expected no-hold composer line to submit pasted text, got %q", line)
	}

	mu.Lock()
	defer mu.Unlock()
	sawActive := false
	sawInactive := false
	for _, snapshot := range snapshots {
		if snapshot.Text != pasted {
			continue
		}
		if snapshot.PasteActive {
			sawActive = true
		} else if sawActive {
			sawInactive = true
		}
	}
	if !sawActive {
		t.Fatalf("expected rapid plain paste to publish paste-active snapshot, got %#v", snapshots)
	}
	if !sawInactive {
		t.Fatalf("expected rapid plain paste to publish paste-inactive snapshot, got %#v", snapshots)
	}
}

func TestReadInteractiveLine_TransientNoHoldEchoesFirstRuneImmediately(t *testing.T) {
	readerR, readerW := io.Pipe()
	defer func() {
		_ = readerR.Close()
		_ = readerW.Close()
	}()

	output := &notifyingBuffer{
		notify: make(chan struct{}),
	}

	done := make(chan struct{})
	var (
		line string
		err  error
	)
	go func() {
		line, err = readInteractiveLineWithOptions(readerR, output, UserPromptText(0), nil, nil, false, false)
		close(done)
	}()

	if _, err := readerW.Write([]byte("1")); err != nil {
		t.Fatalf("write first rune: %v", err)
	}

	select {
	case <-output.notify:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for first rune to echo in transient prompt")
	}

	if got := output.String(); !strings.Contains(got, "1") {
		t.Fatalf("expected transient prompt to echo first rune immediately, got %q", got)
	}

	if _, err := readerW.Write([]byte("\n")); err != nil {
		t.Fatalf("write newline: %v", err)
	}
	if err := readerW.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for transient prompt to finish")
	}

	if err != nil {
		t.Fatalf("readInteractiveLineWithOptions: %v", err)
	}
	if line != "1" {
		t.Fatalf("expected transient prompt line to submit 1, got %q", line)
	}
}

func TestReadInteractiveLine_RedrawDoesNotClearToScreenEnd(t *testing.T) {
	var output bytes.Buffer
	_, err := readInteractiveLine(
		strings.NewReader("first\nsecond\x1b[D\x1b[C\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if strings.Contains(output.String(), clearToEndSequence) {
		t.Fatalf("expected redraw to avoid clear-to-screen-end, got %q", output.String())
	}
}

func TestReadInteractiveLine_PreservesNonBracketedPasteNewlineWhenMoreInputIsPending(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLine(
		strings.NewReader("first\nsecond\x1b[D\x1b[C\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("readInteractiveLine: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected non-bracketed pasted newline to stay intact, got %q", line)
	}
}

func TestReadInteractiveLine_NoHoldPreservesNonBracketedPasteNewlineWhenMoreInputIsPending(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLineWithOptions(
		strings.NewReader("first\nsecond\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithOptions: %v", err)
	}
	if line != "first\nsecond" {
		t.Fatalf("expected no-hold non-bracketed pasted newline to stay intact, got %q", line)
	}
}

func TestReadInteractiveLine_NoHoldTreatsCRLFSubmitAsSubmit(t *testing.T) {
	var output bytes.Buffer
	line, err := readInteractiveLineWithOptions(
		&chunkedReader{chunks: [][]byte{[]byte("hello\r"), []byte("\n")}},
		&output,
		UserPromptText(0),
		nil,
		nil,
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithOptions: %v", err)
	}
	if line != "hello" {
		t.Fatalf("expected CRLF submit to return typed line, got %q", line)
	}
	if strings.Count(output.String(), "\r\n") != 1 {
		t.Fatalf("expected exactly one submit newline echo, got %q", output.String())
	}
}

func TestReadInteractiveLine_CtrlCOnEmptyLineRequestsExit(t *testing.T) {
	var output bytes.Buffer
	_, err := readInteractiveLine(
		strings.NewReader("\x03"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if !errors.Is(err, ErrInteractiveInputExitRequested) {
		t.Fatalf("expected exit request error, got %v", err)
	}
}

func TestReadInteractiveLine_EscOnEmptyLineRequestsBacktrack(t *testing.T) {
	var output bytes.Buffer
	_, err := readInteractiveLine(
		strings.NewReader("\x1b"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if !errors.Is(err, ErrInteractiveInputBacktrackRequested) {
		t.Fatalf("expected backtrack request error, got %v", err)
	}
}

func TestReadInteractiveLine_EscWithTypedContentKeepsDraft(t *testing.T) {
	var output bytes.Buffer
	// Deliver bare Esc as its own chunk so the decoder treats it as CancelPopup,
	// not modified Enter (ESC followed immediately by LF in one buffer).
	line, err := readInteractiveLine(
		io.MultiReader(
			strings.NewReader("hello"),
			strings.NewReader("\x1b"),
			strings.NewReader("\n"),
		),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("expected typed Esc to keep draft and continue, got err %v", err)
	}
	if line != "hello" {
		t.Fatalf("expected draft preserved after Esc, got %q", line)
	}
}

func TestReadInteractiveLine_CtrlCWithTypedContentCancelsInput(t *testing.T) {
	var output bytes.Buffer
	_, err := readInteractiveLine(
		strings.NewReader("hello\x03"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if !errors.Is(err, ErrInteractiveInputInterrupted) {
		t.Fatalf("expected interrupted error, got %v", err)
	}
}

func TestReadInteractiveLine_RestoresCursorBeforeSubmitEcho(t *testing.T) {
	var output bytes.Buffer
	restoreCalls := 0
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("x\n"),
		&output,
		UserPromptText(0),
		nil,
		nil,
		&LineEditorHooks{
			OnBeforeRedraw: func(LineEditorSnapshot, LineEditorRenderSnapshot) {
				restoreCalls++
			},
		},
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "x" {
		t.Fatalf("expected submitted line x, got %q", line)
	}
	if restoreCalls < 2 {
		t.Fatalf("expected cursor restore before redraw and submit echo, got %d", restoreCalls)
	}
}

func TestReadInteractiveLine_SuppressSubmitEchoPreservesSubmitHooksAndCleanup(t *testing.T) {
	var output bytes.Buffer
	submitCalls := 0
	changeCalls := 0
	lastChange := ""
	line, err := readInteractiveLineWithHooks(
		strings.NewReader("x\n"),
		&output,
		UserPromptText(0),
		nil,
		func(text string) {
			changeCalls++
			lastChange = text
		},
		&LineEditorHooks{
			SuppressSubmitEcho: true,
			OnSubmit: func(LineEditorSnapshot) (LineEditorReplacement, bool) {
				submitCalls++
				return LineEditorReplacement{}, false
			},
		},
		true,
		false,
	)
	if err != nil {
		t.Fatalf("readInteractiveLineWithHooks: %v", err)
	}
	if line != "x" {
		t.Fatalf("expected submitted line x, got %q", line)
	}
	if submitCalls != 1 {
		t.Fatalf("expected submit hook once, got %d", submitCalls)
	}
	if changeCalls == 0 || lastChange != "" {
		t.Fatalf("expected submit cleanup to publish empty final state, calls=%d last=%q", changeCalls, lastChange)
	}
	if strings.Contains(output.String(), "\r\n") {
		t.Fatalf("expected submit newline echo to be suppressed, got %q", output.String())
	}
}

func TestReadInteractiveLine_CtrlDOnEmptyLineRequestsExit(t *testing.T) {
	var output bytes.Buffer
	_, err := readInteractiveLine(
		strings.NewReader("\x04"),
		&output,
		UserPromptText(0),
		nil,
		nil,
	)
	if !errors.Is(err, ErrInteractiveInputExitRequested) {
		t.Fatalf("expected exit request error, got %v", err)
	}
}

type notifyingBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	notify chan struct{}
	match  string
	sent   bool
}

func (b *notifyingBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	match := b.match
	if match == "" {
		match = "1"
	}
	if !b.sent && strings.Contains(b.buf.String(), match) {
		b.sent = true
		close(b.notify)
	}
	return n, err
}

func (b *notifyingBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestReadTransientSecretPrompt_DoesNotAddToHistory(t *testing.T) {
	oldStdin := os.Stdin
	oldStdout := os.Stdout
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe stdin: %v", err)
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		_ = stdinRead.Close()
		_ = stdinWrite.Close()
		t.Fatalf("os.Pipe stdout: %v", err)
	}
	defer func() {
		os.Stdin = oldStdin
		os.Stdout = oldStdout
		_ = stdinRead.Close()
		_ = stdoutRead.Close()
		_ = stdoutWrite.Close()
	}()

	os.Stdin = stdinRead
	os.Stdout = stdoutWrite
	if _, err := stdinWrite.WriteString("secret-value\n"); err != nil {
		t.Fatalf("write secret stdin: %v", err)
	}
	if err := stdinWrite.Close(); err != nil {
		t.Fatalf("close secret stdin writer: %v", err)
	}

	ib := NewInputBox(nil)
	ib.AddToHistory("keep")

	line, err := ib.ReadTransientSecretPrompt("API key: ")
	if err != nil {
		t.Fatalf("ReadTransientSecretPrompt: %v", err)
	}
	if line != "secret-value" {
		t.Fatalf("expected secret value, got %q", line)
	}
	if got := ib.GetHistorySize(); got != 1 {
		t.Fatalf("expected secret read not to add history, got size %d", got)
	}
	if stored, ok := ib.GetHistoryAt(0); !ok || stored != "keep" {
		t.Fatalf("expected existing history to remain unchanged, got %q ok=%v", stored, ok)
	}
}
