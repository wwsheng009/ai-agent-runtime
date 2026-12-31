package commands

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
)

func TestChatComposerControllerBuildsCoreHooksWithoutCompletion(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("draft")

	composer := newChatComposerController(session)
	hooks := composer.hooks()

	if !hooks.SubmitOnSteer || hooks.SteerOnShortcut {
		t.Fatal("main composer must submit steer shortcuts as ordinary Enter")
	}
	if hooks.InitialText != "draft" || hooks.InitialCursor != len([]rune("draft")) {
		t.Fatalf("expected composer to seed draft snapshot, got text=%q cursor=%d", hooks.InitialText, hooks.InitialCursor)
	}
	if hooks.MaxVisibleRows != ui.ChatComposerMaxVisibleRows {
		t.Fatalf("expected bounded composer viewport, got %d", hooks.MaxVisibleRows)
	}
	if hooks.ResolveMaxVisibleRows == nil || hooks.ResolveMaxVisibleRows() != ui.ChatComposerMaxVisibleRows {
		t.Fatal("expected composer viewport budget to be resolved dynamically")
	}
	if hooks.OnChange == nil || hooks.OnBeforeTerminalWrite == nil || hooks.OnTerminalWrite == nil {
		t.Fatal("expected core editor hooks to be present")
	}
	if hooks.OnComplete == nil {
		t.Fatal("expected Tab plan-mode toggle hook to be present")
	}
	if hooks.OnNavigate != nil || hooks.OnSubmit != nil || hooks.OnCancelPopup != nil {
		t.Fatal("expected slash-only hooks to be absent without a fixed-bottom surface")
	}

	hooks.OnChange(ui.LineEditorSnapshot{Text: "next", Cursor: 4})
	snapshot := coord.PromptInputSnapshot()
	if snapshot.Text != "next" || snapshot.Cursor != 4 {
		t.Fatalf("expected composer change hook to update interaction prompt, got %#v", snapshot)
	}
}

func TestChatComposerControllerSuppressesSubmitEchoOnlyForFixedSurface(t *testing.T) {
	plainSession := &ChatSession{}
	plain := newChatComposerController(plainSession).hooks()
	if plain.SuppressSubmitEcho {
		t.Fatal("composer without an enabled fixed surface must keep normal submit echo")
	}

	surfaceSession := &ChatSession{}
	surface := ui.NewFixedBottomSurface(ui.NewTerminal())
	surface.EnableForTest(80, 24)
	surfaceSession.Surface = surface
	fixed := newChatComposerController(surfaceSession).hooks()
	if !fixed.SuppressSubmitEcho {
		t.Fatal("fixed-surface composer must suppress raw submit newline echo")
	}

	busy := (&chatBusyComposerCapture{session: surfaceSession}).hooks()
	if !busy.SuppressSubmitEcho {
		t.Fatal("fixed-surface busy composer must suppress raw submit newline echo")
	}
}

func TestChatComposerControllerTabTogglesPlanModeAndPreservesDraft(t *testing.T) {
	session := newPlanCommandSession("")
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	composer := &chatComposerController{
		session: session,
		prompt:  formatSessionUserPrompt(session),
	}
	hooks := composer.hooks()
	if hooks.OnComplete == nil {
		t.Fatal("expected Tab hook")
	}

	replacement, ok := hooks.OnComplete(ui.LineEditorSnapshot{Text: "draft", Cursor: len([]rune("draft"))})
	if !ok {
		t.Fatal("expected Tab to toggle plan mode")
	}
	if replacement.Text != "draft" || replacement.Cursor != len([]rune("draft")) {
		t.Fatalf("expected Tab toggle to preserve draft, got %#v", replacement)
	}
	if session.PermissionMode != "plan" || !chatPlanModeActive(session) {
		t.Fatalf("expected Tab to enter plan mode, permission=%q active=%t", session.PermissionMode, chatPlanModeActive(session))
	}

	replacement, ok = hooks.OnComplete(ui.LineEditorSnapshot{Text: "draft", Cursor: 2})
	if !ok {
		t.Fatal("expected second Tab to toggle plan mode off")
	}
	if replacement.Text != "draft" || replacement.Cursor != 2 {
		t.Fatalf("expected second Tab toggle to preserve cursor, got %#v", replacement)
	}
	if session.PermissionMode != "default" || chatPlanModeActive(session) {
		t.Fatalf("expected Tab to leave plan mode, permission=%q active=%t", session.PermissionMode, chatPlanModeActive(session))
	}
}

