//go:build windows

package ui

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestConsoleEditorReaderSplitSurrogate(t *testing.T) {
	var r consoleEditorReader
	var dst [64]byte
	r.units[0], r.units[1] = '中', 0xd83d
	if got := string(dst[:r.encode(dst[:], 2)]); got != "中" || r.held != 1 {
		t.Fatalf("first read: %q held=%d", got, r.held)
	}
	r.units[1], r.units[2] = 0xde00, '\r'
	if got := string(dst[:r.encode(dst[:], 3)]); got != "\U0001f600\r" || r.held != 0 {
		t.Fatalf("second read: %q held=%d", got, r.held)
	}
}

func TestIdleConsoleSignal(t *testing.T) {
	// Use a private waitable event, never the developer's input queue.
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(event)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := waitForIdleConsoleSignal(ctx, uintptr(event)); err != context.DeadlineExceeded {
		t.Fatalf("empty queue: got %v, want deadline", err)
	}

	if err := windows.SetEvent(event); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := waitForIdleConsoleSignal(ctx, uintptr(event)); err != nil {
		t.Fatalf("signaled: %v", err)
	}
	if err := waitForIdleConsoleSignal(ctx, 0); err != nil {
		t.Fatalf("wait failure should fall through to readiness probe: %v", err)
	}
}

func TestWaitForInteractiveInputReady_InvalidHandleIsUnsupported(t *testing.T) {
	ready, err := waitForInteractiveInputReady(-1, 0)
	if ready {
		t.Fatal("expected invalid handle not to report ready")
	}
	if err != errInteractiveInputReadinessUnsupported {
		t.Fatalf("expected unsupported readiness error, got %v", err)
	}
}

func TestWaitForInteractiveInputReady_DetectsPipeInput(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	ready, err := waitForInteractiveInputReady(int(reader.Fd()), time.Millisecond)
	if err != nil {
		t.Fatalf("waitForInteractiveInputReady before write: %v", err)
	}
	if ready {
		t.Fatal("expected empty pipe not to report ready")
	}

	if _, err := writer.Write([]byte("x")); err != nil {
		t.Fatalf("write pipe: %v", err)
	}
	ready, err = waitForInteractiveInputReady(int(reader.Fd()), time.Second)
	if err != nil {
		t.Fatalf("waitForInteractiveInputReady after write: %v", err)
	}
	if !ready {
		t.Fatal("expected pipe with buffered input to report ready")
	}
}

