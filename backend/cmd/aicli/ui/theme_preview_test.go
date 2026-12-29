package ui

import (
	"strings"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
)

func TestAutoThemeFollowsOSCAndDriverWithoutOverridingExplicitMode(t *testing.T) {
	mode, syntax := CurrentThemeModeName(), CurrentSyntaxThemeName()
	t.Cleanup(func() {
		_ = SetThemeMode(mode)
		_ = SetSyntaxTheme(syntax)
	})
	t.Setenv("COLORFGBG", "15;0")
	t.Setenv("AICLI_DISABLE_OSC_PROBE", "")
	t.Setenv("AICLI_OSC_BG", "rgb:ff/ff/ff")
	if err := SetThemeMode("auto"); err != nil {
		t.Fatal(err)
	}
	if err := SetSyntaxTheme("auto"); err != nil {
		t.Fatal(err)
	}
	if CurrentThemeResolvedModeName() != "light" || CurrentResolvedSyntaxThemeName() != "github" {
		t.Fatal("offline OSC light background did not override COLORFGBG")
	}
	t.Setenv("AICLI_DISABLE_OSC_PROBE", "1")
	if CurrentThemeResolvedModeName() != "dark" {
		t.Fatal("disabled probe should fall back to COLORFGBG")
	}
	profile := style.ColorProfile{Background: style.BackgroundLight}
	// A concrete lookup before auto must not pin the cached theme to dark.
	if ctx := ThemeContextForTheme(GetTheme(ThemeDark), profile); ctx.Palette.Variant != style.VariantDark {
		t.Fatal("driver background overrode explicit dark")
	}
	if ctx := ThemeContextForProfile(profile); ctx.Palette.Variant != style.VariantLight || ctx.SyntaxName != "github" {
		t.Fatal("auto did not follow the negotiated driver background")
	}
	if err := SetThemeMode("dark"); err != nil {
		t.Fatal(err)
	}
	if ctx := ThemeContextForProfile(profile); ctx.Palette.Variant != style.VariantDark || ctx.SyntaxName != "monokai" {
		t.Fatal("explicit dark preference did not override driver background")
	}
	_, preview := buildThemePreviewDocument(ThemePreviewOptions{Mode: "auto", Profile: &profile})
	if preview.Palette.Variant != style.VariantLight || preview.SyntaxName != "github" || CurrentThemeModeName() != "dark" {
		t.Fatal("auto preview must follow the profile independently of active mode")
	}
}

func TestThemeUsesLiveOSCResultAfterInitialLookup(t *testing.T) {
	t.Setenv("COLORFGBG", "15;0")
	t.Setenv("AICLI_DISABLE_OSC_PROBE", "")
	t.Setenv("AICLI_OSC_BG", "")
	previous := liveOSCColors.Swap(nil)
	t.Cleanup(func() { liveOSCColors.Store(previous) })
	if BuildThemePreview("", "auto").Type != ThemeDark {
		t.Fatal("expected environment fallback before probe")
	}
	liveOSCColors.Store(&oscDefaults{bg: &style.RGB{R: 255, G: 255, B: 255}})
	if BuildThemePreview("", "auto").Type != ThemeLight {
		t.Fatal("cached OSC reply was ignored")
	}
	t.Setenv("AICLI_OSC_BG", "rgb:00/00/00")
	if BuildThemePreview("", "auto").Type != ThemeDark {
		t.Fatal("offline OSC default should override the live result")
	}
}

func TestFormatThemePreviewRichContainsDiffSigns(t *testing.T) {
	out := FormatThemePreviewRich(ThemePreviewOptions{
		Width:       80,
		Palette:     ThemePresetFocus,
		Mode:        ThemeModeDark,
		SyntaxTheme: "monokai",
		Compact:     true,
	})
	if out == "" {
		t.Fatal("empty preview")
	}
	if !strings.Contains(out, "+") || !strings.Contains(out, "-") {
		t.Fatalf("expected diff signs in preview: %q", out)
	}
	// Should include semantic swatch words
	if !strings.Contains(out, "tool") && !strings.Contains(out, "ok") {
		// colored may strip plain detection; ensure Hello or hi from code
		if !strings.Contains(out, "Hello") && !strings.Contains(out, "hi") {
			t.Fatalf("unexpected preview content: %q", out)
		}
	}
}

func TestSetSyntaxThemeRoundTrip(t *testing.T) {
	prev := CurrentSyntaxThemeName()
	t.Cleanup(func() { _ = SetSyntaxTheme(prev) })
	if err := SetSyntaxTheme("dracula"); err != nil {
		t.Fatal(err)
	}
	if CurrentSyntaxThemeName() != "dracula" {
		t.Fatalf("got %q", CurrentSyntaxThemeName())
	}
	if err := SetSyntaxTheme("not-a-real-theme-xyz"); err == nil {
		t.Fatal("expected error for unknown theme")
	}
	if CurrentSyntaxThemeName() != "dracula" {
		t.Fatal("unknown theme mutated state")
	}
}

func TestFormatThemePreviewRichHonorsColorProfile(t *testing.T) {
	tests := []struct {
		name    string
		profile style.ColorProfile
		check   func(t *testing.T, output string)
	}{
		{
			name:    "no-color",
			profile: style.ColorProfile{ColorProfile: render.NoColorProfile()},
			check: func(t *testing.T, output string) {
				if strings.ContainsRune(output, '\x1b') {
					t.Fatalf("no-color preview contains ESC: %q", output)
				}
			},
		},
		{
			name: "ansi-16",
			profile: style.ColorProfile{ColorProfile: render.ColorProfile{
				Enabled: true,
				Depth:   render.ColorANSI16,
			}},
			check: func(t *testing.T, output string) {
				if strings.Contains(output, "\x1b[38;2;") || strings.Contains(output, "\x1b[38;5;") {
					t.Fatalf("ANSI-16 preview contains higher-depth color: %q", output)
				}
			},
		},
		{
			name:    "truecolor",
			profile: style.ColorProfile{ColorProfile: render.TrueColorProfile()},
			check: func(t *testing.T, output string) {
				if !strings.Contains(output, "\x1b[38;2;") {
					t.Fatalf("truecolor preview lost syntax RGB: %q", output)
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := FormatThemePreviewRich(ThemePreviewOptions{
				Width:       80,
				Palette:     ThemePresetFocus,
				Mode:        ThemeModeDark,
				SyntaxTheme: "monokai",
				Profile:     &test.profile,
				Compact:     true,
			})
			test.check(t, output)
		})
	}
}
