package commands

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
)

var chatRuntimeGOOS = runtime.GOOS
var chatIsInteractiveTerminal = ui.IsInteractiveTerminal
var errChatInteractivePromptCancelled = errors.New("interactive prompt cancelled")
var errChatInteractivePromptResolvedElsewhere = errors.New("interactive prompt resolved by another entry")

func isChatInteractivePromptCancelError(err error) bool {
	return errors.Is(err, errChatInteractivePromptCancelled) ||
		errors.Is(err, ui.ErrInteractiveInputInterrupted) ||
		errors.Is(err, ui.ErrInteractiveInputExitRequested) ||
		errors.Is(err, io.EOF)
}

type chatQueuedInput struct {
	Text       string
	Source     string
	EnqueuedAt time.Time
}

type chatInputRouteDisposition uint8

const (
	chatInputRouteQueued chatInputRouteDisposition = iota
	chatInputRoutePriority
	chatInputRouteRejectedCommand
	// chatInputRouteImmediate / chatInputRouteScreen 是 P1 新增的两档（方案 §5 P1-3）：
	// 仅本地终端来源可达（INV-8），且仅在对应消费方已注册时才会被路由返回；
	// 消费方缺失（P1-5/P2-4 未落地）时回退 chatInputRouteQueued，保证不丢输入。
	chatInputRouteImmediate
	chatInputRouteScreen
	chatInputRoutePromptChanged
)

type chatInputRouteResult struct {
	Disposition chatInputRouteDisposition
}

func (r chatInputRouteResult) queued() bool {
	return r.Disposition == chatInputRouteQueued
}

func (r chatInputRouteResult) rejected() bool {
	return r.Disposition == chatInputRouteRejectedCommand
}

func (r chatInputRouteResult) immediate() bool {
	return r.Disposition == chatInputRouteImmediate
}

func (r chatInputRouteResult) screen() bool {
	return r.Disposition == chatInputRouteScreen
}

type chatPendingInputSuspension struct {
	queue       *chatInputQueue
	queued      []chatQueuedInput
	readyText   string
	draftText   string
	draftLines  int
	draftActive bool
	count       int
	restoreOnce sync.Once
}

func (s *chatPendingInputSuspension) Count() int {
	if s == nil {
		return 0
	}
	return s.count
}

func (s *chatPendingInputSuspension) Restore() int {
	if s == nil || s.queue == nil {
		return 0
	}
	restored := 0
	s.restoreOnce.Do(func() {
		q := s.queue
		q.ensureChannels()
		q.routeMu.Lock()

		q.queuedMu.Lock()
		if len(s.queued) > 0 {
			front := make([]chatQueuedInput, 0, len(s.queued)+len(q.queuedFront))
			front = append(front, s.queued...)
			front = append(front, q.queuedFront...)
			q.queuedFront = front

			preview := make([]chatQueuedInput, 0, len(s.queued)+len(q.queuedPreview))
			preview = append(preview, s.queued...)
			preview = append(preview, q.queuedPreview...)
			q.queuedPreview = preview
		}
		q.queuedMu.Unlock()

		q.draftMu.Lock()
		if strings.TrimSpace(s.readyText) != "" {
			q.readyText = prependPendingInputText(s.readyText, q.readyText)
		}
		if s.draftActive && strings.TrimSpace(s.draftText) != "" {
			q.draftText = prependPendingInputText(s.draftText, q.draftText)
			q.draftLines = countInputLines(q.draftText)
			q.draftActive = true
		}
		draftNotify := q.draftNotify
		draftActive := q.draftActive
		draftLines := q.draftLines
		draftText := q.draftText
		q.draftMu.Unlock()
		q.routeMu.Unlock()

		if draftNotify != nil && draftActive {
			draftNotify(true, draftLines, draftText)
		}
		if len(s.queued) > 0 || strings.TrimSpace(s.readyText) != "" {
			q.signalReadySubmission()
		}
		restored = s.count
	})
	return restored
}

func prependPendingInputText(prefix, current string) string {
	if prefix == "" {
		return current
	}
	if current == "" {
		return prefix
	}
	if strings.HasSuffix(prefix, "\n") || strings.HasPrefix(current, "\n") {
		return prefix + current
	}
	return prefix + "\n" + current
}

func (s *chatPendingInputSuspension) pendingText() string {
	if s == nil {
		return ""
	}
	var builder strings.Builder
	appendLine := func(text string) {
		text = strings.TrimSpace(normalizeQueuedInputLine(text))
		if text == "" {
			return
		}
		builder.WriteString(text)
		builder.WriteString("\n")
	}
	appendLine(s.readyText)
	for _, item := range s.queued {
		appendLine(item.Text)
	}
	if s.draftActive {
		appendLine(s.draftText)
	}
	return strings.TrimSuffix(builder.String(), "\n")
}

// RestoreToComposer moves interrupted pending input into the composer, or back
// into the queue as an unconfirmed draft when no composer exists. It never
// signals a ready submission, so an interrupted turn cannot auto-send the
// follow-ups that were typed while the run was active.
func (s *chatPendingInputSuspension) RestoreToComposer(session *ChatSession) int {
	return s.restoreWithDraft(session, ui.LineEditorSnapshot{})
}

// Keep the live editor's cursor, whitespace and folded pastes intact when
// placing interrupted follow-ups ahead of its draft.
func (s *chatPendingInputSuspension) restoreWithDraft(session *ChatSession, draft ui.LineEditorSnapshot) int {
	if s == nil || s.queue == nil {
		return 0
	}
	restored := 0
	s.restoreOnce.Do(func() {
		prefix := s.pendingText()
		restored = s.count
		if prefix != "" && draft.Text != "" {
			prefix += "\n"
		}
		draft = draft.WithDraftPrefix(prefix)
		if draft.Text == "" {
			return
		}
		if session != nil && session.Interaction != nil {
			session.Interaction.SetPromptInputSnapshot(draft)
			return
		}
		s.queue.stageDraft(draft.Text)
	})
	return restored
}

func restoreChatPendingInputAfterInterrupt(session *ChatSession, draft ui.LineEditorSnapshot) {
	if session == nil {
		return
	}
	if session.InputQueue != nil {
		suspension := session.InputQueue.suspendPendingInput()
		suspension.restoreWithDraft(session, draft)
		session.setQueuedInputDrainActive(false)
		session.setQueuedInputEchoed(false)
		return
	}
	if draft.Text != "" && session.Interaction != nil {
		session.Interaction.SetPromptInputSnapshot(draft)
	}
}

type chatInputReadLifecycle struct {
	session      *ChatSession
	consoleOwned bool
}

// A single read owns both its answer and its cancellation. A late result
// cannot be picked up by another prompt, even one with the same label.
type chatCaptureRevision struct {
	changed  chan struct{}
	reply    chan chatPriorityReply
	resolved <-chan struct{}
	external bool
}

type chatPriorityReply struct {
	item chatQueuedInput
	err  error
}

// Never block the route lock on a reader that has already picked a result.
func (r chatCaptureRevision) respond(item chatQueuedInput, err error) {
	select {
	case r.reply <- chatPriorityReply{item: item, err: err}:
	default:
	}
}

// An approval/question may span several reads (validation, deny reason).
type chatPriorityRequest struct {
	kind, id string
	resolved chan struct{}
}

