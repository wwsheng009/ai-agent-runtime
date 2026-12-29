package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimegoal "github.com/wwsheng009/ai-agent-runtime/internal/goal"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	runtimeskill "github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPrepareChatPersistence_UsesProvidedSessionDir(t *testing.T) {
	dir := t.TempDir()
	state, err := prepareChatPersistence(nil, &chatCommandOptions{
		SessionDirFlag:           dir,
		SessionFeaturesRequested: true,
	}, nil)
	if err != nil {
		t.Fatalf("prepareChatPersistence: %v", err)
	}
	if state == nil || state.runtimeSessionManager == nil {
		t.Fatal("expected runtime session manager")
	}
	t.Cleanup(state.runtimeSessionManager.Stop)
	if state.resolvedSessionDir != dir {
		t.Fatalf("expected session dir %q, got %q", dir, state.resolvedSessionDir)
	}
	if state.sessionUserID == "" {
		t.Fatal("expected resolved session user id")
	}
	if state.loadedRuntimeSession != nil {
		t.Fatalf("expected no loaded runtime session, got %+v", state.loadedRuntimeSession)
	}
}

func TestPrepareChatPersistence_DoesNotOpenSQLiteEagerly(t *testing.T) {
	dir := t.TempDir()
	state, err := prepareChatPersistence(nil, &chatCommandOptions{
		SessionDirFlag:           dir,
		SessionFeaturesRequested: true,
	}, nil)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.NotNil(t, state.runtimeSessionManager)
	t.Cleanup(state.runtimeSessionManager.Stop)

	// New-chat bootstrap only prepares a lazy manager; the large history DB
	// must stay closed until the first Save/Load/List.
	_, statErr := os.Stat(filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName))
	require.True(t, os.IsNotExist(statErr), "prepareChatPersistence must not open sqlite for a new chat")
	if pathReader, ok := state.runtimeSessionManager.GetStorage().(interface{ Path() string }); ok {
		require.Equal(t, filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName), pathReader.Path())
	}
}

func TestCreateNewRuntimeConversation_DefersDurableSave(t *testing.T) {
	dir := t.TempDir()
	manager, userID, _, err := newChatSessionManager(dir)
	require.NoError(t, err)
	t.Cleanup(manager.Stop)

	session := &ChatSession{
		ProviderName:   "codex_ee",
		Provider:       config.Provider{Protocol: "codex"},
		Model:          "gpt-5.2-code",
		SessionManager: manager,
		SessionUserID:  userID,
		SessionDir:     dir,
		Logger:         NewChatLogger("codex_ee", "codex", "gpt-5.2-code", false, ""),
	}
	require.NoError(t, createNewRuntimeConversation(session, "deferred"))
	require.True(t, session.runtimeSessionUnpersisted)
	require.NotNil(t, session.RuntimeSession)
	require.NotEmpty(t, session.RuntimeSession.ID)
	require.Equal(t, session.RuntimeSession.ID, session.Logger.sessionLog.RuntimeSessionID)
	require.Equal(t, "deferred", session.Logger.sessionLog.Title)

	_, statErr := os.Stat(filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName))
	require.True(t, os.IsNotExist(statErr), "empty new session must not open sqlite")

	// Shutdown without conversation content must stay off the durable path.
	finalizeChatSession(session)
	require.True(t, session.runtimeSessionUnpersisted)
	_, statErr = os.Stat(filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName))
	require.True(t, os.IsNotExist(statErr), "empty finalize must not open sqlite")

	session.Messages = append(session.Messages, *runtimetypes.NewUserMessage("hello"))
	require.NoError(t, ensureChatRuntimeSessionPersisted(session))
	require.False(t, session.runtimeSessionUnpersisted)
	_, statErr = os.Stat(filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName))
	require.NoError(t, statErr)

	loaded, err := manager.Get(context.Background(), session.RuntimeSession.ID)
	require.NoError(t, err)
	require.Equal(t, session.RuntimeSession.ID, loaded.ID)
}

func TestCreateNewRuntimeConversation_RotatesChatLogAndArtifacts(t *testing.T) {
	dir := t.TempDir()
	manager, userID, _, err := newChatSessionManager(dir)
	require.NoError(t, err)
	t.Cleanup(manager.Stop)

	existingSession, err := manager.Create(context.Background(), userID)
	require.NoError(t, err)

	logger := NewChatLogger("codex_ee", "codex", "gpt-5.2-code", false, "https://example.com")
	logDir := t.TempDir()
	require.NoError(t, logger.SetLogDir(logDir))
	logger.LogRequest(aicliLogScope{TurnID: "turn-1", RequestID: "req-1"}, "ping")
	require.NoError(t, logger.FlushSession())

	oldLogSessionID := logger.sessionID
	oldLogPath := logger.SessionLogPath()
	oldHTTPDir := logger.RuntimeHTTPArtifactDir()
	oldShellDir := logger.LocalShellArtifactDir()

	capture := &chatRuntimeHTTPCapture{}
	capture.SetArtifactDir(oldHTTPDir)
	capture.RecordArtifactPath("request", filepath.Join(oldHTTPDir, "001_request_gateway_client.json"))
	capture.RecordArtifactPath("response", filepath.Join(oldHTTPDir, "001_response_gateway_client.json"))
	capture.artifactCounter = 3

	session := &ChatSession{
		ProviderName:               "codex_ee",
		Provider:                   config.Provider{Protocol: "codex"},
		Model:                      "gpt-5.2-code",
		SessionManager:             manager,
		SessionUserID:              userID,
		SessionDir:                 dir,
		RuntimeSession:             existingSession,
		Logger:                     logger,
		runtimeHTTPCapture:         capture,
		localShellArtifactCounter:  2,
		lastLocalShellArtifactPath: filepath.Join(oldShellDir, "001_git.txt"),
		ImagePaths:                 []string{"old.png"},
		MsgCount:                   4,
		TurnRequestCount:           2,
	}

	require.NoError(t, createNewRuntimeConversation(session, "fresh"))
	require.NotNil(t, session.RuntimeSession)
	require.NotEqual(t, existingSession.ID, session.RuntimeSession.ID)
	require.NotEqual(t, oldLogSessionID, session.Logger.sessionID)
	require.NotEqual(t, oldLogPath, currentChatLogFile(session))
	require.NotEqual(t, oldHTTPDir, currentRuntimeHTTPArtifactDir(session))
	require.NotEqual(t, oldShellDir, currentLocalShellArtifactDir(session))
	require.Equal(t, 0, session.MsgCount)
	require.Equal(t, 0, session.TurnRequestCount)
	require.Empty(t, session.ImagePaths)
	require.Equal(t, 0, session.localShellArtifactCounter)
	require.Empty(t, session.lastLocalShellArtifactPath)

	snapshot := session.runtimeHTTPCapture.Snapshot()
	require.Empty(t, snapshot.RequestArtifactPath)
	require.Empty(t, snapshot.ResponseArtifactPath)
	require.Equal(t, currentRuntimeHTTPArtifactDir(session), snapshot.ArtifactDir)
	require.Equal(t, 0, session.runtimeHTTPCapture.artifactCounter)

	// Previous chat log stays available after /new.
	_, statErr := os.Stat(oldLogPath)
	require.NoError(t, statErr)
}

func TestRestoreChatPersistenceState_NewSessionStaysUnpersisted(t *testing.T) {
	dir := t.TempDir()
	manager, userID, _, err := newChatSessionManager(dir)
	require.NoError(t, err)
	t.Cleanup(manager.Stop)

	session := &ChatSession{
		Provider:       config.Provider{Protocol: "codex"},
		Model:          "gpt-5.2-code",
		SessionManager: manager,
		SessionUserID:  userID,
	}
	err = restoreChatPersistenceState(session, &chatPersistenceState{
		runtimeSessionManager: manager,
		sessionUserID:         userID,
		resolvedSessionDir:    dir,
	}, &chatCommandOptions{})
	require.NoError(t, err)
	require.True(t, session.runtimeSessionUnpersisted)
	_, statErr := os.Stat(filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName))
	require.True(t, os.IsNotExist(statErr))
}

func TestBuildChatSession_NoInteractive(t *testing.T) {
	cfg := &config.Config{}
	opts := &chatCommandOptions{
		NoInteractive: true,
		OutputFormat:  "json",
		JSONEnvelope:  true,
		DisableTools:  true,
		Message:       "hello",
	}
	runtimeState := &chatRuntimeState{
		providerName:    "codex_ee",
		provider:        config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		adapter:         &adapter.CodexAdapter{},
		modelName:       "gpt-5.2-code",
		reasoningEffort: "medium",
		shouldStream:    false,
		baseURL:         "https://example.com/v1/responses",
		retryCfg:        defaultRetryConfig(),
		requestTimeout:  30 * time.Second,
	}

	session, cleanup, err := buildChatSession(cfg, opts, nil, &chatPersistenceState{sessionUserID: "tester", resolvedSessionDir: t.TempDir()}, runtimeState)
	if err != nil {
		t.Fatalf("buildChatSession: %v", err)
	}
	if cleanup == nil {
		t.Fatal("expected cleanup function")
	}
	defer cleanup()

	if session.ProviderName != "codex_ee" || session.Model != "gpt-5.2-code" {
		t.Fatalf("unexpected session identity: %+v", session)
	}
	if !session.NoInteractive || !session.JSONOutput || !session.JSONEnvelope {
		t.Fatalf("unexpected session output flags: %+v", session)
	}
	if session.KeyHandler != nil || session.Layout != nil || session.InputBox != nil {
		t.Fatalf("expected no interactive UI artifacts, got %+v", session)
	}
	if session.Logger == nil || session.FunctionCatalog == nil || session.FunctionRegistry == nil {
		t.Fatalf("expected logger and function catalog to be initialized: %+v", session)
	}
}