func TestChatComposerControllerTabKeepsSlashCompletionSemantics(t *testing.T) {
	session := newPlanCommandSession("")
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	composer := &chatComposerController{
		session:    session,
		prompt:     formatSessionUserPrompt(session),
		completion: newChatSlashCompletionController(session),
	}
	hooks := composer.hooks()

	replacement, ok := hooks.OnComplete(ui.LineEditorSnapshot{Text: "/m", Cursor: 2})
	if !ok || replacement.Text == "/m" {
		t.Fatalf("expected slash completion to keep owning Tab, replacement=%#v ok=%t", replacement, ok)
	}
	if chatPlanModeActive(session) {
		t.Fatal("slash completion Tab must not toggle plan mode")
	}

	replacement, ok = hooks.OnComplete(ui.LineEditorSnapshot{Text: "/unknown", Cursor: len([]rune("/unknown"))})
	if ok || replacement.Text != "" {
		t.Fatalf("expected unknown slash draft to leave Tab unconsumed, replacement=%#v ok=%t", replacement, ok)
	}
	if chatPlanModeActive(session) {
		t.Fatal("unknown slash Tab must not toggle plan mode")
	}
}

func TestFormatChatComposerEditorStatusIsConditionalAndTracksLogicalLine(t *testing.T) {
	if status := formatChatComposerEditorStatus(ui.LineEditorSnapshot{LogicalLine: 1, LogicalLines: 1, DisplayRows: 1}); status != "" {
		t.Fatalf("expected single-line composer status to stay hidden, got %q", status)
	}
	status := formatChatComposerEditorStatus(ui.LineEditorSnapshot{
		LogicalLine:  2,
		LogicalLines: 4,
		DisplayRows:  4,
	})
	if status != "多行 2/4" {
		t.Fatalf("unexpected multiline composer status %q", status)
	}
	status = formatChatComposerEditorStatus(ui.LineEditorSnapshot{
		LogicalLine:   1,
		LogicalLines:  1,
		DisplayRows:   12,
		ViewportStart: 6,
		ViewportRows:  ui.ChatComposerMaxVisibleRows,
	})
	if status != "自动换行 · 显示 12 行 · 视图 7-12/12" {
		t.Fatalf("unexpected wrapped composer status %q", status)
	}
}

func TestChatComposerControllerAddsSlashCompletionHooksWhenCompletionIsPresent(t *testing.T) {
	session := newSlashCompletionArgumentTestSession()
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	composer := &chatComposerController{
		session:    session,
		prompt:     formatSessionUserPrompt(session),
		completion: newChatSlashCompletionController(session),
	}

	hooks := composer.hooks()
	if hooks.OnComplete == nil || hooks.OnNavigate == nil || hooks.OnSubmit == nil || hooks.OnCancelPopup == nil {
		t.Fatal("expected slash completion hooks to be installed")
	}

	replacement, ok := hooks.OnComplete(ui.LineEditorSnapshot{Text: "/sh", Cursor: 3})
	if !ok {
		t.Fatal("expected slash completion to replace /sh")
	}
	if replacement.Text != "/shell " || replacement.Cursor != len([]rune("/shell ")) {
		t.Fatalf("expected slash completion to choose /shell, got %#v", replacement)
	}

	replacement, ok = hooks.OnSubmit(ui.LineEditorSnapshot{Text: "/unknown", Cursor: len([]rune("/unknown"))})
	if ok {
		t.Fatalf("expected unknown command submission to remain unconsumed, got %#v", replacement)
	}

	// 空参数位（/model 后的空格）现在直接提交；未填值的赋值位仍由 Enter
	// 接受补全，避免 /model --model= 这类命令被半截提交。
	replacement, ok = hooks.OnSubmit(ui.LineEditorSnapshot{Text: "/model --model=", Cursor: len([]rune("/model --model="))})
	if !ok {
		t.Fatal("expected empty assignment value completion to be consumed")
	}
	if !strings.HasPrefix(replacement.Text, "/model --model=") {
		t.Fatalf("expected slash submission to keep the model assignment prefix, got %#v", replacement)
	}

	replacement, ok = hooks.OnSubmit(ui.LineEditorSnapshot{Text: "/model ", Cursor: len([]rune("/model "))})
	if ok {
		t.Fatalf("expected empty argument slot submission to execute /model, got %#v", replacement)
	}
}