type chatInputQueue struct {
	reader      *bufio.Reader
	lines       chan chatQueuedInput
	errs        chan error
	readySignal chan struct{}
	start       sync.Once
	// stdinLoopDone 在 stdinReadLoop 退出（parked/EOF/错误）时关闭。生产无消费者；
	// 测试用它在恢复 os.Stdin 全局前与读循环建立 join——EOF 判定会读该全局，
	// 未 join 的替换是数据竞争（go test -race 已暴露）。
	stdinLoopDone    chan struct{}
	mu               sync.RWMutex
	priorityMode     bool
	priorityPrompt   string
	priorityRevision chatCaptureRevision
	priorityRequest  chatPriorityRequest
	// externalCaptureActive：TUI busy queued-input capture 持有底部 prompt 行
	// （chat_send.go -> startBusyQueuedInputCapture）。它只表示"主读取循环不是
	// 读者"，提问/审批仍必须走控制台合并回答路径。
	externalCaptureActive bool
	// webCaptureActive：外部 Web/远程客户端接管输入面，控制台没有读者，
	// 提问/审批只能经 Web 的 pending_question/pending_approval 回流。
	webCaptureActive     bool
	priorityAnswerMerged bool
	terminalMu           sync.RWMutex
	terminalErr          error
	routeMu              sync.Mutex

	draftMu     sync.RWMutex
	draftNotify func(active bool, lines int, text string)
	draftText   string
	draftLines  int
	draftActive bool
	readyText   string

	queuedMu      sync.Mutex
	queuedFront   []chatQueuedInput
	queuedPreview []chatQueuedInput

	// commandPolicy 是命令门（P1-3 起为策略解析器；旧布尔门经 setCommandGate
	// 兼容包装换算为 deferred/reject，测试与既有调用点零改动）。
	commandPolicy func(string) chatBusyCommandPolicy
	// busyCommandExecutor 是 I/S 档消费方（P1-5/P2-4 注册）。未注册时路由把
	// I/S 回退为排队——「占有后必达」，绝不丢输入。
	busyCommandExecutor func(chatQueuedInput) bool
	routeFeedback       func(string, chatInputRouteResult)
}

func newChatInputQueue(reader *bufio.Reader) *chatInputQueue {
	if reader == nil {
		reader = newChatInputReader()
	}
	return &chatInputQueue{
		reader:        reader,
		lines:         make(chan chatQueuedInput, 32),
		errs:          make(chan error, 1),
		readySignal:   make(chan struct{}, 1),
		stdinLoopDone: make(chan struct{}),
	}
}

func ensureChatInputQueue(session *ChatSession) *chatInputQueue {
	if session == nil {
		return nil
	}
	if session.InputQueue == nil {
		session.InputQueue = newChatInputQueue(chatSessionInputReader(session))
	}
	session.InputQueue.setDraftNotifier(func(active bool, lines int, text string) {
		notifyChatInputDraftState(session, active, lines, text)
	})
	session.InputQueue.setCommandPolicyResolver(func(text string) chatBusyCommandPolicy {
		return chatInputCommandBusyPolicy(session, text)
	})
	session.InputQueue.setBusyCommandExecutor(func(item chatQueuedInput) bool {
		return runtimeCommandHostFor(session).SubmitBusy(item.Text)
	})
	session.InputQueue.setRouteFeedback(func(text string, result chatInputRouteResult) {
		renderBusyInputRouteFeedback(session, text, result)
	})
	session.InputQueue.startPump()
	return session.InputQueue
}

func (q *chatInputQueue) startPump() {
	if q == nil {
		return
	}
	q.start.Do(func() {
		q.ensureChannels()
		if q.reader == nil {
			q.reader = newChatInputReader()
		}
		go q.stdinPump()
	})
}

type stdinLineEvent struct {
	Text     string
	Err      error
	Buffered int
	revision chatCaptureRevision
}

// stdinPump 读取 stdin，把短时间内连续到达的行归并成一个 batch。
//
// 规则很直接：
// 1. 单行输入在 settle 窗口后直接投递给聊天循环。
// 2. batch 中有多行时，先暂存为 draft，不直接发送。
// 3. draft 存在时，后续非空输入会继续追加到 draft。
// 4. 用户再按一次独立的空 Enter 时，draft 被确认并等待读取。
//
// 这里不再依赖 `bufio.Reader.Buffered()` 或并发读同一个 reader。
func (q *chatInputQueue) stdinPump() {
	events := make(chan stdinLineEvent, 8)
	go q.stdinReadLoop(events)

	settle := inputPasteSettleDelay()
	if settle <= 0 {
		settle = 75 * time.Millisecond
	}

	var batch strings.Builder
	var batchRevision chatCaptureRevision
	var batchHasBufferedInput bool
	var terminalErr error
	var timer *time.Timer
	var timerC <-chan time.Time

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
		}
		timerC = nil
	}

	resetTimer := func() {
		stopTimer()
		timer = time.NewTimer(settle)
		timerC = timer.C
	}

	flushBatch := func() {
		if batch.Len() == 0 {
			batchHasBufferedInput = false
			return
		}
		text := normalizeBatchText(batch.String())
		hasBufferedInput := batchHasBufferedInput
		batch.Reset()
		batchHasBufferedInput = false
		if strings.TrimSpace(text) == "" {
			return
		}

		if batchRevision.reply == nil {
			if q.hasDraft() {
				if !isSubmissionCommand(strings.TrimSpace(text)) {
					q.appendDraft(text)
					return
				}
			} else if q.shouldStageBufferedInput(text, hasBufferedInput) {
				q.stageDraft(text)
				return
			}
		}

		// A prompt can change while waiting for a paste to settle. Park
		// ordinary text for review; never replay a stale answer as chat.
		result := q.routeInputTextAtRevision(text, chatInputSourceStdin, batchRevision.changed)
		if result.Disposition == chatInputRoutePromptChanged && batchRevision.reply == nil {
			q.appendDraft(text)
		}
	}

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				stopTimer()
				flushBatch()
				if terminalErr != nil {
					q.setTerminalError(terminalErr)
				}
				return
			}
			if ev.Err != nil {
				terminalErr = ev.Err
				// EOF is not a blank Enter and cannot confirm a parked draft.
				if ev.Text == "" {
					continue
				}
			}
			if batch.Len() > 0 && batchRevision.changed != ev.revision.changed {
				stopTimer()
				flushBatch()
			}
			batchRevision = ev.revision
			if ev.Err != nil && batchRevision.reply != nil {
				// Discard the whole unfinished answer, not just its last line.
				stopTimer()
				batch.Reset()
				continue
			}
			if batch.Len() == 0 && strings.TrimSpace(normalizeBatchText(ev.Text)) == "" {
				if ev.Err == nil && batchRevision.reply == nil && q.hasDraft() {
					q.confirmDraft()
				}
				continue
			}

			batch.WriteString(ev.Text)
			if ev.Buffered > 0 {
				batchHasBufferedInput = true
			}
			resetTimer()
		case <-timerC:
			stopTimer()
			flushBatch()
		}
	}
}

func (q *chatInputQueue) stdinReadLoop(events chan<- stdinLineEvent) {
	defer func() {
		if q.stdinLoopDone != nil {
			close(q.stdinLoopDone)
		}
	}()
	// 网格拉起的脱离节点（stdin 是空设备，见 chatDetachedNodeStdinExhausted）
	// 读到 EOF 时不能上报终态错误：节点还要靠 Web 队列继续服务浏览器窗口。
	// events 保持打开、pump 停在等待队列上，readLine 于是只阻塞不报错。
	parked := false
	defer func() {
		if !parked {
			close(events)
		}
	}()
	for {
		line, err := readChatSessionLine(context.Background(), q.reader)
		if line == "" && err != nil {
			if errors.Is(err, io.EOF) && chatDetachedNodeStdinExhausted() {
				parked = true
				return
			}
			events <- stdinLineEvent{Err: err}
			return
		}
		buffered := 0
		if q.reader != nil {
			buffered = q.reader.Buffered()
		}
		// The pump can still be waiting on its settle timer when the next
		// prompt takes over. Bind the line before sending it to the pump.
		_, _, revision := q.capturePrompt("")
		events <- stdinLineEvent{Text: line, Err: err, Buffered: buffered, revision: revision}
		if err != nil {
			return
		}
	}
}

