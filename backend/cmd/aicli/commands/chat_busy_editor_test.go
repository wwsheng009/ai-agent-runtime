package commands

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
)

// Feed the editor and real composer hooks together. In particular, do not
// split the read at Ctrl+C: the next keystrokes can be in the same OS read.
func readBusyEditorKeys(t *testing.T, hooks ui.LineEditorHooks, keys string) (string, error) {
	t.Helper()
	return ui.ReadInteractiveLineContextWithPromptHooks(t.Context(), strings.NewReader(keys), io.Discard, "> ", &hooks)
}

func TestBusyEditorKeepsReading(t *testing.T) {
	for _, tc := range []struct {
		name, keys, want string
		wantErr          error
	}{
		{"paste-clear-queue", "\x1b[200~链接\n第二行\x1b[201~\x03继续\r", "继续", nil},
		{"clear-then-steer", "old\x03新任务\x07", "新任务", ui.ErrInteractiveInputSteerRequested},
		{"empty-ctrl-d", "\x04继续\r", "继续", nil},
		{"end-ctrl-d", "a\x04b\r", "ab", nil},
		{"delete-forward", "甲乙\x01\x04\r", "乙", nil},
		{"paste-controls", "\x1b[200~甲\x03乙\x04丙\x1b[201~\r", "甲乙丙", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &ChatSession{}
			s.Interaction = newTestChatInteractionCoordinator(t, s)
			c := newChatBusyComposerCapture(s, "> ", false, false)
			line, err := readBusyEditorKeys(t, c.hooks(), tc.keys)
			if !errors.Is(err, tc.wantErr) || line != tc.want || c.Cancelled() {
				t.Fatalf("line=%q err=%v cancelled=%t", line, err, c.Cancelled())
			}
		})
	}
}

func TestBusyEditorEmptyCtrlCCancelsLikeEsc(t *testing.T) {
	for _, keys := range []string{"\x03", "草稿\x03\x03", "\x1b"} {
		s := &ChatSession{}
		s.Interaction = newTestChatInteractionCoordinator(t, s)
		c := newChatBusyComposerCapture(s, "> ", false, false)
		line, err := readBusyEditorKeys(t, c.hooks(), keys)
		if err != nil || line != "" || !c.Cancelled() {
			t.Fatalf("%q: line=%q err=%v cancelled=%t", keys, line, err, c.Cancelled())
		}
		c.PreserveDraft()
		if draft := s.Interaction.PromptInputSnapshot(); draft.Text != "" || draft.Cursor != 0 || draft.PasteActive {
			t.Fatalf("unexpected restored draft: %+v", draft)
		}
	}
}

func TestBusyEditorRealEOFDoesNotSubmit(t *testing.T) {
	for _, mode := range []struct{ priority, merged bool }{{}, {true, false}, {true, true}} {
		for _, keys := range []string{"", "未提交", "\x1b[200~未结束的粘贴"} {
			c := newChatBusyComposerCapture(&ChatSession{}, "> ", mode.priority, mode.merged)
			line, err := readBusyEditorKeys(t, c.hooks(), keys)
			if !errors.Is(err, io.EOF) || line != "" || c.Cancelled() {
				t.Errorf("mode=%+v %q: line=%q err=%v cancelled=%t", mode, keys, line, err, c.Cancelled())
			}
		}
	}
}

func TestBusyEditorBufferedFallbackRequiresSubmit(t *testing.T) {
	for _, input := range []string{"y", "y\r\n"} {
		restore := withTransientStdio(t, input)
		s := &ChatSession{InputBox: ui.NewInputBox(nil)}
		c := newChatBusyComposerCapture(s, "answer: ", true, false)
		line, err := c.ReadLine(t.Context())
		restore()
		if input == "y" && (!errors.Is(err, io.EOF) || line != "") {
			t.Fatalf("unterminated buffered answer: %q err=%v", line, err)
		}
		if input != "y" && (err != nil || line != "y") {
			t.Fatalf("explicit buffered answer: %q err=%v", line, err)
		}
	}
}

