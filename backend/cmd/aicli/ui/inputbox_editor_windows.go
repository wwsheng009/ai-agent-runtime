//go:build windows

package ui

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	maxPeekConsoleInputRecords  = 1 << 20
	maxSpecialConsoleInputScan  = 64
	windowsClipboardUnicodeText = 13
	windowsVKV                  = 0x56
	windowsVKG                  = 0x47
	windowsVKReturn             = 0x0D
	windowsVKShift              = 0x10
	windowsVKControl            = 0x11
	windowsVKMenu               = 0x12
	windowsShiftPressed         = 0x0010
	windowsLeftAltPressed       = 0x0002
	windowsRightAltPressed      = 0x0001
	windowsLeftCtrlPressed      = 0x0008
	windowsRightCtrlPressed     = 0x0004
	windowsClipboardOpenRetries = 5
	windowsClipboardRetryDelay  = 10 * time.Millisecond
	windowsInputPollInterval    = 20 * time.Millisecond
)

var (
	procPeekConsoleInputW          = windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekConsoleInputW")
	procReadConsoleInputW          = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReadConsoleInputW")
	procWriteConsoleInputW         = windows.NewLazySystemDLL("kernel32.dll").NewProc("WriteConsoleInputW")
	procPeekNamedPipe              = windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekNamedPipe")
	procOpenClipboard              = windows.NewLazySystemDLL("user32.dll").NewProc("OpenClipboard")
	procCloseClipboard             = windows.NewLazySystemDLL("user32.dll").NewProc("CloseClipboard")
	procGetClipboardData           = windows.NewLazySystemDLL("user32.dll").NewProc("GetClipboardData")
	procIsClipboardFormatAvailable = windows.NewLazySystemDLL("user32.dll").NewProc("IsClipboardFormatAvailable")
	procGlobalLock                 = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalLock")
	procGlobalUnlock               = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalUnlock")
	procLstrlenW                   = windows.NewLazySystemDLL("kernel32.dll").NewProc("lstrlenW")
)

type consoleInputRecord struct {
	EventType uint16
	_         uint16
	Event     [16]byte
}

type consoleKeyEventRecord struct {
	KeyDown         int32
	RepeatCount     uint16
	VirtualKeyCode  uint16
	VirtualScanCode uint16
	UnicodeChar     uint16
	ControlKeyState uint32
}

// interactiveStdinNeedsPolledReadiness 决定 nextInteractiveKey 是否需要
// 轮询 readiness 判定后再读。仅真实 Windows 控制台（conhost，按键以
// KEY_EVENT_RECORD 记录到达、可被 GetNumberOfConsoleInputEvents 轮询）
// 需要；MobaXterm/cygwin/mintty/winpty/SSH 等桥接场景下 stdin 是管道或
// 字符设备，按键以字节流到达，应直接阻塞读——轮询依赖的 PeekNamedPipe
// 在 cygwin 桥接管道上可能永远报告无数据，导致编辑器空转永远读不到键。
func interactiveStdinNeedsPolledReadiness() bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) == nil
}

// os.File.Read on a console can consume len(dst) UTF-16 units but return
// only len(dst) UTF-8 bytes. The rest (possibly including Enter) stays in
// Go's private buffer, invisible to the next console readiness check.
// Bound each ReadConsoleW so the whole result fits in the editor buffer.
type consoleEditorReader struct {
	handle windows.Handle
	units  [maxSpecialConsoleInputScan]uint16
	held   int // one trailing high surrogate, completed by the next read
}

func platformInteractiveReader(file *os.File) io.Reader {
	if file != os.Stdin || !interactiveStdinNeedsPolledReadiness() {
		return file
	}
	return &consoleEditorReader{handle: windows.Handle(file.Fd())}
}

func (r *consoleEditorReader) Read(dst []byte) (int, error) {
	// One UTF-16 unit encodes to at most three bytes, a pair to four.
	limit := min(len(r.units), len(dst)/3) - r.held
	if limit <= 0 {
		return 0, io.ErrShortBuffer
	}
	var n uint32
	if err := windows.ReadConsole(r.handle, &r.units[r.held], uint32(limit), &n, nil); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return r.encode(dst, int(n)+r.held), nil
}