// 输入来源：终端 stdin 与 Web/外部注入共用同一条队列，来源是两者唯一的区分
// 维度（见 evalBypassPermissionModeConfirmation 的确认门，§13 F3）。
const (
	chatInputSourceStdin = "stdin"
	chatInputSourceWeb   = "web"
)

// chatInputSourceIsLocalTerminal 报告某来源是否等价于「终端前的人」。
// 只放行终端/控制台来源：Web、外部注入与**未知来源**一律不放行（fail-closed），
// 因为未知来源可能来自被转发的远程调用方，而这类确认的语义就是「人类手势」。
func chatInputSourceIsLocalTerminal(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case chatInputSourceStdin, "console", "tui", "editor", "keyboard", "local":
		return true
	default:
		return false
	}
}

func (q *chatInputQueue) routeInputText(text string) chatInputRouteResult {
	return q.routeInputTextFromSource(text, chatInputSourceStdin)
}

// routeInputTextFromSource 与 routeInputText 相同，但显式标注输入来源：
// Web/远程注入必须传 chatInputSourceWeb，否则优先级确认门会把转发输入误当成
// 终端人手势。空来源按未知处理（确认门会拒绝）。
func (q *chatInputQueue) routeInputTextFromSource(text string, source string) chatInputRouteResult {
	return q.routeInputTextAtRevision(text, source, nil)
}

func (q *chatInputQueue) routeInputTextAtRevision(text, source string, expected <-chan struct{}) chatInputRouteResult {
	item := chatQueuedInput{
		Text:       text,
		Source:     strings.TrimSpace(source),
		EnqueuedAt: time.Now().UTC(),
	}
	result := q.routeLineWithCommandGate(item, true, expected)
	if result.rejected() {
		q.notifyRouteFeedback(text, result)
	}
	return result
}

// requeueFront 把一行放回队列最前（优先级读取被拒绝后的无损回填，保持原始
// 顺序与来源；不能让它阻塞在已满的 lines 通道上）。
func (q *chatInputQueue) requeueFront(item chatQueuedInput) {
	if q == nil {
		return
	}
	q.ensureChannels()
	q.queuedMu.Lock()
	defer q.queuedMu.Unlock()
	q.queuedFront = append([]chatQueuedInput{item}, q.queuedFront...)
	q.queuedPreview = append([]chatQueuedInput{item}, q.queuedPreview...)
}

func (q *chatInputQueue) stageDraft(text string) {
	text = normalizeBatchText(text)
	if text == "" {
		return
	}
	q.draftMu.Lock()
	q.draftText = text
	q.draftLines = countInputLines(text)
	q.draftActive = true
	lines := q.draftLines
	fn := q.draftNotify
	q.draftMu.Unlock()
	if fn != nil {
		fn(true, lines, text)
	}
}

func (q *chatInputQueue) appendDraft(text string) {
	text = normalizeBatchText(text)
	if text == "" {
		return
	}
	q.draftMu.Lock()
	if q.draftText == "" {
		q.draftText = text
	} else {
		q.draftText = q.draftText + text
	}
	q.draftLines = countInputLines(q.draftText)
	q.draftActive = true
	lines := q.draftLines
	currentText := q.draftText
	fn := q.draftNotify
	q.draftMu.Unlock()
	if fn != nil {
		fn(true, lines, currentText)
	}
}

func (q *chatInputQueue) consumeDraft() (string, bool) {
	q.draftMu.Lock()
	if !q.draftActive || strings.TrimSpace(q.draftText) == "" {
		q.draftText = ""
		q.draftLines = 0
		q.draftActive = false
		q.draftMu.Unlock()
		return "", false
	}
	text := q.draftText
	q.draftText = ""
	q.draftLines = 0
	q.draftActive = false
	fn := q.draftNotify
	q.draftMu.Unlock()
	if fn != nil {
		fn(false, 0, "")
	}
	return text, true
}

func (q *chatInputQueue) confirmDraft() bool {
	q.draftMu.RLock()
	text := q.draftText
	active := q.draftActive
	q.draftMu.RUnlock()
	if !active || strings.TrimSpace(text) == "" {
		return false
	}
	if q.rejectCommandInput(text) {
		// 保留被拒绝的 slash draft，避免状态变化期间确认草稿导致内容丢失。
		q.notifyRouteFeedback(text, chatInputRouteResult{Disposition: chatInputRouteRejectedCommand})
		return false
	}
	text, ok := q.consumeDraft()
	if !ok {
		return false
	}
	q.draftMu.Lock()
	if q.readyText == "" {
		q.readyText = text
	} else {
		q.readyText += text
	}
	q.draftMu.Unlock()
	q.signalReadySubmission()
	return true
}

func (q *chatInputQueue) discardDraft() int {
	q.draftMu.Lock()
	if !q.draftActive && q.draftText == "" {
		q.draftLines = 0
		q.draftMu.Unlock()
		return 0
	}
	count := q.draftLines
	if count <= 0 && strings.TrimSpace(q.draftText) != "" {
		count = 1
	}
	q.draftText = ""
	q.draftLines = 0
	q.draftActive = false
	fn := q.draftNotify
	q.draftMu.Unlock()
	if fn != nil {
		fn(false, 0, "")
	}
	return count
}

func (q *chatInputQueue) discardReadySubmission() int {
	q.draftMu.Lock()
	if strings.TrimSpace(q.readyText) == "" {
		q.readyText = ""
		q.draftMu.Unlock()
		return 0
	}
	q.readyText = ""
	q.draftMu.Unlock()
	return 1
}

func (q *chatInputQueue) draftCount() int {
	if q == nil {
		return 0
	}
	q.draftMu.RLock()
	defer q.draftMu.RUnlock()
	if !q.draftActive || strings.TrimSpace(q.draftText) == "" {
		return 0
	}
	if q.draftLines > 0 {
		return q.draftLines
	}
	return 1
}

func (q *chatInputQueue) hasDraft() bool {
	return q.draftCount() > 0
}

func (q *chatInputQueue) hasReadySubmission() bool {
	if q == nil {
		return false
	}
	q.draftMu.RLock()
	defer q.draftMu.RUnlock()
	return strings.TrimSpace(q.readyText) != ""
}

func (q *chatInputQueue) hasReadableInput() bool {
	if q == nil {
		return false
	}
	return q.pendingCount() > 0 || q.hasReadySubmission()
}

func (q *chatInputQueue) queuedPreviewLines(limit int) []string {
	if q == nil {
		return nil
	}
	if limit <= 0 {
		limit = 5
	}
	out := make([]string, 0, limit+1)
	q.draftMu.RLock()
	readyText := q.readyText
	q.draftMu.RUnlock()
	if strings.TrimSpace(readyText) != "" {
		out = append(out, normalizeQueuedInputLine(readyText))
	}
	q.queuedMu.Lock()
	takeLimit := limit - len(out)
	if takeLimit < 0 {
		takeLimit = 0
	}
	taken := 0
	for _, item := range q.queuedPreview {
		if taken >= takeLimit {
			break
		}
		if text := normalizeQueuedInputLine(item.Text); strings.TrimSpace(text) != "" {
			out = append(out, text)
			taken++
		}
	}
	remaining := len(q.queuedPreview) - taken
	q.queuedMu.Unlock()
	if remaining > 0 {
		out = append(out, fmt.Sprintf("... %d more", remaining))
	}
	return out
}

func (q *chatInputQueue) readAvailableLine() (string, bool) {
	if q == nil {
		return "", false
	}
	if text, ok := q.takeReadySubmission(); ok {
		return text, true
	}
	if item, ok := q.takeQueuedFront(); ok {
		return item.Text, true
	}
	q.ensureChannels()
	select {
	case item := <-q.lines:
		q.noteQueuedLineRead()
		return item.Text, true
	default:
		return "", false
	}
}

