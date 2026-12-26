package modelcard

import (
	"slices"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func TestModelUserAgentMergeAsGroup(t *testing.T) {
	empty := agentconfig.ModelCapabilitySpec{}
	codex := agentconfig.ModelCapabilitySpec{UserAgentMode: "codex", CodexVersion: "1.2.3"}
	inherit := agentconfig.ModelCapabilitySpec{UserAgentMode: "inherit"}
	legacy := agentconfig.ModelCapabilitySpec{UserAgent: "custom/1"}
	for _, pair := range [][2]agentconfig.ModelCapabilitySpec{
		{codex, legacy}, {inherit, codex}, {legacy, codex}, {inherit, legacy},
	} {
		got := MergeCapability(empty, pair[0], pair[1], empty)
		if !CapabilitySpecsEqual(got, pair[0]) || CapabilitySpecsEqual(got, empty) {
			t.Errorf("merged User-Agent = %+v, want %+v", got, pair[0])
		}
	}
	fields := CapabilityFieldNames(codex)
	if !slices.Contains(fields, "user_agent_mode") || !slices.Contains(fields, "codex_version") {
		t.Errorf("Codex fields = %v", fields)
	}
	next := codex
	next.CodexVersion = "1.2.4"
	if CapabilitySpecsEqual(codex, next) {
		t.Error("version change was ignored")
	}
}