func TestChatComposerControllerTracksSnapshotBeforeCompletionRender(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	completion := newChatSlashCompletionController(session)
	composer := &chatComposerController{
		session:    session,
		prompt:     formatSessionUserPrompt(session),
		completion: completion,
	}

	composer.onChange(ui.LineEditorSnapshot{Text: "/m", Cursor: 2, PasteActive: true})

	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "/m" || !snapshot.PasteActive {
		t.Fatalf("expected interaction snapshot to be updated before completion render, got %#v", snapshot)
	}
	if !completion.editorPasteActive {
		t.Fatal("expected completion controller to observe paste-active snapshot")
	}
	if !completion.isPopupBlockedLocked() {
		t.Fatal("expected completion popup to be blocked by tracked paste state")
	}
}

func TestNormalizeChatComposerReadErrorInterruptsAndResetsPrompt(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("draft")

	err := normalizeChatComposerReadError(session, ui.ErrInteractiveInputInterrupted)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected interrupted composer read to become EOF, got %v", err)
	}
	if !session.IsInterrupted() {
		t.Fatal("expected interrupted composer read to interrupt the session")
	}
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "" {
		t.Fatalf("expected interrupted composer read to reset prompt state, got %#v", snapshot)
	}
}

func TestNormalizeChatComposerReadErrorBacktrackDoesNotInterrupt(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("draft")

	err := normalizeChatComposerReadError(session, ui.ErrInteractiveInputBacktrackRequested)
	if !errors.Is(err, ui.ErrInteractiveInputBacktrackRequested) {
		t.Fatalf("expected backtrack error to pass through, got %v", err)
	}
	if session.IsInterrupted() {
		t.Fatal("did not expect backtrack Esc to interrupt the session")
	}
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "" {
		t.Fatalf("expected backtrack Esc to reset prompt state, got %#v", snapshot)
	}
}

func TestNormalizeChatComposerReadErrorTranscriptKeepsDraft(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("draft")

	err := normalizeChatComposerReadError(session, ui.ErrInteractiveInputTranscriptRequested)
	if !errors.Is(err, ui.ErrInteractiveInputTranscriptRequested) {
		t.Fatalf("expected transcript request to pass through, got %v", err)
	}
	if session.IsInterrupted() {
		t.Fatal("transcript pager must not interrupt the session")
	}
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "draft" {
		t.Fatalf("transcript pager must preserve the composer draft, got %#v", snapshot)
	}
}

func TestChatBusyComposerCaptureTracksAndClearsNonPriorityPrompt(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	capture := newChatBusyComposerCapture(session, "> ", false, false)
	hooks := capture.hooks()
	if !hooks.SteerOnShortcut || hooks.SubmitOnSteer {
		t.Fatal("ordinary busy composer must steer rather than submit to the queue")
	}
	if hooks.ResolveMaxVisibleRows == nil {
		t.Fatal("expected busy composer viewport budget to be resolved dynamically")
	}
	if hooks.OnTerminalWrite == nil {
		t.Fatal("expected busy composer to install the atomic terminal writer")
	}

	hooks.OnChange(ui.LineEditorSnapshot{Text: "queued while busy", Cursor: len([]rune("queued while busy"))})
	snapshot := coord.PromptInputSnapshot()
	if snapshot.Text != "queued while busy" {
		t.Fatalf("expected busy capture to track prompt text, got %#v", snapshot)
	}

	capture.ClearPrompt()
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "" {
		t.Fatalf("expected busy capture clear to reset prompt text, got %#v", snapshot)
	}

	if !hooks.OnCancel(ui.LineEditorSnapshot{}) || !capture.Cancelled() {
		t.Fatal("expected busy capture cancel hook to consume input and mark cancellation")
	}
}