func (q *chatInputQueue) takeQueuedFront() (chatQueuedInput, bool) {
	if q == nil {
		return chatQueuedInput{}, false
	}
	q.queuedMu.Lock()
	defer q.queuedMu.Unlock()
	if len(q.queuedFront) == 0 {
		return chatQueuedInput{}, false
	}
	item := q.queuedFront[0]
	copy(q.queuedFront, q.queuedFront[1:])
	q.queuedFront = q.queuedFront[:len(q.queuedFront)-1]
	q.dropQueuedPreviewLocked()
	return item, true
}

// takeLiveUserInputItems removes submitted, non-command prompts for
// /queue steer. Slash and shell commands stay in the normal queue so a command
// can never be accidentally sent to the model as user content. The operation
// is lossless: items that are not eligible for steering are put back at the
// front in their original order.
func (q *chatInputQueue) takeLiveUserInputItems() []chatQueuedInput {
	if q == nil {
		return nil
	}
	q.ensureChannels()
	q.routeMu.Lock()
	defer q.routeMu.Unlock()
	q.draftMu.RLock()
	readyIsCommand := isSubmissionCommand(strings.TrimSpace(normalizeQueuedInputLine(q.readyText)))
	q.draftMu.RUnlock()
	if readyIsCommand {
		return nil
	}
	items := make([]chatQueuedInput, 0, q.pendingCount())
	if ready, ok := q.takeReadyLiveUserInput(); ok {
		items = append(items, ready)
	}
	for {
		if item, ok := q.takeQueuedFront(); ok {
			items = append(items, item)
			continue
		}
		select {
		case item := <-q.lines:
			q.noteQueuedLineRead()
			items = append(items, item)
		default:
			goto drained
		}
	}

drained:
	live := make([]chatQueuedInput, 0, len(items))
	deferred := make([]chatQueuedInput, 0)
	encounteredCommand := false
	for _, item := range items {
		text := strings.TrimSpace(normalizeQueuedInputLine(item.Text))
		if text == "" {
			continue
		}
		if encounteredCommand || isSubmissionCommand(text) {
			encounteredCommand = true
			deferred = append(deferred, item)
			continue
		}
		item.Text = text
		live = append(live, item)
	}
	if len(deferred) > 0 {
		q.requeueFrontItemsLocked(deferred)
	}
	return live
}

func (q *chatInputQueue) takeReadyLiveUserInput() (chatQueuedInput, bool) {
	if q == nil {
		return chatQueuedInput{}, false
	}
	q.draftMu.Lock()
	defer q.draftMu.Unlock()
	text := strings.TrimSpace(normalizeQueuedInputLine(q.readyText))
	if text == "" || isSubmissionCommand(text) {
		return chatQueuedInput{}, false
	}
	q.readyText = ""
	return chatQueuedInput{
		Text:       text,
		Source:     chatInputSourceStdin,
		EnqueuedAt: time.Now().UTC(),
	}, true
}

func (q *chatInputQueue) requeueFrontItems(items []chatQueuedInput) {
	if q == nil || len(items) == 0 {
		return
	}
	q.ensureChannels()
	q.routeMu.Lock()
	defer q.routeMu.Unlock()
	q.requeueFrontItemsLocked(items)
}

func (q *chatInputQueue) requeueFrontItemsLocked(items []chatQueuedInput) {
	if q == nil || len(items) == 0 {
		return
	}
	q.queuedMu.Lock()
	front := make([]chatQueuedInput, 0, len(items)+len(q.queuedFront))
	front = append(front, items...)
	front = append(front, q.queuedFront...)
	q.queuedFront = front
	preview := make([]chatQueuedInput, 0, len(items)+len(q.queuedPreview))
	preview = append(preview, items...)
	preview = append(preview, q.queuedPreview...)
	q.queuedPreview = preview
	q.queuedMu.Unlock()
}

func (q *chatInputQueue) noteQueuedLineRead() {
	if q == nil {
		return
	}
	q.queuedMu.Lock()
	q.dropQueuedPreviewLocked()
	q.queuedMu.Unlock()
}

func (q *chatInputQueue) dropQueuedPreviewLocked() {
	if len(q.queuedPreview) == 0 {
		return
	}
	copy(q.queuedPreview, q.queuedPreview[1:])
	q.queuedPreview = q.queuedPreview[:len(q.queuedPreview)-1]
}

func (q *chatInputQueue) setDraftNotifier(fn func(active bool, lines int, text string)) {
	if q == nil {
		return
	}
	q.draftMu.Lock()
	q.draftNotify = fn
	q.draftMu.Unlock()
}

// setCommandGate 是旧布尔门的兼容包装：true→deferred（可排队），false→reject。
// 生产接线已迁移到 setCommandPolicyResolver（P1-3），保留本函数使既有测试与
// 外部调用点零改动（P1-7 退出条件）。
func (q *chatInputQueue) setCommandGate(fn func(string) bool) {
	if fn == nil {
		q.setCommandPolicyResolver(nil)
		return
	}
	q.setCommandPolicyResolver(func(text string) chatBusyCommandPolicy {
		if fn(text) {
			return chatBusyPolicyDeferred
		}
		return chatBusyPolicyReject
	})
}

// setCommandPolicyResolver 安装忙时命令策略解析器（方案 §5 P1-3）。
func (q *chatInputQueue) setCommandPolicyResolver(fn func(string) chatBusyCommandPolicy) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.commandPolicy = fn
	q.mu.Unlock()
}

// setBusyCommandExecutor 注册 I/S 档消费方（P1-5 执行器 / P2-4 副屏）。
// 返回 true 表示该行已被消费方占有。
func (q *chatInputQueue) setBusyCommandExecutor(fn func(chatQueuedInput) bool) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.busyCommandExecutor = fn
	q.mu.Unlock()
}

// consumeBusyCommand 把一条已判定为 I/S 档的输入交给已注册消费方（P1-5 执行器 /
// P2-4 副屏）。返回 false 表示未占有（执行器缺失或降级），调用方必须回退入队。
func (q *chatInputQueue) consumeBusyCommand(item chatQueuedInput) bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	executor := q.busyCommandExecutor
	q.mu.RUnlock()
	if executor == nil {
		return false
	}
	return executor(item)
}

func (q *chatInputQueue) setRouteFeedback(fn func(string, chatInputRouteResult)) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.routeFeedback = fn
	q.mu.Unlock()
}

func (q *chatInputQueue) notifyRouteFeedback(text string, result chatInputRouteResult) {
	if q == nil {
		return
	}
	q.mu.RLock()
	feedback := q.routeFeedback
	q.mu.RUnlock()
	if feedback != nil {
		feedback(text, result)
	}
}

func (q *chatInputQueue) rejectCommandInput(text string) bool {
	if q == nil || !isSlashCommandInput(text) {
		return false
	}
	q.mu.RLock()
	resolver := q.commandPolicy
	q.mu.RUnlock()
	if resolver == nil {
		return false
	}
	return resolver(text) == chatBusyPolicyReject
}

func (q *chatInputQueue) shouldStageBufferedInput(text string, bufferedInput bool) bool {
	if q == nil {
		return false
	}
	if len(normalizeInputLines(text)) > 1 {
		return true
	}
	if bufferedInput && shouldDiscardPendingInput() {
		return true
	}
	if pending, err := pendingConsoleLineInput(); err == nil && pending {
		return true
	}
	if pending, err := pendingConsoleTextInput(); err == nil && pending {
		return true
	}
	return false
}

func normalizeBatchText(text string) string {
	return ui.NormalizePastedText(text)
}

