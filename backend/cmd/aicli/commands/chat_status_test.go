package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestHandleCommand_StatusPrintsSessionSummaryAndDoesNotEnterChatFlow(t *testing.T) {
	baseDir := t.TempDir()
	workspaceRoot := filepath.Join(baseDir, "status-workspace")
	if err := os.MkdirAll(workspaceRoot, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "AGENTS.md"), []byte("Stay within the workspace boundary."), 0o644); err != nil {
		t.Fatalf("write agents md: %v", err)
	}

	logger := NewChatLogger("OpenAI-go-away", "openai", "gpt-5.4-mini", false, "http://localhost:8080/v1")
	scope := aicliLogScope{TurnID: "turn-1", RequestID: "req-1"}
	logger.LogResponse(scope, map[string]interface{}{
		"usage": map[string]interface{}{
			"input_tokens":  21,
			"output_tokens": 13,
			"total_tokens":  34,
		},
	}, nil, false, nil, 12)

	oldVersion := chatStatusVersion
	oldBuildTime := chatStatusBuildTime
	SetChatStatusBuildInfo("v0.128.0", "unknown")
	t.Cleanup(func() {
		chatStatusVersion = oldVersion
		chatStatusBuildTime = oldBuildTime
	})

	session := &ChatSession{
		ProviderName:      "OpenAI-go-away",
		Provider:          config.Provider{Enabled: true, Protocol: "openai", BaseURL: "http://localhost:8080"},
		Model:             "gpt-5.4-mini",
		ReasoningEffort:   "xhigh",
		BaseURL:           "http://localhost:8080/v1",
		PermissionMode:    runtimepolicy.ModeBypassPermissions,
		WorkspaceAnchor:   workspaceRoot,
		ProfileContext:    map[string]interface{}{"collaboration_mode": "default"},
		RuntimeSession:    &runtimechat.Session{ID: "019de76b-2481-7130-b902-f6166e6d2b96", State: runtimechat.StateActive},
		Logger:            logger,
		TokenCount:        2137949,
		ContextTokenCount: 3277,
		Messages:          nil,
	}

	beforeMessages := len(session.Messages)
	output := captureStdout(t, func() {
		if quit := handleCommand(session, "/status", false); quit {
			t.Fatal("expected status command not to exit")
		}
	})

	if got := len(session.Messages); got != beforeMessages {
		t.Fatalf("expected status command to avoid mutating chat messages, before=%d after=%d", beforeMessages, got)
	}

	expectedFragments := []string{
		">_ AI CLI (v0.128.0)",
		"Model:",
		"gpt-5.4-mini (reasoning xhigh)",
		"Model provider:",
		"OpenAI-go-away - http://localhost:8080/v1",
		"Directory:",
		"status-workspace",
		"Permissions:",
		"Full Access",
		"Agents.md:",
		"AGENTS.md",
		"Collaboration mode:",
		"Default",
		"Session:",
		"019de76b-2481-7130-b902-f6166e6d2b96",
		"Context used:",
		// Codex-aligned percent uses baseline (12k): used_eff=0 → 0% for small early turns.
		"3277 / 256000 (0%)",
		"Token count:",
		"2.1m",
		"Token usage:",
		"34 total (21 input + 13 output)",
		"Limits:",
		// Capability missing: surface provider default window instead of "unavailable".
		// Limits text may hard-wrap inside the fixed box; assert stable fragments.
		"256000 context tokens",
		"provider default",
		"204800",
	}
	for _, expected := range expectedFragments {
		if !strings.Contains(output, expected) {
			t.Fatalf("expected output to contain %q, got:\n%s", expected, output)
		}
	}
	// Full limits sentence should still be present once box borders / wrap gaps
	// are stripped. Hard-wrap inserts "│" between "turn" and "204800)".
	compactOutput := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return -1
		case r == '│' || r == '╭' || r == '╮' || r == '╰' || r == '╯' || r == '─':
			return -1
		default:
			return r
		}
	}, output)
	if !strings.Contains(compactOutput, "256000contexttokens(providerdefault,activeturn204800)") {
		t.Fatalf("expected collapsed limits sentence in status output, got:\n%s", output)
	}
	if !strings.Contains(output, "╭") || !strings.Contains(output, "╰") {
		t.Fatalf("expected boxed status output, got:\n%s", output)
	}
}

