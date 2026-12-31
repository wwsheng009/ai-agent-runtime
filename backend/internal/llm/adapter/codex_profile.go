package adapter

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

type codexInputIDs struct {
	scope string
	seen  map[[sha256.Size]byte]int
}

func newCodexInputIDs(cacheKey, thread string) *codexInputIDs {
	return &codexInputIDs{scope: cmp.Or(cacheKey, thread), seen: make(map[[sha256.Size]byte]int)}
}

func (ids *codexInputIDs) assign(item map[string]any) {
	data, err := json.Marshal(item)
	if err != nil {
		return
	}
	digest := sha256.Sum256(append(data, ids.scope...))
	ids.seen[digest]++
	item["id"] = fmt.Sprintf("msg_%x_%d", digest[:16], ids.seen[digest])
}

func (config RequestConfig) codexCLISummary() bool {
	return config.CodexCLIProfile && !config.UseResponsesLite &&
		config.Metadata["internal_operation"] == "compact" && config.Metadata["compact_mode"] == "summary"
}

func (config RequestConfig) CodexCacheToolDeclarations(body map[string]any) any {
	if !config.codexCLISummary() {
		return CodexToolDeclarations(body)
	}
	if tools := mergeCodexTools(config.Functions); len(tools) > 0 {
		return tools
	}
	return nil
}

func applyCodexCLIControls(request map[string]any, config RequestConfig) {
	extra, _ := openAICompatibleMetadataObject(config.Metadata, "extra_body")
	options, _ := openAICompatibleMetadataObject(extra, "reasoning")
	effort := cmp.Or(NormalizeCodexReasoningEffort(config.ReasoningEffort), stringFromMetadata(options, "effort"))
	if effort != "" {
		reasoning := map[string]any{"effort": effort}
		mergeOpenAICompatibleExtraBody(reasoning, options)
		switch summary := stringFromMetadata(config.Metadata, "reasoning_summary"); summary {
		case "auto", "concise", "detailed":
			reasoning["summary"] = summary
		case "none":
			delete(reasoning, "summary")
		default:
			if _, specified := reasoning["summary"]; !specified {
				reasoning["summary"] = "auto"
			}
		}
		request["reasoning"] = reasoning
		if _, specified := extra["include"]; !specified {
			request["include"] = []string{"reasoning.encrypted_content"}
		}
	}
	text, _ := request["text"].(map[string]any)
	extraText, _ := openAICompatibleMetadataObject(extra, "text")
	if text == nil {
		text = make(map[string]any)
	}
	mergeOpenAICompatibleExtraBody(text, extraText)
	switch verbosity := stringFromMetadata(config.Metadata, "verbosity"); verbosity {
	case "low", "medium", "high":
		text["verbosity"] = verbosity
	}
	if len(text) > 0 {
		request["text"] = text
	}
}