func normalizeInputLines(text string) []string {
	text = normalizeBatchText(text)
	if text == "" {
		return nil
	}
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return []string{""}
	}
	return strings.Split(text, "\n")
}

func countInputLines(text string) int {
	lines := normalizeInputLines(text)
	if len(lines) == 0 {
		return 0
	}
	return len(lines)
}

func isSubmissionCommand(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "/") || strings.HasPrefix(text, "!")
}

func (q *chatInputQueue) handlePumpError(err error) {
	if q == nil || err == nil {
		return
	}
	q.setTerminalError(err)
	if !errors.Is(err, io.EOF) {
		time.Sleep(50 * time.Millisecond)
	}
}

func (q *chatInputQueue) readLine(ctx context.Context) (string, error) {
	if q == nil {
		return "", io.EOF
	}
	q.startPump()
	for {
		if text, ok := q.takeReadySubmission(); ok {
			return text, nil
		}
		if item, ok := q.takeQueuedFront(); ok {
			return item.Text, nil
		}
		select {
		case item := <-q.lines:
			q.noteQueuedLineRead()
			return item.Text, nil
		default:
		}
		if terminalErr := q.terminalError(); terminalErr != nil {
			return "", terminalErr
		}
		select {
		case item := <-q.lines:
			q.noteQueuedLineRead()
			return item.Text, nil
		case err := <-q.errs:
			select {
			case item := <-q.lines:
				q.noteQueuedLineRead()
				return item.Text, nil
			default:
			}
			return "", err
		case <-q.readySignal:
			continue
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (q *chatInputQueue) readPriorityLine(ctx context.Context) (string, error) {
	return q.readPriorityLineWithPrompt(ctx, "")
}

// readPriorityLineWithPrompt 等待一行优先级输入，并在等待期间可被外部信号
// （同一审批/问题由其它入口解决）中断。调用方负责在哨兵错误上重试/跳过。
func (q *chatInputQueue) readPriorityLineWithPrompt(ctx context.Context, prompt string) (string, error) {
	item, err := q.readPriorityItemWithPrompt(ctx, prompt)
	if err != nil {
		return "", err
	}
	return item.Text, nil
}

// readPriorityItemWithPrompt 与 readPriorityLineWithPrompt 同语义，但把整条
// chatQueuedInput（含 Source）交回调用方：终端 stdin 与 Web/外部注入共用同一
// 条优先级队列，只有来源能区分「终端前的人」与「被转发的调用方」——bypass
// 确认门（§13 F3）依赖它。
func (q *chatInputQueue) readPriorityItemWithPrompt(ctx context.Context, prompt string) (chatQueuedInput, error) {
	if q == nil {
		return chatQueuedInput{}, io.EOF
	}
	revision := q.setPriorityCapture(true, prompt)
	if revision.reply == nil {
		// Another prompt already owns stdin. Do not release its row.
		return chatQueuedInput{}, errChatInteractivePromptCancelled
	}
	defer q.setPriorityCapture(false, "")
	if !revision.external {
		q.startPump()
	}
	for {
		select {
		case <-revision.resolved:
			return chatQueuedInput{}, errChatInteractivePromptResolvedElsewhere
		default:
		}
		select {
		case reply := <-revision.reply:
			return reply.item, reply.err
		default:
		}
		if terminalErr := q.terminalError(); terminalErr != nil {
			return chatQueuedInput{}, terminalErr
		}
		select {
		case reply := <-revision.reply:
			return reply.item, reply.err
		case <-revision.resolved:
			return chatQueuedInput{}, errChatInteractivePromptResolvedElsewhere
		case err := <-q.errs:
			select {
			case reply := <-revision.reply:
				return reply.item, reply.err
			case <-revision.resolved:
				return chatQueuedInput{}, errChatInteractivePromptResolvedElsewhere
			default:
			}
			return chatQueuedInput{}, err
		case <-q.readySignal:
			continue
		case <-ctx.Done():
			return chatQueuedInput{}, ctx.Err()
		}
	}
}

func (q *chatInputQueue) pendingCount() int {
	if q == nil {
		return 0
	}
	q.ensureChannels()
	// 这里只统计已经进入队列、等待消费的输入。
	// draft 只表示“暂存中、等待用户确认”，不能影响 prompt / drain 判断。
	q.queuedMu.Lock()
	front := len(q.queuedFront)
	q.queuedMu.Unlock()
	return front + len(q.lines)
}

func (q *chatInputQueue) queuedSubmissionCount() int {
	if q == nil {
		return 0
	}
	count := q.pendingCount()
	if q.hasReadySubmission() {
		count++
	}
	return count
}

func (q *chatInputQueue) discardPending() int {
	if q == nil {
		return 0
	}
	q.ensureChannels()
	q.routeMu.Lock()
	q.queuedMu.Lock()
	discarded := len(q.queuedFront)
	q.queuedFront = nil
	for {
		select {
		case <-q.lines:
			discarded++
		default:
			q.queuedPreview = nil
			q.queuedMu.Unlock()
			q.routeMu.Unlock()
			return discarded + q.discardDraft() + q.discardReadySubmission()
		}
	}
}

func (q *chatInputQueue) suspendPendingInput() *chatPendingInputSuspension {
	suspension := &chatPendingInputSuspension{queue: q}
	if q == nil {
		return suspension
	}
	q.ensureChannels()

	q.routeMu.Lock()
	q.queuedMu.Lock()
	suspension.queued = append(suspension.queued, q.queuedFront...)
	q.queuedFront = nil
	for {
		select {
		case item := <-q.lines:
			suspension.queued = append(suspension.queued, item)
		default:
			q.queuedPreview = nil
			q.queuedMu.Unlock()
			goto queuedCaptured
		}
	}

queuedCaptured:
	q.draftMu.Lock()
	suspension.readyText = q.readyText
	suspension.draftText = q.draftText
	suspension.draftLines = q.draftLines
	suspension.draftActive = q.draftActive
	q.readyText = ""
	q.draftText = ""
	q.draftLines = 0
	q.draftActive = false
	draftNotify := q.draftNotify
	q.draftMu.Unlock()
	q.routeMu.Unlock()

	suspension.count = len(suspension.queued)
	if strings.TrimSpace(suspension.readyText) != "" {
		suspension.count++
	}
	if suspension.draftActive && strings.TrimSpace(suspension.draftText) != "" {
		suspension.count++
	}
	if draftNotify != nil && suspension.draftActive {
		draftNotify(false, 0, "")
	}
	return suspension
}

func newChatInputReadLifecycle(session *ChatSession) chatInputReadLifecycle {
	return chatInputReadLifecycle{
		session:      session,
		consoleOwned: session != nil && session.InputQueue.consoleInputCaptureActive(),
	}
}

func (l chatInputReadLifecycle) beginReadyRead() {
	if l.session != nil {
		l.session.lastInteractiveInputQueued = false
	}
}

func (l chatInputReadLifecycle) finishQueuedReadyRead(line string, err error) {
	if l.session == nil {
		return
	}
	if err == nil {
		recordChatPromptHistory(l.session, line)
		return
	}
	l.resetPromptState()
}

func (l chatInputReadLifecycle) finishQueuedPriorityRead(err error) {
	// Use ownership at read start. On EOF the busy editor can restore
	// the draft and release stdin before this waiter gets scheduled.
	if err == nil || l.consoleOwned {
		return
	}
	l.resetPromptState()
}

func (l chatInputReadLifecycle) markReadyLineQueued(line string) {
	if l.session == nil {
		return
	}
	l.session.lastInteractiveInputQueued = true
	recordChatPromptHistory(l.session, line)
}

func (l chatInputReadLifecycle) finishMainRead(readErr error) {
	if l.session == nil || l.session.Interaction == nil {
		return
	}
	if errors.Is(readErr, ui.ErrInteractiveInputTranscriptRequested) {
		// Ctrl+T temporarily transfers physical screen ownership to the pager;
		// the composer draft remains authoritative and must survive the return.
		return
	}
	if readErr != nil {
		l.session.lastInteractiveInputQueued = false
		// An aborted read (Ctrl+C / stdin failure) cancels the draft too.
		l.session.Interaction.DiscardPrompt()
		return
	}
	if l.session.lastInteractiveInputQueued {
		l.session.lastInteractiveInputQueued = false
		l.session.Interaction.RefreshStatus("")
		return
	}
	l.resetPromptState()
}

func (l chatInputReadLifecycle) resetPromptState() {
	if l.session != nil && l.session.Interaction != nil {
		l.session.Interaction.ResetPromptState()
	}
}

func chatInteractiveReadLine(session *ChatSession, ctx context.Context) (string, error) {
	lifecycle := newChatInputReadLifecycle(session)
	lifecycle.beginReadyRead()
	// 挂起期暂存的 deferred 档命令：会话 Ready 后优先取出执行（见
	// deferBusySlashCommandFromMainLoop）。非 Ready 时 takeDeferredSlashCommand
	// 不消费，避免自旋重取。
	if line, ok := takeDeferredSlashCommand(session); ok {
		lifecycle.markReadyLineQueued(line)
		return line, nil
	}
	if session != nil && session.InputQueue != nil {
		if line, ok := session.InputQueue.readAvailableLine(); ok {
			lifecycle.markReadyLineQueued(line)
			return line, nil
		}
	}
	// 创建可被 Web 输入唤醒的读取上下文（覆盖 composer / pipe editor / buffered reader）。
	readCtx, readCancel := session.newComposerReadContext()
	if readCancel != nil {
		defer readCancel()
	}
	if shouldUseInteractiveLineEditor(session) {
		return newChatComposerController(session).ReadLine()
	}
	if session != nil && session.InputQueue != nil {
		line, err := session.InputQueue.readLine(readCtx)
		lifecycle.finishQueuedReadyRead(line, normalizeChatComposerReadError(session, err))
		return line, normalizeChatComposerReadError(session, err)
	}
	reader := chatSessionInputReader(session)
	if line, ok, err := readConfiguredChatConsoleLine(readCtx); ok || err != nil {
		return line, normalizeChatComposerReadError(session, err)
	}
	if pipeConsoleLineEditorSupported() {
		line, ok, err := readPipeInteractiveLineFn(readCtx, session, chatInteractiveInputPromptText(session))
		if ok || err != nil {
			return line, normalizeChatComposerReadError(session, err)
		}
	}
	line, err := reader.ReadString('\n')
	if line != "" {
		return line, nil
	}
	return "", err
}

func recordChatPromptHistory(session *ChatSession, input string) {
	if session == nil || session.InputBox == nil {
		return
	}
	session.InputBox.AddToHistory(normalizeQueuedInputLine(input))
}

func finishChatInteractiveReadPromptState(session *ChatSession, readErr error) {
	newChatInputReadLifecycle(session).finishMainRead(readErr)
}

func shouldUseInteractiveLineEditor(session *ChatSession) bool {
	// AICLI_CHAT_INPUT_LINE_MODE=1（ConPTY E2E helper 缝）：伪控制台下
	// IsInteractiveTerminal() 为真，但 win32-input-mode（?9001）下 composer
	// 逐键编辑器经 conhost 编码读按键，注入的原始字符永远无法成行——强制
	// 回落到行队列。生产不设置该变量，行为不变（2026-10-11）。
	if os.Getenv("AICLI_CHAT_INPUT_LINE_MODE") == "1" {
		return false
	}
	if session == nil || session.InputBox == nil {
		return false
	}
	return chatIsInteractiveTerminal()
}

func shouldEnableSlashCompletion(session *ChatSession) bool {
	if !chatSessionSurfaceUsable(session) {
		return false
	}
	return chatInputCommandAllowed(session, "/")
}

func isSlashCommandInput(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "/")
}

func chatInputCommandAllowed(session *ChatSession, text string) bool {
	if !isSlashCommandInput(text) {
		return true
	}
	if session == nil || session.Interaction == nil {
		return true
	}
	return session.Interaction.IsReady()
}

// chatInputCommandQueuable decides whether a slash command may be parked in
// the busy input queue while the agent is not Ready. Codex-style slash
// follow-ups are queued and dispatched only after the current turn reaches
// Ready; destructive or exit commands stay rejected so their effect cannot be
// deferred silently.
func chatInputCommandQueuable(session *ChatSession, text string) bool {
	if !isSlashCommandInput(text) {
		return true
	}
	if session != nil && session.Interaction != nil && session.Interaction.IsReady() {
		return true
	}
	return chatSlashCommandQueueSafe(text)
}

// chatSlashCommandQueueSafe reports whether a slash command may be parked in
// the busy input queue while the agent is not Ready. The allowlist is limited
// to finite, read-only diagnostics that are safe to defer until the current
// turn reaches Ready:
//   - status/session/history/help/model: pure read-only inspection;
//   - debug 的只读诊断子命令（display/status/routing，及裸 /debug 状态页）:
//     /debug display 是定位"统一渲染器不更新"等运行中问题的主要观测手段，
//     若在 Agent 忙碌时被直接拒绝（而非排队），用户会看到命令没有任何输出、
//     界面毫无变化——正是实测现象。排队执行既保持"不在忙时改变状态"的
//     安全边界，又保证诊断信息最终可见。
//
// State-changing or destructive commands (debug on/off/export, clear, exit,
// quit, ...) stay rejected so their effect cannot be deferred silently.
func chatSlashCommandQueueSafe(text string) bool {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return false
	}
	name := strings.ToLower(strings.TrimPrefix(fields[0], "/"))
	switch name {
	case "queue":
		return len(fields) < 2 || !strings.EqualFold(fields[1], "clear")
	case "provider", "model", "help", "?", "status", "session", "history", "h":
		return true
	case "todos":
		// v1.3 §3.8 / 附录 F.7：目标是运行时只读任务面板（screen，无副屏降级
		// inline）。统一 runtimeCommandHost 落地前先纳入排队白名单，保证忙时
		// 输入不丢、回合结束后立即可查看（fail-safe，与 INV-6 一致）。
		return true
	case "debug":
		// 只读诊断可排队；on/off/export 变更状态或写文件，忙时拒绝。
		return chatDebugSubcommandQueueSafe(fields[1:])
	case "routing":
		// 会话级路由（方案 §5.2）：show/doctor 是只读投影可排队；写入类
		// 子命令忙时拒绝，避免与进行中 turn 的路由快照交错（§4.5）。
		return chatRoutingSubcommandQueueSafe(fields[1:])
	default:
		return false
	}
}

// chatDebugSubcommandQueueSafe reports whether a /debug subcommand is read-only
// (safe to defer until Ready). Bare /debug prints the mode status page.
func chatDebugSubcommandQueueSafe(args []string) bool {
	if len(args) == 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "display", "show", "info", "status", "state", "routing", "route", "routes":
		return true
	default:
		// on/off/export 及未知参数：状态变更或需立即反馈，忙时拒绝。
		return false
	}
}