func TestBuildChatStatusAgentsMarkdownValue_ListsLayersInLoadOrder(t *testing.T) {
	homeDir := t.TempDir()
	projectDir := t.TempDir()
	workspace := filepath.Join(projectDir, "workspace")
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	for _, dir := range []string{filepath.Join(homeDir, ".aicli"), workspace} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	paths := []string{
		filepath.Join(homeDir, ".aicli", "AGENTS.md"),
		filepath.Join(projectDir, "AGENTS.md"),
		filepath.Join(workspace, "AGENTS.md"),
	}
	for _, path := range append(append([]string{}, paths...), filepath.Join(workspace, "AGENTS.override.md")) {
		if err := os.WriteFile(path, []byte("Instructions."), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	got := buildChatStatusAgentsMarkdownValue(&ChatSession{WorkspaceAnchor: workspace})
	if want := strings.Join(paths, ", "); got != want {
		t.Fatalf("expected all AGENTS sources in load order %q, got %q", want, got)
	}
}

func TestBuildChatStatusAgentsMarkdownValue_IgnoresOverrideOnly(t *testing.T) {
	homeDir := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	if err := os.WriteFile(filepath.Join(workspace, "AGENTS.override.md"), []byte("Ignored."), 0o644); err != nil {
		t.Fatalf("write override: %v", err)
	}
	if got := buildChatStatusAgentsMarkdownValue(&ChatSession{WorkspaceAnchor: workspace}); got != "<none>" {
		t.Fatalf("expected no AGENTS sources for override-only directory, got %q", got)
	}
}

func TestBuildChatStatusTokenCountValue_FormatsCumulativeCount(t *testing.T) {
	session := &ChatSession{TokenCount: 2137949}

	if got := buildChatStatusTokenCountValue(session); got != "2.1m" {
		t.Fatalf("expected compact cumulative token count, got %q", got)
	}
}

func TestBuildChatStatusPermissionsValueSeparatesReadOnlyFromApprovalMode(t *testing.T) {
	ordinary := &ChatSession{PermissionMode: runtimepolicy.ModeBypassPermissions}
	if got := buildChatStatusPermissionsValue(ordinary); got != "Full Access" {
		t.Fatalf("ordinary bypass session should preserve the existing label, got %q", got)
	}

	runtimeSession := runtimechat.NewSession("tester")
	runtimeSession.SetContext(toolbroker.AgentSessionContextAgentType, "explore")
	runtimeSession.SetContext(toolbroker.AgentSessionContextReadOnly, true)
	readOnly := &ChatSession{
		PermissionMode: runtimepolicy.ModeBypassPermissions,
		RuntimeSession: runtimeSession,
	}
	if got := buildChatStatusPermissionsValue(readOnly); got != chatReadOnlyApprovalBypassedLabel {
		t.Fatalf("read-only bypass session should show both capability and approval mode, got %q", got)
	}

	// The descriptive agent type alone is not treated as the enforced boundary.
	typeOnlyRuntimeSession := runtimechat.NewSession("tester")
	typeOnlyRuntimeSession.SetContext(toolbroker.AgentSessionContextAgentType, "explore")
	typeOnly := &ChatSession{
		PermissionMode: runtimepolicy.ModeBypassPermissions,
		RuntimeSession: typeOnlyRuntimeSession,
	}
	if got := buildChatStatusPermissionsValue(typeOnly); got != "Full Access" {
		t.Fatalf("agent type without the runtime read_only flag must not imply a read-only boundary, got %q", got)
	}
}

func TestBuildChatStatusSessionValueIncludesTitleAndCompactGeneration(t *testing.T) {
	runtimeSession := runtimechat.NewSession("tester")
	runtimeSession.ID = "session-status-1"
	runtimeSession.Metadata.Title = "检查登录流程为什么失败"
	runtimeSession.Metadata.Context = map[string]interface{}{
		runtimechat.ContextCompactGeneration: 2,
		runtimechat.ContextCompactRootTitle:  "检查登录流程为什么失败",
	}
	session := &ChatSession{RuntimeSession: runtimeSession}

	got := buildChatStatusSessionValue(session)
	for _, expected := range []string{
		"session-status-1",
		"检查登录流程为什么失败",
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("expected status session value to contain %q, got %q", expected, got)
		}
	}
	// Clean title + generation badge: exactly one "compact #2" occurrence.
	if strings.Count(got, "compact #2") != 1 {
		t.Fatalf("expected a single compact badge in status session value, got %q", got)
	}

	// When generation is present but the title does not embed the badge, append one.
	runtimeSession.Metadata.Title = "检查登录流程为什么失败"
	got = buildChatStatusSessionValue(session)
	if !strings.Contains(got, "检查登录流程为什么失败 · compact #2") {
		t.Fatalf("expected appended compact badge when title lacks marker, got %q", got)
	}
}

func TestBuildChatStatusBoxLines_IncludesFastModeOnlyForCodex(t *testing.T) {
	codex := &ChatSession{
		ProviderName: "codex_ee",
		Provider:     config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		Model:        "gpt-5.2-codex",
		FastMode:     true,
	}
	lines := buildChatStatusBoxLines(codex, chatStatusDefaultContentWidth)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "Fast mode:") {
		t.Fatalf("expected Fast mode row for codex, got:\n%s", joined)
	}
	if !strings.Contains(joined, "on (priority)") {
		t.Fatalf("expected Fast on (priority), got:\n%s", joined)
	}

	openai := &ChatSession{
		ProviderName: "openai",
		Provider:     config.Provider{Enabled: true, Protocol: "openai", BaseURL: "https://example.com"},
		Model:        "gpt-4.1",
		FastMode:     true,
	}
	openaiLines := strings.Join(buildChatStatusBoxLines(openai, chatStatusDefaultContentWidth), "\n")
	if strings.Contains(openaiLines, "Fast mode:") {
		t.Fatalf("expected Fast mode omitted for non-codex, got:\n%s", openaiLines)
	}
}

