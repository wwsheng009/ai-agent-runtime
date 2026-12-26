package useragent

import "testing"

func TestBuildCodexUserAgent(t *testing.T) {
	host := CodexUserAgentContext{
		OS: "windows", OSVersion: "10.0.26300", Architecture: "x86_64", Terminal: "WindowsTerminal",
	}
	if got := BuildCodexUserAgent(" 0.180.0 ", host); got != "codex_cli_rs/0.180.0 (Windows 10.0.26300; x86_64; WindowsTerminal)" {
		t.Fatalf("unexpected User-Agent: %q", got)
	}
	if got := BuildCodexUserAgent("1.2.3-rc.1+build", CodexUserAgentContext{OS: "darwin"}); got != "codex_cli_rs/1.2.3-rc.1+build (macOS unknown; unknown; unknown)" {
		t.Fatalf("unexpected User-Agent: %q", got)
	}
	for _, version := range []string{"", "1.2", "codex_cli_rs/1.2.3", "0.180.0\r\nFoo: bar"} {
		if got := BuildCodexUserAgent(version, host); got != "" {
			t.Errorf("invalid version %q produced %q", version, got)
		}
	}
}