func chatInteractiveReadPriorityLine(session *ChatSession, ctx context.Context) (string, error) {
	return chatInteractiveReadTransientLine(session, ctx)
}

func shouldRoutePriorityPromptThroughQueue(session *ChatSession) bool {
	if session == nil || session.InputQueue == nil {
		return false
	}
	if shouldUseInteractiveLineEditor(session) && !session.InputQueue.hasExternalInputCaptureActive() {
		return false
	}
	return true
}

func chatInteractiveReadTransientLine(session *ChatSession, ctx context.Context) (string, error) {
	if shouldRoutePriorityPromptThroughQueue(session) {
		lifecycle := newChatInputReadLifecycle(session)
		line, err := session.InputQueue.readPriorityLine(ctx)
		lifecycle.finishQueuedPriorityRead(err)
		return line, err
	}
	if session != nil && session.InputBox != nil {
		return newChatTransientLineComposer(session).ReadLine()
	}
	line, err := readChatSessionLine(ctx, chatSessionInputReader(session))
	if err != nil {
		return "", err
	}
	return line, nil
}

func chatInteractiveReadPriorityLineWithPrompt(session *ChatSession, ctx context.Context, prompt string) (string, error) {
	item, err := chatInteractiveReadPriorityItemWithPrompt(session, ctx, prompt)
	if err != nil {
		return "", err
	}
	return item.Text, nil
}