func TestBuildChatStatusBoxLines_KeepsLongValuesWithinContentWidth(t *testing.T) {
	// Use an absolute deep path so Directory resolves to a value longer than the box.
	longDir := filepath.Join(
		t.TempDir(),
		"very",
		"long",
		"project",
		"path",
		"that",
		"would",
		"previously",
		"expand",
		"the",
		"status",
		"box",
		"past",
		"the",
		"terminal",
		"width",
		"and",
		"make",
		"borders",
		"wrap",
		"midline",
		"status-workspace",
	)
	runtimeSession := runtimechat.NewSession("tester")
	runtimeSession.ID = "019de76b-2481-7130-b902-f6166e6d2b96"
	runtimeSession.Metadata.Title = "检查 aicli chat 中 /status 只渲染一半数据时的超长会话标题为什么会把边框撑破"

	session := &ChatSession{
		ProviderName:    "OpenAI-go-away",
		Provider:        config.Provider{Enabled: true, Protocol: "openai", BaseURL: "http://localhost:8080"},
		Model:           "gpt-5.4-mini",
		BaseURL:         "http://localhost:8080/v1/with/a/very/long/provider/path/that/should-wrap",
		PermissionMode:  runtimepolicy.ModeBypassPermissions,
		WorkspaceAnchor: longDir,
		RuntimeSession:  runtimeSession,
	}

	contentWidth := chatStatusMinimumContentWidth
	lines := buildChatStatusBoxLines(session, contentWidth)
	if len(lines) < 3 {
		t.Fatalf("expected boxed status lines, got %d", len(lines))
	}

	maxLineWidth := contentWidth + 2 // left and right box borders
	joined := strings.Join(lines, "\n")
	// Long values (session id/title, directory) hard-wrap inside the fixed box
	// width, so identity checks must tolerate mid-token line breaks and box
	// border glyphs that sit between wrapped segments.
	compact := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return -1
		case r == '│' || r == '╭' || r == '╮' || r == '╰' || r == '╯' || r == '─':
			return -1
		default:
			return r
		}
	}, joined)
	for _, expected := range []string{
		"Directory:",
		"status-workspace",
		"Session:",
		"019de76b-2481-7130-b902-f6166e6d2b96",
		"只渲染一半数据",
	} {
		if strings.Contains(joined, expected) || strings.Contains(compact, expected) {
			continue
		}
		t.Fatalf("expected wrapped status output to retain %q, got:\n%s", expected, joined)
	}

	var directoryLines int
	for _, line := range lines {
		width := ui.DisplayWidth(line)
		if width > maxLineWidth {
			t.Fatalf("status line wider than content budget (%d > %d): %q\nfull output:\n%s", width, maxLineWidth, line, joined)
		}
		if strings.Contains(line, "Directory:") || (directoryLines > 0 && strings.Contains(line, "status-workspace")) {
			directoryLines++
		}
	}
	if directoryLines < 2 {
		t.Fatalf("expected long directory value to wrap across multiple box rows, got:\n%s", joined)
	}
}

