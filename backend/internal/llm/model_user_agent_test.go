package llm

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/useragent"
)

func TestModelUserAgentHeaders(t *testing.T) {
	const legacy = "codex_cli_rs/1.2.3 (old host)"
	capabilities := map[string]agentconfig.ModelCapabilitySpec{
		"inherit": {UserAgentMode: "inherit", UserAgent: "ignored"},
		"legacy":  {UserAgent: legacy},
		"number":  {UserAgent: "0.180.0"},
		"custom":  {UserAgentMode: "custom", UserAgent: "0.180.0"},
		"codex":   {UserAgentMode: "codex", CodexVersion: "0.180.0", UserAgent: "ignored"},
	}
	t.Setenv("TERM_PROGRAM", "TestTerminal")
	t.Setenv("TERM_PROGRAM_VERSION", "42")
	wantCodex := useragent.BuildCodexUserAgent("0.180.0", useragent.CurrentCodexUserAgentContext())
	for model, want := range map[string]string{
		"inherit": "provider/1", "unlisted": "provider/1", "legacy": legacy,
		"number": "0.180.0", "custom": "0.180.0", "codex": wantCodex,
	} {
		got := ApplyModelCapabilityHeaders(map[string]string{"user-agent": "provider/1"}, model, capabilities)
		if len(got) != 1 || got["user-agent"] != want {
			t.Errorf("%s: headers = %v, want user-agent %q", model, got, want)
		}
	}
}