func TestNextInteractiveKeyReadsFromPipeBackedStdin(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	result := make(chan struct {
		key editorKey
		ok  bool
		err error
	}, 1)
	pending := make([]byte, 0, 16)

	go func() {
		key, ok, err := nextInteractiveKey(context.Background(), reader, &pending, reader)
		result <- struct {
			key editorKey
			ok  bool
			err error
		}{key: key, ok: ok, err: err}
	}()

	time.Sleep(20 * time.Millisecond)
	if _, err := writer.Write([]byte("x")); err != nil {
		t.Fatalf("write pipe: %v", err)
	}

	select {
	case got := <-result:
		if got.err != nil {
			t.Fatalf("nextInteractiveKey returned error: %v", got.err)
		}
		if !got.ok || got.key.kind != editorKeyRune || got.key.r != 'x' {
			t.Fatalf("expected rune x, got key=%#v ok=%v", got.key, got.ok)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for pipe-backed input")
	}
}

func TestConsoleKeyEventCanProduceInputAcceptsCtrlVClipboardShortcut(t *testing.T) {
	ctrlV := &consoleKeyEventRecord{
		KeyDown:         1,
		VirtualKeyCode:  windowsVKV,
		UnicodeChar:     0,
		ControlKeyState: windowsLeftCtrlPressed,
	}
	if !consoleKeyEventCanProduceInput(ctrlV) {
		t.Fatal("expected Ctrl+V key event to mark stdin ready for clipboard paste")
	}
	if !consoleKeyEventIsCtrlVDown(ctrlV) {
		t.Fatal("expected Ctrl+V key event to be consumable as explicit clipboard paste")
	}

	ctrlVWithUnicode := *ctrlV
	ctrlVWithUnicode.UnicodeChar = 'v'
	if consoleKeyEventIsCtrlVDown(&ctrlVWithUnicode) {
		t.Fatal("expected Ctrl+V recognizer not to consume normal Unicode input")
	}
}

func TestConsoleKeyEventModifiedEnter(t *testing.T) {
	for _, tc := range []struct {
		state uint32
		want  editorKeyKind
	}{
		{0, editorKeyEnter},
		{windowsShiftPressed, editorKeyInsertNewline},
		{windowsLeftCtrlPressed, editorKeyInsertNewline},
		{windowsLeftCtrlPressed | windowsShiftPressed, editorKeyInsertNewline},
		{windowsLeftCtrlPressed | windowsLeftAltPressed | windowsShiftPressed, editorKeyInsertNewline},
		{windowsLeftAltPressed, editorKeyIgnore},
		{windowsRightAltPressed, editorKeyIgnore},
		{windowsLeftCtrlPressed | windowsLeftAltPressed, editorKeyIgnore},
		{windowsRightCtrlPressed | windowsRightAltPressed, editorKeyIgnore},
		{windowsShiftPressed | windowsLeftAltPressed, editorKeyIgnore},
		{windowsShiftPressed | windowsRightAltPressed, editorKeyIgnore},
	} {
		enter := consoleKeyRecord(true, windowsVKReturn, '\r')
		consoleRecordKey(&enter).ControlKeyState = tc.state
		key, n, ok := specialConsoleKey([]consoleInputRecord{enter, consoleKeyRecord(true, 0, 'x')})
		if tc.want == editorKeyEnter {
			if ok || n != 0 {
				t.Fatal("plain Enter must remain available to the byte reader")
			}
		} else if !ok || n != 1 || key.kind != tc.want {
			t.Fatalf("modifier %#x: key=%+v count=%d ok=%v want kind=%v", tc.state, key, n, ok, tc.want)
		}
	}
}

func TestSpecialConsoleKeyAcrossConPTYPolls(t *testing.T) {
	ctrlAlt := uint32(windowsLeftCtrlPressed | windowsLeftAltPressed)
	shiftAlt := uint32(windowsShiftPressed | windowsLeftAltPressed)
	modified := func(down bool, vk, char uint16, state uint32) consoleInputRecord {
		record := consoleKeyRecord(down, vk, char)
		consoleRecordKey(&record).ControlKeyState = state
		return record
	}
	alt := modified(true, windowsVKMenu, 0, shiftAlt)
	esc := consoleKeyRecord(true, 0, '\x1b')
	cr := consoleKeyRecord(true, 0, '\r')
	lf := consoleKeyRecord(true, 0, '\n')
	text := consoleKeyRecord(true, 0, 'a')
	for _, tc := range []struct {
		name    string
		records []consoleInputRecord
		consume int
		ok      bool
		kind    editorKeyKind
	}{
		{"native alt without unicode", []consoleInputRecord{modified(true, windowsVKReturn, 0, windowsLeftAltPressed), text}, 1, true, editorKeyIgnore},
		{"keep held modifiers", []consoleInputRecord{modified(true, windowsVKShift, 0, windowsShiftPressed), alt}, 1, false, editorKeyIgnore},
		{"shift lf", []consoleInputRecord{modified(true, windowsVKShift, 0, windowsShiftPressed), lf, text}, 2, true, editorKeyInsertNewline},
		{"shift alt esc cr", []consoleInputRecord{alt, esc, cr, text}, 3, true, editorKeyIgnore},
		{"ctrl alt lf", []consoleInputRecord{modified(true, windowsVKMenu, 0, ctrlAlt), lf, text}, 2, true, editorKeyIgnore},
		{"adjacent release", []consoleInputRecord{lf, modified(false, windowsVKReturn, '\n', ctrlAlt)}, 1, true, editorKeyIgnore},
		{"release alone", []consoleInputRecord{modified(false, windowsVKReturn, '\r', shiftAlt)}, 1, false, editorKeyIgnore},
		{"released modifier", []consoleInputRecord{alt, consoleKeyRecord(false, windowsVKMenu, 0), cr}, 2, false, editorKeyIgnore},
		{"esc cr", []consoleInputRecord{esc, cr, text}, 2, true, editorKeyIgnore},
		{"esc lf", []consoleInputRecord{esc, lf, text}, 2, true, editorKeyIgnore},
		{"esc crlf", []consoleInputRecord{esc, cr, lf, text}, 3, true, editorKeyIgnore},
		{"plain lf", []consoleInputRecord{lf}, 0, false, editorKeyIgnore},
		{"unrelated escape", []consoleInputRecord{alt, esc, text}, 1, false, editorKeyIgnore},
		{"ordinary text first", []consoleInputRecord{text, alt, esc, cr}, 0, false, editorKeyIgnore},
		{"ctrl g", []consoleInputRecord{modified(true, windowsVKG, 0x07, windowsLeftCtrlPressed)}, 1, true, editorKeySteer},
		{"ctrl g without unicode", []consoleInputRecord{modified(true, windowsVKG, 0, windowsRightCtrlPressed)}, 1, true, editorKeySteer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, count, ok := specialConsoleKey(tc.records)
			if ok != tc.ok || count != tc.consume || (ok && key.kind != tc.kind) {
				t.Fatalf("specialConsoleKey: key=%+v count=%d ok=%v", key, count, ok)
			}
		})
	}
}

