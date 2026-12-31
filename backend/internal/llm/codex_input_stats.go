package llm

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

func measureCodexInput(raw any, count int) historyguard.CodexInput {
	items := decodeSliceOfMaps(raw)
	if len(items) != count {
		return historyguard.CodexInput{}
	}
	stats := historyguard.CodexInput{Items: count}
	for _, item := range items {
		switch item["type"] {
		case "function_call":
			stats.FunctionCalls++
		case "custom_tool_call":
			stats.CustomCalls++
		case "function_call_output", "custom_tool_call_output":
			stats.ToolResults++
		case "reasoning":
			stats.Reasoning++
		case "message":
			if item["role"] == "user" {
				stats.Users++
			}
			if item["role"] != "assistant" || !hasCodexOutputText(item["content"]) {
				continue
			}
			stats.AssistantText++
			switch item["phase"] {
			case "commentary":
				stats.Commentary++
			case "partial_answer":
				stats.PartialAnswers++
			case "final_answer":
				stats.FinalAnswers++
			}
		}
	}
	return stats
}

func hasCodexOutputText(content any) bool {
	for _, part := range decodeSliceOfMaps(content) {
		text, _ := part["text"].(string)
		if part["type"] == "output_text" && strings.TrimSpace(text) != "" {
			return true
		}
	}
	return false
}