func TestBuildChatSession_FallsBackToPlainModeWithoutOwnedRendererCapabilities(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	chatIsInteractiveTerminal = func() bool { return true }
	defer func() { chatIsInteractiveTerminal = oldInteractive }()
	// FixedBottomSurface explicitly rejects Zellij because its DECSTBM behavior
	// is not safe for the owned primary transaction. This makes the capability
	// failure deterministic even when `go test` itself has a real TTY.
	t.Setenv("ZELLIJ", "test-unsupported-owned-renderer")

	runtimeState := &chatRuntimeState{
		providerName:    "codex_ee",
		provider:        config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		adapter:         &adapter.CodexAdapter{},
		modelName:       "gpt-5.2-code",
		reasoningEffort: "medium",
		shouldStream:    true,
		baseURL:         "https://example.com/v1/responses",
		retryCfg:        defaultRetryConfig(),
		requestTimeout:  30 * time.Second,
	}
	session, cleanup, err := buildChatSession(
		&config.Config{},
		&chatCommandOptions{OutputFormat: "interactive", DisableTools: true},
		nil,
		&chatPersistenceState{sessionUserID: "tester", resolvedSessionDir: t.TempDir()},
		runtimeState,
	)
	if err != nil {
		t.Fatalf("buildChatSession should fall back to plain mode: %v", err)
	}
	if session == nil || cleanup == nil {
		t.Fatalf("plain fallback must publish a complete session: session=%+v cleanup=%v", session, cleanup != nil)
	}
	defer cleanup()
	if session.NoInteractive || session.JSONOutput {
		t.Fatalf("plain fallback must remain interactive: %+v", session)
	}
	if session.Layout != nil || session.InputBox != nil || session.KeyHandler != nil || session.Surface != nil {
		t.Fatalf("plain fallback retained terminal UI owners: %+v", session)
	}
	if session.Interaction == nil {
		t.Fatal("plain fallback must retain the sequential interaction coordinator")
	}
	if session.Interaction.UnifiedRendererEnabled() || session.TerminalSession != nil || session.TerminalSessionExecutor != nil {
		t.Fatalf("plain fallback unexpectedly attached unified terminal ownership: %+v", session)
	}
}

func TestBuildChatFinalCleanup_ClearsScreenAndStopsPromptRedraw(t *testing.T) {
	cleanupCalls := 0

	output := captureStdout(t, func() {
		session := &ChatSession{}
		session.Layout = ui.NewLayout(ui.LayoutSimple)
		session.Interaction = newTestChatInteractionCoordinator(t, session)
		session.Interaction.promptDelay = 10 * time.Millisecond
		session.Interaction.SchedulePromptRedraw()

		finalCleanup := buildChatFinalCleanup(session, func() {
			cleanupCalls++
		})

		finalCleanup()
		time.Sleep(40 * time.Millisecond)
		finalCleanup()
	})

	if cleanupCalls != 1 {
		t.Fatalf("expected cleanup session to run once, got %d", cleanupCalls)
	}
	if !strings.Contains(output, "\x1b[2J") {
		t.Fatalf("expected final cleanup to clear the screen, got %q", output)
	}
	if strings.Contains(output, ui.UserPromptText(0)) {
		t.Fatalf("expected prompt redraw to be suppressed after shutdown, got %q", output)
	}
}

func TestBuildChatFinalCleanup_PrintsResumeHintAfterTerminalCleanup(t *testing.T) {
	session := &ChatSession{
		RuntimeSession: &runtimechat.Session{ID: "session_exit_hint"},
	}
	session.Layout = ui.NewLayout(ui.LayoutSimple)

	output := captureStdout(t, func() {
		buildChatFinalCleanup(session, nil)()
	})

	clearAt := strings.LastIndex(output, "\x1b[2J")
	hintAt := strings.LastIndex(output, "aicli resume session_exit_hint")
	if clearAt < 0 {
		t.Fatalf("expected terminal cleanup output, got %q", output)
	}
	if hintAt < 0 {
		t.Fatalf("expected resume hint, got %q", output)
	}
	if hintAt < clearAt {
		t.Fatalf("expected resume hint after terminal cleanup, got %q", output)
	}
}

func TestPrintChatExitResumeHint_SkipsNonResumableSessions(t *testing.T) {
	for _, session := range []*ChatSession{
		nil,
		{Ephemeral: true, RuntimeSession: &runtimechat.Session{ID: "session_ephemeral"}},
		{runtimeSessionUnpersisted: true, RuntimeSession: &runtimechat.Session{ID: "session_empty"}},
		{RuntimeSession: &runtimechat.Session{}},
	} {
		if output := captureStdout(t, func() { printChatExitResumeHint(session) }); output != "" {
			t.Fatalf("expected no resume hint for non-resumable session, got %q", output)
		}
	}
}

// TestPrintChatExitResumeHintCarriesRecordedLaunchArgs 锁住「重启时能再次拿到参数」
// 的最后一环：退出提示那句必须带上会话记录的有效旗标。
//
// 场景刻意是「上一轮带了 --web --yolo -m，这一轮只敲了 resume <id>」——这时提示里
// 仍要给出全部三个参数，否则用户复制的就是一次降级重启。
func TestPrintChatExitResumeHintCarriesRecordedLaunchArgs(t *testing.T) {
	stored := map[string]interface{}{}
	require.True(t, applyLaunchInvocationToContext(stored, &launchInvocationRecord{
		Instance:   "1@x",
		Entry:      "chat",
		Flags:      []string{"--web", "--yolo", "-m", "gpt-4.1"},
		RawArgv:    []string{"chat", "--web", "--yolo", "-m", "gpt-4.1"},
		RecordedAt: time.Now(),
	}, time.Now()))

	runtimeSession := &runtimechat.Session{ID: "session_hint"}
	runtimeSession.Metadata.Context = stored
	session := &ChatSession{
		RuntimeSession: runtimeSession,
		// 本次进程一个旗标都没带：读取端要把已记录的那份合回来。
		LaunchInvocation: &launchInvocationRecord{Instance: "2@y", Entry: "resume"},
	}

	output := captureStdout(t, func() { printChatExitResumeHint(session) })
	if !strings.Contains(output, "aicli resume session_hint --web --yolo -m gpt-4.1") {
		t.Fatalf("退出提示必须带上记录的启动参数，got %q", output)
	}
}

// 没有记录时逐字保持历史输出（多一个空格都会打断依赖这行文案的脚本与测试）。
func TestPrintChatExitResumeHintWithoutRecordIsUnchanged(t *testing.T) {
	session := &ChatSession{RuntimeSession: &runtimechat.Session{ID: "session_plain"}}
	output := captureStdout(t, func() { printChatExitResumeHint(session) })
	if !strings.Contains(output, "aicli resume session_plain\n") {
		t.Fatalf("无记录时的提示必须保持原样，got %q", output)
	}
	if strings.Contains(output, "session_plain ") {
		t.Fatalf("不得留下尾随空格，got %q", output)
	}
}

func TestPresentChatSession_WritesStartupPreambleAndSkillsToStderr(t *testing.T) {
	session := &ChatSession{
		ProviderName:   "codex_ee",
		Provider:       config.Provider{Protocol: "codex", BaseURL: "https://example.com"},
		Model:          "gpt-5.2-code",
		Stream:         true,
		RequestTimeout: 30 * time.Second,
		SkillsBinding:  &skillsRuntimeBinding{count: 2, exposureMode: "prefer", exposureTopK: 7},
		DisableTools:   false,
	}

	stdout, stderr := captureStdoutStderr(t, func() {
		presentChatSession(session)
	})

	if stdout != "" {
		t.Fatalf("expected no stdout output, got:\n%s", stdout)
	}
	for _, expected := range []string{
		"Provider:",
		"Model:",
		"Stream:",
		"Skills:",
		"Skills Mode:",
		"Skills Top-K:",
	} {
		if !strings.Contains(stderr, expected) {
			t.Fatalf("expected stderr to contain %q, got:\n%s", expected, stderr)
		}
	}
	if !strings.Contains(stderr, "已启用 (2 个 AI 可调用 skills)") {
		t.Fatalf("expected skills summary on stderr, got:\n%s", stderr)
	}
	if !strings.Contains(stderr, "prefer") || !strings.Contains(stderr, "7") {
		t.Fatalf("expected skills mode/top-k details on stderr, got:\n%s", stderr)
	}
}

func TestShouldInitializeChatInteractiveUI_DisabledForJSONAndIgnoresLegacyEscapeHatch(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()
	chatIsInteractiveTerminal = func() bool { return true }

	if shouldInitializeChatInteractiveUI(&chatCommandOptions{OutputFormat: "json"}) {
		t.Fatal("expected JSON output to disable interactive UI")
	}

	for _, legacyValue := range []string{"0", "off", "legacy", "plain"} {
		t.Setenv("AICLI_TUI", legacyValue)
		if !shouldInitializeChatInteractiveUI(&chatCommandOptions{OutputFormat: "interactive"}) {
			t.Fatalf("AICLI_TUI=%q must not restore the retired legacy interactive renderer", legacyValue)
		}
	}
}

func TestShouldInitializeChatKeyHandler_InteractiveTTY(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()

	chatIsInteractiveTerminal = func() bool { return true }

	if !shouldInitializeChatKeyHandler(&chatCommandOptions{OutputFormat: "interactive"}) {
		t.Fatal("expected interactive TTY chat to initialize ESC key handler")
	}
	if shouldInitializeChatKeyHandler(&chatCommandOptions{OutputFormat: "json"}) {
		t.Fatal("expected JSON output to disable ESC key handler")
	}
	if shouldInitializeChatKeyHandler(&chatCommandOptions{NoInteractive: true, OutputFormat: "text"}) {
		t.Fatal("expected non-interactive chat to disable ESC key handler")
	}
}

func TestShouldShowChatStartupBanner_SkipsInTUI(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()

	chatIsInteractiveTerminal = func() bool { return true }
	if shouldShowChatStartupBanner(&chatCommandOptions{OutputFormat: "interactive"}) {
		t.Fatal("expected startup banner to be skipped in TUI mode")
	}
}

func TestShouldShowChatStartupBanner_ShowsWhenTTYIsUnavailable(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()

	chatIsInteractiveTerminal = func() bool { return false }
	if !shouldShowChatStartupBanner(&chatCommandOptions{OutputFormat: "interactive"}) {
		t.Fatal("expected startup banner to show when the interactive TTY is unavailable")
	}
}

func TestShouldShowChatSessionStartupPreamble_SkipsInTUI(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()

	chatIsInteractiveTerminal = func() bool { return true }
	if shouldShowChatSessionStartupPreamble(&chatCommandOptions{OutputFormat: "interactive"}) {
		t.Fatal("expected startup preamble to be skipped in TUI mode")
	}
}