func TestPrintChatStatus_WritesThroughFixedBottomSurfaceAfterPromptClear(t *testing.T) {
	// /status must use Surface.WriteOutput after clearing the prompt so deferred
	// bottom-reserve shrink is flushed. Otherwise restoring the prompt paints
	// over Token usage / Limits / the bottom border.
	t.Setenv("NO_COLOR", "1")
	ui.SetTheme(ui.ThemeAuto)

	surface := ui.NewFixedBottomSurface(ui.NewTerminal())
	surface.EnableForTest(80, 24)

	session := &ChatSession{
		ProviderName:   "OpenAI-go-away",
		Provider:       config.Provider{Enabled: true, Protocol: "openai", BaseURL: "http://localhost:8080"},
		Model:          "gpt-5.4-mini",
		BaseURL:        "http://localhost:8080/v1",
		PermissionMode: runtimepolicy.ModeBypassPermissions,
		RuntimeSession: &runtimechat.Session{ID: "019de76b-2481-7130-b902-f6166e6d2b96", State: runtimechat.StateActive},
	}
	coord := newTestChatInteractionCoordinator(t, session)
	session.Interaction = coord
	session.Surface = surface
	coord.SetSurface(surface)
	coord.promptAdvanceFn = func() bool { return false }

	// Rebind the writer so ClearPrompt recognizes the interactive surface
	// writer and releases reserved rows.
	coord.SetWriter(os.Stdout)
	// Paint a real reserved prompt row, then mark the coordinator so
	// ClearPrompt releases it (same state as an interactive /status).
	if !surface.ShowPrompt("> ") {
		t.Fatal("expected surface prompt")
	}
	coord.promptVisible = true
	coord.promptRenderedOnSurface = true
	printChatStatus(session)

	// L3-2 后物理绘制退役：状态写入的权威观察面是合成帧，不再回放字节。
	frame := composedFrameText(surface)
	for _, expected := range []string{
		"Token usage",
		"Limits",
		"╰",
	} {
		if !strings.Contains(frame, expected) {
			t.Fatalf("expected surface status frame to contain %q, got:\n%s", expected, frame)
		}
	}
	// Owned path recomposes the full frame; assert the content is present and no
	// multi-row blank hole remains inside the status cell.
	assertNoFrameBlankRun(t, "status write", surface, "Token usage", "╰")
}

func TestBuildChatStatusContextUsedValue_UsesContextWindow(t *testing.T) {
	session := &ChatSession{
		TokenCount:              90000,
		ContextTokenCount:       90000,
		ContextWindowTokenCount: 100000,
	}

	// used_eff = 90000-12000, effective = 100000-12000 → ~89% (Codex baseline).
	if got := buildChatStatusContextUsedValue(session); got != "90000 / 100000 (89%)" {
		t.Fatalf("expected context usage percentage, got %q", got)
	}
}

func TestBuildChatStatusContextUsedValue_ClampsPercentAt100(t *testing.T) {
	session := &ChatSession{
		ContextTokenCount:       145642,
		ContextWindowTokenCount: 128000,
	}

	// Absolute counts stay unclamped; percent must never exceed 100.
	if got := buildChatStatusContextUsedValue(session); got != "145642 / 128000 (100%)" {
		t.Fatalf("expected over-window usage to clamp percent to 100, got %q", got)
	}
}

func TestBuildChatStatusLimitsValue_FallsBackToSessionWindow(t *testing.T) {
	session := &ChatSession{
		ContextWindowTokenCount: 128000,
	}

	if got := buildChatStatusLimitsValue(session); got != "128000 context tokens (session window, active turn 204800)" {
		t.Fatalf("expected limits fallback to session window, got %q", got)
	}
}

func TestBuildChatStatusLimitsValue_FallsBackToProviderDefault(t *testing.T) {
	session := &ChatSession{}

	if got := buildChatStatusLimitsValue(session); got != "256000 context tokens (provider default, active turn 204800)" {
		t.Fatalf("expected limits fallback to provider default, got %q", got)
	}
}

