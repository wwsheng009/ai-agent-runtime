package modelcard

import (
	"strings"
	"testing"
)

func TestBuiltinCatalogSupplementsGatewayGPTModelInfo(t *testing.T) {
	catalog, warnings, err := LoadSources([]Source{BuiltinSource()}, true)
	if err != nil {
		t.Fatalf("LoadSources builtin: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %+v", warnings)
	}

	ctx := Context{
		RuntimeProtocol:  "openai",
		LoginProtocol:    "openai",
		ProviderTemplate: "openai.chat",
	}
	// 模型卡只补充能力信息，不因命名空间前缀伪造协议支持。
	spec, applied := catalog.Resolve(ctx, "gpthelp/gpt-6.1-sol")
	if len(applied) == 0 || applied[0].CardID != "gpt-6.1-sol" {
		t.Fatalf("expected capability card gpt-6.1-sol, got %+v", applied)
	}
	if spec.MaxContextTokens != 1000000 || !spec.ReasoningModel ||
		strings.Join(spec.InputModalities, ",") != "text,image" {
		t.Fatalf("unexpected capability supplement: %+v", spec)
	}
	recs := catalog.RecommendedProviderTemplates(ctx, "gpthelp/gpt-6.1-sol")
	for _, rec := range recs {
		for _, item := range rec.Applied {
			if !item.Fallback {
				t.Fatalf("model cards must not claim protocol support for unmapped gpthelp model: %+v", recs)
			}
		}
	}

	// gpt-image-* 的图片模板信息仍保留。
	for _, modelID := range []string{"gpt-image-2", "gpthelp/gpt-image-2"} {
		matches := catalog.RecommendedProviderTemplates(Context{}, modelID)
		if len(matches) != 1 || matches[0].Template.ID != "openai.images" {
			t.Fatalf("%q should only recommend openai.images, got %+v", modelID, matches)
		}
	}
}

func TestModelPatternGlobUsesNamespaceVariantsWithoutRegexFalsePositive(t *testing.T) {
	catalog, _, err := LoadSources([]Source{{
		Name: "test.yaml",
		Data: []byte(`
version: 1
provider_templates:
  - id: openai.chat
    protocol: openai
  - id: codex.responses
    protocol: codex
cards:
  - id: glob.gpt
    provider_template: openai.chat
    match:
      model_patterns:
        - gpt-*
    capability:
      input_modalities: [text]
  - id: regex.gpt-6.1-sol
    provider_template: codex.responses
    match:
      model_patterns:
        - '^gpt-6\.1-sol$'
    capability:
      input_modalities: [text]
`),
	}}, true)
	if err != nil {
		t.Fatalf("LoadSources: %v", err)
	}

	// glob 应通过去命名空间变体命中原生模型 ID。
	matches := catalog.RecommendedProviderTemplates(Context{}, "gpthelp/gpt-6.1-sol")
	if len(matches) != 1 || matches[0].Template.ID != "openai.chat" {
		t.Fatalf("glob should match namespaced gpthelp model, got %+v", matches)
	}
	// 锚定正则只认完整模型 ID，避免探测证据泄漏到未探测的命名空间别名。
	matches = catalog.RecommendedProviderTemplates(Context{}, "gpt-6.1-sol")
	if len(matches) != 2 {
		t.Fatalf("bare model should match glob and anchored regex, got %+v", matches)
	}
	// glob 失败后不能回落成正则，否则 gpt-* 会误命中 gpthelp/foo。
	matches = catalog.RecommendedProviderTemplates(Context{}, "gpthelp/foo")
	if len(matches) != 0 {
		t.Fatalf("gpt-* must not match gpthelp/foo, got %+v", matches)
	}

	// 模型卡片解析仍应保留 glob 命中。
	_, applied := catalog.Resolve(Context{RuntimeProtocol: "openai"}, "gpthelp/gpt-6.1-sol")
	cardIDs := make([]string, 0, len(applied))
	for _, item := range applied {
		cardIDs = append(cardIDs, item.CardID)
	}
	if strings.Join(cardIDs, ",") != "glob.gpt" {
		t.Fatalf("unexpected applied cards: %v", cardIDs)
	}
}