func TestChatBusyComposerCaptureDoesNotSteerPriorityAnswer(t *testing.T) {
	for _, merged := range []bool{false, true} {
		capture := newChatBusyComposerCapture(&ChatSession{}, "> ", true, merged)
		if hooks := capture.hooks(); hooks.SteerOnShortcut || hooks.SubmitOnSteer {
			t.Fatalf("priority answer merged=%v must not steer or submit", merged)
		}
	}
}

func TestChatBusyComposerCaptureSeedsAndPreservesDraftAcrossRestarts(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("half typed follow-up")

	capture := newChatBusyComposerCapture(session, "> ", false, false)
	hooks := capture.hooks()
	if hooks.InitialText != "half typed follow-up" || hooks.InitialCursor != len([]rune("half typed follow-up")) {
		t.Fatalf("expected busy capture to seed the existing draft, got text=%q cursor=%d", hooks.InitialText, hooks.InitialCursor)
	}

	// A prompt switch (approval popup) or a finished turn only releases the
	// painted rows; the draft must survive for the next capture/composer.
	capture.PreserveDraft()
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "half typed follow-up" {
		t.Fatalf("expected preserved busy draft, got %#v", snapshot)
	}
	if next := newChatBusyComposerCapture(session, "> ", false, false).hooks(); next.InitialText != "half typed follow-up" {
		t.Fatalf("expected restarted busy capture to re-seed the draft, got %q", next.InitialText)
	}
}

func TestBusyDraftSurvivesTurnEndOutputAndFeedsNextComposer(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord

	// The user types a follow-up while the previous turn is still streaming.
	busyHooks := newChatBusyComposerCapture(session, "> ", false, false).hooks()
	busyHooks.OnChange(ui.LineEditorSnapshot{Text: "下一轮再说这件事", Cursor: 4})

	// Turn end: the streamed answer and the status refresh take over the prompt
	// rows, then the busy capture is stopped by the finished /llm response.
	beginDirectInteractiveOutput(session)
	refreshChatComposerContext(session)

	ready := newChatComposerController(session).hooks()
	if ready.InitialText != "下一轮再说这件事" || ready.InitialCursor != 4 {
		t.Fatalf("expected the finished turn to keep the composer draft, got text=%q cursor=%d", ready.InitialText, ready.InitialCursor)
	}
}

func TestChatBusyComposerCaptureDoesNotTrackPriorityPrompt(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("main draft")
	capture := newChatBusyComposerCapture(session, "approval> ", true, false)
	hooks := capture.hooks()

	hooks.OnChange(ui.LineEditorSnapshot{Text: "yes", Cursor: 3})
	capture.ClearPrompt()
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "main draft" {
		t.Fatalf("expected priority capture not to mutate main prompt, got %#v", snapshot)
	}
}

// 回归：运行期遇到审批/提问时，priority prompt 由 busy composer capture 独占
// stdin（底部 prompt 行已被 park）。它必须像 modal composer 一样把输入并进
// popup 输入行，否则固定 surface 从不重绘输入文本，用户敲键后屏幕上只剩每秒
// 刷新的状态时钟（「Waiting for approval」），表现就是审批提示下无法输入答案。
func TestChatBusyComposerCaptureFoldsPriorityInputIntoSurfacePopup(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	ui.SetTheme(ui.ThemeAuto)

	surface := ui.NewFixedBottomSurface(ui.NewTerminal())
	surface.EnableForTest(80, 24)
	surface.SetPhysicalWritesEnabled(false)

	session := &ChatSession{Surface: surface}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("main draft")

	lines := []string{
		"⚑ 需要授权执行 shell 命令",
		"tool=shell | reason=policy | risk=high",
	}
	readPrompt, cleanup, transient := showChatRuntimePriorityPrompt(session, lines, "批准执行？[y/N]: ")
	if !transient {
		t.Fatal("expected surface priority prompt to run in transient popup mode")
	}
	defer cleanup()
	if !session.priorityPopupHandle.Valid() {
		t.Fatal("expected surface priority prompt to retain its popup handle")
	}

	capture := newChatBusyComposerCapture(session, readPrompt, true, false)
	hooks := capture.hooks()
	hooks.OnChange(ui.LineEditorSnapshot{Text: "y", Cursor: 1})

	frameText := commandResultFrameText(surface)
	if !strings.Contains(frameText, readPrompt+"y") {
		t.Fatalf("expected popup input line %q to include typed text, frame:\n%s", readPrompt+"y", frameText)
	}

	// 继续输入：输入行继续增长并保留提示前缀。
	hooks.OnChange(ui.LineEditorSnapshot{Text: "yes, 仅这一次", Cursor: 12})
	frameText = commandResultFrameText(surface)
	if !strings.Contains(frameText, readPrompt+"yes, 仅这一次") {
		t.Fatalf("expected popup input line %q after second change, frame:\n%s", readPrompt+"yes, 仅这一次", frameText)
	}

	// 主 prompt 行已 park，priority capture 不得把审批答案写进用户原有草稿。
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "main draft" {
		t.Fatalf("expected priority capture not to mutate main prompt, got %#v", snapshot)
	}
}