func (r *consoleEditorReader) encode(dst []byte, count int) int {
	r.held = 0
	last := r.units[count-1]
	if last >= 0xd800 && last <= 0xdbff {
		r.held = 1
		count--
	}
	out := dst[:0]
	for _, ch := range utf16.Decode(r.units[:count]) {
		out = utf8.AppendRune(out, ch)
	}
	if r.held != 0 {
		r.units[0] = last
	}
	return len(out)
}

// interactiveOutputNeedsTrailingNewline 判断输出设备是否需要「帧尾 \n」补偿。
// MobaXterm/cygwin/mintty 等桥接终端把 stdout 按 \n 行缓冲（实测探针：无 \n
// 的字节流会积压到下一个 \n 才显示），交互渲染帧必须以 \n 结尾才会实时可见。
// 真 conhost（GetConsoleMode 成功）直接写屏幕，无需补偿；winpty/管道下补
// 偿同样安全（序列被逐字节转发，语义不变）。
func interactiveOutputNeedsTrailingNewline() bool {
	return !interactiveStdinNeedsPolledReadiness()
}

// An empty console input handle is waitable. Keep the 50ms cancellation
// bound without repeatedly asking conhost for the event count, peeking the
// queue and rechecking the console mode. A signal may be just a resize or
// a held modifier: leave filtering (and the unsupported-handle fallback)
// to the regular readiness probe. Never wait this way on pipes.
func waitForIdleConsoleSignal(ctx context.Context, fd uintptr) error {
	for ctx.Err() == nil {
		status, err := windows.WaitForSingleObject(windows.Handle(fd), 50)
		if err != nil || status != uint32(windows.WAIT_TIMEOUT) {
			break
		}
	}
	return ctx.Err()
}

func platformWaitForInteractiveInputReady(fd int, timeout time.Duration) (bool, error) {
	if timeout < 0 {
		timeout = 0
	}
	if fd <= 0 {
		return false, errInteractiveInputReadinessUnsupported
	}

	handle := windows.Handle(uintptr(fd))
	deadline := time.Time{}
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}

	for {
		ready, err := hasPendingConsoleKeyEvent(handle)
		if err != nil {
			// Some Windows terminals expose stdin as a pipe/PTY instead of a
			// console input handle. Console event peeking fails there, but
			// PeekNamedPipe can still provide non-blocking readiness.
			ready, err = hasPendingPipeInput(handle)
			if errors.Is(err, windows.ERROR_BROKEN_PIPE) {
				// The writer closed and all buffered bytes have been read.
				return false, io.EOF
			}
			if err != nil {
				// If neither console nor pipe peeking works, callers must
				// choose between direct blocking reads and timeout-based
				// fallbacks instead of looping forever as if there were no input.
				return false, errInteractiveInputReadinessUnsupported
			}
		}
		if ready {
			return true, nil
		}
		if timeout <= 0 {
			return false, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		sleep := windowsInputPollInterval
		if remaining < sleep {
			sleep = remaining
		}
		time.Sleep(sleep)
	}
}

func hasPendingConsoleKeyEvent(handle windows.Handle) (bool, error) {
	var eventCount uint32
	if err := getNumberOfConsoleInputEvents(handle, &eventCount); err != nil {
		return false, err
	}
	if eventCount == 0 {
		return false, nil
	}
	if eventCount > maxPeekConsoleInputRecords {
		eventCount = maxPeekConsoleInputRecords
	}
	if eventCount > maxSpecialConsoleInputScan {
		eventCount = maxSpecialConsoleInputScan
	}

	records := make([]consoleInputRecord, eventCount)
	var read uint32
	ret, _, callErr := procPeekConsoleInputW.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(&records[0])),
		uintptr(eventCount),
		uintptr(unsafe.Pointer(&read)),
	)
	if ret == 0 {
		if callErr != syscall.Errno(0) {
			return false, callErr
		}
		return false, windows.GetLastError()
	}

	for i := 0; i < int(read); i++ {
		if records[i].EventType != consoleKeyEventType {
			continue
		}
		key := (*consoleKeyEventRecord)(unsafe.Pointer(&records[i].Event[0]))
		if consoleKeyEventCanProduceInput(key) {
			return true, nil
		}
	}
	return false, nil
}

