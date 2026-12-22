package runtimeapi

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
)

// buildSessionAgentForContext 组装会话执行所需的 agent 与选中 runtime 配置。
//
// E3.1b-2b 接缝：把 buildSessionActor 的「profile 解析结果 → agent.Config →
// apiAgent → 工具策略 → hooks/runtime services」装配抽成独立方法，便于后续以
// runtimehost.Deps 回调（公开类型）暴露给执行核。
//
// **行为零变化**：方法体与抽取前的内联块逐条一致；profileState 由调用方传入
// （避免二次解析）。
func (h *Handler) buildSessionAgentForContext(
	sessionID string,
	sessionCtx runtimehost.SessionContext,
	profileState *profileRuntimeState,
	runtimeConfig *runtimecfg.RuntimeConfig,
) (*agent.Agent, *runtimecfg.RuntimeConfig) {
	selectedConfig := runtimeConfig
	if profileState != nil && profileState.RuntimeConfig != nil {
		selectedConfig = profileState.RuntimeConfig
	}

	workspacePath := sessionCtx.WorkspacePath
	childAgentType := sessionCtx.ChildAgentType
	childDepth := sessionCtx.ChildDepth
	childReadOnly := sessionCtx.ChildReadOnly
	disableTools := sessionCtx.DisableTools
	streamRequested := sessionCtx.StreamRequested
	requestedReasoningEffort := sessionCtx.RequestedReasoningEffort
	var roleBinding *agentdef.Binding
	rolePrompt := ""
	if sessionCtx.ChildRoleSnapshot != nil {
		if binding, err := sessionCtx.ChildRoleSnapshot.Binding(); err == nil {
			roleBinding = binding
			if !sessionCtx.ChildRolePromptExternal {
				rolePrompt = runtimehost.RolePromptForSnapshot(sessionCtx.ChildRoleSnapshot)
			}
		}
	}

	agentProvider := resolveAgentProvider(profileState, selectedConfig, h.llmRuntime)
	if roleBinding != nil && strings.TrimSpace(sessionCtx.RequestedProvider) == "" &&
		strings.TrimSpace(roleBinding.Provider) != "" {
		agentProvider = strings.TrimSpace(roleBinding.Provider)
	}
	if strings.TrimSpace(sessionCtx.RequestedProvider) != "" {
		agentProvider = strings.TrimSpace(sessionCtx.RequestedProvider)
	}
	agentModel := resolveAgentModel(profileState, selectedConfig, h.llmRuntime)
	if roleBinding != nil && strings.TrimSpace(sessionCtx.RequestedModel) == "" &&
		strings.TrimSpace(roleBinding.Model) != "" {
		agentModel = strings.TrimSpace(roleBinding.Model)
	}
	if strings.TrimSpace(sessionCtx.RequestedModel) != "" {
		agentModel = strings.TrimSpace(sessionCtx.RequestedModel)
	}
	if strings.TrimSpace(agentModel) == "" {
		agentModel = defaultAgentModel(h.llmRuntime)
	}

	agentConfig := runtimehost.BuildAgentConfig(runtimehost.AgentConfigSpec{
		Name:          firstNonEmptyString(strings.TrimSpace(childAgentType), "session-actor"),
		Provider:      agentProvider,
		Model:         agentModel,
		RuntimeConfig: selectedConfig,
	})
	instructionMessages := buildRuntimeInstructionMessages(profileState, workspacePath, agentProvider)
	instructionHeadMessages := buildRuntimeInstructionHeadMessages(profileState, workspacePath, agentProvider)
	if rolePrompt != "" {
		instructionMessages = runtimehost.MergeRolePromptIntoMessages(instructionMessages, rolePrompt)
		instructionHeadMessages = runtimehost.MergeRolePromptIntoMessages(instructionHeadMessages, rolePrompt)
	}
	if strings.TrimSpace(requestedReasoningEffort) == "" && roleBinding != nil {
		requestedReasoningEffort = strings.TrimSpace(roleBinding.ReasoningEffort)
	}
	if frozen := strings.TrimSpace(sessionCtx.FrozenSystemPrompt); frozen != "" {
		// Provider prompt caching requires messages[0] to stay byte-identical
		// for the session. Rebuilding an actor must reuse the anchored head
		// instead of recomposing it from possibly changed workspace inputs.
		agentConfig.SystemPrompt = frozen
	} else if systemPrompt := primarySystemInstructionContent(instructionMessages); systemPrompt != "" {
		agentConfig.SystemPrompt = systemPrompt
	} else if profileState != nil && strings.TrimSpace(profileState.PromptText) != "" {
		agentConfig.SystemPrompt = strings.TrimSpace(profileState.PromptText)
	}
	if selectedConfig != nil {
		agentConfig.Options = contextOptionsFromRuntimeConfig(selectedConfig, h.knowledgeActivation)
	}
	runtimehost.ApplyAgentRequestOptions(agentConfig, streamRequested, requestedReasoningEffort)
	if workspacePath != "" {
		if agentConfig.Options == nil {
			agentConfig.Options = make(map[string]interface{})
		}
		agentConfig.Options["workspace_path"] = workspacePath
	}
	runtimehost.ApplyToolBasePathOption(agentConfig, workspacePath)
	shellRuntime, _, _ := h.sessionShellResolution(workspacePath, profileState)
	runtimehost.ApplyShellRuntimeOption(agentConfig, shellRuntime)
	runtimehost.ApplySessionRootOptions(agentConfig, sessionCtx.AllowedRoots, sessionCtx.ReadOnlyRoots)
	if profilePack := buildProfileContextPack(profileState); len(profilePack) > 0 {
		if agentConfig.Options == nil {
			agentConfig.Options = make(map[string]interface{})
		}
		agentConfig.Options["profile_context"] = cloneProfileContextValues(profilePack)
	}
	if profileState != nil && len(profileState.ContextValues) > 0 {
		if agentConfig.Options == nil {
			agentConfig.Options = make(map[string]interface{})
		}
		mergeProfileContextInto(agentConfig.Options, profileState.ContextValues)
	}
	if disableTools {
		runtimehost.ApplyDisableToolsOption(agentConfig, true)
	}
	if agentConfig.Options == nil {
		agentConfig.Options = make(map[string]interface{})
	}
	agentConfig.Options[agent.ChildPromptHeadOption] = primarySystemInstructionContent(instructionHeadMessages)
	// Preserve the same provider-request route metadata as the direct
	// AgentChat path. The values come from durable session context (written by
	// the request prelude) and the same provider/model resolvers used below.
	route := executionRouteTransparency{
		RequestedProvider:        firstNonEmptyString(sessionCtx.RequestedProvider, agentProvider),
		EffectiveProvider:        agentProvider,
		RequestedModel:           firstNonEmptyString(sessionCtx.RequestedModel, agentModel),
		EffectiveModel:           agentModel,
		RequestedReasoningEffort: sessionCtx.RequestedReasoningEffort,
		EffectiveReasoningEffort: sessionCtx.RequestedReasoningEffort,
		RequestedPermissionMode:  sessionCtx.PermissionMode,
		EffectivePermissionMode:  sessionCtx.PermissionMode,
	}
	agentConfig.Options["route"] = route.payload()

	// Always construct the request catalog. disable_tools is an execution/choice
	// decision and must not remove definitions from an existing cache lane.
	sessionMCPManager := h.runtimeServerToolSurfaceForSession(context.Background(), sessionID, h.sessionBaseMCPManagerByID(context.Background(), sessionID), true)
	skillRegistry := h.skillRegistry
	embeddingRouter := h.embeddingRouter
	if profileState != nil {
		if profileState.Registry != nil {
			skillRegistry = profileState.Registry
		}
		if profileState.Embedding != nil {
			embeddingRouter = profileState.Embedding
		}
		if profileState.MCPAdapter != nil {
			sessionMCPManager = profileState.MCPAdapter
		}
	}
	apiAgent := h.newAPIAgentWithRuntime(agentConfig, &agentRuntimeComponents{
		registry:        skillRegistry,
		embeddingRouter: embeddingRouter,
		mcpManager:      sessionMCPManager,
		llmRuntime:      h.llmRuntime,
	})
	// Every loop derived from this agent (including in-process child agents)
	// inherits the same durable obligation readers.
	if disableTools {
		apiAgent.SetToolExecutionPolicy(agent.NewToolExecutionPolicy([]string{}, false))
	} else {
		h.applyAgentExecutionPolicy(apiAgent, workspacePath, selectedConfig, profileStateToolPolicy(profileState))
	}
	runtimehost.ApplySessionPermissionMode(apiAgent, sessionCtx.PermissionMode)
	profileRoot := ""
	if profileState != nil && profileState.Resolved != nil {
		profileRoot = strings.TrimSpace(profileState.Resolved.ProfileRoot)
	}
	if roleBinding != nil {
		if _, err := runtimehost.ApplyChildAgentdefToolPolicy(apiAgent, roleBinding, childAgentType, workspacePath, profileRoot); err != nil {
			// The policy is applied even when sandbox materialization warns;
			// diagnostics are surfaced by the host logger, matching the
			// existing agentdef path.
		}
		runtimehost.ApplyChildAgentdefSkillPolicy(apiAgent, roleBinding)
	} else if strings.TrimSpace(childAgentType) != "" {
		applyAPIChildAgentdefToolPolicy(apiAgent, childAgentType, workspacePath, profileRoot)
	}
	if childReadOnly {
		runtimehost.ApplyChildReadOnlyPolicy(apiAgent, true)
	}
	applyAPIChildShellPolicy(apiAgent, sessionCtx.ChildShellDisabled)
	applyAPIAgentChildDepthPolicy(apiAgent, childDepth, apiAgentDepthCeiling(selectedConfig))
	h.applyAgentHooks(apiAgent, selectedConfig)
	h.applyAgentRuntimeServices(apiAgent, selectedConfig)

	return apiAgent, selectedConfig
}