func TestPresentChatStartupSession_ReplaysHistoryInTUI(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()

	chatIsInteractiveTerminal = func() bool { return true }
	t.Setenv("NO_COLOR", "1")
	ui.SetTheme(ui.ThemeAuto)

	loaded := runtimechat.NewSession("tester")
	loaded.ID = "session_startup_resume_tui"
	loaded.Metadata.Title = "Resume history fixture"
	loaded.ReplaceHistory([]runtimetypes.Message{
		*runtimetypes.NewUserMessage("继续上次任务"),
		*runtimetypes.NewAssistantMessage("好的，我先回顾上下文。"),
	})

	session := &ChatSession{
		RuntimeSession: loaded,
	}
	session.Interaction = newTestChatInteractionCoordinator(t, session)
	var transcript bytes.Buffer
	session.Interaction.SetWriter(&transcript)
	if err := replaceRuntimeMessages(session, loaded.GetMessages()); err != nil {
		t.Fatalf("replaceRuntimeMessages: %v", err)
	}

	opts := &chatCommandOptions{OutputFormat: "interactive"}
	if shouldShowChatSessionStartupPreamble(opts) {
		t.Fatal("precondition failed: TUI preamble should stay suppressed")
	}

	stdout := captureStdout(t, func() {
		presentChatStartupSession(session, opts, loaded)
	})
	combined := stdout + transcript.String()
	for _, expected := range []string{
		"已恢复历史会话",
		"继续上次任务",
		"好的，我先回顾上下文。",
		"已加载历史会话",
	} {
		if !strings.Contains(combined, expected) {
			t.Fatalf("expected TUI resume startup to contain %q, got:\n%s", expected, combined)
		}
	}
}

func TestShouldShowChatSessionStartupPreamble_ShowsInLegacyInteractiveMode(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()

	chatIsInteractiveTerminal = func() bool { return false }
	if !shouldShowChatSessionStartupPreamble(&chatCommandOptions{OutputFormat: "interactive"}) {
		t.Fatal("expected startup preamble to show in legacy interactive mode")
	}
}

func TestShouldClearChatStartupScreen_OnlyInteractiveTextChat(t *testing.T) {
	oldInteractive := chatIsInteractiveTerminal
	defer func() {
		chatIsInteractiveTerminal = oldInteractive
	}()

	chatIsInteractiveTerminal = func() bool { return true }
	if !shouldClearChatStartupScreen(&chatCommandOptions{OutputFormat: "interactive"}) {
		t.Fatal("expected interactive chat to clear startup screen")
	}

	for name, opts := range map[string]*chatCommandOptions{
		"nil":            nil,
		"nonInteractive": {NoInteractive: true, OutputFormat: "text"},
		"json":           {NoInteractive: true, OutputFormat: "json"},
		"listSessions":   {OutputFormat: "interactive", ListSessionsFlag: true},
	} {
		if shouldClearChatStartupScreen(opts) {
			t.Fatalf("expected %s not to clear startup screen", name)
		}
	}

	chatIsInteractiveTerminal = func() bool { return false }
	if shouldClearChatStartupScreen(&chatCommandOptions{OutputFormat: "interactive"}) {
		t.Fatal("expected non-TTY chat not to clear startup screen")
	}
}

func TestRestoreChatPersistenceState_LoadedSession(t *testing.T) {
	runtimeSession := runtimechat.NewSession("tester")
	runtimeSession.AddMessage(*runtimetypes.NewUserMessage("hello"))
	if runtimeSession.Metadata.Context == nil {
		runtimeSession.Metadata.Context = make(map[string]interface{})
	}
	runtimeSession.Metadata.Context[chatRuntimeContextTokenCount] = 987

	session := &ChatSession{}
	err := restoreChatPersistenceState(session, &chatPersistenceState{
		loadedRuntimeSession: runtimeSession,
	}, &chatCommandOptions{
		SessionTitleFlag: "restored title",
	})
	if err != nil {
		t.Fatalf("restoreChatPersistenceState: %v", err)
	}
	if session.RuntimeSession == nil {
		t.Fatal("expected runtime session to be restored")
	}
	if len(session.Messages) != 2 {
		t.Fatalf("expected restored messages, got %d", len(session.Messages))
	}
	if session.Messages[0].Role != "system" {
		t.Fatalf("expected restored system prompt to be prepended, got %#v", session.Messages[0])
	}
	if got := session.Messages[0].Content; got != composeDurableChatSystemPromptWithGuidance(session) {
		t.Fatalf("expected restored durable system prompt to include runtime guidance, got %#v", got)
	}
	if session.RuntimeSession.Metadata.Title != "restored title" {
		t.Fatalf("expected updated session title, got %q", session.RuntimeSession.Metadata.Title)
	}
	if session.TokenCount != 987 {
		t.Fatalf("expected restored token count 987, got %d", session.TokenCount)
	}
	if session.ContextTokenCount != 0 || session.ContextWindowTokenCount != 0 || session.TurnContextTokenCount != 0 {
		t.Fatalf("expected missing explicit context usage to restore as zero, got ctx=%d window=%d turn=%d",
			session.ContextTokenCount, session.ContextWindowTokenCount, session.TurnContextTokenCount)
	}
	// §8.4 窄读法：从持久化历史续接的运行时会话带 resume 标签（有历史才打标）。
	if value, ok := runtimeSession.GetContext(agent.CacheLineageModeSessionContextKey); !ok || value != agent.CacheLineageModeResume {
		t.Fatalf("restored runtime session cache lineage = %v/%v, want resume", value, ok)
	}
}

// TestRestoreChatPersistenceState_EmptySessionNotStampedAsResume 锁定 §8.4 窄读法
// 的诚实边界：空会话（没有可续接的前缀）不得被贴 resume 标签——否则分析侧会把
// 「无历史的全新会话」误读成「续接命中失败」。
func TestRestoreChatPersistenceState_EmptySessionNotStampedAsResume(t *testing.T) {
	empty := runtimechat.NewSession("tester")
	session := &ChatSession{}
	if err := restoreChatPersistenceState(session, &chatPersistenceState{
		loadedRuntimeSession: empty,
	}, &chatCommandOptions{}); err != nil {
		t.Fatalf("restoreChatPersistenceState: %v", err)
	}
	if _, ok := empty.GetContext(agent.CacheLineageModeSessionContextKey); ok {
		t.Fatal("empty restored session must not be stamped as resume")
	}
}

// TestRestoreChatPersistenceState_DisarmsActiveGoal 锁定 G4 的启动期覆盖：
// --session/--resume（bootstrap 恢复，含启动选择器）必须与进程内 /resume、
// resume-latest 同语义——含 active goal 的历史会话恢复后默认不自动续跑；
// 非 active goal 不置闸。2026-10-18 真机复现缺口：--session 启动未 disarm。
func TestRestoreChatPersistenceState_DisarmsActiveGoal(t *testing.T) {
	activeSession := runtimechat.NewSession("tester")
	goal, err := runtimegoal.NewSessionGoal(activeSession.ID, "keep shipping", time.Now())
	require.NoError(t, err)
	require.NoError(t, runtimegoal.NewMetadataStore().Put(activeSession, goal))

	session := &ChatSession{}
	require.NoError(t, restoreChatPersistenceState(session, &chatPersistenceState{
		loadedRuntimeSession: activeSession,
	}, &chatCommandOptions{}))
	require.True(t, session.goalContinuationDisarmed.Load(),
		"bootstrap resume of a session with an active goal must disarm auto-continuation")

	completedSession := runtimechat.NewSession("tester")
	completedGoal, err := runtimegoal.NewSessionGoal(completedSession.ID, "already done", time.Now())
	require.NoError(t, err)
	completedGoal.Status = runtimegoal.StatusComplete
	completedGoal.CompletedBy = "user"
	require.NoError(t, runtimegoal.NewMetadataStore().Put(completedSession, completedGoal))

	session2 := &ChatSession{}
	require.NoError(t, restoreChatPersistenceState(session2, &chatPersistenceState{
		loadedRuntimeSession: completedSession,
	}, &chatCommandOptions{}))
	require.False(t, session2.goalContinuationDisarmed.Load(),
		"restore without an active goal must not disarm")
}

func TestRestoreChatPersistenceState_LoadedSessionRestoresCanonicalHistory(t *testing.T) {
	storage, err := runtimechat.NewSQLiteSessionStorage(runtimechat.DefaultPersistentSessionStorageConfig(t.TempDir()))
	require.NoError(t, err)
	manager := runtimechat.NewSessionManager(storage, &runtimechat.SessionManagerConfig{
		TTL:             24 * time.Hour,
		CleanupInterval: 0,
		AutoArchive:     false,
	})
	t.Cleanup(manager.Stop)

	ctx := context.Background()
	runtimeSession, err := manager.Create(ctx, "tester")
	require.NoError(t, err)
	const messageCount = 150
	messages := make([]runtimetypes.Message, 0, messageCount)
	for i := 0; i < messageCount; i++ {
		if i%2 == 0 {
			messages = append(messages, *runtimetypes.NewUserMessage(fmt.Sprintf("user %d", i)))
		} else {
			messages = append(messages, *runtimetypes.NewAssistantMessage(fmt.Sprintf("assistant %d", i)))
		}
	}
	runtimeSession.ReplaceHistory(messages)
	require.NoError(t, storage.Save(ctx, runtimeSession))
	loaded, err := manager.Get(ctx, runtimeSession.ID)
	require.NoError(t, err)
	require.Equal(t, messageCount, len(loaded.History), "loaded session must expose the lossless prompt projection")

	chatSession := &ChatSession{
		SessionManager: manager,
		SessionUserID:  "tester",
	}
	require.NoError(t, restoreChatPersistenceState(chatSession, &chatPersistenceState{
		loadedRuntimeSession: loaded,
	}, &chatCommandOptions{}))
	require.Len(t, chatSession.ResumeHistory, messageCount,
		"bootstrap resume must load canonical history instead of the compact projection")
	require.Equal(t, "user 0", chatSession.ResumeHistory[0].Content)
	require.Equal(t, "assistant 149", chatSession.ResumeHistory[messageCount-1].Content)
}

func TestRestoreChatPersistenceState_LoadedSessionRestoresExplicitContextUsage(t *testing.T) {
	runtimeSession := runtimechat.NewSession("tester")
	if runtimeSession.Metadata.Context == nil {
		runtimeSession.Metadata.Context = make(map[string]interface{})
	}
	runtimeSession.Metadata.Context[chatRuntimeContextContextTokenCount] = 4321
	runtimeSession.Metadata.Context[chatRuntimeContextContextWindowTokenCount] = 128000
	runtimeSession.Metadata.Context[chatRuntimeContextTurnContextTokenCount] = 987

	session := &ChatSession{}
	err := restoreChatPersistenceState(session, &chatPersistenceState{
		loadedRuntimeSession: runtimeSession,
	}, &chatCommandOptions{})
	if err != nil {
		t.Fatalf("restoreChatPersistenceState: %v", err)
	}
	if session.ContextTokenCount != 4321 || session.ContextWindowTokenCount != 128000 || session.TurnContextTokenCount != 987 {
		t.Fatalf("expected explicit restored context usage, got ctx=%d window=%d turn=%d",
			session.ContextTokenCount, session.ContextWindowTokenCount, session.TurnContextTokenCount)
	}
}

