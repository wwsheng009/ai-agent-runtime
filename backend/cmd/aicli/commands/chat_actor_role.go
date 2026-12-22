package commands

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
)

// applyLocalRoleSnapshot applies the admission-time role snapshot captured by
// subagent_spawn to a locally built child actor. It mirrors the API host:
// role prompt, model defaults, and narrowing tool policy come from the same
// Definition/Binding projection.
func applyLocalRoleSnapshot(
	apiAgent *agent.Agent,
	sessionCtx runtimehost.SessionContext,
	workspaceRoot, toolkitBasePath string,
) {
	if apiAgent == nil || sessionCtx.ChildRoleSnapshot == nil {
		return
	}
	binding, err := sessionCtx.ChildRoleSnapshot.Binding()
	if err != nil || binding == nil {
		return
	}
	prompt := runtimehost.RolePromptForSnapshot(sessionCtx.ChildRoleSnapshot)
	if sessionCtx.ChildRolePromptExternal {
		prompt = ""
	}
	if cfg := apiAgent.GetConfig(); cfg != nil && prompt != "" {
		cfg.SystemPrompt = runtimehost.ComposeRolePrompt(cfg.SystemPrompt, prompt)
		if cfg.Options == nil {
			cfg.Options = make(map[string]interface{})
		}
		head, _ := cfg.Options[agent.ChildPromptHeadOption].(string)
		cfg.Options[agent.ChildPromptHeadOption] = runtimehost.ComposeRolePrompt(head, prompt)
	}
	if cfg := apiAgent.GetConfig(); cfg != nil {
		if strings.TrimSpace(sessionCtx.RequestedProvider) == "" && strings.TrimSpace(binding.Provider) != "" {
			cfg.Provider = strings.TrimSpace(binding.Provider)
		}
		if strings.TrimSpace(sessionCtx.RequestedModel) == "" && strings.TrimSpace(binding.Model) != "" {
			cfg.Model = strings.TrimSpace(binding.Model)
		}
		if strings.TrimSpace(sessionCtx.RequestedReasoningEffort) == "" && strings.TrimSpace(binding.ReasoningEffort) != "" {
			if cfg.Options == nil {
				cfg.Options = make(map[string]interface{})
			}
			cfg.Options["reasoning_effort"] = strings.TrimSpace(binding.ReasoningEffort)
		}
	}
	_, _ = runtimehost.ApplyChildAgentdefToolPolicy(apiAgent, binding, sessionCtx.ChildAgentType, workspaceRoot, toolkitBasePath)
	runtimehost.ApplyChildAgentdefSkillPolicy(apiAgent, binding)
}
