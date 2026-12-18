package providerops

import (
	"path/filepath"
	"strings"
	"testing"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func providerOpsTestConfig(t *testing.T) *config.Config {
	t.Helper()
	missingUser := filepath.Join(t.TempDir(), "missing-user-cards.yaml")
	missingWorkspace := filepath.Join(t.TempDir(), "missing-workspace-cards.yaml")
	return &config.Config{
		AICLI: &config.AICLIConfig{
			ModelCards: &config.AICLIModelCardsConfig{
				UserPath:      missingUser,
				WorkspacePath: missingWorkspace,
			},
		},
	}
}

func TestClassifyFetchedModelsWithEvidencePrioritizesProbeOverCards(t *testing.T) {
	models := []ModelInfo{
		{ID: "gpthelp/gpt-6-astra"},
		{ID: "gpthelp/gpt-6.1-sol"},
		{ID: "gpthelp/gpt-6.2-astra"},
		{ID: "gpthelp/gpt-image-2"},
		{ID: "claude-sonnet-4-6"},
		{ID: "unmapped-model"},
	}
	evidence := map[string]ProtocolEvidence{
		"gpthelp/gpt-6-astra": {
			Model: "gpthelp/gpt-6-astra", Supported: []string{"openai"}, Unsupported: []string{"codex", "anthropic"},
		},
		"gpthelp/gpt-6.1-sol": {
			Model: "gpthelp/gpt-6.1-sol", Supported: []string{"openai", "codex"}, Unsupported: []string{"anthropic"},
		},
		"gpthelp/gpt-6.2-astra": {
			Model: "gpthelp/gpt-6.2-astra", Supported: []string{"codex"}, Unsupported: []string{"openai", "anthropic"},
		},
		"claude-sonnet-4-6": {
			Model: "claude-sonnet-4-6", Supported: []string{"anthropic"}, Unsupported: []string{"openai", "codex"},
		},
		"unmapped-model": {
			Model: "unmapped-model", Unknown: []string{"openai", "codex", "anthropic"},
		},
	}
	cfg := providerOpsTestConfig(t)

	t.Run("openai provider", func(t *testing.T) {
		provider := config.Provider{
			Protocol: "openai",
			APIPath:  "/v1/chat/completions",
			BaseURL:  "https://gateway.example.com/v1",
		}
		classification := ClassifyFetchedModelsWithEvidence(
			"magpie", provider, "openai", "openai", models, cfg, evidence,
		)
		if classification == nil {
			t.Fatal("expected classification")
		}
		if classification.RuntimeProtocol != "openai" {
			t.Fatalf("runtime protocol = %q, want openai", classification.RuntimeProtocol)
		}
		expectedPrimary := []string{"gpthelp/gpt-6-astra", "gpthelp/gpt-6.1-sol", "unmapped-model"}
		if got := strings.Join(ModelIDs(classification.PrimaryModels), ","); got != strings.Join(expectedPrimary, ",") {
			t.Fatalf("primary = %q, want %q", got, strings.Join(expectedPrimary, ","))
		}
		if got := strings.Join(ModelIDs(classification.VerifiedModels), ","); got != "gpthelp/gpt-6-astra,gpthelp/gpt-6.1-sol" {
			t.Fatalf("verified = %q", got)
		}
		if got := strings.Join(ModelIDs(classification.AssumedModels), ","); got != "unmapped-model" {
			t.Fatalf("assumed = %q", got)
		}
		groups := modelGroupsByTemplate(classification.Groups)
		// gpt-6-astra 有 codex 卡片，但实测只支持 openai：必须以实测为准。
		if got := strings.Join(groups["openai.chat"].Models, ","); !strings.Contains(got, "gpthelp/gpt-6-astra") ||
			strings.Contains(got, "gpthelp/gpt-6.2-astra") {
			t.Fatalf("unexpected openai.chat group: %v", groups["openai.chat"].Models)
		}
		if got := strings.Join(groups["codex.responses"].Models, ","); strings.Contains(got, "gpthelp/gpt-6-astra") ||
			!strings.Contains(got, "gpthelp/gpt-6.1-sol") || !strings.Contains(got, "gpthelp/gpt-6.2-astra") {
			t.Fatalf("unexpected codex.responses group: %v", groups["codex.responses"].Models)
		}
		if got := strings.Join(groups["openai.images"].Models, ","); got != "gpthelp/gpt-image-2" {
			t.Fatalf("image group = %q", got)
		}
		if got := strings.Join(groups["anthropic.messages"].Models, ","); got != "claude-sonnet-4-6" {
			t.Fatalf("anthropic group = %q", got)
		}
	})

	t.Run("codex provider", func(t *testing.T) {
		provider := config.Provider{
			Protocol: "codex",
			APIPath:  "/v1/responses",
			BaseURL:  "https://gateway.example.com/v1",
		}
		classification := ClassifyFetchedModelsWithEvidence(
			"magpie_codex", provider, "codex", "codex", models, cfg, evidence,
		)
		if classification == nil {
			t.Fatal("expected classification")
		}
		if classification.RuntimeProtocol != "codex" {
			t.Fatalf("runtime protocol = %q, want codex", classification.RuntimeProtocol)
		}
		// gpt-6-astra 虽然卡片推荐 codex，但实测不支持 codex，不能进入 codex 主组。
		expectedPrimary := []string{"gpthelp/gpt-6.1-sol", "gpthelp/gpt-6.2-astra", "unmapped-model"}
		if got := strings.Join(ModelIDs(classification.PrimaryModels), ","); got != strings.Join(expectedPrimary, ",") {
			t.Fatalf("primary = %q, want %q", got, strings.Join(expectedPrimary, ","))
		}
		if got := strings.Join(ModelIDs(classification.VerifiedModels), ","); got != "gpthelp/gpt-6.1-sol,gpthelp/gpt-6.2-astra" {
			t.Fatalf("verified = %q", got)
		}
		if got := strings.Join(ModelIDs(classification.AssumedModels), ","); got != "unmapped-model" {
			t.Fatalf("assumed = %q", got)
		}
		groups := modelGroupsByTemplate(classification.Groups)
		if got := strings.Join(groups["openai.chat"].Models, ","); !strings.Contains(got, "gpthelp/gpt-6-astra") ||
			strings.Contains(got, "gpthelp/gpt-6.2-astra") {
			t.Fatalf("unexpected openai.chat group: %v", groups["openai.chat"].Models)
		}
	})
}

func TestClassifyFetchedModelsWithEvidenceKeepsUnprobedModelsAssumed(t *testing.T) {
	models := []ModelInfo{{ID: "gpthelp/gpt-6-astra"}}
	provider := config.Provider{
		Protocol: "codex",
		APIPath:  "/v1/responses",
		BaseURL:  "https://gateway.example.com/v1",
	}
	cfg := providerOpsTestConfig(t)

	// 探测已启用但该模型没有探测结论（例如超出预算）：卡片只能作为回退提示，
	// 不能把模型标成 verified。
	classification := ClassifyFetchedModelsWithEvidence(
		"gateway", provider, "codex", "codex", models, cfg, map[string]ProtocolEvidence{},
	)
	if classification == nil || len(classification.PrimaryModels) != 1 {
		t.Fatalf("expected primary classification, got %+v", classification)
	}
	if len(classification.VerifiedModels) != 0 || len(classification.AssumedModels) != 1 {
		t.Fatalf("unprobed model must be assumed: verified=%+v assumed=%+v",
			classification.VerifiedModels, classification.AssumedModels)
	}

	// 未启用探测时保持旧行为：模型卡仍作为分类来源。
	cardOnly := ClassifyFetchedModels("gateway", provider, "codex", "codex", models, cfg)
	if cardOnly == nil || len(cardOnly.VerifiedModels) != 1 {
		t.Fatalf("card-only fallback should keep card-backed verified: %+v", cardOnly)
	}
}

func modelGroupsByTemplate(groups []ModelGroup) map[string]ModelGroup {
	out := make(map[string]ModelGroup, len(groups))
	for _, group := range groups {
		out[group.ProviderTemplate] = group
	}
	return out
}