func TestSyncAndRestoreChatTokenCountRoundTrip(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}

	session := &ChatSession{
		ProviderName:            "codex_ee",
		Provider:                config.Provider{Protocol: "codex"},
		Config:                  &config.Config{ConfigFilePath: filepath.Join(t.TempDir(), "config.yaml")},
		Model:                   "gpt-5.2-code",
		SessionManager:          manager,
		RuntimeSession:          runtimeSession,
		TokenCount:              1234,
		ContextTokenCount:       321,
		ContextWindowTokenCount: 128000,
		TurnContextTokenCount:   654,
		Messages: []runtimetypes.Message{
			*runtimetypes.NewUserMessage("hello"),
			*runtimetypes.NewAssistantMessage("world"),
		},
	}

	if err := syncRuntimeSessionFromChat(session); err != nil {
		t.Fatalf("syncRuntimeSessionFromChat: %v", err)
	}

	cloned, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if got, ok := runtimeSessionContextInt(cloned, chatRuntimeContextTokenCount); !ok || got != 1234 {
		t.Fatalf("expected persisted token count 1234, got ok=%v value=%d", ok, got)
	}
	if got, ok := runtimeSessionContextInt(cloned, chatRuntimeContextContextTokenCount); !ok || got != 321 {
		t.Fatalf("expected persisted context token count 321, got ok=%v value=%d", ok, got)
	}
	if got, ok := runtimeSessionContextInt(cloned, chatRuntimeContextContextWindowTokenCount); !ok || got != 128000 {
		t.Fatalf("expected persisted context window token count 128000, got ok=%v value=%d", ok, got)
	}
	if got, ok := runtimeSessionContextInt(cloned, chatRuntimeContextTurnContextTokenCount); !ok || got != 654 {
		t.Fatalf("expected persisted turn context token count 654, got ok=%v value=%d", ok, got)
	}
	if got := runtimeSessionContextString(cloned, sessionmeta.ConfigFile); got != session.Config.ConfigFilePath {
		t.Fatalf("expected persisted config file %q, got %q", session.Config.ConfigFilePath, got)
	}
	if got := runtimeSessionContextString(cloned, sessionmeta.LegacyAICLIConfigFile); got != session.Config.ConfigFilePath {
		t.Fatalf("expected persisted legacy config file %q, got %q", session.Config.ConfigFilePath, got)
	}

	restored := &ChatSession{}
	if err := restoreChatStateFromRuntimeSession(restored, cloned); err != nil {
		t.Fatalf("restoreChatStateFromRuntimeSession: %v", err)
	}
	if restored.TokenCount != 1234 {
		t.Fatalf("expected restored token count 1234, got %d", restored.TokenCount)
	}
	if restored.ContextTokenCount != 321 || restored.ContextWindowTokenCount != 128000 || restored.TurnContextTokenCount != 654 {
		t.Fatalf("expected restored explicit context token usage, got ctx=%d window=%d turn=%d",
			restored.ContextTokenCount, restored.ContextWindowTokenCount, restored.TurnContextTokenCount)
	}
}

// TestSyncRuntimeSessionFromChatPreservesLoopContextAnchor pins the 2026-10-11
// verification finding: the CLI post-turn sync must not clobber the
// loop-written structured context anchor (prompt identity present) with the
// display-oriented ContextTokenCount, while legacy sessions without a
// structured anchor keep the historical write-back.
func TestSyncRuntimeSessionFromChatPreservesLoopContextAnchor(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	if runtimeSession.Metadata.Context == nil {
		runtimeSession.Metadata.Context = make(map[string]interface{})
	}
	// Simulate the loop-written anchor: provider InputTotal + prompt identity.
	runtimeSession.Metadata.Context["aicli_context_token_fingerprint"] = "fp-loop-anchor"
	runtimeSession.Metadata.Context[chatRuntimeContextContextTokenCount] = 24523

	session := &ChatSession{
		ProviderName:      "codex_ee",
		Provider:          config.Provider{Protocol: "codex"},
		Config:            &config.Config{ConfigFilePath: filepath.Join(t.TempDir(), "config.yaml")},
		Model:             "gpt-5.2-code",
		SessionManager:    manager,
		RuntimeSession:    runtimeSession,
		ContextTokenCount: 24559, // display total; must NOT overwrite the anchor
		Messages: []runtimetypes.Message{
			*runtimetypes.NewUserMessage("hello"),
			*runtimetypes.NewAssistantMessage("world"),
		},
	}
	if err := syncRuntimeSessionFromChat(session); err != nil {
		t.Fatalf("syncRuntimeSessionFromChat: %v", err)
	}
	cloned, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if got, ok := runtimeSessionContextInt(cloned, chatRuntimeContextContextTokenCount); !ok || got != 24523 {
		t.Fatalf("loop anchor must survive the CLI sync, got ok=%v value=%d", ok, got)
	}

	// Legacy sessions without a structured anchor keep the historical write-back.
	legacy, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create(legacy): %v", err)
	}
	legacySession := &ChatSession{
		ProviderName:      "codex_ee",
		Provider:          config.Provider{Protocol: "codex"},
		Config:            &config.Config{ConfigFilePath: filepath.Join(t.TempDir(), "config.yaml")},
		Model:             "gpt-5.2-code",
		SessionManager:    manager,
		RuntimeSession:    legacy,
		ContextTokenCount: 321,
		Messages: []runtimetypes.Message{
			*runtimetypes.NewUserMessage("hello"),
		},
	}
	if err := syncRuntimeSessionFromChat(legacySession); err != nil {
		t.Fatalf("syncRuntimeSessionFromChat(legacy): %v", err)
	}
	clonedLegacy, err := manager.Get(context.Background(), legacy.ID)
	if err != nil {
		t.Fatalf("manager.Get(legacy): %v", err)
	}
	if got, ok := runtimeSessionContextInt(clonedLegacy, chatRuntimeContextContextTokenCount); !ok || got != 321 {
		t.Fatalf("legacy sessions must keep the write-back, got ok=%v value=%d", ok, got)
	}
}

// TestSyncRuntimeSessionFromChatAlignsStaleCanonicalContextCount pins the
// 2026-10-12 fix: when a structured anchor exists, a stale canonical twin
// (written before the anchor appeared) must be aligned with the loop anchor
// during sync — canonical-first readers (status bar / restore) otherwise
// resolve the stale value (observed: status bar stuck at "Context 0%").
func TestSyncRuntimeSessionFromChatAlignsStaleCanonicalContextCount(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	if runtimeSession.Metadata.Context == nil {
		runtimeSession.Metadata.Context = make(map[string]interface{})
	}
	// Live loop anchor (legacy key) + stale canonical twin (pre-anchor value).
	runtimeSession.Metadata.Context["aicli_context_token_fingerprint"] = "fp-loop-anchor"
	runtimeSession.Metadata.Context[chatRuntimeContextContextTokenCount] = 358568
	runtimeSession.Metadata.Context[sessionmeta.ContextTokenCount] = 2395

	session := &ChatSession{
		ProviderName:      "codex_ee",
		Provider:          config.Provider{Protocol: "codex"},
		Config:            &config.Config{ConfigFilePath: filepath.Join(t.TempDir(), "config.yaml")},
		Model:             "gpt-5.2-code",
		SessionManager:    manager,
		RuntimeSession:    runtimeSession,
		ContextTokenCount: 301548, // display total; must NOT overwrite the anchor
		Messages: []runtimetypes.Message{
			*runtimetypes.NewUserMessage("hello"),
			*runtimetypes.NewAssistantMessage("world"),
		},
	}
	if err := syncRuntimeSessionFromChat(session); err != nil {
		t.Fatalf("syncRuntimeSessionFromChat: %v", err)
	}
	cloned, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	// Canonical-first resolution must now return the live anchor, not 2395.
	if got, ok := runtimeSessionContextInt(cloned, chatRuntimeContextContextTokenCount); !ok || got != 358568 {
		t.Fatalf("canonical-first read must resolve to the live anchor, got ok=%v value=%d", ok, got)
	}
	if got := resolveChatStatusContextUsedTokens(&ChatSession{RuntimeSession: cloned}); got != 358568 {
		t.Fatalf("status read must use the live anchor, got %d", got)
	}
}

func TestRestoreChatStateFromRuntimeSessionClearsMissingTokenCount(t *testing.T) {
	runtimeSession := runtimechat.NewSession("tester")
	runtimeSession.AddMessage(*runtimetypes.NewUserMessage("hello"))
	if runtimeSession.Metadata.Context == nil {
		runtimeSession.Metadata.Context = make(map[string]interface{})
	}
	delete(runtimeSession.Metadata.Context, chatRuntimeContextTokenCount)

	session := &ChatSession{TokenCount: 98765}
	if err := restoreChatStateFromRuntimeSession(session, runtimeSession); err != nil {
		t.Fatalf("restoreChatStateFromRuntimeSession: %v", err)
	}
	if session.TokenCount != 0 {
		t.Fatalf("expected missing token metadata to clear cumulative used tokens, got %d", session.TokenCount)
	}
}

func TestSyncRuntimeSessionBackIntoCLI_AllowsHistorySnapshotToLowerAfterShrink(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	runtimeSession.ReplaceHistory([]runtimetypes.Message{
		*runtimetypes.NewSystemMessage("You are helpful."),
		*runtimetypes.NewUserMessage("hello"),
		*runtimetypes.NewAssistantMessage("world"),
	})
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextWindowTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextTurnContextTokenCount)
	if err := manager.Update(context.Background(), runtimeSession); err != nil {
		t.Fatalf("manager.Update: %v", err)
	}

	session := &ChatSession{
		ProviderName:            "test-provider",
		Provider:                config.Provider{Protocol: "openai"},
		Model:                   "test-model",
		SessionManager:          manager,
		RuntimeSession:          runtimeSession,
		SessionUserID:           userID,
		ContextTokenCount:       23099,
		ContextWindowTokenCount: 270000,
	}

	if err := syncRuntimeSessionBackIntoCLI(session); err != nil {
		t.Fatalf("syncRuntimeSessionBackIntoCLI: %v", err)
	}

	expectedContextTokens := countChatContextTokensForMessages(session, session.Messages)
	if expectedContextTokens <= 0 || expectedContextTokens >= 23099 {
		t.Fatalf("expected lower positive history estimate, got %d", expectedContextTokens)
	}
	if session.ContextTokenCount != expectedContextTokens {
		t.Fatalf("expected history shrink to lower active context snapshot, got %d want %d", session.ContextTokenCount, expectedContextTokens)
	}
	if session.ContextWindowTokenCount != 270000 {
		t.Fatalf("expected runtime-observed context window to survive restore, got %d", session.ContextWindowTokenCount)
	}

	stored, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if got, ok := runtimeSessionContextInt(stored, chatRuntimeContextContextTokenCount); !ok || got != expectedContextTokens {
		t.Fatalf("expected persisted lowered context token count %d, got ok=%v value=%d", expectedContextTokens, ok, got)
	}
	if got, ok := runtimeSessionContextInt(stored, chatRuntimeContextContextWindowTokenCount); !ok || got != 270000 {
		t.Fatalf("expected persisted context window token count 270000, got ok=%v value=%d", ok, got)
	}
}

