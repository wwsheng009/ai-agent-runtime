package commands

import (
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
)

func TestThemePickerCommitsOnlyConfirmedAxisAfterClose(t *testing.T) {
	chatScreenTestSeamsInstall(t, true)
	prevPalette, prevMode, prevSyntax := ui.CurrentThemeName(), ui.CurrentThemeModeName(), ui.CurrentSyntaxThemeName()
	t.Cleanup(func() {
		_ = ui.ApplyThemeSelection(prevPalette, prevMode)
		_ = ui.SetSyntaxTheme(prevSyntax)
	})
	configured, path := newThemeCommandSession(t)
	session := newChatScreenTestSession(t)
	session.Config = configured.Config
	if err := ui.SetSyntaxTheme("github"); err != nil {
		t.Fatal(err)
	}
	cancel := true
	chatScreenListRunner = func(_ *ChatSession, lease ui.ScreenLease, opts ui.FullScreenListOptions) (ui.FullScreenListResult, error) {
		if !lease.Active() || opts.PreviewForItem == nil {
			t.Fatal("picker must preview within an active lease")
		}
		target := -1
		for i, item := range opts.Items {
			if opts.OnSelectionChanged != nil {
				opts.OnSelectionChanged(i)
			}
			if opts.PreviewForItem(i) == "" {
				t.Fatalf("empty preview for %q", item.Title)
			}
			if strings.HasPrefix(item.Title, "mono ") {
				target = i
			}
			if ui.CurrentThemeName() != "focus" || ui.CurrentThemeModeName() != "auto" || ui.CurrentSyntaxThemeName() != "github" {
				t.Fatalf("browsing %q changed the active theme", item.Title)
			}
		}
		if target < 0 {
			t.Fatal("mono missing")
		}
		return ui.FullScreenListResult{Index: target, Cancelled: cancel}, nil
	}
	for _, cancelled := range []bool{true, false} {
		cancel = cancelled
		spec := chatThemePickerScreenSpec(session, ThemePickerRequest{})
		out := chatScreenOpenAndApply(session, spec)
		if out.Err != nil || out.Degraded || session.Surface.LeaseActive() {
			t.Fatalf("picker failed to close: %+v", out)
		}
		name, mode := loadThemePreference(t, path)
		if cancel {
			if name != "" || mode != "" || ui.CurrentThemeName() != "focus" {
				t.Fatalf("cancel persisted %s/%s or changed the theme", name, mode)
			}
		} else if name != "mono" || mode != "auto" || ui.CurrentThemeName() != name || ui.CurrentSyntaxThemeName() != "github" {
			t.Fatalf("wrong theme after confirm: %s/%s syntax=%s", name, mode, ui.CurrentSyntaxThemeName())
		}
	}
}

func TestThemeScreenKeepsStructuredPaletteSamples(t *testing.T) {
	chatScreenTestSeamsInstall(t, true)
	session := newChatScreenTestSession(t)
	profile := style.ColorProfile{ColorProfile: render.TrueColorProfile()}
	theme := ui.ThemeContextForTheme(ui.BuildThemePreview("focus", "dark"), profile)
	chatScreenDocumentRunner = func(_ *ChatSession, _ ui.ScreenLease, opts ui.DebugOverlayOptions) error {
		if strings.Contains(opts.Body, "\x1b") || opts.Body != opts.Document.PlainText() {
			t.Fatal("plain fallback must have the same content without ANSI")
		}
		colored := style.RenderDocument(opts.Document, theme)
		if !strings.Contains(colored, "\x1b[38;2;") || !strings.Contains(colored, "Hello") {
			t.Fatal("preview lost syntax colors")
		}
		for _, name := range ui.SupportedThemePresetNames() {
			sample := render.LinesDoc(ui.ThemeSampleLine("", nil))
			ctx := ui.ThemeContextForTheme(ui.BuildThemePreview(name, ""), profile)
			if !strings.Contains(colored, style.RenderDocument(sample, ctx)) {
				t.Fatalf("missing %s sample colors", name)
			}
		}
		return nil
	}
	out := openChatScreen(session, chatScreenThemeReadOnlySpec("preview", buildChatThemePreviewDocument()))
	if out.Err != nil || out.Degraded {
		t.Fatalf("preview unavailable: %+v", out)
	}
}

func TestExecuteStructuredThemeCommandStatusListPreviewStayReadOnly(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	previousPalette := ui.CurrentThemeName()
	previousMode := ui.CurrentThemeModeName()
	previousSyntax := ui.CurrentSyntaxThemeName()
	t.Cleanup(func() {
		_ = ui.ApplyThemeSelection(previousPalette, previousMode)
		_ = ui.SetSyntaxTheme(previousSyntax)
	})
	if err := ui.ApplyThemeSelection(ui.ThemePresetFocus, ui.ThemeModeDark); err != nil {
		t.Fatal(err)
	}

	session := &ChatSession{}
	for _, command := range []string{"/theme status", "/theme list", "/theme preview"} {
		result, handled := executeStructuredThemeCommand(session, command)
		if !handled {
			t.Fatalf("%s was not handled by the structured executor", command)
		}
		if result.Screen != nil {
			t.Fatalf("%s must not open the picker: %#v", command, result.Screen)
		}
		text := strings.TrimSpace(ui.RenderDocumentPlain(result.Document()))
		if text == "" {
			t.Fatalf("%s produced an empty document", command)
		}
	}
}