func TestChatModalComposerPromptTracksAndClearsWhenSurfaceDisabled(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	prompt := newChatModalComposerPrompt(session, "select> ")
	hooks := prompt.hooks()

	prompt.initializePrompt()
	hooks.OnChange(ui.LineEditorSnapshot{Text: "choice", Cursor: 6})
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "choice" {
		t.Fatalf("expected modal prompt to track transient input, got %#v", snapshot)
	}
	prompt.clearPrompt()
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "" {
		t.Fatalf("expected modal prompt to clear transient input, got %#v", snapshot)
	}
}

func TestChatModalComposerPromptCancelReturnsPromptCancelled(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	prompt := newChatModalComposerPrompt(session, "select> ")
	hooks := prompt.hooks()

	if !hooks.OnCancel(ui.LineEditorSnapshot{}) {
		t.Fatal("expected modal cancel hook to consume cancellation")
	}
	err := prompt.normalizeReadError(nil)
	if !errors.Is(err, errChatInteractivePromptCancelled) {
		t.Fatalf("expected modal cancellation error, got %v", err)
	}
}

func TestChatSecretComposerPromptNormalizesInterruptsAndResetsPrompt(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("secret draft")

	composer := newChatSecretComposerPrompt(session, "key> ")
	err := normalizeChatComposerReadError(composer.session, ui.ErrInteractiveInputInterrupted)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected secret prompt interrupt to become EOF, got %v", err)
	}
	if !session.IsInterrupted() {
		t.Fatal("expected secret prompt interrupt to mark session interrupted")
	}
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "" {
		t.Fatalf("expected secret prompt interrupt to reset prompt state, got %#v", snapshot)
	}
}

func TestChatTransientLineComposerNormalizesExitRequest(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("transient draft")

	composer := newChatTransientLineComposer(session)
	err := normalizeChatComposerReadError(composer.session, ui.ErrInteractiveInputExitRequested)
	if !errors.Is(err, ui.ErrInteractiveInputExitRequested) {
		t.Fatalf("expected transient line exit request to be preserved, got %v", err)
	}
	if !session.IsInterrupted() {
		t.Fatal("expected transient line exit request to mark session interrupted")
	}
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "" {
		t.Fatalf("expected transient line exit request to reset prompt state, got %#v", snapshot)
	}
}

func TestChatAgentPanelComposerHooksDriveController(t *testing.T) {
	state := newChatAgentPanelModalState(3)
	controller := newChatAgentPanelModalController(&ChatSession{}, &state, "Agent Panel> ")
	composer := newChatAgentPanelComposer(&ChatSession{}, "Agent Panel> ", controller)
	hooks := composer.hooks()

	if !hooks.OnNavigate(ui.LineEditorSnapshot{}, 1) {
		t.Fatal("expected agent panel navigation to be consumed")
	}
	if state.Cursor != 0 {
		t.Fatalf("expected navigation without agents to keep cursor clamped, got %d", state.Cursor)
	}
	if !hooks.OnMove(ui.LineEditorSnapshot{}, 1) {
		t.Fatal("expected agent panel pane movement to be consumed")
	}
	if state.Pane != chatAgentPanelPaneMailbox {
		t.Fatalf("expected pane movement to focus mailbox, got %s", state.Pane.String())
	}
	if _, ok := hooks.OnSubmit(ui.LineEditorSnapshot{}); !ok {
		t.Fatal("expected agent panel submission to be consumed")
	}
	if !hooks.OnCancel(ui.LineEditorSnapshot{}) {
		t.Fatal("expected agent panel cancellation to be consumed")
	}
}