func TestSyncRuntimeSessionBackIntoCLI_RecomputesContextSnapshotWhenNoObservedUsage(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	runtimeSession.ReplaceHistory([]runtimetypes.Message{
		*runtimetypes.NewSystemMessage("You are helpful."),
		*runtimetypes.NewUserMessage("hello"),
		*runtimetypes.NewAssistantMessage("world"),
	})
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextWindowTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextTurnContextTokenCount)
	if err := manager.Update(context.Background(), runtimeSession); err != nil {
		t.Fatalf("manager.Update: %v", err)
	}

	session := &ChatSession{
		ProviderName:            "test-provider",
		Provider:                config.Provider{Protocol: "openai"},
		Model:                   "test-model",
		SessionManager:          manager,
		RuntimeSession:          runtimeSession,
		SessionUserID:           userID,
		ContextWindowTokenCount: 270000,
	}

	if err := syncRuntimeSessionBackIntoCLI(session); err != nil {
		t.Fatalf("syncRuntimeSessionBackIntoCLI: %v", err)
	}

	expectedContextTokens := countChatContextTokensForMessages(session, session.Messages)
	if expectedContextTokens <= 0 {
		t.Fatalf("expected test history to produce context tokens, got %d", expectedContextTokens)
	}
	if session.ContextTokenCount != expectedContextTokens {
		t.Fatalf("expected context snapshot from runtime history, got %d want %d", session.ContextTokenCount, expectedContextTokens)
	}
	if session.ContextWindowTokenCount != 270000 {
		t.Fatalf("expected runtime-observed context window to survive restore, got %d", session.ContextWindowTokenCount)
	}
}

func TestSyncRuntimeSessionBackIntoCLI_DoesNotUseTurnAggregateAsHistoryHighWater(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	runtimeSession.ReplaceHistory([]runtimetypes.Message{
		*runtimetypes.NewSystemMessage("You are helpful."),
		*runtimetypes.NewUserMessage("hello"),
		*runtimetypes.NewAssistantMessage("world"),
	})
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextWindowTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextTurnContextTokenCount)
	if err := manager.Update(context.Background(), runtimeSession); err != nil {
		t.Fatalf("manager.Update: %v", err)
	}

	session := &ChatSession{
		ProviderName:            "test-provider",
		Provider:                config.Provider{Protocol: "openai"},
		Model:                   "test-model",
		SessionManager:          manager,
		RuntimeSession:          runtimeSession,
		SessionUserID:           userID,
		ContextTokenCount:       23099,
		ContextWindowTokenCount: 270000,
		TurnContextTokenCount:   23099,
	}

	if err := syncRuntimeSessionBackIntoCLI(session); err != nil {
		t.Fatalf("syncRuntimeSessionBackIntoCLI: %v", err)
	}

	expectedContextTokens := countChatContextTokensForMessages(session, session.Messages)
	if expectedContextTokens <= 0 || expectedContextTokens >= 23099 {
		t.Fatalf("expected lower positive history estimate, got %d", expectedContextTokens)
	}
	if session.ContextTokenCount != expectedContextTokens {
		t.Fatalf("expected turn aggregate not to re-inflate history snapshot, got %d want %d", session.ContextTokenCount, expectedContextTokens)
	}
	if session.ContextWindowTokenCount != 270000 {
		t.Fatalf("expected runtime-observed context window to survive restore, got %d", session.ContextWindowTokenCount)
	}

	stored, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if got, ok := runtimeSessionContextInt(stored, chatRuntimeContextContextTokenCount); !ok || got != expectedContextTokens {
		t.Fatalf("expected persisted history context token count %d, got ok=%v value=%d", expectedContextTokens, ok, got)
	}
}

func TestSyncRuntimeSessionBackIntoCLI_PreservesProviderContextSnapshotAfterHistorySync(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	runtimeSession.ReplaceHistory([]runtimetypes.Message{
		*runtimetypes.NewSystemMessage("You are helpful."),
		*runtimetypes.NewUserMessage("hello"),
		*runtimetypes.NewAssistantMessage("world"),
	})
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextWindowTokenCount)
	if err := manager.Update(context.Background(), runtimeSession); err != nil {
		t.Fatalf("manager.Update: %v", err)
	}

	session := &ChatSession{
		ProviderName:                    "test-provider",
		Provider:                        config.Provider{Protocol: "openai"},
		Model:                           "test-model",
		SessionManager:                  manager,
		RuntimeSession:                  runtimeSession,
		SessionUserID:                   userID,
		ContextWindowTokenCount:         270000,
		providerContextTokenCount:       24762,
		providerContextWindowTokenCount: 270000,
	}

	if err := syncRuntimeSessionBackIntoCLI(session); err != nil {
		t.Fatalf("syncRuntimeSessionBackIntoCLI: %v", err)
	}

	if session.ContextTokenCount != 24762 {
		t.Fatalf("expected provider usage snapshot to survive history sync, got %d", session.ContextTokenCount)
	}
	if session.ContextWindowTokenCount != 270000 {
		t.Fatalf("expected provider context window to survive history sync, got %d", session.ContextWindowTokenCount)
	}
	stored, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if got, ok := runtimeSessionContextInt(stored, chatRuntimeContextContextTokenCount); !ok || got != 24762 {
		t.Fatalf("expected persisted provider context token count 24762, got ok=%v value=%d", ok, got)
	}
}

func TestSyncRuntimeSessionBackIntoCLIAfterFailureDoesNotInferContextFromFailedPrompt(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	runtimeSession.ReplaceHistory([]runtimetypes.Message{
		*runtimetypes.NewUserMessage("failed prompt that never reached a usable provider response"),
	})
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextTokenCount)
	delete(runtimeSession.Metadata.Context, chatRuntimeContextContextWindowTokenCount)
	if err := manager.Update(context.Background(), runtimeSession); err != nil {
		t.Fatalf("manager.Update: %v", err)
	}

	session := &ChatSession{
		ProviderName:   "CODEX_04",
		Provider:       config.Provider{Protocol: "codex"},
		Model:          "gpt-5.4",
		SessionManager: manager,
		RuntimeSession: runtimeSession,
		SessionUserID:  userID,
	}

	if err := syncRuntimeSessionBackIntoCLIAfterFailure(session); err != nil {
		t.Fatalf("syncRuntimeSessionBackIntoCLIAfterFailure: %v", err)
	}
	if session.ContextTokenCount != 0 {
		t.Fatalf("expected failed provider request not to infer active context from prompt history, got %d", session.ContextTokenCount)
	}
	stored, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if got, ok := runtimeSessionContextInt(stored, chatRuntimeContextContextTokenCount); ok {
		t.Fatalf("expected persisted failed session to omit active context token count, got %d", got)
	}
}

func TestSyncRuntimeSessionBackIntoCLIClearsTokenCountWhenRuntimeMetadataCleared(t *testing.T) {
	manager, userID, _, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	runtimeSession.ReplaceHistory([]runtimetypes.Message{
		*runtimetypes.NewSystemMessage("You are helpful."),
		*runtimetypes.NewUserMessage("hello"),
		*runtimetypes.NewAssistantMessage("world"),
	})
	delete(runtimeSession.Metadata.Context, chatRuntimeContextTokenCount)
	if err := manager.Update(context.Background(), runtimeSession); err != nil {
		t.Fatalf("manager.Update: %v", err)
	}

	session := &ChatSession{
		ProviderName:   "test-provider",
		Provider:       config.Provider{Protocol: "openai"},
		Model:          "test-model",
		SessionManager: manager,
		RuntimeSession: runtimeSession,
		SessionUserID:  userID,
		TokenCount:     98765,
	}

	if err := syncRuntimeSessionBackIntoCLI(session); err != nil {
		t.Fatalf("syncRuntimeSessionBackIntoCLI: %v", err)
	}
	if session.TokenCount != 0 {
		t.Fatalf("expected cleared runtime token metadata to reset cumulative used tokens, got %d", session.TokenCount)
	}
	stored, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get: %v", err)
	}
	if got, ok := runtimeSessionContextInt(stored, chatRuntimeContextTokenCount); ok {
		t.Fatalf("expected synced runtime session to omit cleared token metadata, got %d", got)
	}
}

func TestBootstrapChatSession_CreatesRuntimeConversation(t *testing.T) {
	cfg := &config.Config{}
	manager, userID, dir, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	session, cleanup, err := bootstrapChatSession(cfg, &chatCommandOptions{
		NoInteractive:            true,
		OutputFormat:             "json",
		DisableTools:             true,
		SessionTitleFlag:         "new conversation",
		SessionFeaturesRequested: true,
	}, nil, &chatPersistenceState{
		runtimeSessionManager: manager,
		sessionUserID:         userID,
		resolvedSessionDir:    dir,
	}, &chatRuntimeState{
		providerName:    "codex_ee",
		provider:        config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		adapter:         &adapter.CodexAdapter{},
		modelName:       "gpt-5.2-code",
		reasoningEffort: "medium",
		shouldStream:    false,
		baseURL:         "https://example.com/v1/responses",
		retryCfg:        defaultRetryConfig(),
		requestTimeout:  15 * time.Second,
	})
	if err != nil {
		t.Fatalf("bootstrapChatSession: %v", err)
	}
	if cleanup == nil {
		t.Fatal("expected cleanup function")
	}
	defer cleanup()

	if session.RuntimeSession == nil {
		t.Fatal("expected runtime session to be created")
	}
	if session.RuntimeSession.Metadata.Title != "new conversation" {
		t.Fatalf("expected session title to be persisted, got %q", session.RuntimeSession.Metadata.Title)
	}
	if session.SessionManager == nil || session.SessionUserID != userID {
		t.Fatalf("expected persistence metadata, got %+v", session)
	}
}