func consoleKeyEventCanProduceInput(key *consoleKeyEventRecord) bool {
	if key == nil || key.KeyDown == 0 {
		return false
	}
	if key.UnicodeChar != 0 {
		return true
	}
	if consoleKeyEventIsCtrlVDown(key) || consoleKeyEventIsCtrlGDown(key) {
		return true
	}
	switch key.VirtualKeyCode {
	case 0x08, // VK_BACK
		0x09, // VK_TAB
		0x0D, // VK_RETURN
		0x1B, // VK_ESCAPE
		0x21, // VK_PRIOR
		0x22, // VK_NEXT
		0x23, // VK_END
		0x24, // VK_HOME
		0x25, // VK_LEFT
		0x26, // VK_UP
		0x27, // VK_RIGHT
		0x28, // VK_DOWN
		0x2D, // VK_INSERT
		0x2E: // VK_DELETE
		return true
	default:
		return false
	}
}

func platformConsumeSpecialInteractiveKey(fd int) (editorKey, bool, error) {
	if fd <= 0 {
		return editorKey{}, false, nil
	}
	handle := windows.Handle(uintptr(fd))
	records, err := peekConsoleInputRecords(handle, maxSpecialConsoleInputScan)
	if err != nil || len(records) == 0 {
		return editorKey{}, false, err
	}
	key, count, ok := specialConsoleKey(records)
	if !ok && count < len(records) {
		if r, n := consoleRuneBeforeModifiedKey(records[count:]); n > 0 {
			key, count, ok = editorKey{kind: editorKeyRune, r: r}, count+n, true
		}
	}
	if err := consumeConsoleInputRecords(handle, count); err != nil {
		return editorKey{}, false, err
	}
	return key, ok, nil
}

func consoleRecordKey(record *consoleInputRecord) *consoleKeyEventRecord {
	if record.EventType != consoleKeyEventType {
		return nil
	}
	return (*consoleKeyEventRecord)(unsafe.Pointer(&record.Event[0]))
}

// ReadConsole can coalesce the end of a draft with Ctrl+G or modified Enter.
// In that case consume one printable rune, leaving the modifier records in
// the console for the next poll. Don't split escape sequences or repeats.
func consoleRuneBeforeModifiedKey(records []consoleInputRecord) (rune, int) {
	if len(records) < 2 {
		return 0, 0
	}
	first := consoleRecordKey(&records[0])
	if first == nil || first.KeyDown == 0 || first.RepeatCount > 1 || first.UnicodeChar < ' ' || first.UnicodeChar == 127 {
		return 0, 0
	}
	for i := 1; i < len(records); i++ {
		// Use the same decoder for native and flattened ConPTY events.
		key, skipped, ok := specialConsoleKey(records[i:])
		if !ok {
			i += skipped
			continue
		}
		// Even an ignored modified Enter would become plain Enter in ReadConsole.
		if key.kind != editorKeySteer && key.kind != editorKeyInsertNewline && key.kind != editorKeyIgnore {
			continue
		}
		r := rune(first.UnicodeChar)
		if !utf16.IsSurrogate(r) {
			return r, 1
		}
		next := consoleRecordKey(&records[1])
		if next != nil && next.KeyDown != 0 && next.RepeatCount <= 1 {
			if pair := utf16.DecodeRune(r, rune(next.UnicodeChar)); pair != '\uFFFD' {
				return pair, 2
			}
		}
		return 0, 0
	}
	return 0, 0
}