// panel popup 拥有输入行显示：编辑器直写必须被认领，且输入要折入 popup
// composer line（否则认领后打字不可见）。
func TestChatAgentPanelComposerClaimsWritesAndFoldsInputIntoPopup(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	ui.SetTheme(ui.ThemeAuto)

	surface := ui.NewFixedBottomSurface(ui.NewTerminal())
	surface.EnableForTest(80, 24)
	surface.SetPhysicalWritesEnabled(false)

	session := &ChatSession{Surface: surface}
	state := newChatAgentPanelModalState(3)
	controller := newChatAgentPanelModalController(session, &state, "Agent Panel> ")
	controller.Render()
	if !controller.popupActive() {
		t.Fatal("expected panel popup to be active")
	}

	composer := newChatAgentPanelComposer(session, "Agent Panel> ", controller)
	hooks := composer.hooks()
	hooks.OnChange(ui.LineEditorSnapshot{Text: "sel"})
	if frameText := commandResultFrameText(surface); !strings.Contains(frameText, "Agent Panel> sel") {
		t.Fatalf("expected popup composer line to fold typed text, frame:\n%s", frameText)
	}
	if !hooks.OnTerminalWrite(ui.LineEditorSnapshot{}, ui.LineEditorRenderSnapshot{}, nil, "sel") {
		t.Fatal("expected editor write to be claimed while the panel popup owns the input line")
	}
}

func TestParseChatAgentPanelOptionsSupportsExplicitClose(t *testing.T) {
	for _, argument := range []string{"panel close", "panel hide", "panel off"} {
		opts := parseChatAgentPanelOptions(argument, 8)
		if opts.Nav != "close" {
			t.Fatalf("expected %q to close the persistent panel, got %#v", argument, opts)
		}
	}
}

func TestParseChatAgentPanelOptionsSupportsFullDetail(t *testing.T) {
	opts := parseChatAgentPanelOptions("panel full 12", 8)
	if !opts.Full || opts.Limit != 12 || opts.Follow || opts.Nav != "" {
		t.Fatalf("expected explicit full detail options, got %#v", opts)
	}
}

func TestChatAgentPanelModalControllerDoesNotMarkRenderedWithoutSurface(t *testing.T) {
	state := newChatAgentPanelModalState(3)
	controller := newChatAgentPanelModalController(&ChatSession{}, &state, "Agent Panel> ")

	controller.Render()

	if controller.rendered {
		t.Fatal("expected agent panel controller not to mark rendered when overlay has no surface")
	}
}

func TestNormalizeChatAgentPanelComposerReadErrorClosesPanelWithoutInterruptingSession(t *testing.T) {
	session := &ChatSession{}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	coord.SetPromptInput("panel draft")

	err := normalizeChatAgentPanelComposerReadError(session, ui.ErrInteractiveInputExitRequested)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected agent panel exit request to become EOF, got %v", err)
	}
	if session.IsInterrupted() {
		t.Fatal("expected agent panel exit request to close only the panel")
	}
	if snapshot := coord.PromptInputSnapshot(); snapshot.Text != "" {
		t.Fatalf("expected agent panel exit request to reset prompt state, got %#v", snapshot)
	}
}

// ---------------------------------------------------------------------------
// P2 `$` 技能补全：composer 集成