func TestBootstrapChatSession_UsesActorExecutorByDefault(t *testing.T) {
	// 指向一份空 runtime 配置：bootstrap 的默认持久化语义（session dir 惰性
	// store）不应被仓库 configs/runtime.yaml 中的 server 专用 storePath 改变。
	// 同时隔离用户主目录：任何回退到真实 ~/.aicli 配置/状态的路径都会让
	// 该断言依赖运行环境（历史 flake 根因，见 docs/plan §16.4）。
	home := isolateInitHome(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// MCP 配置同样必须隔离：本用例走 bootstrapChatSession → discoverChatCapabilities
	// → prepareChatMCPManager，而 MCP 路径解析会按 cwd 回退到仓库真实的
	// configs/mcp.yaml。命中后会建连并写进进程全局 MCPManagerInstance，随后泄漏给
	// 同包后续用例——skill 侧因此拿到「纯 MCP 工具面」，把依赖 builtin 工具的 skill
	// 静默跳过（这正是 skills 侧 imagegen 类用例在整包运行下失败的根因）。
	// 指向一份不存在的临时文件：走「配置缺失 → 不初始化 MCP」分支，且不依赖仓库状态。
	isolateProcessMCPManager(t)
	configPath := filepath.Join(t.TempDir(), "runtime.json")
	require.NoError(t, os.WriteFile(configPath, []byte("{}"), 0o600))
	cfg := &config.Config{
		SkillsRuntime: &config.SkillsRuntimeConfig{ConfigFile: configPath},
		AICLI: &config.AICLIConfig{
			MCP: &config.AICLIMCPConfig{ConfigFile: filepath.Join(t.TempDir(), "absent-mcp.yaml")},
		},
	}
	manager, userID, dir, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	session, cleanup, err := bootstrapChatSession(cfg, &chatCommandOptions{
		NoInteractive:            true,
		OutputFormat:             "json",
		DisableTools:             false,
		SessionFeaturesRequested: true,
	}, nil, &chatPersistenceState{
		runtimeSessionManager: manager,
		sessionUserID:         userID,
		resolvedSessionDir:    dir,
	}, &chatRuntimeState{
		providerName:    "codex_ee",
		provider:        config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		adapter:         &adapter.CodexAdapter{},
		modelName:       "gpt-5.2-code",
		reasoningEffort: "medium",
		shouldStream:    false,
		baseURL:         "https://example.com/v1/responses",
		retryCfg:        defaultRetryConfig(),
		requestTimeout:  15 * time.Second,
	})
	if err != nil {
		t.Fatalf("bootstrapChatSession: %v", err)
	}
	if cleanup == nil {
		t.Fatal("expected cleanup function")
	}
	defer cleanup()

	if session.ChatExecutor == nil {
		t.Fatal("expected chat executor")
	}
	if got := reflect.TypeOf(session.ChatExecutor).String(); got != "*commands.aicliActorChatExecutor" {
		t.Fatalf("expected actor executor, got %s", got)
	}

	sessionValue := reflect.ValueOf(session).Elem()
	hostField := sessionValue.FieldByName("LocalRuntimeHost")
	if !hostField.IsValid() {
		t.Fatalf("expected ChatSession to expose LocalRuntimeHost")
	}
	if hostField.IsNil() {
		t.Fatal("expected LocalRuntimeHost to be initialized")
	}

	hostValue := hostField.Elem()
	sessionHub := hostValue.FieldByName("SessionHub")
	if !sessionHub.IsValid() || sessionHub.IsNil() {
		t.Fatal("expected local runtime host to include SessionHub")
	}

	require.NotNil(t, session.LocalRuntimeHost)
	require.NotNil(t, session.LocalRuntimeHost.TeamStore)
	teamStore, ok := session.LocalRuntimeHost.TeamStore.(*team.SQLiteStore)
	require.True(t, ok)
	require.False(t, teamStore.Opened(), "new chat bootstrap must keep team store closed")
	teamPath := filepath.Join(dir, "runtime", "team_store.sqlite")
	_, statErr := os.Stat(teamPath)
	require.True(t, os.IsNotExist(statErr), "bootstrap must not create team_store.sqlite early")
	require.Equal(t, teamPath, teamStore.Path())

	runtimeStore, ok := session.LocalRuntimeHost.RuntimeStore.(*runtimechat.SQLiteRuntimeStore)
	require.True(t, ok, "expected sqlite runtime store")
	require.False(t, runtimeStore.Opened(), "new chat bootstrap must keep session runtime store closed")
	runtimePath := filepath.Join(dir, "runtime", "session_runtime.sqlite")
	_, statErr = os.Stat(runtimePath)
	require.True(t, os.IsNotExist(statErr), "bootstrap must not create session_runtime.sqlite early")
	require.Equal(t, runtimePath, runtimeStore.Path())

	require.NotNil(t, session.LocalRuntimeHost.AgentControl)
	agentControlPath := filepath.Join(dir, "runtime", "agent_control.sqlite")
	_, statErr = os.Stat(agentControlPath)
	require.True(t, os.IsNotExist(statErr), "bootstrap must not create agent_control.sqlite early")
	if mailbox, ok := session.LocalRuntimeHost.AgentControl.MailboxStore.(interface{ Opened() bool }); ok {
		require.False(t, mailbox.Opened(), "new chat bootstrap must keep agent control mailbox store closed")
	}
	if agentStore, ok := session.LocalRuntimeHost.AgentControl.AgentStore.(interface{ Opened() bool }); ok {
		require.False(t, agentStore.Opened(), "new chat bootstrap must keep agent control agent store closed")
	}

	artifactPath := filepath.Join(dir, "runtime", "artifacts.sqlite")
	_, statErr = os.Stat(artifactPath)
	require.True(t, os.IsNotExist(statErr), "bootstrap must not create artifacts.sqlite early")

	require.NotNil(t, session.LocalRuntimeHost.Background)
	backgroundPath := filepath.Join(dir, "runtime", "background.sqlite")
	_, statErr = os.Stat(backgroundPath)
	require.True(t, os.IsNotExist(statErr), "bootstrap must not create background.sqlite early")
	backgroundLogDir := filepath.Join(dir, "runtime", "background_logs")
	_, statErr = os.Stat(backgroundLogDir)
	require.True(t, os.IsNotExist(statErr), "bootstrap must not create background_logs early")
}

func TestBootstrapChatSession_DisableToolsUsesActorExecutorWithEmptyToolSurface(t *testing.T) {
	cfg := &config.Config{}
	manager, userID, dir, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	session, cleanup, err := bootstrapChatSession(cfg, &chatCommandOptions{
		NoInteractive:            true,
		OutputFormat:             "json",
		DisableTools:             true,
		SessionFeaturesRequested: true,
	}, nil, &chatPersistenceState{
		runtimeSessionManager: manager,
		sessionUserID:         userID,
		resolvedSessionDir:    dir,
	}, &chatRuntimeState{
		providerName:    "codex_ee",
		provider:        config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		adapter:         &adapter.CodexAdapter{},
		modelName:       "gpt-5.2-code",
		reasoningEffort: "medium",
		shouldStream:    false,
		baseURL:         "https://example.com/v1/responses",
		retryCfg:        defaultRetryConfig(),
		requestTimeout:  15 * time.Second,
	})
	if err != nil {
		t.Fatalf("bootstrapChatSession: %v", err)
	}
	if cleanup == nil {
		t.Fatal("expected cleanup function")
	}
	defer cleanup()

	if session.ChatExecutor == nil {
		t.Fatal("expected chat executor")
	}
	if got := reflect.TypeOf(session.ChatExecutor).String(); got != "*commands.aicliActorChatExecutor" {
		t.Fatalf("expected actor executor when tools are disabled, got %s", got)
	}
	if session.LocalRuntimeHost == nil {
		t.Fatal("expected LocalRuntimeHost to be initialized when tools are disabled")
	}
	if !session.ActorFirstReady {
		t.Fatal("expected ActorFirstReady when tools are disabled")
	}
	if session.LocalRuntimeHost.ToolSurface == nil {
		t.Fatal("expected actor tool surface wrapper")
	}
	if tools := session.LocalRuntimeHost.ToolSurface.ListTools(); len(tools) != 0 {
		t.Fatalf("expected disabled tools to expose an empty actor tool surface, got %+v", tools)
	}
}

func TestBuildLocalChatToolPolicy_AllowsBrokerTeamTools(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	policy := buildLocalChatToolPolicy(&ChatSession{}, stubLocalChatToolSurface{
		tools: []runtimeskill.ToolInfo{
			{Name: "bash"},
			{Name: "edit"},
		},
	}, &toolbroker.Broker{TeamStore: store}, false)
	if policy == nil {
		t.Fatal("expected tool policy")
	}
	if !policy.AllowlistEnabled {
		t.Fatal("expected allowlist policy")
	}

	for _, name := range []string{"bash", "edit", agent.SpawnSubagentsToolName, toolbroker.ToolTeamRunCreate, toolbroker.ToolTeamTaskSpec} {
		if !policy.AllowedTools[name] {
			t.Fatalf("expected %q to be allowed, got %#v", name, policy.AllowedTools)
		}
	}
}

func TestBuildLocalChatToolPolicy_DoesNotWidenExplicitAllowlistForScheduler(t *testing.T) {
	session := &ChatSession{
		ToolPolicy: runtimepolicy.NewToolExecutionPolicy([]string{"view"}, false),
	}
	policy := buildLocalChatToolPolicy(session, stubLocalChatToolSurface{
		tools: []runtimeskill.ToolInfo{{Name: "view"}},
	}, nil, false)
	if policy == nil {
		t.Fatal("expected explicit tool policy")
	}
	// buildLocalChatToolPolicy must not mutate an explicit profile allowlist map
	// by inserting scheduler tools. 2026-10-16 起 runtime-owned 工具不再绕过
	// allowlist（见 internal/policy AllowTool）：显式名单必须自行放行目标工具
	//（或用通配），合成路径不代扩权。
	if policy.AllowedTools[agent.SpawnSubagentsToolName] {
		t.Fatal("expected explicit allowlist map not to be widened with spawn_subagents")
	}
	if err := policy.AllowTool(agent.SpawnSubagentsToolName); err == nil {
		t.Fatal("explicit allowlist must gate spawn_subagents like any other tool")
	}
	if err := policy.AllowTool("write"); err == nil {
		t.Fatal("expected non-allowlisted write to stay allowlist-gated")
	}
}

func TestBuildLocalChatToolPolicy_DisableToolsBlocksEveryDefinition(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	broker := &toolbroker.Broker{TeamStore: store}
	policy := buildLocalChatToolPolicy(&ChatSession{DisableTools: true}, stubLocalChatToolSurface{
		tools: []runtimeskill.ToolInfo{{Name: "bash"}, {Name: getGoalFunctionName}},
	}, broker, false)
	if policy == nil || !policy.AllowlistEnabled || len(policy.AllowedTools) != 0 {
		t.Fatalf("expected an enabled empty allowlist, got %#v", policy)
	}
	for _, name := range []string{"bash", getGoalFunctionName, "spawn_subagents"} {
		if policy.AllowsDefinition(name) {
			t.Fatalf("expected disabled tools policy to hide %q", name)
		}
	}
	for _, definition := range broker.Definitions() {
		if policy.AllowsDefinition(definition.Name) {
			t.Fatalf("expected disabled tools policy to hide broker definition %q", definition.Name)
		}
	}
}

func TestApplyLocalChatRuntimePersistenceDefaults_EphemeralClearsDiskStores(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Sessions.Dir = filepath.Join(t.TempDir(), "sessions")
	cfg.SessionRuntime.StorePath = "runtime.sqlite"
	cfg.SessionRuntime.StoreDSN = "file:runtime.db"
	cfg.Team.StorePath = "team.sqlite"
	cfg.Team.StoreDSN = "file:team.db"
	cfg.AgentControl.StorePath = "agent-control.sqlite"
	cfg.AgentControl.StoreDSN = "file:agent-control.db"
	cfg.AgentControl.MailboxStorePath = "mailbox.sqlite"
	cfg.AgentControl.MailboxStoreDSN = "file:mailbox.db"
	cfg.AgentControl.AgentStorePath = "agents.sqlite"
	cfg.AgentControl.AgentStoreDSN = "file:agents.db"
	cfg.Artifact.StorePath = "artifacts.sqlite"
	cfg.Artifact.StoreDSN = "file:artifacts.db"
	cfg.Background.StorePath = "background.sqlite"
	cfg.Background.StoreDSN = "file:background.db"
	cfg.Background.LogDir = "background-logs"

	applyLocalChatRuntimePersistenceDefaults(cfg, &ChatSession{Ephemeral: true}, "runtime.yaml")

	paths := []string{
		cfg.Sessions.Dir,
		cfg.SessionRuntime.StorePath, cfg.SessionRuntime.StoreDSN,
		cfg.Team.StorePath, cfg.Team.StoreDSN,
		cfg.AgentControl.StorePath, cfg.AgentControl.StoreDSN,
		cfg.AgentControl.MailboxStorePath, cfg.AgentControl.MailboxStoreDSN,
		cfg.AgentControl.AgentStorePath, cfg.AgentControl.AgentStoreDSN,
		cfg.Artifact.StorePath, cfg.Artifact.StoreDSN,
		cfg.Background.StorePath, cfg.Background.StoreDSN, cfg.Background.LogDir,
	}
	for _, value := range paths {
		if value != "" {
			t.Fatalf("expected ephemeral persistence path to be empty, got %q", value)
		}
	}
	if cfg.SessionRuntime.DefaultPersistence != "memory" {
		t.Fatalf("expected memory runtime persistence, got %q", cfg.SessionRuntime.DefaultPersistence)
	}
}

func TestBootstrapChatSession_EphemeralIgnoresPersistentRuntimePaths(t *testing.T) {
	root := t.TempDir()
	persistentRoot := filepath.Join(root, "persistent")
	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	runtimeConfig.Sessions.Dir = filepath.Join(persistentRoot, "sessions")
	runtimeConfig.SessionRuntime.StorePath = filepath.Join(persistentRoot, "session-runtime.sqlite")
	runtimeConfig.SessionRuntime.StoreDSN = "file:persistent-runtime?mode=rwc"
	runtimeConfig.Team.StorePath = filepath.Join(persistentRoot, "team.sqlite")
	runtimeConfig.Team.StoreDSN = "file:persistent-team?mode=rwc"
	runtimeConfig.AgentControl.StorePath = filepath.Join(persistentRoot, "agent-control.sqlite")
	runtimeConfig.AgentControl.StoreDSN = "file:persistent-agent-control?mode=rwc"
	runtimeConfig.AgentControl.MailboxStorePath = filepath.Join(persistentRoot, "mailbox.sqlite")
	runtimeConfig.AgentControl.MailboxStoreDSN = "file:persistent-mailbox?mode=rwc"
	runtimeConfig.AgentControl.AgentStorePath = filepath.Join(persistentRoot, "agents.sqlite")
	runtimeConfig.AgentControl.AgentStoreDSN = "file:persistent-agents?mode=rwc"
	runtimeConfig.Artifact.StorePath = filepath.Join(persistentRoot, "artifacts.sqlite")
	runtimeConfig.Artifact.StoreDSN = "file:persistent-artifacts?mode=rwc"
	runtimeConfig.Background.StorePath = filepath.Join(persistentRoot, "background.sqlite")
	runtimeConfig.Background.StoreDSN = "file:persistent-background?mode=rwc"
	runtimeConfig.Background.LogDir = filepath.Join(persistentRoot, "background-logs")

	configPayload, err := json.Marshal(runtimeConfig)
	require.NoError(t, err)
	configPath := filepath.Join(root, "runtime.json")
	require.NoError(t, os.WriteFile(configPath, configPayload, 0o600))
	cfg := &config.Config{SkillsRuntime: &config.SkillsRuntimeConfig{ConfigFile: configPath}}
	persistence := newEphemeralChatPersistenceState("ephemeral-bootstrap-user")

	session, cleanup, err := bootstrapChatSession(cfg, &chatCommandOptions{
		NoInteractive: true,
		OutputFormat:  "json",
		DisableTools:  true,
	}, nil, persistence, &chatRuntimeState{
		providerName:    "codex_ee",
		provider:        config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		adapter:         &adapter.CodexAdapter{},
		modelName:       "gpt-5.2-code",
		reasoningEffort: "medium",
		baseURL:         "https://example.com/v1/responses",
		retryCfg:        defaultRetryConfig(),
		requestTimeout:  15 * time.Second,
	})
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	t.Cleanup(func() {
		cleanup()
		persistence.runtimeSessionManager.Stop()
	})

	require.True(t, session.Ephemeral)
	require.Empty(t, session.SessionDir)
	require.NotNil(t, session.LocalRuntimeHost)
	host := session.LocalRuntimeHost
	_, memoryRuntime := host.RuntimeStore.(*runtimechat.InMemoryRuntimeStore)
	require.True(t, memoryRuntime, "ephemeral actor runtime must use an in-memory state store")
	_, sqliteTeam := host.TeamStore.(*team.SQLiteStore)
	require.True(t, sqliteTeam, "team runtime should use its in-memory SQLite implementation")
	require.Nil(t, host.AgentControl)
	require.Nil(t, host.Background)
	require.Equal(t, "memory", host.RuntimeConfig.SessionRuntime.DefaultPersistence)
	require.Empty(t, host.RuntimeConfig.Sessions.Dir)
	require.Empty(t, host.RuntimeConfig.SessionRuntime.StorePath)
	require.Empty(t, host.RuntimeConfig.SessionRuntime.StoreDSN)
	require.Empty(t, host.RuntimeConfig.Team.StorePath)
	require.Empty(t, host.RuntimeConfig.Team.StoreDSN)
	require.Empty(t, host.RuntimeConfig.AgentControl.StorePath)
	require.Empty(t, host.RuntimeConfig.Artifact.StorePath)
	require.Empty(t, host.RuntimeConfig.Background.StorePath)

	assertEphemeralRuntimePathsAbsent(t, persistentRoot)
	cleanup()
	persistence.runtimeSessionManager.Stop()
	cleanup()
	assertEphemeralRuntimePathsAbsent(t, persistentRoot)
}

func assertEphemeralRuntimePathsAbsent(t *testing.T, root string) {
	t.Helper()
	_, err := os.Stat(root)
	require.ErrorIs(t, err, os.ErrNotExist, "ephemeral bootstrap unexpectedly created %s", root)
}

func TestLoadLocalChatRuntimeConfig_DefaultsTeamStorePathToSessionRuntimeDir(t *testing.T) {
	session := &ChatSession{
		SessionDir: t.TempDir(),
		Model:      "gpt-5.2-codex",
	}

	// 显式指向一份空 runtime 配置，避免测试依赖仓库 configs/runtime.yaml
	// 的存在（仓库默认配置可能携带 server 专用 storePath，会改变默认值断言）。
	configPath := filepath.Join(t.TempDir(), "runtime.json")
	require.NoError(t, os.WriteFile(configPath, []byte("{}"), 0o600))
	cfg, err := loadLocalChatRuntimeConfig(&config.Config{
		SkillsRuntime: &config.SkillsRuntimeConfig{ConfigFile: configPath},
	}, session)
	if err != nil {
		t.Fatalf("loadLocalChatRuntimeConfig: %v", err)
	}

	expectedRuntime := filepath.Join(session.SessionDir, "runtime", "session_runtime.sqlite")
	if cfg.SessionRuntime.StorePath != expectedRuntime {
		t.Fatalf("expected session runtime store path %q, got %q", expectedRuntime, cfg.SessionRuntime.StorePath)
	}
	expected := filepath.Join(session.SessionDir, "runtime", "team_store.sqlite")
	if cfg.Team.StorePath != expected {
		t.Fatalf("expected team store path %q, got %q", expected, cfg.Team.StorePath)
	}
	expectedAgentControl := filepath.Join(session.SessionDir, "runtime", "agent_control.sqlite")
	if cfg.AgentControl.StorePath != expectedAgentControl {
		t.Fatalf("expected agent control store path %q, got %q", expectedAgentControl, cfg.AgentControl.StorePath)
	}
	if cfg.AgentControl.MailboxStorePath != "" {
		t.Fatalf("expected agent control mailbox override to be empty, got %q", cfg.AgentControl.MailboxStorePath)
	}
	if cfg.AgentControl.AgentStorePath != "" {
		t.Fatalf("expected agent control agent override to be empty, got %q", cfg.AgentControl.AgentStorePath)
	}
	expectedArtifacts := filepath.Join(session.SessionDir, "runtime", "artifacts.sqlite")
	if cfg.Artifact.StorePath != expectedArtifacts {
		t.Fatalf("expected artifact store path %q, got %q", expectedArtifacts, cfg.Artifact.StorePath)
	}
	expectedBackgroundStore := filepath.Join(session.SessionDir, "runtime", "background.sqlite")
	if cfg.Background.StorePath != expectedBackgroundStore {
		t.Fatalf("expected background store path %q, got %q", expectedBackgroundStore, cfg.Background.StorePath)
	}
	expectedBackgroundLogDir := filepath.Join(session.SessionDir, "runtime", "background_logs")
	if cfg.Background.LogDir != expectedBackgroundLogDir {
		t.Fatalf("expected background log dir %q, got %q", expectedBackgroundLogDir, cfg.Background.LogDir)
	}
}

func TestRestoreAmbientTeamBindingFromRuntimeStore(t *testing.T) {
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(16)
	require.NoError(t, runtimeStore.SaveState(context.Background(), &runtimechat.RuntimeState{
		SessionID: "lead-session",
		Status:    runtimechat.SessionIdle,
		AmbientRunMeta: &team.RunMeta{
			Team: &team.TeamRunMeta{
				TeamID:  "team-restore",
				AgentID: "lead",
			},
		},
	}))

	session := &ChatSession{
		RuntimeSession:   &runtimechat.Session{ID: "lead-session"},
		PermissionMode:   runtimepolicy.ModeDefault,
		LocalRuntimeHost: &localChatRuntimeHost{RuntimeStore: runtimeStore},
	}

	if !restoreAmbientTeamBindingFromRuntimeStore(session) {
		t.Fatal("expected ambient binding to restore")
	}
	if session.ActiveTeam == nil || session.ActiveTeam.TeamID != "team-restore" || session.ActiveTeam.AgentID != "lead" {
		t.Fatalf("unexpected restored active team: %+v", session.ActiveTeam)
	}
}

func TestRestoreLocalRuntimeHostTeamState_ReplaysTerminalTeamStateWithoutDuplicatingRuntimeEvents(t *testing.T) {
	manager, userID, dir, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}

	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer teamStore.Close()

	const (
		teamID            = "team-restore"
		teammateID        = "mate-1"
		teammateSessionID = "mate-session"
		summaryText       = "restored lead summary"
	)
	if _, err := teamStore.CreateRun(context.Background(), team.RunRecord{
		ID:            teamID,
		LeadSessionID: runtimeSession.ID,
		Status:        team.RunStatusDone,
	}); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if _, err := teamStore.UpsertRunWorker(context.Background(), team.RunWorker{
		ID:        teammateID,
		TeamID:    teamID,
		SessionID: teammateSessionID,
		State:     team.RunWorkerStateIdle,
	}); err != nil {
		t.Fatalf("UpsertTeammate: %v", err)
	}
	if _, err := teamStore.AppendTeamEvent(context.Background(), team.TeamEvent{
		Type:   "team.completed",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"status": string(team.RunStatusDone),
		},
	}); err != nil {
		t.Fatalf("AppendTeamEvent completed: %v", err)
	}
	if _, err := teamStore.AppendTeamEvent(context.Background(), team.TeamEvent{
		Type:   "team.summary",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"summary": summaryText,
		},
	}); err != nil {
		t.Fatalf("AppendTeamEvent summary: %v", err)
	}

	sessionStore := manager.GetStorage()
	teammateSession := runtimechat.NewSession(userID)
	teammateSession.ID = teammateSessionID
	require.NoError(t, sessionStore.Save(context.Background(), teammateSession))

	runtimeStore := runtimechat.NewInMemoryRuntimeStore(16)
	require.NoError(t, runtimeStore.SaveState(context.Background(), &runtimechat.RuntimeState{
		SessionID: runtimeSession.ID,
		Status:    runtimechat.SessionIdle,
		AmbientRunMeta: &team.RunMeta{
			Team: &team.TeamRunMeta{
				TeamID:  teamID,
				AgentID: "lead",
			},
		},
	}))

	session := &ChatSession{
		RuntimeSession:   runtimeSession,
		SessionManager:   manager,
		SessionUserID:    userID,
		SessionDir:       dir,
		PermissionMode:   runtimepolicy.ModeDefault,
		LocalRuntimeHost: &localChatRuntimeHost{},
	}
	host := &localChatRuntimeHost{
		RuntimeStore: runtimeStore,
		EventStore:   runtimeStore,
		EventBus:     runtimeevents.NewBusWithRetention(16),
		SessionStore: sessionStore,
		SessionUser:  userID,
		TeamStore:    teamStore,
		BaseSession:  session,
	}
	host.TeamLifecycle = newLocalTeamLifecycleService(host)
	host.SessionHub = buildCleanupTestSessionHub(t, host, sessionStore)
	host.ActorRegistry = newLocalActorRegistry(host)
	session.LocalRuntimeHost = host

	if _, err := host.SessionHub.GetOrCreate(runtimeSession.ID); err != nil {
		t.Fatalf("GetOrCreate lead: %v", err)
	}
	if _, err := host.SessionHub.GetOrCreate(teammateSessionID); err != nil {
		t.Fatalf("GetOrCreate teammate: %v", err)
	}

	restoreLocalRuntimeHostTeamState(session)

	if session.ActiveTeam == nil || session.ActiveTeam.TeamID != teamID || session.ActiveTeam.AgentID != "lead" {
		t.Fatalf("expected restored active team binding, got %+v", session.ActiveTeam)
	}

	reloaded, err := manager.Get(context.Background(), runtimeSession.ID)
	if err != nil {
		t.Fatalf("manager.Get lead: %v", err)
	}
	foundSummary := false
	for _, message := range reloaded.History {
		if strings.TrimSpace(message.Role) == "assistant" && strings.TrimSpace(message.Content) == summaryText {
			foundSummary = true
			break
		}
	}
	if !foundSummary {
		t.Fatalf("expected mirrored stored terminal summary, got %+v", reloaded.History)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		_, exists := host.SessionHub.Get(teammateSessionID)
		closedSession, loadErr := manager.Get(context.Background(), teammateSessionID)
		if !exists && loadErr == nil && closedSession != nil && closedSession.State == runtimechat.StateClosed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected teammate cleanup after restore replay, exists=%v session=%+v err=%v", exists, closedSession, loadErr)
		}
		time.Sleep(10 * time.Millisecond)
	}

	state, err := runtimeStore.LoadState(context.Background(), runtimeSession.ID)
	require.NoError(t, err)
	if state == nil || state.AmbientRunMeta != nil {
		t.Fatalf("expected ambient team state to be cleared after restore replay, got %+v", state)
	}

	events, err := runtimeSessionEvents(runtimeStore, runtimeSession.ID)
	require.NoError(t, err)
	for _, event := range events {
		if event.Type == "team.completed" || event.Type == "team.summary" {
			t.Fatalf("expected restore replay to avoid duplicating runtime events, got %+v", events)
		}
	}
}