func TestBusyEditorLateAnswerDoesNotReachNextRead(t *testing.T) {
	q := newChatInputQueue(nil)
	q.setExternalInputCaptureActive(true)
	// Model the interval after the reader selected cancellation / a web
	// resolution, but before its deferred prompt release ran.
	q.setPriorityCapture(true, "answer: ")
	q.routeInputText("y")
	q.setPriorityCapture(false, "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// A ready answer is checked before ctx.Done. A new prompt with the
	// same label must have nothing to consume from the previous read.
	line, err := q.readPriorityLineWithPrompt(ctx, "answer: ")
	if line != "" || !errors.Is(err, context.Canceled) || q.pendingCount() != 0 {
		t.Fatalf("stale answer: line=%q err=%v pending=%d", line, err, q.pendingCount())
	}
}

func TestBusyEditorEnterDuringPromptSwitch(t *testing.T) {
	q := newChatInputQueue(nil)
	q.setExternalInputCaptureActive(true)
	_, _, ordinary := q.capturePrompt("> ")
	first := q.setPriorityCapture(true, "answer: ")
	if got := submitBusyCapturedInput(nil, q, ordinary, "ordinary"); got.Disposition != chatInputRoutePromptChanged || len(first.reply) != 0 {
		t.Fatalf("ordinary draft became an answer: %+v", got)
	}
	q.setPriorityCapture(false, "")
	if got := submitBusyCapturedInput(nil, q, first, "y"); got.Disposition != chatInputRoutePromptChanged || q.pendingCount() != 0 {
		t.Fatalf("late answer entered chat: %+v", got)
	}
	second := q.setPriorityCapture(true, "answer: ")
	defer q.setPriorityCapture(false, "")
	first.respond(chatQueuedInput{}, ui.ErrInteractiveInputInterrupted)
	if got := submitBusyCapturedInput(nil, q, first, "/queue steer"); got.Disposition != chatInputRoutePromptChanged || len(second.reply) != 0 {
		t.Fatalf("previous prompt affected next read: %+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.readPriorityLineWithPrompt(ctx, "answer: "); !errors.Is(err, errChatInteractivePromptCancelled) || !q.isPriorityMode() {
		t.Fatalf("overlapping reader released the current prompt: %v", err)
	}
}

func TestBusyEditorPriorityEOFAfterCaptureReleasedKeepsDraft(t *testing.T) {
	s := &ChatSession{}
	s.Interaction = newTestChatInteractionCoordinator(t, s)
	q := ensureChatBufferedInputQueue(s)
	q.setExternalInputCaptureActive(true)
	s.Interaction.SetPromptInput("parked")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := chatInteractiveReadPriorityLineWithPrompt(s, ctx, "answer: ")
		done <- err
	}()
	requireEventuallyPriorityMode(t, q)
	q.endConsoleInputCapture(io.EOF)
	if err := <-done; !errors.Is(err, io.EOF) || len(q.errs) != 0 {
		t.Fatalf("EOF not delivered to just the waiting reader: %v", err)
	}
	if got := s.Interaction.PromptInputSnapshot().Text; got != "parked" {
		t.Fatalf("lost parked draft after EOF: %q", got)
	}
}

func TestBusyEditorPriorityKeepsCancelSemantics(t *testing.T) {
	for _, merged := range []bool{false, true} {
		c := newChatBusyComposerCapture(&ChatSession{}, "answer: ", true, merged)
		line, err := readBusyEditorKeys(t, c.hooks(), "n\x03y\r")
		if !errors.Is(err, ui.ErrInteractiveInputInterrupted) || line != "" || c.Cancelled() {
			t.Fatalf("merged=%t: line=%q err=%v cancelled=%t", merged, line, err, c.Cancelled())
		}
	}
	q := ensureChatBufferedInputQueue(&ChatSession{})
	q.setPriorityCapture(true, "")
	defer q.setPriorityCapture(false, "")
	if _, priority, _ := q.capturePrompt("> "); !priority {
		t.Fatal("an unlabeled priority read must not acquire ordinary draft shortcuts")
	}
}

func TestBusyEditorInterruptRestoresQueuedAndFoldedDraft(t *testing.T) {
	s := &ChatSession{}
	s.Interaction = newTestChatInteractionCoordinator(t, s)
	q := ensureChatBufferedInputQueue(s)
	q.routeInputText("队首")
	large := strings.Repeat("文", ui.LargePasteCharThreshold+1)
	c := newChatBusyComposerCapture(s, "> ", false, false)
	keys := "\x1b[200~" + large + "\x1b[201~尾\x02\x1b"
	if _, err := readBusyEditorKeys(t, c.hooks(), keys); err != nil || !c.Cancelled() {
		t.Fatalf("expected Esc, cancelled=%v err=%v", c.Cancelled(), err)
	}
	c.PreserveDraft()
	interruptChatTurnFromBusyInputCancel(s)
	if q.pendingCount() != 0 || !s.IsInterrupted() {
		t.Fatal("interruption must move the queue to an unconfirmed draft")
	}
	next := newChatBusyComposerCapture(s, "> ", false, false).hooks()
	if !strings.HasPrefix(next.InitialText, "队首\n[已粘贴") {
		t.Fatalf("expected queued text followed by the folded draft, got %.64q", next.InitialText)
	}
	got, err := readBusyEditorKeys(t, next, "新\r")
	if err != nil || got != "队首\n"+large+"新尾" {
		t.Fatalf("lost paste or cursor position after interrupt: %d bytes, err=%v", len(got), err)
	}
}

func TestBusyEditorFoldedPasteSurvivesHandoff(t *testing.T) {
	for _, target := range []string{"ready", "after-answer", "clear"} {
		t.Run(target, func(t *testing.T) {
			s := &ChatSession{}
			s.Interaction = newTestChatInteractionCoordinator(t, s)
			c := newChatBusyComposerCapture(s, "> ", false, false)
			large := strings.Repeat("x", ui.LargePasteCharThreshold+1)
			keys := "前\x1b[200~" + large + "\x1b[201~"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := c.hooks()
			h.OnChange = func(snapshot ui.LineEditorSnapshot) {
				c.onChange(snapshot)
				if !snapshot.PasteActive && strings.Contains(snapshot.Text, "[已粘贴") {
					cancel() // the turn finishes or an approval takes the row
				}
			}
			_, err := ui.ReadInteractiveLineContextWithPromptHooks(ctx, strings.NewReader(keys), io.Discard, "> ", &h)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("did not park folded draft: %v", err)
			}
			c.PreserveDraft()
			nextKeys, want := "后\r", "前"+large+"后"
			switch target {
			case "ready":
				ready := newChatComposerController(s)
				defer ready.Close()
				h = ready.hooks()
			case "after-answer":
				answer := newChatBusyComposerCapture(s, "> ", true, true)
				answer.beginAnswerPrompt()
				answer.onChange(ui.LineEditorSnapshot{Text: "y", Cursor: 1})
				answer.releaseAnswerPrompt()
				h = newChatBusyComposerCapture(s, "> ", false, false).hooks()
			case "clear":
				h = newChatBusyComposerCapture(s, "> ", false, false).hooks()
				nextKeys, want = "\x03新内容\r", "新内容"
			}
			if !strings.Contains(h.InitialText, "[已粘贴") || strings.Contains(h.InitialText, large) {
				t.Fatal("the visible draft must remain folded")
			}
			got, err := readBusyEditorKeys(t, h, nextKeys)
			if err != nil || got != want {
				t.Fatalf("submitted %d bytes, want %d, err=%v", len(got), len(want), err)
			}
		})
	}
}