// Only inspect the first input-producing key. Leave unrelated input to Read.
func specialConsoleKey(records []consoleInputRecord) (editorKey, int, bool) {
	modifier := -1
	for i := range records {
		key := consoleRecordKey(&records[i])
		if key == nil {
			continue
		}
		if !consoleKeyEventCanProduceInput(key) {
			modifier = -1
			switch key.VirtualKeyCode {
			case windowsVKShift, windowsVKControl, windowsVKMenu:
				if key.KeyDown != 0 {
					modifier = i
				}
			}
			continue
		}
		if consoleKeyEventIsCtrlVDown(key) {
			return editorKey{kind: editorKeyPasteClipboard, fromConsoleCtrlV: true}, i + 1, true
		}
		if consoleKeyEventIsCtrlGDown(key) {
			return editorKey{kind: editorKeySteer, chord: "ctrl+g"}, i + 1, true
		}
		end := i
		state := key.ControlKeyState
		if key.VirtualKeyCode == 0 {
			// ConPTY with VT input flattens VK_RETURN down to LF or ESC CR
			// with no modifiers. Recover only from this console's key events.
			if key.UnicodeChar == '\x1b' && i+1 < len(records) {
				end++
				key = consoleRecordKey(&records[end])
			}
			if key == nil || key.KeyDown == 0 || key.VirtualKeyCode != 0 || (key.UnicodeChar != '\r' && key.UnicodeChar != '\n') {
				return editorKey{}, i, false
			}
			if end != i {
				// The ESC prefix itself encodes Alt, even without a modifier record.
				state |= windowsLeftAltPressed
			}
			state |= key.ControlKeyState
			if modifier >= 0 {
				state |= consoleRecordKey(&records[modifier]).ControlKeyState
			} else if end+1 < len(records) {
				up := consoleRecordKey(&records[end+1])
				if up != nil && up.KeyDown == 0 && up.VirtualKeyCode == windowsVKReturn {
					state |= up.ControlKeyState
				}
			}
		} else if key.VirtualKeyCode != windowsVKReturn {
			return editorKey{}, i, false
		}
		kind := consoleEnterKind(state)
		if kind == editorKeyEnter {
			return editorKey{}, i, false
		}
		if kind == editorKeyIgnore && key.VirtualKeyCode == 0 && key.UnicodeChar == '\r' && end+1 < len(records) {
			if next := consoleRecordKey(&records[end+1]); next != nil && next.KeyDown != 0 && next.VirtualKeyCode == 0 && next.UnicodeChar == '\n' {
				end++
			}
		}
		return editorKey{kind: kind}, end + 1, true
	}
	// A user can hold the modifiers across multiple readiness polls. Keep
	// the latest state until a key arrives, without filling the peek window.
	if modifier >= 0 && len(records)-modifier < maxSpecialConsoleInputScan {
		return editorKey{}, modifier, false
	}
	return editorKey{}, len(records), false
}

func consoleEnterKind(state uint32) editorKeyKind {
	shift := state&windowsShiftPressed != 0
	ctrl := state&(windowsLeftCtrlPressed|windowsRightCtrlPressed) != 0
	alt := state&(windowsLeftAltPressed|windowsRightAltPressed) != 0
	// Leave the existing Ctrl+Shift chord unchanged, with or without Alt.
	if alt && !(ctrl && shift) {
		return editorKeyIgnore
	}
	if shift || ctrl {
		return editorKeyInsertNewline
	}
	return editorKeyEnter
}

func consoleKeyEventIsCtrlVDown(key *consoleKeyEventRecord) bool {
	return key != nil &&
		key.KeyDown != 0 &&
		key.UnicodeChar == 0 &&
		key.VirtualKeyCode == windowsVKV &&
		key.ControlKeyState&(windowsLeftCtrlPressed|windowsRightCtrlPressed) != 0
}

func consoleKeyEventIsCtrlGDown(key *consoleKeyEventRecord) bool {
	return key != nil &&
		key.KeyDown != 0 &&
		key.VirtualKeyCode == windowsVKG &&
		key.ControlKeyState&(windowsLeftCtrlPressed|windowsRightCtrlPressed) != 0 &&
		(key.UnicodeChar == 0 || key.UnicodeChar == 0x07)
}

func readConsoleInputRecord(handle windows.Handle) error {
	records := []consoleInputRecord{{}}
	var read uint32
	ret, _, callErr := procReadConsoleInputW.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(&records[0])),
		uintptr(1),
		uintptr(unsafe.Pointer(&read)),
	)
	if ret == 0 {
		if callErr != syscall.Errno(0) {
			return callErr
		}
		return windows.GetLastError()
	}
	return nil
}

func consumeConsoleInputRecords(handle windows.Handle, count int) error {
	for i := 0; i < count; i++ {
		if err := readConsoleInputRecord(handle); err != nil {
			return err
		}
	}
	return nil
}

// readConsoleInputRecords drains count records from the console input queue.
// The queue is a FIFO the caller already peeked; drained records are gone.
func readConsoleInputRecords(handle windows.Handle, count int) ([]consoleInputRecord, error) {
	if count <= 0 {
		return nil, nil
	}
	records := make([]consoleInputRecord, count)
	var read uint32
	ret, _, callErr := procReadConsoleInputW.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(&records[0])),
		uintptr(count),
		uintptr(unsafe.Pointer(&read)),
	)
	if ret == 0 {
		if callErr != syscall.Errno(0) {
			return nil, callErr
		}
		return nil, windows.GetLastError()
	}
	if int(read) > len(records) {
		read = uint32(len(records))
	}
	return records[:read], nil
}