func TestComposeLocalChatSystemPrompt_IncludesWorkspaceGuidance(t *testing.T) {
	session := &ChatSession{SystemPromptText: "Base prompt."}
	got := composeLocalChatSystemPrompt(session, nil, `E:\projects\ai\ai-gateway`)
	require.NotContains(t, got, "<environment_context>")
	env := localChatUserContext(session, `E:\projects\ai\ai-gateway`).Environment
	require.Contains(t, env, `<cwd>E:\projects\ai\ai-gateway</cwd>`)
	require.Contains(t, env, "<current_date>")
	require.Contains(t, env, "<timezone>")

	for _, want := range []string{
		"Base prompt.",
		"Shell guidance:",
		"Detected user shell:",
		"File editing guidance:",
		"Task difficulty rating and subagent delegation policy:",
		"Before decomposing or delegating work, rate the overall user request difficulty as one of: easy, normal, hard, expert.",
		"Multi-agent collaboration guidance:",
		"continue meaningful non-overlapping work in the same turn",
		"Prefer the dedicated file tools for workspace mutations.",
		"Current workspace root: E:\\projects\\ai\\ai-gateway",
		`Interpret "当前目录", ".", and relative paths as relative to the current workspace root unless the user explicitly says otherwise.`,
		"If the user asks to inspect or search the current workspace, do that directly instead of asking which current directory they mean.",
		"When planning file or directory work, only use paths that you directly confirmed from tool output in the current workspace. Do not invent sibling directories or extrapolate missing paths from naming patterns.",
		"Team collaboration tools such as team_task_spec, team_task_context, team_send, team_mailbox, and team_task_report require an active Team Run. Ordinary subagent_spawn children only support completion_requirement=none; use team_run_create + team_run_start or a Team assignment when a structured complete_task outcome is required.",
		`When calling team tools, leave teammate session_id unset unless you truly need a fixed explicit session. Never use session_id="current" for teammates.`,
		"team_run_create only creates an inert draft and returns preflight findings; it does not start work.",
		"team_run_start requires explicit user approval and starts the Run from that draft.",
		"After team_run_start returns, inspect the receipt status and use team_wait with the returned team_id",
		"continue with its next_cursor, and distinguish Team terminal state from summary readiness.",
		"Do not claim work is underway unless persisted Runtime state/events confirm it.",
		"Do not use subagent_wait or subagent_events for Team Run teammates; those tools are only for subagent_spawn children.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected system prompt to contain %q, got %q", want, got)
		}
	}
	if strings.Contains(got, "delegated work as already in progress") {
		t.Fatalf("system prompt must not assume auto_start started execution, got %q", got)
	}
	gotLower := strings.ToLower(got)
	// PowerShell 专项建议只在 Windows 分支渲染（internal/prompt/environment_context.go
	// 的 `runtime.GOOS == "windows"` 门槛），而平台说明本身在任何 OS 下都会提到
	// pwsh/PowerShell。迁移自 gateway（Windows 开发机）时这里隐含了 GOOS=windows
	// 假设，2026-09-27 改为按 <os> 判定，Windows 覆盖不变。
	if strings.Contains(gotLower, "<os>windows</os>") &&
		(strings.Contains(gotLower, "powershell") || strings.Contains(gotLower, "pwsh")) {
		if !strings.Contains(got, "Select-Object -First 200") {
			t.Fatalf("expected PowerShell guidance to mention Select-Object -First 200, got %q", got)
		}
	}
}