// chatInteractiveReadPriorityItemWithPrompt 与 PriorityLineWithPrompt 同语义，
// 但把来源一并交回：队列路径保留 chatQueuedInput.Source，控制台/编辑器的直读
// 路径天然是本机终端，标为 stdin。
func chatInteractiveReadPriorityItemWithPrompt(session *ChatSession, ctx context.Context, prompt string) (chatQueuedInput, error) {
	if shouldRoutePriorityPromptThroughQueue(session) {
		lifecycle := newChatInputReadLifecycle(session)
		item, err := session.InputQueue.readPriorityItemWithPrompt(ctx, prompt)
		lifecycle.finishQueuedPriorityRead(err)
		return item, err
	}
	local := func(line string, err error) (chatQueuedInput, error) {
		return chatQueuedInput{Text: line, Source: chatInputSourceStdin}, err
	}
	if session != nil && session.InputBox != nil {
		line, err := newChatModalComposerPrompt(session, prompt).ReadLine()
		return local(line, err)
	}
	line, err := chatInteractiveReadTransientLine(session, ctx)
	return local(line, err)
}

// chatSignalPriorityResolvedElsewhere 通知 console 端的优先级读取（如提问/审批等待）
// 答案已被其它入口（如 web client）解决，使其通过哨兵错误跳过本次提示。
func chatSignalPriorityResolvedElsewhere(session *ChatSession, kind, id string) {
	if session == nil || session.InputQueue == nil {
		return
	}
	session.InputQueue.signalPriorityReadResolvedElsewhere(kind, id)
}

func chatInteractiveReadPrioritySecretWithPrompt(session *ChatSession, ctx context.Context, prompt string) (string, error) {
	restoreInputMode := pushChatComposerInputMode(session, chatInputModeSecret)
	defer restoreInputMode()
	var suspension *chatPendingInputSuspension
	var notice string
	if session != nil && session.InputQueue != nil {
		suspension = session.InputQueue.suspendPendingInput()
		if count := suspension.Count(); count > 0 {
			notice = fmt.Sprintf("[input] 检测到 %d 条待处理输入；已在密钥输入期间临时挂起，结束后将按原顺序恢复。", count)
		}
	} else {
		notice = discardPendingInteractiveInputForPriorityPrompt(session, "密钥输入")
	}
	if suspension != nil {
		defer suspension.Restore()
	}
	if notice != "" {
		printfDirectInteractiveOutput(session, "%s\n", notice)
	}
	readPrompt := prompt
	renderedOnSurface := showRuntimeComposerPrompt(session, prompt)
	if renderedOnSurface {
		readPrompt = ""
		defer clearRuntimeComposerPrompt(session)
	}
	if shouldRoutePriorityPromptThroughQueue(session) {
		lifecycle := newChatInputReadLifecycle(session)
		line, err := session.InputQueue.readPriorityLineWithPrompt(ctx, readPrompt)
		lifecycle.finishQueuedPriorityRead(err)
		return line, err
	}
	if session != nil && session.InputBox != nil {
		return newChatSecretComposerPrompt(session, readPrompt).ReadLine()
	}
	if chatIsInteractiveTerminal() {
		return ui.NewInputBox(nil).ReadTransientSecretPromptWithHooks(readPrompt, ui.LineEditorHooks{RequireExplicitSubmit: true})
	}
	return chatInteractiveReadTransientLine(session, ctx)
}

func chatInputQueueHasQueuedLines(session *ChatSession) bool {
	if session == nil || session.InputQueue == nil {
		return false
	}
	return session.InputQueue.pendingCount() > 0
}

func lenQueuedInteractiveInput(session *ChatSession) int {
	if session == nil || session.InputQueue == nil {
		return 0
	}
	return session.InputQueue.queuedSubmissionCount()
}

func queuedInteractiveInputState(session *ChatSession) (int, bool) {
	if session == nil {
		return 0, false
	}
	return lenQueuedInteractiveInput(session), session.queuedInputDrainActive()
}

func discardQueuedInteractiveLines(session *ChatSession) int {
	if session == nil || session.InputQueue == nil {
		return 0
	}
	return session.InputQueue.discardPending()
}

func normalizeQueuedInputLine(line string) string {
	return strings.TrimRight(line, "\r\n")
}

func (q *chatInputQueue) takeReadySubmission() (string, bool) {
	q.draftMu.Lock()
	if strings.TrimSpace(q.readyText) == "" {
		q.readyText = ""
		q.draftMu.Unlock()
		return "", false
	}
	text := q.readyText
	q.readyText = ""
	q.draftMu.Unlock()
	return text, true
}

func (q *chatInputQueue) signalReadySubmission() {
	if q == nil {
		return
	}
	q.ensureChannels()
	select {
	case q.readySignal <- struct{}{}:
	default:
	}
}

func (q *chatInputQueue) ensureChannels() {
	if q.lines == nil {
		q.lines = make(chan chatQueuedInput, 32)
	}
	if q.errs == nil {
		q.errs = make(chan error, 1)
	}
	if q.readySignal == nil {
		q.readySignal = make(chan struct{}, 1)
	}
}

// Register before checking actor state: a web answer between that check and
// the first console read must wake this request, not a later question.
func (q *chatInputQueue) watchPriorityRequest(kind, id string) func() {
	if q == nil || strings.TrimSpace(id) == "" {
		return func() {}
	}
	request := chatPriorityRequest{kind: kind, id: strings.TrimSpace(id), resolved: make(chan struct{}, 1)}
	q.mu.Lock()
	q.priorityRequest = request
	q.mu.Unlock()
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.priorityRequest == request {
			q.priorityRequest = chatPriorityRequest{}
		}
	}
}

func (q *chatInputQueue) signalPriorityReadResolvedElsewhere(kind, id string) {
	if q == nil {
		return
	}
	q.mu.RLock()
	request := q.priorityRequest
	q.mu.RUnlock()
	if request.kind != kind || request.id != strings.TrimSpace(id) {
		return
	}
	select {
	case request.resolved <- struct{}{}:
	default:
	}
}

func (q *chatInputQueue) signalReadError(err error) {
	if q == nil || err == nil {
		return
	}
	q.ensureChannels()
	select {
	case q.errs <- err:
	default:
	}
}

func (q *chatInputQueue) setTerminalError(err error) {
	if q == nil || err == nil {
		return
	}
	q.terminalMu.Lock()
	if q.terminalErr == nil {
		q.terminalErr = err
	}
	q.terminalMu.Unlock()
	q.signalReadySubmission()
}

func (q *chatInputQueue) terminalError() error {
	if q == nil {
		return io.EOF
	}
	q.terminalMu.RLock()
	defer q.terminalMu.RUnlock()
	return q.terminalErr
}