// applyAPIChildShellPolicy applies the explicit shell=false flag persisted by
// subagent_spawn. A false flag keeps the inherited behavior.
func applyAPIChildShellPolicy(apiAgent *agent.Agent, shellDisabled bool) {
	runtimehost.ApplyChildShellPolicy(apiAgent, shellDisabled)
}

// resolveProfileStateForSessionContext 解析会话 profile 状态。
// 与原内联块同口径：解析失败不报错，返回 nil（降级为无 profile 行为）。
func (h *Handler) resolveProfileStateForSessionContext(ctx context.Context, sessionCtx runtimehost.SessionContext) (*profileRuntimeState, func()) {
	if strings.TrimSpace(sessionCtx.ProfileRef) == "" {
		return nil, nil
	}
	resolved, cleanup, err := h.resolveProfileRuntimeState(
		ctx, sessionCtx.ProfileRef, sessionCtx.AgentID, usageScopeFromSessionContext(sessionCtx), sessionCtx.WorkspacePath)
	if err != nil {
		return nil, nil
	}
	return resolved, cleanup
}

// buildSessionLoopConfigFor 组装会话 loop 配置（E3.1b-2b 接缝）。
//
// 覆盖义务解析器接线、主 Agent 路由、completion requirement 与知识层观察接线。
// **行为零变化**：方法体与抽取前的内联块逐条一致；profileState 由调用方传入。
func (h *Handler) buildSessionLoopConfigFor(
	sessionID string,
	sessionCtx runtimehost.SessionContext,
	selectedConfig *runtimecfg.RuntimeConfig,
	profileState *profileRuntimeState,
) *agent.LoopReActConfig {
	workspacePath := sessionCtx.WorkspacePath
	childAgentType := sessionCtx.ChildAgentType
	childDepth := sessionCtx.ChildDepth
	childReadOnly := sessionCtx.ChildReadOnly

	loopConfig := buildSessionLoopConfig(selectedConfig, sessionCtx.RequestedReasoningEffort)
	// §6.1 宿主接线：主 Agent 路由只接主会话。child 标记（agent_type / depth /
	// read_only）与上面的子会话策略同口径——带任一标记的会话是子 Agent，走
	// aicli.subagents.routing，主 Agent 的开关不得改变其行为（§6.3 配置隔离）。
	applyAPISessionMainAgentRouting(loopConfig, h.resolveMainAgentRoutingForSession(sessionCtx.RoutingOverrideRaw, workspacePath),
		isBaseSessionContext(sessionCtx))
	applyAPISessionCompletionRequirement(loopConfig, profileState, childAgentType, sessionCtx.ChildCompletionRequirement, workspacePath)
	// Phase 1 交付 4：知识层 shadow 拦截（grep/view → exploration_attribution）。
	// 未注入观察器（知识层 off / 账本不可用）时 hook 为 nil，行为与无知识层一致。
	// W6：来源门禁与子代理判定同口径（agent_type / depth / read_only）——只读
	// 子代理 / 只读会话的观察零写入；可写子代理按 task 作用域写入。
	observationSubagent := strings.TrimSpace(childAgentType) != "" || childDepth > 0 || childReadOnly
	applyAPISessionToolObservation(loopConfig, h, sessionID,
		knowledge.ObservationSourceFor(observationSubagent, childReadOnly), sessionCtx.ObservationTaskID)
	return loopConfig
}