func TestResolveLocalWorkspacePath_ResolvesRelativeRuntimeRootAgainstCurrentDir(t *testing.T) {
	previousWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	workspaceRoot := t.TempDir()
	if err := os.Chdir(workspaceRoot); err != nil {
		t.Fatalf("os.Chdir: %v", err)
	}
	defer func() {
		_ = os.Chdir(previousWD)
	}()

	got := resolveLocalWorkspacePath(&runtimecfg.RuntimeConfig{
		Workspace: runtimecfg.WorkspaceConfig{Root: "."},
	}, &ChatSession{})

	if got != workspaceRoot {
		t.Fatalf("expected workspace root %q, got %q", workspaceRoot, got)
	}
}

type stubLocalChatToolSurface struct {
	tools []runtimeskill.ToolInfo
}

func (s stubLocalChatToolSurface) FindTool(toolName string) (runtimeskill.ToolInfo, error) {
	for _, tool := range s.tools {
		if tool.Name == toolName {
			return tool, nil
		}
	}
	return runtimeskill.ToolInfo{}, nil
}

func (s stubLocalChatToolSurface) CallTool(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, error) {
	return nil, nil
}

func (s stubLocalChatToolSurface) ListTools() []runtimeskill.ToolInfo {
	return append([]runtimeskill.ToolInfo(nil), s.tools...)
}