func TestConsoleRuneBeforeModifiedKeyPreservesDraft(t *testing.T) {
	enter := consoleKeyRecord(true, windowsVKReturn, '\r')
	consoleRecordKey(&enter).ControlKeyState = windowsLeftAltPressed | windowsShiftPressed
	text := consoleKeyRecord(true, 0, '你')
	if r, n := consoleRuneBeforeModifiedKey([]consoleInputRecord{text, enter}); r != '你' || n != 1 {
		t.Fatalf("text before modified Enter = %q, count=%d", r, n)
	}
	alt := consoleKeyRecord(true, windowsVKMenu, 0)
	consoleRecordKey(&alt).ControlKeyState = windowsLeftAltPressed | windowsLeftCtrlPressed
	flattened := []consoleInputRecord{text, text, alt, consoleKeyRecord(true, 0, '\n')}
	if r, n := consoleRuneBeforeModifiedKey(flattened); r != '你' || n != 1 {
		t.Fatalf("text before ConPTY modified Enter = %q, count=%d", r, n)
	}
	pair := []consoleInputRecord{consoleKeyRecord(true, 0, 0xD83D), consoleKeyRecord(true, 0, 0xDE00), enter}
	if r, n := consoleRuneBeforeModifiedKey(pair); r != '😀' || n != 2 {
		t.Fatalf("surrogate pair before modified Enter = %q, count=%d", r, n)
	}
	ctrlG := consoleKeyRecord(true, windowsVKG, 0x07)
	consoleRecordKey(&ctrlG).ControlKeyState = windowsLeftCtrlPressed
	if r, n := consoleRuneBeforeModifiedKey([]consoleInputRecord{text, ctrlG}); r != '你' || n != 1 {
		t.Fatalf("text before Ctrl+G = %q, count=%d", r, n)
	}
	for _, records := range [][]consoleInputRecord{{text, text}, {text, alt}, {consoleKeyRecord(true, 0, '\x1b'), text, enter}} {
		if _, n := consoleRuneBeforeModifiedKey(records); n != 0 {
			t.Fatal("ordinary input and escape sequences must stay with the byte reader")
		}
	}
}

func TestConsoleKeyEventCanProduceInputAcceptsCharactersAndEditingKeys(t *testing.T) {
	character := &consoleKeyEventRecord{
		KeyDown:        1,
		VirtualKeyCode: 0x41,
		UnicodeChar:    'a',
	}
	if !consoleKeyEventCanProduceInput(character) {
		t.Fatal("expected key event with Unicode character to mark stdin ready")
	}

	leftArrow := &consoleKeyEventRecord{
		KeyDown:        1,
		VirtualKeyCode: 0x25, // VK_LEFT
		UnicodeChar:    0,
	}
	if !consoleKeyEventCanProduceInput(leftArrow) {
		t.Fatal("expected navigation key to mark stdin ready")
	}

	keyUp := &consoleKeyEventRecord{
		KeyDown:        0,
		VirtualKeyCode: 0x41,
		UnicodeChar:    'a',
	}
	if consoleKeyEventCanProduceInput(keyUp) {
		t.Fatal("expected key-up event not to mark stdin ready")
	}
}

// TestReadInteractiveLineForcedReadWhenPeekAlwaysEmpty 模拟 MobaXterm 的
// cygwin 桥接管道：PeekNamedPipe 永远报告「无数据」（waitForInteractive
// InputReady 恒返回 false,nil），但字节实际已在管道里。回归验证：编辑器
// 空转超过 nonConsoleForcedReadTicks 后必须切换为直接阻塞读，仍能读到键。
//
// 该兜底分支是 Windows 专属：inputbox_editor.go 的强制直读条件包含
// !interactiveStdinNeedsPolledReadiness()，而 Unix 实现恒返回 true（Poll
// 对 tty/管道都可靠），所以此回归必须在 windows 构建下验证，不能放在
// 无 build tag 的测试文件里（否则 Linux CI 必然 5s 超时）。
func TestReadInteractiveLineForcedReadWhenPeekAlwaysEmpty(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	oldWait := waitForInteractiveInputReady
	waitForInteractiveInputReady = func(int, time.Duration) (bool, error) {
		return false, nil
	}
	defer func() {
		waitForInteractiveInputReady = oldWait
	}()

	if _, err := writer.WriteString("hello cygwin\n"); err != nil {
		t.Fatalf("seed input: %v", err)
	}

	var output bytes.Buffer
	type lineResult struct {
		line string
		err  error
	}
	result := make(chan lineResult, 1)
	go func() {
		line, err := readInteractiveLine(reader, &output, UserPromptText(0), nil, nil)
		result <- lineResult{line, err}
	}()

	select {
	case r := <-result:
		if r.err != nil {
			t.Fatalf("readInteractiveLine: %v", r.err)
		}
		if r.line != "hello cygwin" {
			t.Fatalf("expected 'hello cygwin', got %q", r.line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("editor starved: peek always empty and forced direct read never engaged")
	}
}