func TestChatStatusContextUsedPercent_MatchesCodexBaselineClamp(t *testing.T) {
	if got := chatStatusContextUsedPercent(12000, 128000); got != 0 {
		t.Fatalf("expected baseline-only usage to report 0%% used, got %d", got)
	}
	if got := chatStatusContextUsedPercent(70000, 128000); got != 50 {
		// used_eff=58000, effective=116000 → 50%
		t.Fatalf("expected mid-window usage ~50%%, got %d", got)
	}
	if got := chatStatusContextUsedPercent(200000, 128000); got != 100 {
		t.Fatalf("expected over-window usage to clamp at 100%%, got %d", got)
	}
}

// TestResolveChatStatusContextUsedTokensWithSource pins the 2026-10-12
// reader-side defense (analysis §5.2-C): when a structured loop anchor exists,
// the legacy anchor is read verbatim so a stale canonical twin cannot shadow
// it; without a structured anchor the historical canonical-first order stays.
// The resolved source is exposed for status/debug attribution (web
// used_tokens_source field).
func TestResolveChatStatusContextUsedTokensWithSource(t *testing.T) {
	anchored := runtimechat.NewSession("status-anchor-source")
	anchored.Metadata.Context = map[string]interface{}{
		runtimechat.RuntimeContextAnchorFingerprintKey: "fp-loop-anchor",
		chatRuntimeContextContextTokenCount:            358568,
		sessionmeta.ContextTokenCount:                  2395,
	}
	got, source := resolveChatStatusContextUsedTokensWithSource(&ChatSession{RuntimeSession: anchored})
	if got != 358568 || source != chatContextUsedSourceAnchorLegacy {
		t.Fatalf("structured anchor must win verbatim, got value=%d source=%q", got, source)
	}

	// Web 状态栏快照同步暴露来源字段（可观测性增强）。
	snap := buildChatWebStatusBarSnapshotForSession(&ChatSession{
		RuntimeSession:          anchored,
		ContextWindowTokenCount: 1048576,
	})
	if snap.UsedTokens != 358568 || snap.UsedTokensSource != chatContextUsedSourceAnchorLegacy {
		t.Fatalf("web statusbar must expose anchor source, got used=%d source=%q", snap.UsedTokens, snap.UsedTokensSource)
	}

	// 无结构化锚点：保持历史 canonical-first 顺序。
	canonicalOnly := runtimechat.NewSession("status-canonical-source")
	canonicalOnly.Metadata.Context = map[string]interface{}{
		chatRuntimeContextContextTokenCount: 111,
		sessionmeta.ContextTokenCount:       2395,
	}
	got, source = resolveChatStatusContextUsedTokensWithSource(&ChatSession{RuntimeSession: canonicalOnly})
	if got != 2395 || source != chatContextUsedSourceAnchorCanonical {
		t.Fatalf("canonical-first order must be preserved without a structured anchor, got value=%d source=%q", got, source)
	}

	// 无锚点：快照回退。
	got, source = resolveChatStatusContextUsedTokensWithSource(&ChatSession{ContextTokenCount: 50000})
	if got != 50000 || source != chatContextUsedSourceSnapshot {
		t.Fatalf("snapshot fallback expected, got value=%d source=%q", got, source)
	}

	// 全空：估算回退（空会话估算为 0）。
	got, source = resolveChatStatusContextUsedTokensWithSource(&ChatSession{})
	if got != 0 || source != chatContextUsedSourceEstimate {
		t.Fatalf("estimate fallback expected, got value=%d source=%q", got, source)
	}
}

// TestRestoreChatContextTokenUsagePrefersStructuredAnchor pins that the resume
// path reads the structured anchor verbatim instead of a stale canonical twin.
func TestRestoreChatContextTokenUsagePrefersStructuredAnchor(t *testing.T) {
	runtimeSession := runtimechat.NewSession("restore-anchor-source")
	runtimeSession.Metadata.Context = map[string]interface{}{
		runtimechat.RuntimeContextAnchorFingerprintKey: "fp-loop-anchor",
		chatRuntimeContextContextTokenCount:            358568,
		sessionmeta.ContextTokenCount:                  2395,
	}
	session := &ChatSession{}
	restoreChatContextTokenUsage(session, runtimeSession)
	if session.ContextTokenCount != 358568 {
		t.Fatalf("restore must prefer the structured anchor, got %d", session.ContextTokenCount)
	}
}