func TestExecuteStructuredThemeCommandSelectWithoutSurfaceDegradesToStatus(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	previousPalette := ui.CurrentThemeName()
	previousMode := ui.CurrentThemeModeName()
	previousSyntax := ui.CurrentSyntaxThemeName()
	t.Cleanup(func() {
		_ = ui.ApplyThemeSelection(previousPalette, previousMode)
		_ = ui.SetSyntaxTheme(previousSyntax)
	})
	if err := ui.ApplyThemeSelection(ui.ThemePresetFocus, ui.ThemeModeDark); err != nil {
		t.Fatal(err)
	}

	session := &ChatSession{}
	result, handled := executeStructuredThemeCommand(session, "/theme select")
	if !handled {
		t.Fatal("/theme select was not handled by the structured executor")
	}
	if result.Screen != nil {
		t.Fatalf("/theme select without a picker-capable surface must not open the picker, got %#v", result.Screen)
	}
	text := strings.TrimSpace(ui.RenderDocumentPlain(result.Document()))
	if !strings.Contains(text, "当前明暗: dark") {
		t.Fatalf("/theme select must degrade to the status document, got:\n%s", text)
	}
}

func TestExecuteStructuredThemeCommandSetAppliesAndRendersStatus(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	previousPalette := ui.CurrentThemeName()
	previousMode := ui.CurrentThemeModeName()
	previousSyntax := ui.CurrentSyntaxThemeName()
	t.Cleanup(func() {
		_ = ui.ApplyThemeSelection(previousPalette, previousMode)
		_ = ui.SetSyntaxTheme(previousSyntax)
	})

	session := &ChatSession{}
	result, handled := executeStructuredThemeCommand(session, "/theme dark focus")
	if !handled {
		t.Fatal("/theme dark focus was not handled by the structured executor")
	}
	if result.Screen != nil {
		t.Fatalf("/theme set must not open the picker, got %#v", result.Screen)
	}
	if ui.CurrentThemeModeName() != ui.ThemeModeDark {
		t.Fatalf("expected dark mode, got %q", ui.CurrentThemeModeName())
	}
	if ui.CurrentThemeName() != ui.ThemePresetFocus {
		t.Fatalf("expected focus palette, got %q", ui.CurrentThemeName())
	}
	text := strings.TrimSpace(ui.RenderDocumentPlain(result.Document()))
	if !strings.Contains(text, "当前明暗: dark") || !strings.Contains(text, "当前配色: focus") {
		t.Fatalf("theme set result document missing new state, got:\n%s", text)
	}
}

func TestExecuteStructuredThemeCommandSetUnchangedRendersPlainNotice(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	previousPalette := ui.CurrentThemeName()
	previousMode := ui.CurrentThemeModeName()
	previousSyntax := ui.CurrentSyntaxThemeName()
	t.Cleanup(func() {
		_ = ui.ApplyThemeSelection(previousPalette, previousMode)
		_ = ui.SetSyntaxTheme(previousSyntax)
	})
	if err := ui.ApplyThemeSelection(ui.ThemePresetFocus, ui.ThemeModeDark); err != nil {
		t.Fatal(err)
	}

	session := &ChatSession{}
	result, handled := executeStructuredThemeCommand(session, "/theme dark focus")
	if !handled {
		t.Fatal("/theme dark focus was not handled by the structured executor")
	}
	text := strings.TrimSpace(ui.RenderDocumentPlain(result.Document()))
	// Re-applying the same theme yields an informational notice, not an error
	// or a "警告:"-prefixed warning block.
	if !strings.Contains(text, "提示: 主题未变更") {
		t.Fatalf("unchanged theme set must render the notice, got:\n%s", text)
	}
	if strings.Contains(text, "警告:") {
		t.Fatalf("unchanged theme notice must not be rendered as a warning:\n%s", text)
	}
}

func TestExecuteStructuredThemeCommandInvalidArgsReportUsage(t *testing.T) {
	session := &ChatSession{}
	result, handled := executeStructuredThemeCommand(session, "/theme --bogus")
	if !handled {
		t.Fatal("invalid /theme args must be handled by the structured executor")
	}
	if result.Screen != nil {
		t.Fatalf("invalid args must not open the picker, got %#v", result.Screen)
	}
	if !strings.Contains(ui.RenderDocumentPlain(result.Document()), "未知主题参数") {
		t.Fatalf("invalid args must report the parse error, got:\n%s", ui.RenderDocumentPlain(result.Document()))
	}
}

func TestThemePickerFullScreenItemsCoverModesPalettesSyntax(t *testing.T) {
	items, picks := buildThemePickerFullScreenItems("", "", "")
	if len(items) == 0 || len(picks) == 0 || len(items) != len(picks) {
		t.Fatalf("picker items=%d picks=%d must be non-empty and index-aligned", len(items), len(picks))
	}
	var sawMode, sawPalette, sawSyntax bool
	for _, p := range picks {
		switch p.kind {
		case pickMode:
			sawMode = true
		case pickPalette:
			sawPalette = true
		case pickSyntax:
			sawSyntax = true
		}
	}
	if !sawMode || !sawPalette || !sawSyntax {
		t.Fatalf("picker must cover mode/palette/syntax, got mode=%v palette=%v syntax=%v", sawMode, sawPalette, sawSyntax)
	}
}

func TestCanOpenChatThemePickerRequiresUnifiedSurface(t *testing.T) {
	if canOpenChatThemePicker(nil) {
		t.Fatal("nil session must not open the theme picker")
	}
	session := &ChatSession{}
	if canOpenChatThemePicker(session) {
		t.Fatal("bare session without interaction/surface must not open the theme picker")
	}
}