func TestChatComposerControllerSkillMentionCompletionTabAndFallbacks(t *testing.T) {
	session, _ := mentionTestSession(t, nil,
		mentionTestSkill("alpha", "alpha body", `C:\skills\alpha\SKILL.md`),
		mentionTestSkill("alpine", "alpine body", `C:\skills\alpine\SKILL.md`),
	)
	surface, _ := skillMentionCompletionTestSurface(t)
	session.Surface = surface
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord

	composer := newChatComposerController(session)
	if composer.completion == nil {
		t.Fatal("slash completion must still be created for the fixed surface")
	}
	if composer.skillCompletion == nil {
		t.Fatal("expected $ skill completion controller when the gate is enabled")
	}
	hooks := composer.hooks()

	// 唯一候选：Tab 替换为 `$name `。
	replacement, ok := hooks.OnComplete(ui.LineEditorSnapshot{Text: "$alp", Cursor: 4})
	if !ok || replacement.Text != "$alpha " || replacement.Cursor != len([]rune("$alpha ")) {
		t.Fatalf("unique $ completion = %#v ok=%v, want $alpha /7", replacement, ok)
	}
	if chatPlanModeActive(session) {
		t.Fatal("$ completion Tab must not toggle plan mode")
	}

	// 多候选：query 能加深公共前缀时只延伸前缀（不插空格）。
	replacement, ok = hooks.OnComplete(ui.LineEditorSnapshot{Text: "$al", Cursor: 3})
	if !ok || replacement.Text != "$alp" || replacement.Cursor != 4 {
		t.Fatalf("multi-candidate prefix extension = %#v ok=%v, want $alp/4", replacement, ok)
	}

	// 0 候选：消费 Tab、不改文本、不落 plan mode。
	replacement, ok = hooks.OnComplete(ui.LineEditorSnapshot{Text: "$zzz", Cursor: 4})
	if !ok {
		t.Fatal("zero-candidate $ query must consume Tab")
	}
	if replacement.Text != "" || replacement.Cursor != 0 {
		t.Fatalf("zero-candidate $ query changed the draft: %#v", replacement)
	}
	if chatPlanModeActive(session) {
		t.Fatal("zero-candidate $ query must not toggle plan mode")
	}
}

func TestChatComposerTabPreservesDraft(t *testing.T) {
	root := writeMentionFixture(t, []string{"文档/intro.md"})
	session, _ := mentionTestSession(t, nil, mentionTestSkill("alpha", "body", `C:\skills\alpha\SKILL.md`))
	session.Surface, _ = skillMentionCompletionTestSurface(t)
	session.Interaction = newTestChatInteractionCoordinator(t, session)
	composer := newChatComposerController(session)
	defer composer.Close()
	composer.mentionRoot = root
	// Exercise the editor too: the hook can claim Tab without replacing any text.
	hooks := ui.LineEditorHooks{OnComplete: composer.onComplete}
	large := strings.Repeat("测", ui.LargePasteCharThreshold+1)
	paste := "\x1b[200~" + large + "\x1b[201~"
	second := strings.Repeat("另", ui.LargePasteCharThreshold+1)
	for _, tc := range []struct{ name, keys, want string }{
		{"no-path", "前 @zzz\t后", "前 @zzz后"},
		{"no-skill", "前 $zzz\t后", "前 $zzz后"},
		{"no-path-mid-line", "前 @zzz尾\x02\t后", "前 @zzz后尾"},
		{"after-paste", paste + " @intro\t", large + " @文档/intro.md "},
		{"before-paste", paste + "\x01@intro\t", "@文档/intro.md " + large},
		{"between-pastes", paste + "\x01\x1b[200~" + second + "\x1b[201~ @intro\t", second + " @文档/intro.md " + large},
		{"no-skill-after-paste", paste + " $zzz\t", large + " $zzz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ui.ReadInteractiveLineContextWithPromptHooks(t.Context(), strings.NewReader(tc.keys+"\r"), io.Discard, "> ", &hooks)
			if err != nil || got != tc.want {
				t.Fatalf("submitted %.32q (%d bytes), want %d bytes, err=%v", got, len(got), len(tc.want), err)
			}
		})
	}
}

func TestChatComposerControllerSkillMentionNoTokenStillTogglesPlanMode(t *testing.T) {
	session := newPlanCommandSession("")
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	composer := &chatComposerController{
		session:         session,
		prompt:          formatSessionUserPrompt(session),
		skillCompletion: newChatSkillMentionCompletionController(session),
	}
	hooks := composer.hooks()

	replacement, ok := hooks.OnComplete(ui.LineEditorSnapshot{Text: "draft", Cursor: len([]rune("draft"))})
	if !ok {
		t.Fatal("plain text Tab with a $ controller present must still toggle plan mode")
	}
	if replacement.Text != "draft" || replacement.Cursor != len([]rune("draft")) {
		t.Fatalf("plan-mode toggle must preserve the draft, got %#v", replacement)
	}
	if !chatPlanModeActive(session) {
		t.Fatal("expected plan mode to be active after plain text Tab")
	}
}

