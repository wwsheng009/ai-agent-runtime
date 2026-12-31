//go:build windows && integration

package commands

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/internal/pty"
	"golang.org/x/sys/windows"
)

// Unlike the line-mode chat loop tests, exercise the actual per-key editor,
// console mode changes and queue routing. Synchronize on observable state,
// not on a sleep between writes (Ctrl+C in cooked mode is a process signal).
func TestBusyEditorConPTY(t *testing.T) {
	const helper = "AICLI_TEST_BUSY_EDITOR_CHILD"
	// Fits one 64-unit ReadConsoleW, but not a 64-byte UTF-8 read.
	chinese := strings.Repeat("继续", 20)
	if os.Getenv(helper) == "1" {
		runBusyEditorConsole(t, chinese)
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p, err := pty.Start(binary, []string{"-test.run=^TestBusyEditorConPTY$", "-test.timeout=30s"},
		pty.WithSize(100, 30), pty.WithEnv(append(os.Environ(), helper+"=1")))
	if errors.Is(err, pty.ErrUnsupported) {
		t.Skip("ConPTY unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	script := chatTTYConPTYScript{Steps: []chatTTYConPTYScriptStep{
		{WaitSignal: "BUSY-READY", RawBytes: "draft"},
		{WaitSignal: "ANSWER-READY", RawBytes: "no"},
		{WaitSignal: "ANSWER-TYPED", RawBytes: "\x03"},
		{WaitSignal: "REMOTE-READY", RawBytes: "partial"},
		{WaitSignal: "RETRY-READY", RawBytes: "local\r"},
		{WaitSignal: "BUSY-DRAFT", RawBytes: "\x03\x04next\r"},
		{WaitSignal: "BUSY-QUEUED", RawBytes: "\x03"},
		{WaitSignal: "BUSY-INTERRUPTED", RawBytes: "\x03again\r"},
		{WaitSignal: "BUSY-RECOVERED", RawBytes: chinese + "\r"},
		{WaitSignal: "BUSY-CHINESE", RawBytes: "tail"},
		{WaitSignal: "BUSY-TAIL", RawBytes: "\x1b"},
	}}
	driveChatTTYConPTYStream(t, p, script, "", 8*time.Second)
}

func runBusyEditorConsole(t *testing.T, chinese string) {
	t.Setenv("AICLI_CHAT_INPUT_LINE_MODE", "0")
	s := &ChatSession{InputBox: ui.NewInputBox(nil)}
	s.Interaction = newTestChatInteractionCoordinator(t, s)
	q := ensureChatBufferedInputQueue(s)
	stop := startBusyQueuedInputCapture(s)
	defer stop()
	if !q.consoleInputCaptureActive() {
		t.Fatal("busy reader did not start")
	}
	wait := func(marker string, ready func() bool) {
		t.Helper()
		waitForApprovalTestCondition(t, 5*time.Second, marker, func() bool {
			var mode uint32
			return ready() && q.consoleInputCaptureActive() &&
				windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) == nil &&
				mode&windows.ENABLE_PROCESSED_INPUT == 0
		})
		fmt.Println(marker)
	}
	wait("BUSY-READY", func() bool { return true })
	// A cancelled question must not stop the turn's only stdin reader or
	// overwrite the ordinary draft parked under the answer row.
	wait("DRAFT-PARKING", func() bool { return s.Interaction.PromptInputSnapshot().Text == "draft" })
	q.setPriorityAnswerMerged(true)
	answer := make(chan error, 1)
	go func() {
		_, err := chatInteractiveReadPriorityLineWithPrompt(s, t.Context(), "answer: ")
		answer <- err
	}()
	wait("ANSWER-READY", func() bool {
		return q.isPriorityMode() && s.Interaction.PromptInputSnapshot().Text == ""
	})
	wait("ANSWER-TYPED", func() bool { return s.Interaction.PromptInputSnapshot().Text == "no" })
	select {
	case err := <-answer:
		if !errors.Is(err, ui.ErrInteractiveInputInterrupted) {
			t.Fatalf("unexpected question result: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Ctrl+C did not cancel the question")
	}
	if !q.consoleInputCaptureActive() || s.Interaction.PromptInputSnapshot().Text != "draft" {
		t.Fatalf("after cancelling question: capture=%t draft=%q", q.consoleInputCaptureActive(), s.Interaction.PromptInputSnapshot().Text)
	}
	// Resolve a half-typed answer elsewhere. The next prompt has the
	// same label but must collect a fresh, explicitly submitted answer.
	for _, id := range []string{"REMOTE", "RETRY"} {
		release := q.watchPriorityRequest("question", id)
		result := make(chan chatPriorityReply, 1)
		go func() {
			item, err := chatInteractiveReadPriorityItemWithPrompt(s, t.Context(), "answer: ")
			result <- chatPriorityReply{item: item, err: err}
		}()
		wait(id+"-READY", func() bool {
			return q.isPriorityMode() && s.Interaction.PromptInputSnapshot().Text == ""
		})
		if id == "REMOTE" {
			wait("REMOTE-TYPED", func() bool { return s.Interaction.PromptInputSnapshot().Text == "partial" })
			chatSignalPriorityResolvedElsewhere(s, "question", id)
		}
		select {
		case r := <-result:
			if id == "REMOTE" && !errors.Is(r.err, errChatInteractivePromptResolvedElsewhere) {
				t.Fatalf("remote result: %+v", r)
			}
			if id == "RETRY" && (r.err != nil || r.item.Text != "local" || r.item.Source != chatInputSourceStdin) {
				t.Fatalf("local result: %+v", r)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s answer timed out", id)
		}
		release()
		wait(id+"-RESTORED", func() bool { return s.Interaction.PromptInputSnapshot().Text == "draft" })
	}
	q.setPriorityAnswerMerged(false)
	wait("BUSY-DRAFT", func() bool { return s.Interaction.PromptInputSnapshot().Text == "draft" })
	wait("BUSY-QUEUED", func() bool {
		return !s.IsInterrupted() && slices.Equal(q.queuedPreviewLines(2), []string{"next"})
	})
	// Interruption moves pending messages back to the draft for review.
	// They must neither disappear nor be submitted automatically.
	wait("BUSY-INTERRUPTED", func() bool {
		return s.IsInterrupted() && q.pendingCount() == 0 && s.Interaction.PromptInputSnapshot().Text == "next"
	})
	wait("BUSY-RECOVERED", func() bool {
		return slices.Equal(q.queuedPreviewLines(2), []string{"again"})
	})
	s.ResetInterrupt()
	wait("BUSY-CHINESE", func() bool {
		return slices.Equal(q.queuedPreviewLines(3), []string{"again", chinese})
	})
	wait("BUSY-TAIL", func() bool { return s.Interaction.PromptInputSnapshot().Text == "tail" })
	wait("BUSY-DONE", func() bool {
		return s.IsInterrupted() && q.pendingCount() == 0 && s.Interaction.PromptInputSnapshot().Text == "again\n"+chinese+"\ntail"
	})
	stop()
	if snap, _ := chatInputArbitrationSnapshotOf(s); snap.LastReadExit != nil || q.consoleInputCaptureActive() {
		t.Fatalf("unexpected capture state after normal shutdown: %+v", snap)
	}
}