// writeConsoleInputRecords re-injects previously drained records so input
// queued before a consumed ESC survives the interrupt (plan doc P1-4).
func writeConsoleInputRecords(handle windows.Handle, records []consoleInputRecord) error {
	if len(records) == 0 {
		return nil
	}
	var written uint32
	ret, _, callErr := procWriteConsoleInputW.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(&records[0])),
		uintptr(len(records)),
		uintptr(unsafe.Pointer(&written)),
	)
	if ret == 0 {
		if callErr != syscall.Errno(0) {
			return callErr
		}
		return windows.GetLastError()
	}
	if int(written) != len(records) {
		return errors.New("write console input: short write")
	}
	return nil
}

func peekConsoleInputRecords(handle windows.Handle, limit uint32) ([]consoleInputRecord, error) {
	var eventCount uint32
	if err := getNumberOfConsoleInputEvents(handle, &eventCount); err != nil {
		return nil, err
	}
	if eventCount == 0 {
		return nil, nil
	}
	if limit > 0 && eventCount > limit {
		eventCount = limit
	}
	if eventCount > maxPeekConsoleInputRecords {
		eventCount = maxPeekConsoleInputRecords
	}
	records := make([]consoleInputRecord, eventCount)
	var read uint32
	ret, _, callErr := procPeekConsoleInputW.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(&records[0])),
		uintptr(eventCount),
		uintptr(unsafe.Pointer(&read)),
	)
	if ret == 0 {
		if callErr != syscall.Errno(0) {
			return nil, callErr
		}
		return nil, windows.GetLastError()
	}
	return records[:read], nil
}

func hasPendingPipeInput(handle windows.Handle) (bool, error) {
	var available uint32
	ret, _, callErr := procPeekNamedPipe.Call(
		uintptr(handle),
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&available)),
		0,
	)
	if ret == 0 {
		if callErr != syscall.Errno(0) {
			return false, callErr
		}
		return false, windows.GetLastError()
	}
	return available > 0, nil
}

func platformClipboardText() (string, error) {
	available, _, _ := procIsClipboardFormatAvailable.Call(windowsClipboardUnicodeText)
	if available == 0 {
		return "", nil
	}
	clipboardOpened := false
	var callErr syscall.Errno
	for attempt := 0; attempt <= windowsClipboardOpenRetries; attempt++ {
		opened, _, err := procOpenClipboard.Call(0)
		if opened != 0 {
			clipboardOpened = true
			callErr = 0
			break
		}
		if errno, ok := err.(syscall.Errno); ok {
			callErr = errno
		}
		if attempt < windowsClipboardOpenRetries {
			time.Sleep(windowsClipboardRetryDelay)
		}
	}
	if callErr != 0 {
		return "", callErr
	}
	if !clipboardOpened {
		return "", errors.New("open clipboard failed")
	}
	defer procCloseClipboard.Call()

	handle, _, err := procGetClipboardData.Call(windowsClipboardUnicodeText)
	if handle == 0 {
		if err != syscall.Errno(0) {
			return "", err
		}
		return "", errors.New("clipboard unicode text unavailable")
	}
	ptr, _, err := procGlobalLock.Call(handle)
	if ptr == 0 {
		if err != syscall.Errno(0) {
			return "", err
		}
		return "", errors.New("lock clipboard data failed")
	}
	defer procGlobalUnlock.Call(handle)

	length, _, _ := procLstrlenW.Call(ptr)
	if length == 0 {
		return "", nil
	}
	text := make([]uint16, int(length))
	byteLength := uintptr(len(text)) * unsafe.Sizeof(text[0])
	var bytesRead uintptr
	if err := windows.ReadProcessMemory(
		windows.CurrentProcess(),
		ptr,
		(*byte)(unsafe.Pointer(&text[0])),
		byteLength,
		&bytesRead,
	); err != nil {
		return "", err
	}
	if bytesRead != byteLength {
		return "", errors.New("read clipboard data returned partial UTF-16 text")
	}
	return windows.UTF16ToString(text), nil
}