func TestChatComposerControllerSkillMentionGateSkipsController(t *testing.T) {
	newComposer := func(mode string, trusted bool) *chatComposerController {
		session, _ := mentionTestSession(t, nil,
			mentionTestSkill("alpha", "alpha body", `C:\skills\alpha\SKILL.md`),
		)
		surface, _ := skillMentionCompletionTestSurface(t)
		session.Surface = surface
		session.Config.SkillsRuntime.MentionInjection = mode
		session.FolderTrust.Trusted = trusted
		return newChatComposerController(session)
	}

	if composer := newComposer("off", true); composer.skillCompletion != nil {
		t.Fatal("mode off must not create the $ completion controller")
	}
	if composer := newComposer("auto", false); composer.skillCompletion != nil {
		t.Fatal("auto + untrusted must not create the $ completion controller")
	}
	if composer := newComposer("on", false); composer.skillCompletion == nil {
		t.Fatal("explicit on must create the controller even when untrusted")
	}
}

func TestChatComposerControllerSkillAndSlashCompletionCoexist(t *testing.T) {
	session, _ := mentionTestSession(t, nil,
		mentionTestSkill("alpha", "alpha body", `C:\skills\alpha\SKILL.md`),
		mentionTestSkill("alpine", "alpine body", `C:\skills\alpine\SKILL.md`),
	)
	surface, _ := skillMentionCompletionTestSurface(t)
	session.Surface = surface
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	composer := newChatComposerController(session)
	if composer.completion == nil || composer.skillCompletion == nil {
		t.Fatal("expected both completion controllers")
	}
	hooks := composer.hooks()

	// slash 行为不因 `$` 控制器回归：/sh 仍由 slash 补全接管并选 /shell。
	replacement, ok := hooks.OnComplete(ui.LineEditorSnapshot{Text: "/sh", Cursor: 3})
	if !ok || replacement.Text != "/shell " {
		t.Fatalf("slash completion regression: %#v ok=%v", replacement, ok)
	}

	if slashCompletionPopupOwner == skillMentionCompletionPopupOwner {
		t.Fatal("slash and skill popups must use distinct owners")
	}

	// 互斥：slash 弹层 active 时 `$` 不 active；输入 `$` 后 slash 自行清理。
	composer.onChange(ui.LineEditorSnapshot{Text: "/m", Cursor: 2})
	if !composer.completion.state.Active {
		t.Fatalf("expected slash popup active for /m, got %+v", composer.completion.state)
	}
	if composer.skillCompletion.state.Active {
		t.Fatalf("$ popup must stay inactive for slash text, got %+v", composer.skillCompletion.state)
	}

	composer.onChange(ui.LineEditorSnapshot{Text: "$a", Cursor: 2})
	if composer.completion.state.Active {
		t.Fatalf("slash popup must clear for `$` text, got %+v", composer.completion.state)
	}
	if !composer.skillCompletion.state.Active {
		t.Fatalf("expected $ popup active for $a, got %+v", composer.skillCompletion.state)
	}

	// onNavigate/onCancelPopup 双控制器分发：`$` 弹层先由 skill 控制器消费。
	if !composer.onNavigate(ui.LineEditorSnapshot{Text: "$a", Cursor: 2}, 1) {
		t.Fatal("navigate must be consumed by the active $ popup")
	}
	if composer.skillCompletion.state.Selected != 1 {
		t.Fatalf("expected $ selection to advance, got %+v", composer.skillCompletion.state)
	}
	if !composer.onCancelPopup(ui.LineEditorSnapshot{}) {
		t.Fatal("cancel must close the active $ popup")
	}
	if composer.skillCompletion.state.Active || composer.completion.state.Active {
		t.Fatal("cancel must reset the $ popup and leave slash inactive")
	}
}