func (q *chatInputQueue) setPriorityCapture(active bool, prompt string) chatCaptureRevision {
	if q == nil {
		return chatCaptureRevision{}
	}
	q.ensureChannels()
	prompt = strings.TrimRight(prompt, "\r\n")
	if !active {
		prompt = ""
	}
	q.routeMu.Lock()
	defer q.routeMu.Unlock()
	q.mu.Lock()
	defer q.mu.Unlock()
	if active && q.priorityMode {
		return chatCaptureRevision{}
	}
	if q.priorityMode != active || q.priorityPrompt != prompt {
		if q.priorityRevision.changed != nil {
			close(q.priorityRevision.changed)
		}
		q.priorityRevision = chatCaptureRevision{changed: make(chan struct{})}
		if active {
			q.priorityRevision.reply = make(chan chatPriorityReply, 1)
			q.priorityRevision.resolved = q.priorityRequest.resolved
			q.priorityRevision.external = q.externalCaptureActive || q.webCaptureActive
		}
		q.priorityMode, q.priorityPrompt = active, prompt
	}
	return q.priorityRevision
}

func (q *chatInputQueue) isPriorityMode() bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.priorityMode
}

func (q *chatInputQueue) capturePrompt(defaultPrompt string) (string, bool, chatCaptureRevision) {
	if q == nil {
		return defaultPrompt, false, chatCaptureRevision{}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.priorityRevision.changed == nil {
		q.priorityRevision.changed = make(chan struct{})
	}
	if q.priorityMode && strings.TrimSpace(q.priorityPrompt) != "" {
		return q.priorityPrompt, true, q.priorityRevision
	}
	// An unlabeled priority read still owns the answer channel. It must not
	// inherit the ordinary draft or its Ctrl+C / Ctrl+G shortcuts.
	return defaultPrompt, q.priorityMode, q.priorityRevision
}

// setExternalInputCaptureActive 标记 TUI busy queued-input capture 持有底部
// prompt 行。它不代表"控制台没有读者"：运行期提问/审批的答案正是由该 capture
// 绘制到 prompt 行并回流（见 readChatRuntimeMergedAnswer）。
func (q *chatInputQueue) setExternalInputCaptureActive(active bool) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.externalCaptureActive = active
}

// Release stdin and wake any outstanding console waiter atomically. A
// per-read failure must not sit in the main queue for the next prompt.
func (q *chatInputQueue) endConsoleInputCapture(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.externalCaptureActive = false
	if q.priorityMode {
		if err == nil {
			err = context.Canceled
		}
		q.priorityRevision.respond(chatQueuedInput{}, err)
	}
}

// setWebInputCaptureActive 标记输入面由外部 Web/远程客户端接管。与 busy
// capture 分开登记：Web 注入没有控制台读者，askQuestion/askApproval 不能在此
// 阻塞事件 worker（2026-09-24 停摆回归，见 chat_runtime_events.go 的
// externalInputCaptureOwnsInput）。
func (q *chatInputQueue) setWebInputCaptureActive(active bool) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.webCaptureActive = active
}

// webInputCaptureOwnsInput 报告输入面是否已被外部 Web/远程客户端接管。
// TUI 自身的 busy capture 故意不计入：它仍有控制台读者，面板必须照常弹出。
func (q *chatInputQueue) webInputCaptureOwnsInput() bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.webCaptureActive
}

// setPriorityAnswerMerged 标记当前优先提示（审批/提问）的输入由底部 prompt 行
// 呈现。运行期 stdin 由 busy capture 独占，读取方无法自己调用行编辑器，因此
// 只能通过该标记告诉 busy capture：本次优先提示不要使用 popup 输入行，而应把
// 输入并入底部 prompt 行。
func (q *chatInputQueue) setPriorityAnswerMerged(merged bool) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.priorityAnswerMerged = merged
}

// priorityAnswerMergedPrompt 报告当前优先提示是否要求把输入并入底部 prompt 行。
func (q *chatInputQueue) priorityAnswerMergedPrompt() bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.priorityMode && q.priorityAnswerMerged
}

// hasExternalInputCaptureActive 报告控制台主读取循环是否不再是 prompt 行的
// 读者（TUI busy capture 或 Web/远程客户端任一接管）。它用于"答案怎么读"
// （合并回答 / 队列回流），不用于"要不要弹面板"——后者只看
// webInputCaptureOwnsInput。
func (q *chatInputQueue) hasExternalInputCaptureActive() bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.externalCaptureActive || q.webCaptureActive
}

// consoleInputCaptureActive 报告 TUI busy queued-input capture 是否正在持有
// 控制台输入（externalCaptureActive）。与 hasExternalInputCaptureActive 的区别：
// 不包含 webCaptureActive —— 后者是"外部 Web/远程客户端接管输入面"的粘滞标记
// （首次 Web 注入即置真，直到下一次控制台前台回合释放，见
// beginConsoleForegroundInputCapture），既不消费 Esc，也不代表有在途回合。
// ESC 可用性与 /stop 的目标判定必须用它（2026-10-18 真机会话
// session_20261018233755_ZxzOaDFH：Web 注入过一行命令后，空闲 /stop 误报
// "已请求停止"并真的触发了中断）。
func (q *chatInputQueue) consoleInputCaptureActive() bool {
	if q == nil {
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.externalCaptureActive
}

func (q *chatInputQueue) routeLine(item chatQueuedInput) chatInputRouteResult {
	return q.routeLineWithCommandGate(item, false, nil)
}

// enqueueOrdinaryLine bypasses the priority-answer channel while preserving
// the FIFO position of a busy composer submission.
func (q *chatInputQueue) enqueueOrdinaryLine(item chatQueuedInput) {
	if q == nil {
		return
	}
	q.ensureChannels()
	q.routeMu.Lock()
	defer q.routeMu.Unlock()
	q.queuedMu.Lock()
	q.queuedPreview = append(q.queuedPreview, item)
	q.queuedMu.Unlock()
	q.lines <- item
}

func (q *chatInputQueue) routeLineWithCommandGate(item chatQueuedInput, enforceCommandGate bool, expected <-chan struct{}) chatInputRouteResult {
	if q == nil {
		return chatInputRouteResult{Disposition: chatInputRouteQueued}
	}
	q.ensureChannels()
	q.routeMu.Lock()
	defer q.routeMu.Unlock()
	q.mu.RLock()
	revision := q.priorityRevision
	resolver := q.commandPolicy
	executor := q.busyCommandExecutor
	q.mu.RUnlock()
	// Check and route under the same lock as setPriorityCapture. A prompt
	// can change after ReadLine returned but before Enter reaches this gate.
	if expected != nil && expected != revision.changed {
		return chatInputRouteResult{Disposition: chatInputRoutePromptChanged}
	}
	if revision.reply != nil {
		revision.respond(item, nil)
		return chatInputRouteResult{Disposition: chatInputRoutePriority}
	}
	if enforceCommandGate && isSlashCommandInput(item.Text) && resolver != nil {
		policy := resolver(item.Text)
		if policy == chatBusyPolicyImmediate || policy == chatBusyPolicyScreen {
			if executor == nil || !chatInputSourceIsLocalTerminal(item.Source) {
				// INV-8：web/远程/未知来源一律 deferred；消费方未注册
				//（P1-5/P2-4 未落地）同样回退排队，保证输入不丢。
				policy = chatBusyPolicyDeferred
			}
		}
		switch policy {
		case chatBusyPolicyImmediate:
			return chatInputRouteResult{Disposition: chatInputRouteImmediate}
		case chatBusyPolicyScreen:
			return chatInputRouteResult{Disposition: chatInputRouteScreen}
		case chatBusyPolicyDeferred:
			// 落入下方入队路径
		default:
			// reject / inherit（解析器契约外取值）：fail-closed
			return chatInputRouteResult{Disposition: chatInputRouteRejectedCommand}
		}
	}
	q.queuedMu.Lock()
	q.queuedPreview = append(q.queuedPreview, item)
	q.queuedMu.Unlock()
	q.lines <- item
	return chatInputRouteResult{Disposition: chatInputRouteQueued}
}
