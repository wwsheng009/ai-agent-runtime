package runtimeapi

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentstatus"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/isolation/worktree"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/providerhealth"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolprotocol"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

type sessionActorClient struct {
	hub        *chat.SessionHub
	store      team.Store
	eventStore chat.EventStore
	eventBus   *runtimeevents.Bus
	handler    *Handler
}

func (h *Handler) getAgentSessionController() *sessionAgentController {
	if h == nil || h.sessionManager == nil {
		return nil
	}
	h.sessionRuntimeMu.RLock()
	closed := h.sessionHubClosed
	h.sessionRuntimeMu.RUnlock()
	if closed {
		return nil
	}
	// A controller also serves observation endpoints. Obtaining one must not
	// provision a hub or start recipient recovery; command paths acquire the
	// services they need only when admitting work or routing an inbox wake.
	return &sessionAgentController{handler: h}
}

func (c *sessionActorClient) SubmitPrompt(ctx context.Context, sessionID, prompt string, runMeta *team.RunMeta) (*team.SessionResult, error) {
	return c.submitPrompt(ctx, sessionID, prompt, runMeta)
}

// SubmitIndependentSummaryPrompt runs the lead's final summary prompt on a
// short-lived session when the lead session is busy (for example while the
// parent turn is waiting on team_wait). The temporary session is deleted after
// the summary attempt so the happy path does not leave stray sessions behind.
func (c *sessionActorClient) SubmitIndependentSummaryPrompt(ctx context.Context, leadSessionID, prompt string, _ *team.RunMeta) (*team.SessionResult, error) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, fmt.Errorf("session manager is not configured")
	}
	return runtimehost.WithTeamSummarySession(ctx, c.handler.sessionManager, c.hub, leadSessionID,
		func(id string, route *chat.RunRouteOverride) (*team.SessionResult, error) {
			return c.submitPrompt(ctx, id, prompt, team.NewFinalSummaryRunMeta(), chat.SubmitPromptOption{RouteOverride: route})
		})
}

func (c *sessionActorClient) submitPrompt(ctx context.Context, sessionID, prompt string, runMeta *team.RunMeta, opts ...chat.SubmitPromptOption) (*team.SessionResult, error) {
	if c == nil || c.hub == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	result, err := c.submitPromptResult(ctx, sessionID, prompt, runMeta, opts...)
	sessionResult := sessionResultFromActorRun(result, err)
	if err != nil {
		if sessionResult != nil {
			return sessionResult, err
		}
		return nil, err
	}
	if sessionResult == nil {
		return nil, fmt.Errorf("session result is nil")
	}
	return sessionResult, nil
}

// submitPromptResult is the single actor submission primitive for both the
// command endpoint and AgentChat's in-process actor path. It deliberately
// returns the raw agent result so callers that need usage/observations/tool
// receipts (AgentChat) do not lose fields in the team.SessionResult projection.
func (c *sessionActorClient) submitPromptResult(ctx context.Context, sessionID, prompt string, runMeta *team.RunMeta, opts ...chat.SubmitPromptOption) (*agent.Result, error) {
	if c == nil || c.hub == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	actor, err := c.hub.GetOrCreate(strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	if team.WantsStreamingTransport(runMeta) {
		// Team worker and final-summary turns are internal runs with no user
		// stream toggle. Providers such as Responses-compatible gateways may
		// reject non-streaming calls, so use streaming transport for these turns.
		actor.EnableStreaming()
	}
	result, err := actor.SubmitPrompt(ctx, prompt, runMeta, opts...)
	return result, err
}

func (c *sessionActorClient) TriggerTask(ctx context.Context, request team.TaskTriggerRequest) (*team.SessionResult, error) {
	store := team.Store(nil)
	if c != nil {
		store = c.store
	}
	_, _ = team.AppendTaskDispatchRequested(ctx, store, request)
	_ = c.deliverTaskAssignmentMailbox(ctx, request.SessionID, team.BuildTaskAssignmentMailboxMessage(request))
	_, _ = team.AppendTaskDispatchStarted(ctx, store, request)
	runCtx := team.DetachedTaskExecutionContext(ctx)
	result, err := c.submitPrompt(runCtx, request.SessionID, request.Prompt, request.RunMeta, chat.SubmitPromptOption{
		RouteOverride: chatRouteOverrideFromTaskExecutionRoute(request.Route),
	})
	_, _ = team.AppendTaskDispatchCompleted(runCtx, store, request, result, err)
	return result, err
}

func chatRouteOverrideFromTaskExecutionRoute(route *team.TaskExecutionRoute) *chat.RunRouteOverride {
	if route == nil {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(route.Source), modelrouting.SourceDisabled) {
		return nil
	}
	override := &chat.RunRouteOverride{
		Provider:        strings.TrimSpace(route.Provider),
		Model:           strings.TrimSpace(route.Model),
		ReasoningEffort: strings.TrimSpace(route.ReasoningEffort),
	}
	if override.Provider == "" && override.Model == "" && override.ReasoningEffort == "" {
		return nil
	}
	return override
}

func (c *sessionActorClient) deliverTaskAssignmentMailbox(ctx context.Context, sessionID string, mail team.MailMessage) error {
	if c == nil {
		return nil
	}
	return chat.DeliverMailboxEventFirst(ctx, c.eventStore, c.eventBus, c.deliverMailboxToActor, sessionID, mail)
}

func (c *sessionActorClient) deliverMailboxToActor(ctx context.Context, sessionID string, mail team.MailMessage) error {
	if c == nil || c.hub == nil {
		return fmt.Errorf("session hub not configured")
	}
	actor, err := c.hub.GetOrCreate(strings.TrimSpace(sessionID))
	if err != nil {
		return err
	}
	return actor.DeliverMailboxMessage(ctx, mail)
}

func sessionResultFromActorRun(result *agent.Result, err error) *team.SessionResult {
	if result == nil && err == nil {
		return nil
	}
	sessionResult := &team.SessionResult{}
	if result != nil {
		sessionResult.Success = result.Success
		sessionResult.Output = result.Output
		sessionResult.Error = result.Error
		sessionResult.TraceID = result.TraceID
		sessionResult.Steps = result.Steps
		sessionResult.ToolCalls = result.ToolCalls
		sessionResult.Usage = result.Usage.Clone()
		sessionResult.Duration = result.Duration.GetDuration()
		sessionResult.Observations = team.SessionObservationsFromRuntime(result.Observations)
	}
	if err != nil {
		if strings.TrimSpace(sessionResult.Error) == "" {
			sessionResult.Error = err.Error()
		}
		if preflightErr, ok := agent.AsPromptPreflightError(err); ok && preflightErr != nil {
			sessionResult.ErrorType = "prompt_preflight"
			sessionResult.ErrorMetadata = cloneSessionErrorMetadata(preflightErr.Metadata())
		}
	}
	return sessionResult
}

func cloneSessionErrorMetadata(input map[string]interface{}) map[string]interface{} {
	if len(input) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(input))
	for key, value := range input {
		cloned[key] = value
	}
	return cloned
}

type sessionAgentController struct {
	handler *Handler
	// bindingExternalDirTempRoots overrides the OS temp exemption for the
	// pre-spawn workspace gate. The zero value keeps the production default.
	bindingExternalDirTempRoots []string
}

const sessionAgentAllSessionListLimit = 100000

const supervisionContinuationMetadataKey = "aicli_supervision_continuation"

type apiAgentForkMode int

const (
	apiAgentForkNone apiAgentForkMode = iota
	apiAgentForkAll
	apiAgentForkLastN
)

func apiAgentForkModeForText(forkTurns string) (apiAgentForkMode, int, error) {
	forkTurns = strings.ToLower(strings.TrimSpace(forkTurns))
	switch forkTurns {
	case "":
		return apiAgentForkNone, 0, nil
	case "none":
		return apiAgentForkNone, 0, nil
	case "all":
		return apiAgentForkAll, 0, nil
	default:
		n, err := strconv.Atoi(forkTurns)
		if err != nil || n <= 0 {
			return apiAgentForkNone, 0, fmt.Errorf("fork_turns must be none, all, or a positive integer")
		}
		return apiAgentForkLastN, n, nil
	}
}

func resolveAPIAgentForkMode(args toolbroker.SpawnAgentArgs) (apiAgentForkMode, int, error) {
	if strings.TrimSpace(args.ForkTurns) != "" {
		return apiAgentForkModeForText(args.ForkTurns)
	}
	if args.ForkContext != nil && *args.ForkContext {
		return apiAgentForkAll, 0, nil
	}
	return apiAgentForkNone, 0, nil
}

func (c *sessionAgentController) subagentRoutingConfig() *agentconfig.AICLISubagentRoutingConfig {
	if c == nil || c.handler == nil {
		return nil
	}
	return c.handler.subagentRoutingConfig()
}

func teamExpertConcurrencyLimit(routingConfig *agentconfig.AICLISubagentRoutingConfig) int {
	if !modelrouting.RoutingEnabled(routingConfig) || routingConfig.MaxExpertConcurrency <= 0 {
		return 0
	}
	return routingConfig.MaxExpertConcurrency
}

func (c *sessionAgentController) resolveSpawnAgentRoute(parentSession *chat.Session, sessionID string, args toolbroker.SpawnAgentArgs) (toolbroker.SpawnAgentArgs, error) {
	if !args.RequestedRouteCaptured {
		args.RequestedProvider = strings.TrimSpace(args.Provider)
		args.RequestedModel = strings.TrimSpace(args.Model)
		args.RequestedReasoningEffort = firstNonEmptyString(strings.TrimSpace(args.ReasoningEffort), strings.TrimSpace(args.ThinkingEffort))
		args.RequestedPermissionMode = strings.TrimSpace(args.PermissionMode)
		args.RequestedRouteCaptured = true
	}
	parent := c.spawnAgentParentDefaults(parentSession)
	routingConfig := c.subagentRoutingConfig()
	// The parent session's own mode is the session-level policy for its
	// children; the broker only sees the current run meta, which follow-up and
	// resumed runs may not carry. A --yolo parent must not silently spawn
	// approval-asking children, and a plan parent must not delegate writes.
	args = toolbroker.ResolveSpawnAgentPermissionPolicy(args, toolbroker.ParentSessionPermissionMode(parentSession))
	args.EffectivePermissionMode = strings.TrimSpace(args.PermissionMode)
	task := modelrouting.TaskHint{
		ID:                  strings.TrimSpace(sessionID),
		Role:                strings.TrimSpace(args.AgentType),
		Goal:                strings.TrimSpace(args.Message),
		Difficulty:          strings.TrimSpace(args.Difficulty),
		DifficultyRationale: strings.TrimSpace(args.DifficultyRationale),
		TaskType:            strings.TrimSpace(args.TaskType),
		TaskSubject:         strings.TrimSpace(args.TaskSubject),
		Provider:            strings.TrimSpace(args.Provider),
		Model:               strings.TrimSpace(args.Model),
		ReasoningEffort:     firstNonEmptyString(strings.TrimSpace(args.ReasoningEffort), strings.TrimSpace(args.ThinkingEffort)),
		ReadOnly:            false,
		Warnings:            append([]string(nil), args.RouteWarnings...),
	}
	var catalog modelrouting.ProviderCatalog
	if c != nil && c.handler != nil && c.handler.llmRuntime != nil {
		catalog = modelrouting.NewRuntimeCatalog(c.handler.llmRuntime)
	}
	decision, err := (modelrouting.Resolver{
		Config:  routingConfig,
		Catalog: catalog,
		Health:  providerhealth.Default(),
	}).Resolve(parent, task)
	if err != nil {
		return args, err
	}
	if !modelrouting.RoutingEnabled(routingConfig) {
		if strings.TrimSpace(task.Model) != "" {
			args.Model = strings.TrimSpace(decision.Model)
		} else {
			args.Model = ""
		}
		args.Provider = ""
		args.ReasoningEffort = ""
		args.ThinkingEffort = ""
		args.Difficulty = strings.TrimSpace(decision.Difficulty)
		args.DifficultySource = strings.TrimSpace(decision.DifficultySource)
		args.DifficultyRationale = strings.TrimSpace(decision.DifficultyRationale)
		args.TaskType = firstNonEmptyString(decision.TaskType, args.TaskType)
		args.TaskSubject = firstNonEmptyString(decision.TaskSubject, args.TaskSubject)
		args.RouteSource = strings.TrimSpace(decision.Source)
		args.RouteWarnings = append([]string(nil), decision.Warnings...)
		args.FallbackUsed = decision.FallbackUsed
		args.FallbackReason = strings.TrimSpace(decision.FallbackReason)
		return args, nil
	}
	args.Provider = strings.TrimSpace(decision.Provider)
	args.Model = strings.TrimSpace(decision.Model)
	args.ReasoningEffort = strings.TrimSpace(decision.ReasoningEffort)
	args.Difficulty = strings.TrimSpace(decision.Difficulty)
	args.DifficultySource = strings.TrimSpace(decision.DifficultySource)
	args.DifficultyRationale = strings.TrimSpace(decision.DifficultyRationale)
	args.TaskType = firstNonEmptyString(decision.TaskType, args.TaskType)
	args.TaskSubject = firstNonEmptyString(decision.TaskSubject, args.TaskSubject)
	args.RouteSource = strings.TrimSpace(decision.Source)
	args.RouteWarnings = append([]string(nil), decision.Warnings...)
	args.FallbackUsed = decision.FallbackUsed
	args.FallbackReason = strings.TrimSpace(decision.FallbackReason)
	return args, nil
}

func (c *sessionAgentController) spawnAgentParentDefaults(parentSession *chat.Session) modelrouting.ParentDefaults {
	parent := modelrouting.ParentDefaults{}
	if c != nil && c.handler != nil {
		runtimeConfig := c.handler.resolveRuntimeConfig(UsageScope{})
		if runtimeConfig != nil {
			parent.Provider = strings.TrimSpace(runtimeConfig.Agent.DefaultProvider)
			parent.Model = strings.TrimSpace(runtimeConfig.Agent.DefaultModel)
			parent.Timeout = runtimeConfig.Agent.Timeout
		}
		if c.handler.llmRuntime != nil {
			runtime := c.handler.llmRuntime
			if strings.TrimSpace(parent.Provider) == "" {
				parent.Provider = strings.TrimSpace(runtime.DefaultProvider())
			}
			if strings.TrimSpace(parent.Model) == "" {
				parent.Model = strings.TrimSpace(runtime.DefaultModel())
			}
		}
	}
	if parentSession != nil {
		if provider := agentcontrol.ContextString(parentSession, sessionmeta.ProviderName); provider != "" {
			parent.Provider = provider
		}
		if model := agentcontrol.ContextString(parentSession, toolbroker.AgentSessionContextRequestedModel); model != "" {
			parent.Model = model
		} else if model := agentcontrol.ContextString(parentSession, sessionmeta.Model); model != "" {
			parent.Model = model
		}
		if effort := agentcontrol.ContextString(parentSession, sessionmeta.ReasoningEffort); effort != "" {
			parent.ReasoningEffort = effort
		}
	}
	return parent
}

type apiTeamTaskRouteResolver struct {
	handler *Handler
}

type apiTeamTaskRouteAuditSink struct {
	store  team.Store
	events *team.TeamEventBus
}

func (h *Handler) newTeamTaskRouteResolver() team.TaskRouteResolver {
	if h == nil {
		return nil
	}
	return &apiTeamTaskRouteResolver{handler: h}
}

func newAPITeamTaskRouteAuditSink(store team.Store, events *team.TeamEventBus) team.TaskRouteAuditSink {
	if store == nil {
		return nil
	}
	return apiTeamTaskRouteAuditSink{
		store:  store,
		events: events,
	}
}

func (s apiTeamTaskRouteAuditSink) RecordTaskRouteAudit(ctx context.Context, audit team.TaskRouteAudit) error {
	err := team.NewAgentControlTaskRegistry(s.store).RecordTaskRouteAudit(ctx, audit)
	if err == nil && s.events != nil {
		event := team.TaskRouteResolvedEventFromAudit(audit)
		if strings.TrimSpace(event.TeamID) != "" {
			s.events.Publish(event)
		}
	}
	return err
}

func (r *apiTeamTaskRouteResolver) ResolveTaskRoute(ctx context.Context, request team.TaskRouteRequest) (*team.TaskRouteResolution, error) {
	if r == nil || r.handler == nil {
		return nil, nil
	}
	routingConfig := r.handler.teamRoutingConfig()
	parent := (&sessionAgentController{handler: r.handler}).spawnAgentParentDefaults(r.parentSession(ctx, request))
	var catalog modelrouting.ProviderCatalog
	if r.handler.llmRuntime != nil {
		catalog = modelrouting.NewRuntimeCatalog(r.handler.llmRuntime)
	}
	return team.ResolveTaskModelRoute(request, parent, modelrouting.Resolver{
		Config:  routingConfig,
		Catalog: catalog,
		Health:  providerhealth.Default(),
	})
}

func (r *apiTeamTaskRouteResolver) parentSession(ctx context.Context, request team.TaskRouteRequest) *chat.Session {
	if r == nil || r.handler == nil || r.handler.sessionManager == nil {
		return nil
	}
	for _, sessionID := range []string{
		strings.TrimSpace(request.Team.LeadSessionID),
		strings.TrimSpace(request.SessionID),
	} {
		if sessionID == "" {
			continue
		}
		session, err := r.handler.sessionManager.Get(ctx, sessionID)
		if err == nil && session != nil {
			return session
		}
	}
	return nil
}

func (c *sessionAgentController) Spawn(ctx context.Context, parentSessionID string, args toolbroker.SpawnAgentArgs) (*toolbroker.AgentStatusResult, error) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, fmt.Errorf("session manager not configured")
	}
	normalizedArgs, err := toolbroker.NormalizeOrdinarySpawnAgentArgs(args)
	if err != nil {
		return nil, err
	}
	args = normalizedArgs
	sessionID := firstNonEmptyString(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	// 与 aicli 侧 localActorRegistry.Spawn 同源的问题：外部传入的 ID 只有在
	// 规范化下保持不变时才能按原字符串读回（见 chat.IsAddressableSessionID）。
	// 否则下面的 Load 永远 not found（读取先取路径最后一段），而 Save 会把原始
	// 字符串落库，结果是列表里可见、打开即 404 的孤儿记录（如 "/root/p26s3b"）。
	// 与 CLI 侧一致选择快速失败，不做静默改写。
	if sessionID != "" && !chat.IsAddressableSessionID(sessionID) {
		return nil, fmt.Errorf("invalid session id %q: session ids must not contain path separators, trailing separators or nil placeholders", sessionID)
	}
	storage := c.handler.sessionManager.GetStorage()
	if storage == nil {
		return nil, fmt.Errorf("session storage not configured")
	}

	var parentSession *chat.Session
	if strings.TrimSpace(parentSessionID) != "" {
		if session, err := c.handler.sessionManager.Get(ctx, strings.TrimSpace(parentSessionID)); err == nil {
			parentSession = session
		} else if !stderrors.Is(err, chat.ErrSessionNotFound) && !strings.Contains(strings.ToLower(err.Error()), "not found") {
			return nil, err
		}
	}
	childDepth := apiAgentChildDepth(parentSession)
	if err := c.enforceSpawnLimits(ctx, parentSession, parentSessionID, childDepth); err != nil {
		return nil, err
	}
	// Explicit workspace binding is verified before any child session is
	// created or persisted. Omitting it keeps the inherited/worktree semantics.
	var workspaceBinding runtimehost.ChildWorkspaceBinding
	if strings.TrimSpace(args.WorkspacePath) != "" {
		workspaceBinding, err = runtimehost.ResolveChildWorkspaceBinding(ctx, runtimehost.ChildWorkspaceBindingRequest{
			Requested:            args.WorkspacePath,
			ParentWorkspace:      apiParentWorkspacePath(parentSession),
			ParentAllowedRoots:   apiParentAllowedRoots(parentSession),
			PermissionMode:       apiSpawnBindingPermissionMode(args, parentSession),
			Policy:               c.apiParentBindingPolicy(parentSession),
			ExternalDirTempRoots: c.bindingExternalDirTempRoots,
		})
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(args.ForkTurns) == "" && args.ForkContext == nil {
		args.ForkTurns = strings.TrimSpace(c.agentsConfig().DefaultForkTurns)
	}
	forkMode, forkTurns, err := resolveAPIAgentForkMode(args)
	if err != nil {
		return nil, err
	}
	userID := "agent"
	if parentSession != nil && strings.TrimSpace(parentSession.UserID) != "" {
		userID = strings.TrimSpace(parentSession.UserID)
	}

	var childSession *chat.Session
	if sessionID == "" {
		created, err := c.handler.sessionManager.Create(ctx, userID)
		if err != nil {
			return nil, err
		}
		childSession = created
		sessionID = created.ID
	} else {
		existing, err := storage.Load(ctx, sessionID)
		if err == nil && existing != nil {
			return nil, fmt.Errorf("session already exists: %s", sessionID)
		}
		if err != nil && !stderrors.Is(err, chat.ErrSessionNotFound) {
			return nil, err
		}
		childSession = chat.NewSession(userID)
		childSession.ID = sessionID
	}

	if forkMode != apiAgentForkNone && parentSession != nil {
		childSession = parentSession.Clone()
		if forkMode == apiAgentForkLastN {
			childSession.ReplaceHistory(parentSession.GetRecentMessages(forkTurns))
		}
		childSession.ID = sessionID
		childSession.UserID = userID
		childSession.UpdateState(chat.StateActive)
	}
	// Forked history is not a transfer of session-owned directory approvals.
	childSession.SetContext(chat.AllowedRootsContextKey, []string{})
	if workspaceBinding.Root != "" {
		if childSession.Metadata.Context == nil {
			childSession.Metadata.Context = make(map[string]interface{})
		}
		sessionmeta.Set(childSession.Metadata.Context, sessionmeta.WorkspacePath, workspaceBinding.Root)
		if len(workspaceBinding.Admitted) > 0 {
			childSession.SetContext(chat.AllowedRootsContextKey, append([]string(nil), workspaceBinding.Admitted...))
		}
	}
	args, err = c.resolveSpawnAgentRoute(parentSession, childSession.ID, args)
	if err != nil {
		_ = storage.Delete(ctx, childSession.ID)
		return nil, err
	}
	childSession.SetContext(toolbroker.AgentSessionContextParentSessionID, strings.TrimSpace(parentSessionID))
	// 子代理身份：创建时铸造唯一 agent id 并落进子会话上下文，使 agent 身份成为
	// 显式可读的一等字段，而不是靠「agent_id == session_id」的隐式约定反推；
	// 同时把父代理的 agent 身份带进子会话（父 session id 只标识执行容器，
	// 子代理需要能直接读回父 agent 身份来自报家门、按 agent 身份归位）。
	childSession.SetContext(toolbroker.AgentSessionContextAgentID, apiChildAgentID(childSession))
	childSession.SetContext(toolbroker.AgentSessionContextParentAgentID, apiAgentIDForSession(parentSession, strings.TrimSpace(parentSessionID)))
	// 工作目录继承：子代理必须落在父代理绑定的工作目录上，否则它会读到
	// agentChatEffectiveWorkspacePath 的兜底分支（空路径 → server cwd），在错误的
	// 仓库里读写文件。必须在 applyAPISpawnIsolation 之前继承，worktree 模式才能
	// 以父目录为 repoRoot 建树；反过来 isolation=worktree 会在继承完成后用
	// worktree 路径覆盖 workspace_path（applyAPISpawnIsolation），符合
	//「子已绑定目录优先」的继承语义。
	if parentSession != nil {
		// 出处快照：真正生效的是继承后的 workspace_path（可能已被 worktree 覆盖），
		// 此键保留「从哪继承而来」，两者不可互相替代。
		childSession.SetContext(toolbroker.AgentSessionContextParentWorkspacePath, sessionmeta.String(parentSession.Metadata.Context, sessionmeta.WorkspacePath))
		sessionmeta.CopyParentWorkspaceBinding(&childSession.Metadata.Context, parentSession.Metadata.Context)
	}
	// 父侧工具调用归位（D）：broker 在 subagent_spawn 执行上下文注入
	// ParentToolCallID，宿主落进子会话上下文，进度镜像据此回填
	// parent_tool_call_id（见 subscribeAgentCompletion）。
	if parentToolCallID := strings.TrimSpace(args.ParentToolCallID); parentToolCallID != "" {
		childSession.SetContext(toolbroker.AgentSessionContextParentToolCallID, parentToolCallID)
	}
	if turnID := strings.TrimSpace(agent.TurnIDFromContext(ctx)); turnID != "" {
		childSession.SetContext(toolbroker.AgentSessionContextParentTurnID, turnID)
		// A fork clones the parent's context. The generation belongs to the
		// new direct binding, not to the parent execution, so never inherit a
		// parent's fencing value into this child. Hosts that explicitly
		// materialize a later generation replace this value before binding.
		childSession.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(0))
	}
	if episodeID := strings.TrimSpace(agent.EpisodeIDFromContext(ctx)); episodeID != "" {
		childSession.SetContext(toolbroker.AgentSessionContextParentEpisodeID, episodeID)
	}
	childSession.SetContext(toolbroker.AgentSessionContextRootSessionID, apiAgentRootSessionID(parentSession, parentSessionID))
	childSession.SetContext(toolbroker.AgentSessionContextPath, apiAgentChildPath(parentSession, sessionID))
	childSession.SetContext(toolbroker.AgentSessionContextDepth, childDepth)
	if agentType := strings.TrimSpace(args.AgentType); agentType != "" {
		childSession.SetContext(toolbroker.AgentSessionContextAgentType, agentType)
	}
	if snapshot := strings.TrimSpace(args.RoleSnapshotJSON); snapshot != "" {
		childSession.SetContext(toolbroker.AgentSessionContextRoleSnapshot, snapshot)
	}
	// FR-9/D8：spawn 子会话在装配点快照父会话的 profile 绑定（引用/名称/代理/根目录）。
	// 子 actor 构建期据此解析出父级 profile，再按「父 profile ∩ 子 agentdef 声明」
	// 派生策略（只收窄）；父会话之后切换 profile 不追溯已有子代理。父未绑定 profile
	// 时不写任何键，保持「不声明 = 零变化」。
	if parentSession != nil {
		sessionmeta.CopyProfileBinding(&childSession.Metadata.Context, parentSession.Metadata.Context)
	}
	toolbroker.ApplySpawnAgentRouteContext(childSession, args)
	if err := c.applyAPISpawnIsolation(ctx, childSession, args); err != nil {
		_ = storage.Delete(ctx, childSession.ID)
		return nil, err
	}
	if err := storage.Save(ctx, childSession); err != nil {
		c.cleanupAPISpawnIsolation(ctx, childSession)
		return nil, err
	}
	if err := c.reserveOrRegisterAgentSpawn(ctx, parentSession, parentSessionID, childSession, args, childDepth); err != nil {
		c.cleanupAPISpawnIsolation(ctx, childSession)
		_ = storage.Delete(ctx, childSession.ID)
		return nil, err
	}
	requiredTurnID, requiredTaskID := "", ""
	var registeredDirectKey agentmailbox.DirectExecutionKey
	directBindingRegistered := false
	if turnID := strings.TrimSpace(runtimeSessionContextString(childSession, toolbroker.AgentSessionContextParentTurnID)); turnID != "" {
		if registrar, ok := c.handler.AgentMailboxStore().(agentmailbox.RequiredTaskStore); ok && registrar != nil {
			requestedKey := agentmailbox.DirectExecutionKey{
				ParentSessionID:     parentSessionID,
				OriginTurnID:        turnID,
				TaskID:              childSession.ID,
				ExecutionGeneration: agentcontrol.ContextInt64(childSession, toolbroker.AgentSessionContextExecutionGeneration),
			}
			requiredTurnID, requiredTaskID = turnID, childSession.ID
			if directRegistrar, directOK := c.handler.AgentMailboxStore().(agentmailbox.DirectExecutionBindingStore); directOK && directRegistrar != nil {
				bound, registerErr := directRegistrar.RegisterDirectRequiredTask(ctx, requestedKey)
				if registerErr != nil {
					c.cleanupAPISpawnIsolation(ctx, childSession)
					_ = storage.Delete(ctx, childSession.ID)
					return nil, fmt.Errorf("register parent direct required task: %w", registerErr)
				}
				registeredDirectKey = bound
				directBindingRegistered = true
				childSession.SetContext(toolbroker.AgentSessionContextExecutionGeneration, bound.ExecutionGeneration)
			} else if err := registrar.RegisterRequiredTask(ctx, parentSessionID, turnID, childSession.ID); err != nil {
				c.cleanupAPISpawnIsolation(ctx, childSession)
				_ = storage.Delete(ctx, childSession.ID)
				return nil, fmt.Errorf("register parent required task: %w", err)
			} else {
				childSession.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(1))
			}
			if err := storage.Save(ctx, childSession); err != nil {
				if directBindingRegistered {
					_ = c.handler.AgentMailboxStore().(agentmailbox.DirectExecutionBindingStore).UnregisterDirectRequiredTask(ctx, registeredDirectKey)
				} else {
					_ = registrar.UnregisterRequiredTask(ctx, parentSessionID, requiredTurnID, requiredTaskID)
				}
				c.cleanupAPISpawnIsolation(ctx, childSession)
				_ = storage.Delete(ctx, childSession.ID)
				return nil, fmt.Errorf("persist direct execution binding: %w", err)
			}
		}
	}
	c.subscribeAgentCompletion(parentSessionID, childSession)

	// The durable reservation exists from this point on. Any failure that
	// leaves the child unusable must compensate it, otherwise the row stays
	// active and keeps counting against agents.maxThreads until a manual
	// consistency audit (N1).
	rollbackSpawnFailure := func(cause error) error {
		c.cleanupAPISpawnIsolation(ctx, childSession)
		if requiredTurnID != "" && requiredTaskID != "" {
			if registrar, ok := c.handler.AgentMailboxStore().(agentmailbox.RequiredTaskStore); ok && registrar != nil {
				var unregisterErr error
				if directBindingRegistered {
					if directRegistrar, directOK := c.handler.AgentMailboxStore().(agentmailbox.DirectExecutionBindingStore); directOK && directRegistrar != nil {
						unregisterErr = directRegistrar.UnregisterDirectRequiredTask(ctx, registeredDirectKey)
					} else {
						unregisterErr = fmt.Errorf("direct execution binding store is unavailable")
					}
				} else {
					unregisterErr = registrar.UnregisterRequiredTask(ctx, parentSessionID, requiredTurnID, requiredTaskID)
				}
				if unregisterErr != nil {
					cause = fmt.Errorf("%w (required task unregister failed: %v)", cause, unregisterErr)
				}
			}
		}
		if hub := c.handler.getSessionHub(); hub != nil {
			hub.Stop(sessionID)
		}
		if deleteErr := storage.Delete(ctx, childSession.ID); deleteErr != nil && !stderrors.Is(deleteErr, chat.ErrSessionNotFound) {
			cause = fmt.Errorf("%w (spawn session cleanup failed: %v)", cause, deleteErr)
		}
		// 释放预约必须是回滚的最后一次写入：投影刷新（materialize）按会话存储重写
		// registry，若先释放、后删容器，并发投影会按“仍在存储里的 active 子会话”
		// 把刚释放的行重新写回 active，预约就不再被回收（flaky：N1 回滚用例）。
		if releaseErr := c.releaseAgentSpawnReservation(ctx, childSession, cause.Error()); releaseErr != nil {
			cause = fmt.Errorf("%w (spawn reservation release failed: %v)", cause, releaseErr)
		}
		return cause
	}

	actor, err := c.handler.getSessionHub().GetOrCreate(sessionID)
	if err != nil {
		return nil, rollbackSpawnFailure(fmt.Errorf("create child session actor: %w", err))
	}
	queued := false
	if message := strings.TrimSpace(args.Message); message != "" {
		// Delegated spawn runs are independent of this turn's clean completion:
		// otherwise a parent that finishes (or parks) while its child is still
		// working cancels the child via the inherited run context. Explicit
		// interrupts, failures and deadlines still propagate.
		if err := actor.SubmitChildPromptAsync(ctx, message, toolbroker.SpawnAgentRunMetaFromContext(childSession)); err != nil {
			return nil, rollbackSpawnFailure(fmt.Errorf("queue child prompt: %w", err))
		}
		queued = true
	}
	result, err := c.snapshot(ctx, sessionID)
	if err != nil {
		if !queued {
			// 没有排队任何 prompt，因此不存在会把这笔预约推到终态的 run：不回滚就等于
			// 留下一个永久 active 的僵尸行，持续占用 agents.maxThreads（与 N1 同类）。
			return nil, rollbackSpawnFailure(fmt.Errorf("snapshot child session: %w", err))
		}
		// 已有 prompt 在跑：此时删除子会话等于杀掉一个活着的 agent，只上报诊断原因，
		// 让正常的完成回调（subscribeAgentCompletion）去收敛预约。
		return nil, err
	}
	result.Created = true
	result.Queued = queued
	c.dispatchAgentHook(runtimehooks.EventSubagentStart, apiSpawnAgentHookPayload(parentSessionID, childSession, map[string]interface{}{
		"queued": queued,
	}))
	return result, nil
}

// apiParentWorkspacePath returns the parent's effective directory binding.
func apiParentWorkspacePath(parentSession *chat.Session) string {
	if parentSession == nil {
		return ""
	}
	return strings.TrimSpace(sessionmeta.String(parentSession.Metadata.Context, sessionmeta.WorkspacePath))
}

// apiParentAllowedRoots snapshots the parent session's own admissions. The child
// never inherits them; the snapshot only authorizes the requested binding.
func apiParentAllowedRoots(parentSession *chat.Session) []string {
	if parentSession == nil {
		return nil
	}
	return chat.SessionAllowedRoots(parentSession)
}

// apiSpawnBindingPermissionMode resolves the child's effective mode for the
// pre-spawn directory gate: the broker's resolved request first, then the
// parent session's persisted mode, then the ordinary default.
func apiSpawnBindingPermissionMode(args toolbroker.SpawnAgentArgs, parentSession *chat.Session) runtimepolicy.Mode {
	mode := strings.TrimSpace(args.EffectivePermissionMode)
	if mode == "" {
		mode = strings.TrimSpace(args.PermissionMode)
	}
	if mode == "" {
		mode = strings.TrimSpace(runtimehost.ExtractSessionContext(parentSession).PermissionMode)
	}
	if mode == "" {
		mode = string(runtimepolicy.ModeDefault)
	}
	return runtimepolicy.Mode(mode)
}

// apiParentBindingPolicy returns the main agent's live policy for the pre-spawn
// check. It does not reconstruct a second policy; execution-time policy still
// enforces the same boundary when no actor is live.
func (c *sessionAgentController) apiParentBindingPolicy(parentSession *chat.Session) *runtimepolicy.ToolExecutionPolicy {
	if c == nil || c.handler == nil || parentSession == nil {
		return nil
	}
	// The live parent actor holds the main agent's effective policy. Do not
	// rebuild a second policy for preflight: no actor means no inherited
	// boundary to check here, and execution-time policy still applies.
	if hub := c.handler.getSessionHub(); hub != nil {
		if actor, ok := hub.Get(parentSession.ID); ok && actor != nil {
			return actor.ToolExecutionPolicy()
		}
	}
	return nil
}

// applyAPISpawnIsolation creates a git worktree when isolation=worktree and binds
// workspace_path for the child actor. Failures do not fall back to the main tree.
func (c *sessionAgentController) applyAPISpawnIsolation(ctx context.Context, childSession *chat.Session, args toolbroker.SpawnAgentArgs) error {
	if c == nil || childSession == nil {
		return nil
	}
	mode, err := worktree.NormalizeMode(args.Isolation)
	if err != nil {
		return err
	}
	childSession.SetContext(toolbroker.AgentSessionContextIsolation, mode)
	if mode != worktree.ModeWorktree {
		return nil
	}
	repoRoot := c.resolveAPISpawnRepoRoot(childSession)
	handle, err := worktree.Create(ctx, worktree.Options{
		RepoRoot:  repoRoot,
		SessionID: childSession.ID,
	})
	if err != nil {
		return err
	}
	childSession.SetContext(toolbroker.AgentSessionContextWorktreePath, handle.Path)
	childSession.SetContext(toolbroker.AgentSessionContextWorktreeBranch, handle.Branch)
	childSession.SetContext(toolbroker.AgentSessionContextWorktreeRepoRoot, handle.RepoRoot)
	childSession.SetContext(sessionmeta.WorkspacePath, handle.Path)
	// Default claim/write scope: isolation root so path claims / team write_paths
	// can inherit the worktree without falling back to the main tree.
	childSession.SetContext(toolbroker.AgentSessionContextWritePaths, []string{handle.Path})
	return nil
}

func (c *sessionAgentController) resolveAPISpawnRepoRoot(childSession *chat.Session) string {
	if childSession != nil {
		if path := agentcontrol.ContextString(childSession, sessionmeta.WorkspacePath); path != "" {
			return path
		}
		if path := agentcontrol.ContextString(childSession, toolbroker.AgentSessionContextWorktreeRepoRoot); path != "" {
			return path
		}
	}
	if c != nil && c.handler != nil {
		if runtimeConfig := c.handler.resolveRuntimeConfig(UsageScope{}); runtimeConfig != nil {
			if root := strings.TrimSpace(runtimeConfig.Workspace.Root); root != "" {
				return root
			}
		}
	}
	return ""
}

// cleanupAPISpawnIsolation removes a child worktree when isolation=worktree.
// Safe when isolation is none, already applied/discarded, or context is incomplete.
func (c *sessionAgentController) cleanupAPISpawnIsolation(ctx context.Context, childSession *chat.Session) error {
	if childSession == nil {
		return nil
	}
	session := childSession
	if c != nil && c.handler != nil && c.handler.sessionManager != nil {
		if loaded, err := c.handler.sessionManager.Get(ctx, childSession.ID); err == nil && loaded != nil {
			session = loaded
		}
	}
	mode := agentcontrol.ContextString(session, toolbroker.AgentSessionContextIsolation)
	path := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreePath)
	if mode != worktree.ModeWorktree || path == "" {
		return nil
	}
	handle := &worktree.Handle{
		Path:      path,
		Branch:    agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeBranch),
		RepoRoot:  agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeRepoRoot),
		SessionID: strings.TrimSpace(session.ID),
	}
	// Product invariant (same as the CLI host): close must never silently
	// destroy uncommitted worktree changes. A dirty worktree is kept for an
	// explicit apply/discard decision; only clean worktrees are removed. A
	// status failure is treated as "worktree already gone" and falls through to
	// Remove, matching the CLI cleanup path.
	if dirty, statusErr := handle.DiffStat(ctx); statusErr == nil && strings.TrimSpace(dirty) != "" {
		if childSession != nil {
			childSession.SetContext(toolbroker.AgentSessionContextWorktreeDisposition, toolbroker.WorktreeDispositionKeptUncommitted)
		}
		session.SetContext(toolbroker.AgentSessionContextWorktreeDisposition, toolbroker.WorktreeDispositionKeptUncommitted)
		if c != nil && c.handler != nil && c.handler.sessionManager != nil {
			_ = c.handler.sessionManager.Update(ctx, session)
		}
		return nil
	}
	if err := handle.Remove(ctx); err != nil {
		return err
	}
	clearAPISpawnWorktreeContext(session, "")
	if c != nil && c.handler != nil && c.handler.sessionManager != nil {
		_ = c.handler.sessionManager.Update(ctx, session)
	}
	return nil
}

func clearAPISpawnWorktreeContext(session *chat.Session, disposition string) {
	if session == nil {
		return
	}
	session.SetContext(toolbroker.AgentSessionContextWorktreePath, "")
	session.SetContext(toolbroker.AgentSessionContextWorktreeBranch, "")
	session.SetContext(toolbroker.AgentSessionContextWritePaths, []string{})
	if repoRoot := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeRepoRoot); repoRoot != "" {
		session.SetContext(sessionmeta.WorkspacePath, repoRoot)
	}
	if disposition = strings.TrimSpace(disposition); disposition != "" {
		session.SetContext(toolbroker.AgentSessionContextWorktreeDisposition, disposition)
	}
}

// apiSessionReadOnlyRoots returns the session's read-only exempt external roots
// (F5): a worktree-isolated child names its main repo so reading it (view/grep)
// skips the external_dir:admit approval; writes under the repo still go
// through the gate.
func apiSessionReadOnlyRoots(session *chat.Session) []string {
	return runtimehost.ExtractSessionContext(session).ReadOnlyRoots
}

func apiSpawnWorktreeHandle(session *chat.Session) (*worktree.Handle, error) {
	if session == nil {
		return nil, fmt.Errorf("session is required")
	}
	mode := agentcontrol.ContextString(session, toolbroker.AgentSessionContextIsolation)
	path := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreePath)
	branch := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeBranch)
	repoRoot := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeRepoRoot)
	disposition := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeDisposition)
	if mode != worktree.ModeWorktree {
		return nil, fmt.Errorf("session %s isolation is %q (want worktree)", strings.TrimSpace(session.ID), mode)
	}
	if path == "" {
		if disposition != "" {
			return nil, fmt.Errorf("session %s worktree already %s", strings.TrimSpace(session.ID), disposition)
		}
		return nil, fmt.Errorf("session %s has no worktree path", strings.TrimSpace(session.ID))
	}
	if branch == "" || repoRoot == "" {
		return nil, fmt.Errorf("session %s worktree context incomplete (branch/repo_root required)", strings.TrimSpace(session.ID))
	}
	return &worktree.Handle{
		Path:      path,
		Branch:    branch,
		RepoRoot:  repoRoot,
		SessionID: strings.TrimSpace(session.ID),
	}, nil
}

func (c *sessionAgentController) ApplyWorktree(ctx context.Context, args toolbroker.ApplyAgentWorktreeArgs) (*toolbroker.AgentWorktreeResult, error) {
	sessionRef := strings.TrimSpace(firstNonEmptyAPIString(args.ID, args.SessionID))
	if sessionRef == "" {
		return nil, fmt.Errorf("id is required")
	}
	sessionID, err := c.resolveTargetSessionID(ctx, sessionRef)
	if err != nil {
		return nil, err
	}
	if err := c.rejectAPIBatchTaskMessageTarget(ctx, toolbroker.ToolSubagentApplyWorktree, sessionID); err != nil {
		return nil, err
	}
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, fmt.Errorf("session manager is not configured")
	}
	session, err := c.handler.sessionManager.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	handle, err := apiSpawnWorktreeHandle(session)
	if err != nil {
		return nil, err
	}
	if state := c.handler.resolveAgentRuntimeState(ctx, sessionID); apiAgentRuntimeStateExecuting(state) {
		// Landing a worktree while its session still holds a turn races the
		// child's remaining writes (2026-09-27 incident: a child applied its own
		// worktree mid-turn). Wait or close first; "no evidence" never blocks.
		return nil, fmt.Errorf(
			"apply refused: session %s is still executing (runtime_state=%s); wait for it to finish (subagent_wait) or close it (subagent_close) before landing its worktree",
			sessionID, state,
		)
	}
	diffStat, _ := handle.DiffStat(ctx)
	report, err := handle.ApplyWithReport(ctx, worktree.ApplyOptions{
		Paths: append([]string(nil), args.Paths...),
		Force: args.Force,
	})
	if err != nil {
		// H14: a refused apply already carries the conflicting paths and the
		// next_action in its message, so the parent sees what to do instead of
		// a bare git failure.
		return nil, err
	}
	result := &toolbroker.AgentWorktreeResult{
		ID:                sessionID,
		SessionID:         sessionID,
		Action:            "apply",
		Isolation:         worktree.ModeWorktree,
		WorktreePath:      handle.Path,
		WorktreeBranch:    handle.Branch,
		RepoRoot:          handle.RepoRoot,
		DiffStat:          diffStat,
		Paths:             append([]string(nil), args.Paths...),
		Applied:           report.Applied,
		Kept:              args.Keep,
		SkippedPaths:      append([]string(nil), report.SkippedPaths...),
		DeferredDeletions: append([]string(nil), report.DeferredDeletions...),
		ForceBackupCommit: report.BackupCommit,
	}
	notes := make([]string, 0, 3)
	if len(report.SkippedPaths) > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d worktree path(s) are outside the requested paths filter and were not applied: %s",
			len(report.SkippedPaths), strings.Join(report.SkippedPaths, ", ")))
	}
	if len(report.DeferredDeletions) > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d path(s) deleted in the worktree branch were left in place (a path checkout cannot express deletions): %s",
			len(report.DeferredDeletions), strings.Join(report.DeferredDeletions, ", ")))
	}
	if report.BackupCommit != "" {
		notes = append(notes, fmt.Sprintf(
			"forced apply overwrote tracked main-tree changes; a snapshot was kept at %s (recover with: git stash apply %s)",
			report.BackupCommit, report.BackupCommit))
	}
	result.NextAction = strings.Join(notes, "; ")
	if !args.Keep {
		if err := handle.Remove(ctx); err != nil {
			return nil, fmt.Errorf("apply succeeded but worktree remove failed: %w", err)
		}
		clearAPISpawnWorktreeContext(session, toolbroker.WorktreeDispositionApplied)
		result.Removed = true
		result.WorktreePath = ""
	} else {
		session.SetContext(toolbroker.AgentSessionContextWorktreeDisposition, toolbroker.WorktreeDispositionApplied)
	}
	if err := c.handler.sessionManager.Update(ctx, session); err != nil {
		return nil, err
	}
	if status, statusErr := c.snapshot(ctx, sessionID); statusErr == nil {
		result.Status = status
	}
	return result, nil
}

func (c *sessionAgentController) DiscardWorktree(ctx context.Context, args toolbroker.DiscardAgentWorktreeArgs) (*toolbroker.AgentWorktreeResult, error) {
	sessionRef := strings.TrimSpace(firstNonEmptyAPIString(args.ID, args.SessionID))
	if sessionRef == "" {
		return nil, fmt.Errorf("id is required")
	}
	sessionID, err := c.resolveTargetSessionID(ctx, sessionRef)
	if err != nil {
		return nil, err
	}
	if err := c.rejectAPIBatchTaskMessageTarget(ctx, toolbroker.ToolSubagentDiscardWorktree, sessionID); err != nil {
		return nil, err
	}
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, fmt.Errorf("session manager is not configured")
	}
	session, err := c.handler.sessionManager.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	handle, err := apiSpawnWorktreeHandle(session)
	if err != nil {
		return nil, err
	}
	if state := c.handler.resolveAgentRuntimeState(ctx, sessionID); apiAgentRuntimeStateExecuting(state) {
		// Removing a worktree under a session that still holds a turn deletes
		// the child's workspace while it may still be writing.
		return nil, fmt.Errorf(
			"discard refused: session %s is still executing (runtime_state=%s); wait for it to finish (subagent_wait) or close it (subagent_close) before discarding its worktree",
			sessionID, state,
		)
	}
	diffStat, _ := handle.DiffStat(ctx)
	if err := handle.Remove(ctx); err != nil {
		return nil, err
	}
	clearAPISpawnWorktreeContext(session, toolbroker.WorktreeDispositionDiscarded)
	if err := c.handler.sessionManager.Update(ctx, session); err != nil {
		return nil, err
	}
	result := &toolbroker.AgentWorktreeResult{
		ID:             sessionID,
		SessionID:      sessionID,
		Action:         "discard",
		Isolation:      worktree.ModeWorktree,
		WorktreeBranch: handle.Branch,
		RepoRoot:       handle.RepoRoot,
		DiffStat:       diffStat,
		Discarded:      true,
		Removed:        true,
	}
	if status, statusErr := c.snapshot(ctx, sessionID); statusErr == nil {
		result.Status = status
	}
	return result, nil
}

func firstNonEmptyAPIString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func annotateAPISpawnWorktreeCompletion(ctx context.Context, c *sessionAgentController, childSession *chat.Session, payload map[string]interface{}) {
	if payload == nil || childSession == nil {
		return
	}
	session := childSession
	if c != nil && c.handler != nil && c.handler.sessionManager != nil {
		if loaded, err := c.handler.sessionManager.Get(ctx, childSession.ID); err == nil && loaded != nil {
			session = loaded
		}
	}
	mode := agentcontrol.ContextString(session, toolbroker.AgentSessionContextIsolation)
	if mode != worktree.ModeWorktree {
		return
	}
	path := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreePath)
	branch := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeBranch)
	repoRoot := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeRepoRoot)
	disposition := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreeDisposition)
	if path != "" {
		payload["worktree_path"] = path
		payload["worktree_pending"] = disposition == ""
		payload["isolation"] = mode
		if branch != "" {
			payload["worktree_branch"] = branch
		}
		if repoRoot != "" {
			payload["worktree_repo_root"] = repoRoot
		}
		handle := &worktree.Handle{Path: path, Branch: branch, RepoRoot: repoRoot, SessionID: strings.TrimSpace(session.ID)}
		if diff, err := handle.DiffStat(ctx); err == nil && strings.TrimSpace(diff) != "" {
			payload["worktree_diff_stat"] = diff
		}
		payload["next_action"] = "Call subagent_apply_worktree to land changes in the main repo, or subagent_discard_worktree to drop them. subagent_close also cleans remaining worktrees."
		return
	}
	if disposition != "" {
		payload["worktree_disposition"] = disposition
		payload["worktree_pending"] = false
		payload["isolation"] = mode
	}
}

func (c *sessionAgentController) subscribeAgentCompletion(parentSessionID string, childSession *chat.Session) {
	if c == nil || c.handler == nil || childSession == nil || c.handler.supervisionRuntimeClosed.Load() || agentcontrol.IsBatchWorkerSession(childSession) {
		return
	}
	bus := c.handler.getRuntimeEventBus()
	store := c.handler.getSessionEventStore()
	if bus == nil || store == nil {
		return
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID := strings.TrimSpace(childSession.ID)
	if parentSessionID == "" || childSessionID == "" {
		return
	}
	childPath := apiAgentSessionPath(childSession)
	childDepth := apiAgentSessionDepth(childSession)
	childType := ""
	if value, ok := childSession.GetContext(toolbroker.AgentSessionContextAgentType); ok {
		if text, ok := value.(string); ok {
			childType = strings.TrimSpace(text)
		}
	}

	// P1-5 方案 2: mirror throttled child tool progress onto the parent stream as
	// the live-only subagent.progress event. P0-1c/M7: the mirror is per host
	handler := func(event runtimeevents.Event) {
		if !strings.EqualFold(strings.TrimSpace(event.SessionID), childSessionID) {
			return
		}
		eventType := strings.TrimSpace(event.Type)
		// P0-2: a child blocked on an approval/question must reach the parent
		// even when the parent already ended its turn. Both edges are projected
		// into the durable inbox and the request edge doubles as a controlled
		// wake request.
		switch eventType {
		case chat.EventApprovalRequested, chat.EventQuestionAsked:
			c.projectAgentApproval(context.Background(), parentSessionID, childSessionID, childPath, eventType, event.Payload)
			return
		case chat.EventApprovalResolved, chat.EventQuestionAnswered:
			c.resolveAgentApproval(context.Background(), parentSessionID, childSessionID, childPath, eventType, event.Payload)
			return
		case toolprotocol.EventTypeProgress:
			return
		}
		if eventType != chat.EventSessionEnd && eventType != chat.EventSessionInterrupted {
			return
		}
		if !chat.IsFinalChildCompletionEvent(event) {
			return
		}
		status := agentCompletionStatus(event)
		payload := map[string]interface{}{
			"agent_id":              childSessionID,
			"session_id":            childSessionID,
			"child_session_id":      childSessionID,
			"parent_session_id":     parentSessionID,
			"path":                  childPath,
			"source_event_type":     eventType,
			"source_event_trace_id": strings.TrimSpace(event.TraceID),
			"status":                status,
		}
		if !event.Timestamp.IsZero() {
			payload["source_event_timestamp"] = event.Timestamp.UTC().Format(time.RFC3339Nano)
		}
		if childDepth > 0 {
			payload["depth"] = childDepth
		}
		if childType != "" {
			payload["agent_type"] = childType
			payload["role"] = childType
		}
		toolbroker.AddSpawnAgentRoutePayload(payload, childSession)
		chat.CopyChildCompletionFields(payload, event.Payload)
		if strings.TrimSpace(payloadStringValue(payload, "summary")) == "" {
			completionSession := childSession
			if c.handler.sessionManager != nil {
				if loaded, loadErr := c.handler.sessionManager.Get(context.Background(), childSessionID); loadErr == nil && loaded != nil {
					completionSession = loaded
				}
			}
			if summary := chat.ChildCompletionSummary(completionSession, event.Payload); summary != "" {
				payload["summary"] = summary
			}
		}
		// 方案 §2.1 / D4：镜像载荷补齐规范化字段，使 agent-controller 与
		// scheduler 两个生产者的 subagent.completed 同构（success 为权威，
		// status 保留为兼容别名）。归一化只有一处实现（usageanalytics）。
		payload["source"] = "agent_controller"
		// Durable batch workers report through the batch coordinator/outbox,
		// including workers whose session context was not yet tagged. A failed
		// lookup is not evidence that this is a direct child; retry via recovery.
		if batchStore := c.handler.peekSubagentBatchStore(); batchStore != nil {
			_, _, batch, err := subagentbatch.FindTaskByChildSessionIDInParentSession(context.Background(), batchStore, parentSessionID, childSessionID)
			if err != nil {
				c.handler.releaseAgentChildCompletionRecovery(childSessionID)
				logger.Warnf("api child completion batch lookup failed: parent=%s child=%s: %v", parentSessionID, childSessionID, err)
				return
			}
			if batch {
				return
			}
		}
		if strings.TrimSpace(payloadStringValue(payload, "batch_id")) != "" {
			return // Batch coordinator/outbox owns completion, including run settlement.
		}
		usageanalytics.NormalizeSubagentCompletionPayload(payload, status)
		// Keep worktree after completion so parent can apply/discard explicitly.
		// subagent_close still cleans remaining worktrees.
		annotateAPISpawnWorktreeCompletion(context.Background(), c, childSession, payload)
		// Persist the result before publishing any wake that can start the
		// parent. Otherwise the resumed turn can race ahead of this mailbox row
		// and observe a settled child without its result.
		completionMessage := toolbroker.BuildSubagentCompletionMailboxMessage(parentSessionID, childSessionID, childPath, childType, eventType, payload)
		if strings.TrimSpace(payloadStringValue(payload, "batch_id")) == "" {
			if err := agentmailboxadapter.DirectChildReport(
				context.Background(),
				c.handler.AgentMailboxStore(),
				parentSessionID,
				childSessionID,
				childType,
				runtimeSessionContextString(childSession, toolbroker.AgentSessionContextParentTurnID),
				status,
				event,
				payload,
				"",
				agentcontrol.ContextInt64(childSession, toolbroker.AgentSessionContextExecutionGeneration),
			); err != nil {
				c.handler.releaseAgentChildCompletionRecovery(childSessionID)
				logger.Warnf("api child report mailbox persistence failed: parent=%s child=%s: %v", parentSessionID, childSessionID, err)
				return
			}
		}
		var completionErr error
		// A terminal settles an execution, never the reusable child container or
		// its descendants. Only explicit close commands own subtree closure.
		payload = toolbroker.AnnotateSubagentCompletionDisplayMirror(payload, completionMessage, nil)
		if runErr := c.completeSupervisedRun(context.Background(), parentSessionID, childSessionID, status, eventType, event.Payload); runErr != nil {
			completionErr = stderrors.Join(completionErr, runErr)
		}
		c.dispatchAgentHook(runtimehooks.EventSubagentStop, cloneProfileContextValues(payload))
		mirrored := runtimeevents.Event{
			Type:      "subagent.completed",
			TraceID:   strings.TrimSpace(event.TraceID),
			AgentName: "agent-controller",
			SessionID: parentSessionID,
			Payload:   payload,
			Timestamp: event.Timestamp,
		}
		if mirrored.Timestamp.IsZero() {
			mirrored.Timestamp = time.Now().UTC()
		}
		if seq, err := store.AppendEvent(context.Background(), mirrored); err == nil {
			if mirrored.Payload == nil {
				mirrored.Payload = map[string]interface{}{}
			}
			mirrored.Payload["seq"] = seq
		} else {
			completionErr = stderrors.Join(completionErr, fmt.Errorf("append parent completion mirror: %w", err))
		}
		bus.Publish(mirrored)
		if completionErr != nil {
			c.handler.releaseAgentChildCompletionRecovery(childSessionID)
			logger.Warnf("api child completion projection will be retried: parent=%s child=%s: %v", parentSessionID, childSessionID, completionErr)
		}
	}
	c.handler.replaceAgentChildCompletionSubscription(bus, childSessionID, handler)
}

// completeSupervisedRun marks the child's supervised execution run terminal
// (P3 doc 7.3 mapping): session_end -> succeeded, interrupted/stopped ->
// canceled, explicit failure -> failed. Best-effort: an absent run (unsupervised
// spawn, already terminal) is a no-op. Ambiguous identities never settle a run.
func (c *sessionAgentController) completeSupervisedRun(ctx context.Context, parentSessionID, childSessionID, completionStatus, sourceEventType string, eventPayload ...map[string]interface{}) error {
	if c == nil || c.handler == nil {
		return nil
	}
	supervisor := c.handler.getExecutionSupervisor()
	if supervisor == nil || supervisor.Store == nil {
		return nil
	}
	var payload map[string]interface{}
	if len(eventPayload) > 0 {
		payload = eventPayload[0]
	}
	run, err := resolveAPIChildCompletionRun(ctx, supervisor.Store, parentSessionID, childSessionID, payload)
	if err != nil {
		return err
	}
	if run == nil || run.Terminal() {
		return nil
	}
	status := supervision.RunStatusSucceeded
	switch strings.ToLower(strings.TrimSpace(completionStatus)) {
	case "canceled", "cancelled", "stopped", "interrupted":
		status = supervision.RunStatusCanceled
	case "failed", "error", "failure", "failed_with_result":
		status = supervision.RunStatusFailed
	case "timed_out", "timeout":
		status = supervision.RunStatusTimedOut
	}
	if err := supervisor.CompleteRun(ctx, run.RunID, status, "", "", map[string]interface{}{
		"source_event_type": sourceEventType,
		"status":            status,
	}); err != nil {
		return fmt.Errorf("complete supervised child run %s: %w", run.RunID, err)
	}
	return nil
}

// projectAgentApproval bridges a child approval/question edge into the durable
// parent mailbox as an attention message. Mailbox v2 is the only model-visible
// path; no supervision notification is written here.
func (c *sessionAgentController) projectAgentApproval(ctx context.Context, parentSessionID, childSessionID, childPath, eventType string, payload map[string]interface{}) {
	if c == nil || c.handler == nil {
		return
	}
	var childSession *chat.Session
	if c.handler.sessionManager != nil {
		if session, err := c.handler.sessionManager.Get(ctx, childSessionID); err == nil && session != nil {
			childSession = session
		}
	}
	c.appendAPIAgentAttention(ctx, parentSessionID, childSessionID, childPath, eventType, payload, childSession)
}

func (c *sessionAgentController) appendAPIAgentAttention(ctx context.Context, parentSessionID, childSessionID, childPath, eventType string, payload map[string]interface{}, childSession *chat.Session) {
	if c == nil || c.handler == nil || c.handler.AgentMailboxStore() == nil {
		return
	}
	taskID, displayName, parentTurnID := c.apiAgentMailboxIdentity(ctx, parentSessionID, childSessionID, childSession)
	message, ok, err := agentmailboxadapter.AttentionReport(
		parentSessionID,
		taskID,
		childSessionID,
		displayName,
		parentTurnID,
		eventType,
		payload,
		time.Now().UTC(),
	)
	if err != nil || !ok {
		return
	}
	if err := agentmailbox.EnqueueOrAppend(ctx, c.handler.AgentMailboxStore(), message); err != nil {
		logger.Warnf("api child attention mailbox persistence failed: parent=%s child=%s path=%s: %v",
			parentSessionID, childSessionID, childPath, err)
	}
}

func (c *sessionAgentController) apiAgentMailboxIdentity(ctx context.Context, parentSessionID, childSessionID string, childSession *chat.Session) (taskID, displayName, parentTurnID string) {
	taskID = strings.TrimSpace(childSessionID)
	if childSession != nil {
		parentTurnID = runtimeSessionContextString(childSession, toolbroker.AgentSessionContextParentTurnID)
		displayName = runtimeSessionContextString(childSession, toolbroker.AgentSessionContextAgentType)
	}
	if c == nil || c.handler == nil {
		return taskID, displayName, parentTurnID
	}
	store := c.handler.peekSubagentBatchStore()
	if store == nil {
		return taskID, displayName, parentTurnID
	}
	task, batchID, found, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, store, parentSessionID, childSessionID)
	if err != nil || !found {
		return taskID, displayName, parentTurnID
	}
	if value := strings.TrimSpace(task.TaskID); value != "" {
		taskID = value
	}
	if value := firstNonEmptyString(strings.TrimSpace(task.TaskSubject), strings.TrimSpace(task.Role)); value != "" {
		displayName = value
	}
	if parentTurnID == "" {
		if batch, getErr := store.GetBatch(ctx, batchID); getErr == nil && batch != nil {
			parentTurnID = strings.TrimSpace(batch.ParentTurnID)
		}
	}
	return taskID, displayName, parentTurnID
}

// resolveAgentApproval supersedes the attention row with a mailbox-v2 progress
// report. The task is not terminal yet, so it must not fabricate a terminal
// message or write a second supervision lifecycle row.
func (c *sessionAgentController) resolveAgentApproval(ctx context.Context, parentSessionID, childSessionID, childPath, eventType string, payload map[string]interface{}) {
	if c == nil || c.handler == nil || c.handler.AgentMailboxStore() == nil {
		return
	}
	var childSession *chat.Session
	if session, err := c.handler.sessionManager.Get(ctx, childSessionID); err == nil && session != nil {
		childSession = session
	}
	taskID, displayName, parentTurnID := c.apiAgentMailboxIdentity(ctx, parentSessionID, childSessionID, childSession)
	message, ok, err := agentmailboxadapter.AttentionResolutionReport(
		parentSessionID,
		taskID,
		childSessionID,
		displayName,
		parentTurnID,
		eventType,
		payload,
		time.Now().UTC(),
	)
	if err != nil || !ok {
		return
	}
	if err := agentmailbox.EnqueueOrAppend(ctx, c.handler.AgentMailboxStore(), message); err != nil {
		logger.Warnf("api child attention resolution mailbox persistence failed: parent=%s child=%s path=%s: %v",
			parentSessionID, childSessionID, childPath, err)
	}
}

// wakeSupervisedParent drains pending critical-lifecycle wakes for the
// parent session and starts one parent turn when the parent is runnable.
// Busy parents keep the wake durable for the next runnable transition; the
// natural-turn preflight additionally injects the digest as a fallback.
func (c *sessionAgentController) wakeSupervisedParent(ctx context.Context, rootScopeID, parentSessionID string) error {
	if c == nil || c.handler == nil {
		return fmt.Errorf("supervision wake: controller is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rootScopeID = strings.TrimSpace(rootScopeID)
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return fmt.Errorf("supervision wake: parent session id is required")
	}
	if rootScopeID == "" {
		rootScopeID = parentSessionID
	}
	store := c.handler.getSupervisionStore()
	if store == nil {
		return fmt.Errorf("supervision wake: supervision store is not configured")
	}
	digest, err := supervision.BuildDigest(ctx, store, supervision.DigestRequest{
		RootScopeID:           rootScopeID,
		TargetParentSessionID: parentSessionID,
		Limit:                 20,
		HostCapabilities:      c.handler.supervisionHostCapabilities(),
	})
	if err != nil {
		return fmt.Errorf("supervision wake: build durable digest: %w", err)
	}
	// A notification that has already been delivered and has no new decision
	// is intentionally left durable but does not justify another synthetic
	// model turn. The normal user turn still sees it through preflight.
	if digest == nil || len(digest.Items) == 0 {
		return nil
	}
	hub := c.handler.getSessionHub()
	if hub == nil {
		return fmt.Errorf("supervision wake: session hub is not configured")
	}
	actor, err := hub.GetOrCreate(parentSessionID)
	if err != nil {
		return fmt.Errorf("supervision wake: get parent actor: %w", err)
	}
	if state, ok := actor.StateSummary(); ok {
		switch state.Status {
		case chat.SessionRunning, chat.SessionWaitingApproval, chat.SessionWaitingInput, chat.SessionRewinding:
			// Do not turn a busy/interactive parent into a competing run. The
			// lifecycle row remains unresolved and will be picked up by the
			// next natural turn or another wake edge.
			return fmt.Errorf("supervision wake: parent session %s is busy (%s)", parentSessionID, state.Status)
		}
		if state.TurnPhase == chat.ParentTurnPhaseWaiting {
			// A parked parent turn is owned by the mailbox turn gate. A
			// supervision digest is not a child terminal report and must not
			// bypass that gate by minting a successor turn.
			return fmt.Errorf("supervision wake: parent session %s is waiting on its mailbox turn", parentSessionID)
		}
	}
	prompt := strings.TrimSpace(digest.Text)
	if prompt == "" {
		prompt = "A durable supervision notification is pending for this session. Review it with the supervision tools before continuing."
	}
	_, err = actor.ContinueAsyncWithReceipt(context.WithoutCancel(ctx), &team.RunMeta{
		Source: "supervision_wake",
	}, chat.ContinueOption{
		ContinuationPrompt: prompt,
		ContinuationMetadata: map[string]interface{}{
			supervisionContinuationMetadataKey: true,
		},
		StripMetadataKeys: []string{supervisionContinuationMetadataKey},
	})
	if err != nil {
		return fmt.Errorf("supervision wake: parent admission failed: %w", err)
	}
	// Acceptance is deliberately not treated as notification acknowledgement.
	// The lifecycle row remains durable until the parent actually reads and
	// decides it; this method only proves that an actor run was admitted.
	return nil
}
func (c *sessionAgentController) dispatchAgentHook(event runtimehooks.Event, payload map[string]interface{}) {
	if c == nil || c.handler == nil || len(payload) == 0 {
		return
	}
	runtimeConfig := c.handler.resolveRuntimeConfig(UsageScope{})
	if runtimeConfig == nil {
		return
	}
	workspace := strings.TrimSpace(runtimeConfig.Workspace.Root)
	merged := c.handler.mergeDeclarativeAgentHooks(runtimeConfig.Hooks, workspace)
	if len(merged) == 0 {
		return
	}
	runtimehooks.NewManager(merged).DispatchAsync(context.Background(), event, payload)
}

func apiSpawnAgentHookPayload(parentSessionID string, childSession *chat.Session, extra map[string]interface{}) map[string]interface{} {
	if childSession == nil {
		return nil
	}
	childSessionID := strings.TrimSpace(childSession.ID)
	if childSessionID == "" {
		return nil
	}
	payload := map[string]interface{}{
		"agent_id":          childSessionID,
		"session_id":        childSessionID,
		"child_session_id":  childSessionID,
		"parent_session_id": strings.TrimSpace(parentSessionID),
		"path":              apiAgentSessionPath(childSession),
	}
	if depth := apiAgentSessionDepth(childSession); depth > 0 {
		payload["depth"] = depth
	}
	if value, ok := childSession.GetContext(toolbroker.AgentSessionContextAgentType); ok {
		if agentType, ok := value.(string); ok && strings.TrimSpace(agentType) != "" {
			payload["agent_type"] = strings.TrimSpace(agentType)
			payload["role"] = strings.TrimSpace(agentType)
		}
	}
	toolbroker.AddSpawnAgentRoutePayload(payload, childSession)
	for key, value := range extra {
		if strings.TrimSpace(key) != "" {
			payload[key] = value
		}
	}
	return payload
}

func (c *sessionAgentController) reserveOrRegisterAgentSpawn(ctx context.Context, parentSession *chat.Session, parentSessionID string, childSession *chat.Session, args toolbroker.SpawnAgentArgs, childDepth int) error {
	if c == nil || c.handler == nil || childSession == nil {
		return nil
	}
	store := c.handler.getAgentControlAgentStore()
	if store == nil {
		return nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID := strings.TrimSpace(childSession.ID)
	if childSessionID == "" {
		return fmt.Errorf("child session id is required")
	}
	rootRecord := apiRootAgentRecord(parentSession, parentSessionID)
	childRecord := apiChildAgentRecord(parentSession, parentSessionID, childSession, args, childDepth)
	// API/CLI parity: a session id can be re-bound inside the same root after a
	// restart. Close stale rows for the same session id first, otherwise the
	// reserve transaction would count two active rows for one container.
	if err := agentcontrol.CloseStaleAgentSessionBindings(ctx, store, rootRecord); err != nil {
		return err
	}
	if err := agentcontrol.CloseStaleAgentSessionBindings(ctx, store, childRecord); err != nil {
		return err
	}
	if reserver, ok := store.(agentcontrol.AgentSpawnReservationStore); ok && reserver != nil {
		_, err := reserver.ReserveAgentControlAgentSpawn(ctx, rootRecord, childRecord, c.agentsConfig().MaxThreads)
		return err
	}
	if _, err := store.UpsertAgentControlAgent(ctx, rootRecord); err != nil {
		return err
	}
	if _, err := store.UpsertAgentControlAgent(ctx, childRecord); err != nil {
		return err
	}
	return nil
}

// releaseAgentSpawnReservation compensates a durable spawn reservation whose
// child never became runnable. Stores implementing
// agentcontrol.AgentSpawnReservationReleaser move the row to stale in one
// step; older stores degrade to the stale-marker/close path.
func (c *sessionAgentController) releaseAgentSpawnReservation(ctx context.Context, childSession *chat.Session, reason string) error {
	if c == nil || c.handler == nil || childSession == nil {
		return nil
	}
	store := c.handler.getAgentControlAgentStore()
	if store == nil {
		return nil
	}
	agentID := strings.TrimSpace(childSession.ID)
	if agentID == "" {
		return nil
	}
	if releaser, ok := store.(agentcontrol.AgentSpawnReservationReleaser); ok && releaser != nil {
		_, err := releaser.ReleaseAgentControlAgentSpawn(ctx, agentID, reason)
		return err
	}
	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		AgentID:       agentID,
		IncludeClosed: true,
		Limit:         1,
	})
	if err != nil || len(records) == 0 {
		return err
	}
	record := records[0].Normalize()
	if record.Closed() || record.RootSessionID == "" || record.AgentPath == "" {
		return nil
	}
	staleAt := time.Now().UTC()
	if marker, ok := store.(agentcontrol.AgentStaleMarker); ok && marker != nil {
		_, err := marker.MarkAgentControlAgentSubtreeStale(ctx, record.RootSessionID, record.AgentPath, staleAt)
		return err
	}
	_, err = store.CloseAgentControlAgentSubtree(ctx, record.RootSessionID, record.AgentPath, staleAt)
	return err
}

func apiRootAgentRecord(parentSession *chat.Session, parentSessionID string) agentcontrol.AgentRecord {
	parentSessionID = strings.TrimSpace(parentSessionID)
	rootSessionID := apiAgentRootSessionID(parentSession, parentSessionID)
	if rootSessionID == "" {
		rootSessionID = parentSessionID
	}
	return agentcontrol.AgentRecord{
		AgentID:       apiRootAgentID(rootSessionID),
		RootSessionID: rootSessionID,
		SessionID:     rootSessionID,
		AgentPath:     "/root",
		AgentType:     agentcontrol.AgentTypeRoot,
		Status:        agentcontrol.AgentStatusActive,
		WorkspacePath: apiSessionWorkspacePath(parentSession),
	}
}

// apiChildAgentID resolves the unique control-plane agent id of a child session.
// The id is minted once at spawn time and persisted in the session context; the
// session-id fallback keeps pre-existing child sessions (and callers that only
// hold a session) addressable under the same value.
func apiChildAgentID(childSession *chat.Session) string {
	if childSession == nil {
		return ""
	}
	if agentID := agentcontrol.ContextString(childSession, toolbroker.AgentSessionContextAgentID); agentID != "" {
		return agentID
	}
	return strings.TrimSpace(childSession.ID)
}

// apiSessionWorkspacePath returns the directory a session is bound to. Sessions
// without a bound path return "" (they fall back to the server cwd), which keeps
// the control-plane row honest instead of recording a directory nobody works in.
func apiSessionWorkspacePath(session *chat.Session) string {
	if session == nil {
		return ""
	}
	return strings.TrimSpace(sessionmeta.String(session.Metadata.Context, sessionmeta.WorkspacePath))
}

// apiExternalDirectoryPolicy maps the approval mode to the effective directory
// policy shown to callers: bypass admits silently, dont_ask denies, and every
// other mode asks.
func apiExternalDirectoryPolicy(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case string(runtimepolicy.ModeBypassPermissions):
		return "bypass"
	case string(runtimepolicy.ModeDontAsk):
		return "deny"
	default:
		return "ask"
	}
}

// apiAgentDefinitionSource resolves where the caller-visible role came from.
// Unknown or deleted definitions stay empty instead of inventing a source.
func apiAgentDefinitionSource(sessionCtx runtimehost.SessionContext, session *chat.Session) string {
	agentType := strings.TrimSpace(sessionCtx.ChildAgentType)
	if agentType == "" {
		return ""
	}
	profileRoot := ""
	if session != nil {
		profileRoot = strings.TrimSpace(sessionmeta.String(session.Metadata.Context, sessionmeta.ProfileRoot))
	}
	opts := agentdef.DiscoverOptions{ProfileRoot: profileRoot}
	if workspaceFolderTrust(sessionCtx.WorkspacePath).Trusted {
		opts.ProjectRoot = strings.TrimSpace(sessionCtx.WorkspacePath)
	} else {
		opts.SkipProjectRoot = true
	}
	def, err := agentdef.Resolve(agentType, opts)
	if err != nil || def == nil {
		return ""
	}
	return string(def.Source)
}

func apiChildAgentRecord(parentSession *chat.Session, parentSessionID string, childSession *chat.Session, args toolbroker.SpawnAgentArgs, childDepth int) agentcontrol.AgentRecord {
	childSessionID := ""
	if childSession != nil {
		childSessionID = strings.TrimSpace(childSession.ID)
	}
	rootSessionID := apiAgentRootSessionID(parentSession, strings.TrimSpace(parentSessionID))
	agentType := firstNonEmptyString(strings.TrimSpace(args.AgentType), agentcontrol.AgentTypeChild)
	record := agentcontrol.AgentRecord{
		AgentID:         apiChildAgentID(childSession),
		RootSessionID:   rootSessionID,
		ParentAgentID:   apiAgentIDForSession(parentSession, strings.TrimSpace(parentSessionID)),
		ParentSessionID: strings.TrimSpace(parentSessionID),
		SessionID:       childSessionID,
		AgentPath:       apiAgentChildPath(parentSession, childSessionID),
		Depth:           childDepth,
		AgentType:       agentType,
		Workflow:        agentcontrol.WorkflowSpawnAgent,
		Status:          agentcontrol.AgentStatusActive,
		// Built after applyAPISpawnIsolation, so this is the directory the child
		// actually runs in: the inherited parent directory, or the worktree path
		// when isolation=worktree replaced it.
		WorkspacePath: apiSessionWorkspacePath(childSession),
	}
	toolbroker.ApplySpawnAgentRouteRecord(&record, args)
	return record
}

func apiAgentIDForSession(session *chat.Session, sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if session == nil || !isAPIAgentSession(session) {
		rootSessionID := apiAgentRootSessionID(session, sessionID)
		return apiRootAgentID(rootSessionID)
	}
	// Prefer the agent id minted at this session's own spawn so the
	// parent_agent_id chain matches AgentRecord.AgentID layer by layer instead of
	// re-deriving an id from the execution container.
	if agentID := agentcontrol.ContextString(session, toolbroker.AgentSessionContextAgentID); agentID != "" {
		return agentID
	}
	return sessionID
}

func apiRootAgentID(rootSessionID string) string {
	rootSessionID = strings.TrimSpace(rootSessionID)
	if rootSessionID == "" {
		return "root"
	}
	return "root:" + rootSessionID
}

func firstNonZeroInt(values ...int) int {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func (c *sessionAgentController) listAgentsFromRegistry(ctx context.Context, parentSessionID string, args toolbroker.ListAgentsArgs, store agentcontrol.AgentRegistryStore) (*toolbroker.AgentListResult, error) {
	if store == nil {
		return nil, nil
	}
	rootSessionID, parentPath, err := c.agentRegistryRootAndPath(ctx, parentSessionID)
	if err != nil {
		return nil, err
	}
	if rootSessionID == "" {
		return nil, nil
	}
	pathPrefix := strings.TrimSpace(args.PathPrefix)
	if pathPrefix == "" && parentPath != "" && parentPath != "/root" {
		pathPrefix = parentPath
	}
	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		RootSessionID: rootSessionID,
		PathPrefix:    pathPrefix,
		IncludeClosed: args.IncludeClosed,
	})
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	agents := make([]toolbroker.AgentStatusResult, 0, len(records))
	for _, record := range records {
		record = record.Normalize()
		if strings.EqualFold(record.AgentType, agentcontrol.AgentTypeRoot) || record.AgentPath == "/root" {
			continue
		}
		status, err := c.agentStatusFromRecord(ctx, record)
		if err != nil {
			return nil, err
		}
		agents = append(agents, status)
	}
	sort.SliceStable(agents, func(i, j int) bool {
		left := firstNonEmptyString(agents[i].Path, agents[i].SessionID, agents[i].ID)
		right := firstNonEmptyString(agents[j].Path, agents[j].SessionID, agents[j].ID)
		return left < right
	})
	return &toolbroker.AgentListResult{Agents: agents, Count: len(agents)}, nil
}

func (c *sessionAgentController) agentRegistryRootAndPath(ctx context.Context, parentSessionID string) (string, string, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return "", "", nil
	}
	if strings.HasPrefix(parentSessionID, "/") {
		if store := c.handler.getAgentControlAgentStore(); store != nil {
			records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
				AgentPath:     parentSessionID,
				IncludeClosed: true,
				Limit:         1,
			})
			if err != nil {
				return "", "", err
			}
			if len(records) > 0 {
				return records[0].RootSessionID, records[0].AgentPath, nil
			}
		}
		return "", parentSessionID, nil
	}
	parent, err := c.handler.sessionManager.Get(ctx, parentSessionID)
	if err != nil {
		if stderrors.Is(err, chat.ErrSessionNotFound) || strings.Contains(strings.ToLower(err.Error()), "not found") {
			return parentSessionID, "", nil
		}
		return "", "", err
	}
	return apiAgentRootSessionID(parent, parentSessionID), apiAgentSessionPath(parent), nil
}

func (c *sessionAgentController) agentStatusFromRecord(ctx context.Context, record agentcontrol.AgentRecord) (toolbroker.AgentStatusResult, error) {
	sessionID := strings.TrimSpace(record.SessionID)
	var result *toolbroker.AgentStatusResult
	if sessionID != "" {
		snapshot, err := c.snapshot(ctx, sessionID)
		if err != nil {
			return toolbroker.AgentStatusResult{}, err
		}
		result = snapshot
	}
	if result == nil {
		result = &toolbroker.AgentStatusResult{
			ID:        firstNonEmptyString(record.AgentID, record.SessionID),
			SessionID: sessionID,
			Status:    "missing",
		}
	}
	result.ID = firstNonEmptyString(strings.TrimSpace(result.ID), record.AgentID, sessionID)
	result.SessionID = firstNonEmptyString(strings.TrimSpace(result.SessionID), sessionID)
	result.ExecutionID = firstNonEmptyString(strings.TrimSpace(result.ExecutionID), record.ExecutionID(), result.SessionID)
	result.ParentSessionID = firstNonEmptyString(strings.TrimSpace(result.ParentSessionID), record.ParentSessionID)
	result.ParentAgentID = firstNonEmptyString(strings.TrimSpace(result.ParentAgentID), record.ParentAgentID)
	result.WorkspacePath = firstNonEmptyString(strings.TrimSpace(result.WorkspacePath), record.WorkspacePath)
	result.Path = firstNonEmptyString(strings.TrimSpace(result.Path), record.AgentPath)
	result.Depth = firstNonZeroInt(result.Depth, record.Depth)
	result.AgentType = firstNonEmptyString(strings.TrimSpace(result.AgentType), record.AgentType)
	result.TeamID = firstNonEmptyString(strings.TrimSpace(result.TeamID), record.TeamID)
	result.TeammateID = firstNonEmptyString(strings.TrimSpace(result.TeammateID), record.TeammateID)
	toolbroker.ApplySpawnAgentRouteStatusRecord(result, record)
	// AgentControl is identity/routing metadata, not an execution-state writer.
	// A stale close/reclaim row must not overwrite a live canonical runtime
	// snapshot. Fall back to identity terminal state only when runtime evidence
	// is genuinely absent.
	if record.Closed() && agentRuntimeStatusNeedsIdentityFallback(*result) {
		result.Status = string(chat.SessionStopped)
		if result.SessionState == "" {
			result.SessionState = string(chat.StateClosed)
		}
	}
	return *result, nil
}

func agentRuntimeStatusNeedsIdentityFallback(result toolbroker.AgentStatusResult) bool {
	status := strings.ToLower(strings.TrimSpace(result.Status))
	return status == "" || status == "missing" || status == "unknown"
}

func (c *sessionAgentController) List(ctx context.Context, parentSessionID string, args toolbroker.ListAgentsArgs) (*toolbroker.AgentListResult, error) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, fmt.Errorf("session manager not configured")
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	// Scope is host-derived: resolve the caller to its main agent (the root
	// session of its tree). The model cannot name a scope (broker dispatch
	// drops parent_session_id) and an unresolvable caller fails closed
	// instead of scanning every session.
	scopeSessionID := parentSessionID
	if parentSessionID != "" {
		if parent, err := c.handler.sessionManager.Get(ctx, parentSessionID); err == nil && parent != nil {
			scopeSessionID = apiAgentRootSessionID(parent, parentSessionID)
		}
	}
	if scopeSessionID == "" {
		return &toolbroker.AgentListResult{}, nil
	}
	agents, err := c.listAgentStatusItems(ctx, scopeSessionID, args)
	if err != nil {
		return nil, err
	}
	// 统一观测面：subagent_spawn_batch worker 现在是真实子会话（执行/交互走统一
	// SessionActor），但清单/配额投影由批任务账本负责；普通会话投影会跳过带
	// batch_id 的 worker 行，这里再并入本会话的账本行，避免重复。path_prefix 收窄
	// 到子树时批任务账本行不参与过滤命中；终态行遵循 include_closed。
	if toolbroker.PathPrefixCoversWholeAgentTree(args.PathPrefix) {
		batchAgents, err := c.apiAgentBatchItems(ctx, scopeSessionID, args.IncludeClosed)
		if err != nil {
			return nil, err
		}
		agents = toolbroker.MergeAgentStatusResults(agents, batchAgents)
	}
	return &toolbroker.AgentListResult{Agents: agents, Count: len(agents)}, nil
}

// listAgentStatusItems 读取会话/注册表来源的子代理行（subagent_spawn 派发的轻量
// 会话）。subagent_spawn_batch 的账本来源由 List 统一合并，两种派发方式共用同一去重
// 与排序口径。
func (c *sessionAgentController) listAgentStatusItems(ctx context.Context, scopeSessionID string, args toolbroker.ListAgentsArgs) ([]toolbroker.AgentStatusResult, error) {
	if store := c.handler.getAgentControlAgentStore(); store != nil {
		result, err := c.listAgentsFromRegistry(ctx, scopeSessionID, args, store)
		if err != nil {
			return nil, err
		}
		if result != nil {
			return result.Agents, nil
		}
	}
	sessions, err := c.listSessions(ctx, scopeSessionID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*chat.Session, len(sessions))
	for _, session := range sessions {
		if session != nil && strings.TrimSpace(session.ID) != "" {
			byID[strings.TrimSpace(session.ID)] = session
		}
	}
	rootSessionID := scopeSessionID
	if parent := byID[scopeSessionID]; parent != nil {
		rootSessionID = apiAgentRootSessionID(parent, scopeSessionID)
	}
	if rootSessionID == "" {
		return nil, nil
	}
	pathPrefix := strings.TrimSpace(args.PathPrefix)
	agents := make([]toolbroker.AgentStatusResult, 0)
	for _, session := range sessions {
		if session == nil || !isAPIAgentSession(session) {
			continue
		}
		if agentcontrol.IsBatchWorkerSession(session) {
			continue
		}
		if !args.IncludeClosed && isClosedAPIAgentSession(session) {
			continue
		}
		if apiAgentRootSessionID(session, "") != rootSessionID && !apiAgentHasAncestor(session, scopeSessionID, byID) {
			continue
		}
		path := apiAgentSessionPath(session)
		if pathPrefix != "" && !agentcontrol.AgentPathMatchesPrefix(path, pathPrefix) {
			continue
		}
		snapshot, err := c.snapshot(ctx, strings.TrimSpace(session.ID))
		if err != nil {
			return nil, err
		}
		if snapshot != nil {
			agents = append(agents, *snapshot)
		}
	}
	sort.SliceStable(agents, func(i, j int) bool {
		left := firstNonEmptyString(agents[i].Path, agents[i].SessionID, agents[i].ID)
		right := firstNonEmptyString(agents[j].Path, agents[j].SessionID, agents[j].ID)
		return left < right
	})
	return agents, nil
}

func (c *sessionAgentController) SendMessage(ctx context.Context, fromSessionID string, args toolbroker.AgentMessageArgs) (*toolbroker.AgentMessageResult, error) {
	return c.deliverAgentMessage(ctx, fromSessionID, args, false)
}

func (c *sessionAgentController) FollowupTask(ctx context.Context, fromSessionID string, args toolbroker.AgentMessageArgs) (*toolbroker.AgentMessageResult, error) {
	return c.deliverAgentMessage(ctx, fromSessionID, args, true)
}

func (c *sessionAgentController) deliverAgentMessage(ctx context.Context, fromSessionID string, args toolbroker.AgentMessageArgs, trigger bool) (*toolbroker.AgentMessageResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("handler not configured")
	}
	sessionID := firstNonEmptyString(strings.TrimSpace(args.Target), strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("target is required")
	}
	message := strings.TrimSpace(args.Message)
	if message == "" {
		return nil, fmt.Errorf("message is required")
	}
	toolName := toolbroker.ToolSubagentSend
	if trigger {
		toolName = toolbroker.ToolSubagentFollowup
	}
	fromSessionID = firstNonEmptyString(strings.TrimSpace(toolctx.SessionID(ctx)), strings.TrimSpace(fromSessionID))
	sessionID, err := c.resolveAgentMailboxTarget(ctx, fromSessionID, toolName, sessionID)
	if err != nil {
		return nil, err
	}
	mail := toolbroker.BuildAgentMailboxMessage(fromSessionID, sessionID, message, trigger)
	chat.AnnotateAgentMailboxDelivery(&mail, chat.MailboxDeliveryStatusQueued, nil, false)
	delivery, err := c.deliverAgentMailboxEventResult(ctx, sessionID, mail)
	if err != nil {
		if c.handler.supervisionConfig.MessageSemanticsV2Enabled() {
			c.recordAPIAgentMailboxDeliveryAudit(ctx, chat.MailboxDeliveryAudit{
				FromSessionID: fromSessionID, TargetSessionID: sessionID,
				Tool: toolName, Status: chat.MailboxDeliveryStatusFailed, Error: err.Error(),
			})
		}
		return nil, err
	}
	receipt := apiAgentMessageReceipt(sessionID, delivery.Duplicate)
	c.wakeAgentMailbox(sessionID, receipt)
	result := &toolbroker.AgentMessageResult{
		TargetSessionID: sessionID,
		Delivered:       true,
		Queued:          true,
		Duplicate:       delivery.Duplicate,
		Status:          receipt,
	}
	if c.handler.supervisionConfig.MessageSemanticsV2Enabled() {
		c.recordAPIAgentMailboxDeliveryAudit(ctx, chat.MailboxDeliveryAudit{
			FromSessionID:   fromSessionID,
			TargetSessionID: sessionID,
			Tool:            toolName,
			MessageID:       chat.MailboxDeliveryResultMessageID(delivery),
			Status:          chat.MailboxDeliveryStatusQueued,
			Delivered:       true,
			Queued:          true,
			Duplicate:       delivery.Duplicate,
		})
	}
	return result, nil
}

// deliverAgentMailboxEventResult accepts instructions only after a durable
// mailbox write. A failed write must never fall back to a live actor command.
func (c *sessionAgentController) deliverAgentMailboxEventResult(ctx context.Context, sessionID string, mail team.MailMessage) (chat.MailboxDeliveryResult, error) {
	if c == nil || c.handler == nil {
		return chat.MailboxDeliveryResult{}, fmt.Errorf("handler not configured")
	}
	annotateAPIAgentMailboxOrigin(ctx, &mail)
	mailbox := c.handler.AgentMailboxStore()
	if mailbox != nil && toolbroker.AgentMailboxDispatchesTask(mail) {
		session, err := c.loadAgentMailboxSession(ctx, sessionID)
		if err != nil && !stderrors.Is(err, chat.ErrSessionNotFound) {
			return chat.MailboxDeliveryResult{}, err
		}
		if session != nil {
			if batchID := agentcontrol.ContextString(session, toolbroker.AgentSessionContextBatchID); batchID != "" {
				mail.Metadata["batch_id"] = batchID
			}
		}
	}
	undo, err := toolbroker.BindAgentMailboxDispatch(ctx, mailbox, &mail)
	if err != nil {
		return chat.MailboxDeliveryResult{}, err
	}
	delivery, err := chat.DeliverMailboxEventFirstDurable(ctx, c.handler.getSessionEventStore(), c.handler.getRuntimeEventBus(), sessionID, mail)
	if err != nil {
		undo()
	}
	return delivery, err
}

// The sender carries its identity in the instruction, not in the child's
// session context. Only the receiving runtime may bind a new execution.
func annotateAPIAgentMailboxOrigin(ctx context.Context, mail *team.MailMessage) {
	if ctx == nil || mail == nil {
		return
	}
	if mail.Metadata == nil {
		mail.Metadata = make(map[string]interface{})
	}
	if turnID := strings.TrimSpace(agent.TurnIDFromContext(ctx)); turnID != "" {
		mail.Metadata["origin_turn_id"] = turnID
	}
	if episodeID := strings.TrimSpace(agent.EpisodeIDFromContext(ctx)); episodeID != "" {
		mail.Metadata["origin_episode_id"] = episodeID
	}
}

func apiAgentMessageReceipt(sessionID string, duplicate bool) *toolbroker.AgentStatusResult {
	return &toolbroker.AgentStatusResult{
		ID: sessionID, SessionID: sessionID, ExecutionID: sessionID,
		Status: "message_queued", Accepted: true, Queued: true,
		Delivered: true, Duplicate: duplicate,
		NextAction: "message accepted in the durable mailbox; consume subagent_wait mailbox reports for the child's actual status and result",
	}
}

// A routing failure cannot undo durable acceptance. Report pending inbox
// recovery without turning an accepted message into a failed delivery.
func (c *sessionAgentController) wakeAgentMailbox(sessionID string, receipt *toolbroker.AgentStatusResult) {
	if receipt == nil {
		return
	}
	var err error
	if c == nil || c.handler == nil {
		err = fmt.Errorf("handler not configured")
	} else if hub := c.handler.getSessionHub(); hub != nil {
		err = hub.WakeMailbox(sessionID)
	} else {
		err = fmt.Errorf("session hub not configured")
	}
	if err != nil {
		receipt.NextAction = fmt.Sprintf("mailbox_wake_pending for %s: instruction is durably accepted, but inbox routing needs recovery (%v); %s", sessionID, err, receipt.NextAction)
	}
}

func (c *sessionAgentController) queueAgentSignal(ctx context.Context, fromSessionID, sessionID, signal, message string) (*toolbroker.AgentStatusResult, error) {
	mail := toolbroker.BuildAgentSignalMailboxMessage(fromSessionID, sessionID, signal, message)
	delivery, err := c.deliverAgentMailboxEventResult(ctx, sessionID, mail)
	if err != nil {
		return nil, err
	}
	receipt := toolbroker.AgentSignalReceipt(sessionID, signal, delivery.Duplicate)
	receipt.SignalTargets = []string{sessionID}
	c.wakeAgentMailbox(sessionID, receipt)
	return receipt, nil
}

// recordAPIAgentMailboxDeliveryAudit writes the best-effort parent-side delivery
// record (agent mailbox_delivery event). It never fails the delivery.
func (c *sessionAgentController) recordAPIAgentMailboxDeliveryAudit(ctx context.Context, audit chat.MailboxDeliveryAudit) {
	if c == nil || c.handler == nil {
		return
	}
	// Sender identity comes from the trusted runtime context, including input.
	// Keep the target fallback only for legacy callers of this audit helper.
	sessionID := strings.TrimSpace(audit.FromSessionID)
	if sessionID == "" {
		sessionID = audit.TargetSessionID
	}
	chat.AppendMailboxDeliveryAudit(ctx, c.handler.getSessionEventStore(), c.handler.getRuntimeEventBus(), sessionID, audit)
}

// apiAgentActor is retained for the legacy team transport adapter. Subagent
// communication entry points only route durable mailbox events through the hub.
func (c *sessionAgentController) apiAgentActor(ctx context.Context, sessionID string) *chat.SessionActor {
	if c == nil {
		return nil
	}
	if err := c.checkAPIDirectCloseAdmission(ctx, sessionID); err != nil {
		return nil
	}
	actor, _ := c.handler.getSessionHub().GetOrCreate(sessionID)
	return actor
}

// checkAPIDirectCloseAdmission keeps restored child execution from reopening a
// key whose close intent is still pending. Session metadata is the identity
// source; absent legacy metadata is not evidence of cancellation.
func (c *sessionAgentController) checkAPIDirectCloseAdmission(ctx context.Context, sessionID string) error {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil
	}
	store := c.handler.AgentMailboxStore()
	if store == nil {
		return nil
	}
	session, err := c.handler.sessionManager.Get(ctx, strings.TrimSpace(sessionID))
	if err != nil {
		if stderrors.Is(err, chat.ErrSessionNotFound) {
			return nil
		}
		return err
	}
	if session == nil {
		return nil
	}
	parentID := runtimeSessionContextString(session, toolbroker.AgentSessionContextParentSessionID)
	turnID := runtimeSessionContextString(session, toolbroker.AgentSessionContextParentTurnID)
	if parentID == "" || turnID == "" {
		return nil
	}
	return agentmailbox.CheckDirectCloseAdmission(ctx, store, agentmailbox.DirectExecutionKey{
		ParentSessionID:     parentID,
		OriginTurnID:        turnID,
		TaskID:              strings.TrimSpace(sessionID),
		ExecutionGeneration: agentcontrol.ContextInt64(session, toolbroker.AgentSessionContextExecutionGeneration),
	})
}

// apiAgentRunMeta 复用 handler 级实现：Child follow-up/resume 的 RunMeta 重建
// 口径必须与 wake 投递完全一致（SpawnAgentRunMetaFromContext 会把普通 spawn
// 子会话的 completion_requirement 归一为 none，避免 legacy complete_task 重新
// 进入 run）。
func (c *sessionAgentController) apiAgentRunMeta(ctx context.Context, sessionID string) *team.RunMeta {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil
	}
	session, err := c.handler.sessionManager.Get(ctx, strings.TrimSpace(sessionID))
	if err != nil || session == nil {
		return nil
	}
	// Child follow-up/resume must rebuild RunMeta from the child session only.
	// SpawnAgentRunMetaFromContext forces completion_requirement=none for
	// ordinary subagent_spawn children so a legacy complete_task context value
	// cannot re-enter the run.
	return toolbroker.SpawnAgentRunMetaFromContext(session)
}

func (c *sessionAgentController) deliverAgentMailboxEvent(ctx context.Context, sessionID string, mail team.MailMessage) error {
	_, err := c.deliverAgentMailboxEventResult(ctx, sessionID, mail)
	return err
}

// deliverMailboxToActor supports the separate legacy team transport fallback.
// It is not used by the durable-only subagent communication boundary.
func (c *sessionAgentController) deliverMailboxToActor(ctx context.Context, sessionID string, mail team.MailMessage) error {
	actor := c.apiAgentActor(ctx, sessionID)
	if actor == nil {
		return fmt.Errorf("session hub not configured")
	}
	return actor.DeliverMailboxMessage(ctx, mail)
}

func (c *sessionAgentController) SendInput(ctx context.Context, args toolbroker.SendAgentInputArgs) (*toolbroker.AgentStatusResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("handler not configured")
	}
	sessionID := firstNonEmptyString(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	message := strings.TrimSpace(args.Message)
	if message == "" {
		return nil, fmt.Errorf("message is required")
	}
	fromSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
	sessionID, err := c.resolveAgentMailboxTarget(ctx, fromSessionID, toolbroker.ToolSubagentInput, sessionID)
	if err != nil {
		return nil, err
	}
	mail := toolbroker.BuildAgentMailboxMessage(fromSessionID, sessionID, message, true)
	interrupt := args.Interrupt != nil && *args.Interrupt
	if interrupt {
		mail = toolbroker.BuildAgentSignalMailboxMessage(fromSessionID, sessionID, toolbroker.AgentMailboxSignalInterrupt, message)
	}
	chat.AnnotateAgentMailboxDelivery(&mail, chat.MailboxDeliveryStatusQueued, nil, false)
	delivery, err := c.deliverAgentMailboxEventResult(ctx, sessionID, mail)
	if err != nil {
		return nil, err
	}
	result := apiAgentMessageReceipt(sessionID, delivery.Duplicate)
	if interrupt {
		result = toolbroker.AgentSignalReceipt(sessionID, toolbroker.AgentMailboxSignalInterrupt, delivery.Duplicate)
		result.SignalTargets = []string{sessionID}
	}
	c.wakeAgentMailbox(sessionID, result)
	if c.handler.supervisionConfig.MessageSemanticsV2Enabled() {
		c.recordAPIAgentMailboxDeliveryAudit(ctx, chat.MailboxDeliveryAudit{
			FromSessionID:   fromSessionID,
			TargetSessionID: sessionID,
			Tool:            toolbroker.ToolSubagentInput,
			MessageID:       chat.MailboxDeliveryResultMessageID(delivery),
			Status:          chat.MailboxDeliveryStatusQueued,
			Delivered:       true,
			Queued:          true,
			Duplicate:       delivery.Duplicate,
		})
	}
	return result, nil
}

func (c *sessionAgentController) ResolveApproval(ctx context.Context, args toolbroker.ResolveAgentApprovalArgs) (*toolbroker.AgentApprovalResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("handler not configured")
	}
	sessionID := firstNonEmptyString(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	requestID := strings.TrimSpace(args.RequestID)
	if requestID == "" {
		return nil, fmt.Errorf("request_id is required")
	}
	if caller := strings.TrimSpace(toolctx.SessionID(ctx)); caller != "" {
		sessionID, err := c.resolveAgentMailboxTarget(ctx, caller, toolbroker.ToolSubagentApprove, sessionID)
		if err != nil {
			return nil, err
		}
		// An attention decision is not another required dispatch. The recipient
		// validates the request and owns the decision and its eventual report.
		mail := toolbroker.BuildAgentApprovalMailboxMessage(caller, sessionID, requestID, args.Allow, args.PatchedArgs)
		delivery, err := c.deliverAgentMailboxEventResult(ctx, sessionID, mail)
		if err != nil {
			return nil, err
		}
		status := toolbroker.AgentSignalReceipt(sessionID, toolbroker.AgentMailboxSignalApprove, delivery.Duplicate)
		c.wakeAgentMailbox(sessionID, status)
		return &toolbroker.AgentApprovalResult{
			SessionID: sessionID, RequestID: requestID,
			Resolution: "signal_queued", Status: status,
		}, nil
	}
	resolvedSessionID, err := c.resolveTargetSessionID(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	sessionID = resolvedSessionID
	if err := c.rejectAPIBatchTaskMessageTarget(ctx, toolbroker.ToolSubagentApprove, sessionID); err != nil {
		return nil, err
	}
	if c.handler.sessionManager != nil {
		if session, loadErr := c.handler.sessionManager.Get(ctx, sessionID); loadErr == nil && isClosedAPIAgentSession(session) {
			return nil, fmt.Errorf("agent session %s is closed", sessionID)
		}
	}
	actor, err := c.handler.getSessionHub().GetOrCreate(sessionID)
	if err != nil {
		return nil, err
	}
	approveErr := actor.ApproveToolWithArgs(ctx, requestID, args.Allow, args.PatchedArgs)
	resolution, resumed := actor.ApprovalOutcome(requestID)
	// Expiry is a recorded terminal decision, not an internal failure. Return the
	// structured resolution so HTTP and tool callers can report "expired"
	// without turning a stale approval into a 500.
	if approveErr != nil && resolution != chat.ApprovalResolutionExpired {
		return nil, approveErr
	}
	status, err := c.snapshot(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	// A decision against an already-terminated run is recorded but never applied,
	// so it is reported as not allowed (P0-3).
	allowed := args.Allow
	resolved := strings.TrimSpace(resolution) != ""
	if toolbroker.ApprovalResolutionNotApplied(resolution) {
		allowed = false
	}
	if !resolved {
		// handleApproveTool is deliberately idempotent for a request another
		// entry already resolved. Without a recorded outcome we must not echo
		// the caller's allow bit as if this decision had been applied.
		allowed = false
	}
	return &toolbroker.AgentApprovalResult{
		SessionID:  sessionID,
		RequestID:  requestID,
		Allowed:    allowed,
		Resolved:   resolved,
		Resumed:    resumed,
		Resolution: resolution,
		Status:     status,
	}, nil
}

// AnswerQuestion queues model-originated decisions for the recipient's inbox.
// Human/admin callers without a toolctx identity retain synchronous actor
// answers, as used by the Web/TUI/connector paths.
func (c *sessionAgentController) AnswerQuestion(ctx context.Context, target, questionID, answer string) error {
	if c == nil || c.handler == nil {
		return fmt.Errorf("handler not configured")
	}
	target = strings.TrimSpace(target)
	questionID = strings.TrimSpace(questionID)
	if target == "" {
		return fmt.Errorf("id is required")
	}
	if questionID == "" {
		return fmt.Errorf("question id is required")
	}
	if caller := strings.TrimSpace(toolctx.SessionID(ctx)); caller != "" {
		sessionID, err := c.resolveAgentMailboxTarget(ctx, caller, toolbroker.ToolSubagentAnswer, target)
		if err != nil {
			return err
		}
		mail := toolbroker.BuildAgentAnswerMailboxMessage(caller, sessionID, questionID, answer)
		delivery, err := c.deliverAgentMailboxEventResult(ctx, sessionID, mail)
		if err != nil {
			return err
		}
		c.wakeAgentMailbox(sessionID, toolbroker.AgentSignalReceipt(sessionID, toolbroker.AgentMailboxSignalAnswer, delivery.Duplicate))
		return nil
	}
	sessionID, err := c.resolveTargetSessionID(ctx, target)
	if err != nil {
		return err
	}
	if err := c.rejectAPIBatchTaskMessageTarget(ctx, toolbroker.ToolSubagentAnswer, sessionID); err != nil {
		return err
	}
	if c.handler.sessionManager != nil {
		if session, loadErr := c.handler.sessionManager.Get(ctx, sessionID); loadErr == nil && isClosedAPIAgentSession(session) {
			return fmt.Errorf("agent session %s is closed", sessionID)
		}
	}
	actor, err := c.handler.getSessionHub().GetOrCreate(sessionID)
	if err != nil {
		return err
	}
	return actor.AnswerQuestion(ctx, questionID, answer)
}

// Wait 是 subagent_wait 的账本外壳（plan §C3-4 统一返回契约，AC-P2-4d/e）：等待前先读
// 一次**调用方自己**（父会话）本 turn 的 obligation 账本，账本非空且已无待办时立即
// 返回结果（不空等）；否则按旧语义等待，并在返回结果上附账本视图与
// terminal_delta。mailbox-only 与状态快照两条分支共用这一外壳，返回契约一致。
//
// 调用方会话取自 toolctx（internal/agent/loop.go 在每次工具执行前注入调用方会话），
// 不能用等待参数里的 id——那是被等待的子会话。取不到会话、宿主未装配运行态库或
// 批次库、或任一步判读失败，一律退化为旧语义（plan §13.8：判读失败 fail-open，
// 绝不丢输入也绝不谎报账本）。
func (c *sessionAgentController) Wait(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if args.MailboxOnly {
		return c.waitForMailboxEvent(ctx, args)
	}
	return c.waitForAgentStatus(ctx, args)
}

func (c *sessionAgentController) waitForAgentStatus(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	startedAt := time.Now()
	sessionIDs := normalizeAgentWaitIDs(args)
	if len(sessionIDs) == 0 {
		return nil, fmt.Errorf("id is required")
	}
	// 2026-09-26 真机 E2E（与 CLI 宿主对齐）：派发回执里最显眼的 id 是 batch id，
	// 父模型会直接 subagent_wait(batch_id)。batch id 既不是 agent session 也不是
	// task id，旧路径只能报 target_not_found；先把它展开成已早绑定
	// child_session_id 的 task 子会话，再走既有解析/快照路径。
	expandedIDs, err := c.expandBatchWaitTargets(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	sessionIDs = expandedIDs
	// 未绑定子会话的 durable 批任务：wait 的正确语义是继续等（绑定是异步的），
	// 而不是硬失败把模型推去换 id 重试（与 CLI 宿主同修）。每轮重试解析；窗口内
	// 绑定即转入正常快照路径，始终解析不出的按 pending 返回（pending_count 不漏报）。
	unresolved := make(map[int]string)
	for index, sessionID := range sessionIDs {
		resolvedSessionID, err := c.resolveTargetSessionID(ctx, sessionID)
		if err != nil {
			// A batch id whose tasks have no child_session_id yet is still a valid
			// pending status-wait target; expandBatchWaitTargets intentionally
			// leaves it in place until binding completes.
			if isTaskUnboundError(err) || stderrors.Is(err, toolbroker.ErrAgentBatchIDNotSession) {
				unresolved[index] = sessionID
				continue
			}
			return nil, err
		}
		sessionIDs[index] = resolvedSessionID
	}
	var (
		resolution agentcontrol.WaitTimeoutResolution
		timeout    time.Duration
	)
	if !args.Peek {
		resolution, err = agentcontrol.ResolveWaitTimeout(args.TimeoutMs, c.waitTimeoutPolicy())
		if err != nil {
			return nil, err
		}
		timeout = time.Duration(resolution.EffectiveMs) * time.Millisecond
	}
	// 与 CLI 宿主同修（2026-09-26 真机）：窗口锚点必须与 waited_ms 的起点
	// 一致，否则解析/订阅耗时会变成请求窗口之外的"超调"（90000 → 92617）。
	var (
		waitCtx context.Context
		cancel  context.CancelFunc
	)
	if timeout > 0 {
		waitCtx, cancel = context.WithDeadline(ctx, startedAt.Add(timeout))
	} else {
		waitCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	wakeCh, unsubscribe := c.subscribeWaitEvents(waitCtx, sessionIDs)
	defer unsubscribe()
	for {
		// 未绑定任务每轮重试一次：绑定完成后当轮即转入正常快照路径。
		for index, target := range unresolved {
			resolvedSessionID, err := c.resolveTargetSessionID(waitCtx, target)
			if err != nil {
				if isTaskUnboundError(err) || stderrors.Is(err, toolbroker.ErrAgentBatchIDNotSession) {
					continue
				}
				return nil, err
			}
			sessionIDs[index] = resolvedSessionID
			delete(unresolved, index)
		}
		snapshots := make([]toolbroker.AgentStatusResult, 0, len(sessionIDs))
		readyIDs := make([]string, 0, len(sessionIDs))
		pendingIDs := make([]string, 0, len(sessionIDs))
		var matched *toolbroker.AgentStatusResult
		readyCount := 0
		for index, sessionID := range sessionIDs {
			if _, pendingUnbound := unresolved[index]; pendingUnbound {
				continue
			}
			result, err := c.snapshot(waitCtx, sessionID)
			if err != nil {
				return nil, err
			}
			if result == nil {
				continue
			}
			snapshots = append(snapshots, *result)
			if isAgentWaitReady(result.Status) {
				readyCount++
				readyIDs = append(readyIDs, firstNonEmptyString(result.ID, result.SessionID, sessionID))
				if matched == nil {
					cloned := *result
					matched = &cloned
				}
			} else {
				pendingIDs = append(pendingIDs, firstNonEmptyString(result.ID, result.SessionID, sessionID))
			}
		}
		pendingCount := len(snapshots) - readyCount
		for index := range sessionIDs {
			if target, ok := unresolved[index]; ok {
				pendingIDs = append(pendingIDs, target)
				pendingCount++
			}
		}
		waitResult := &toolbroker.AgentWaitResult{
			Agents:       snapshots,
			ReadyCount:   readyCount,
			PendingCount: pendingCount,
			ReadyIDs:     readyIDs,
			PendingIDs:   pendingIDs,
		}
		if args.Peek {
			waitResult.Peek = true
		} else {
			waitResult.WaitTimeoutMs = int(timeout.Milliseconds())
			waitResult.WaitTimeoutRequestedMs = resolution.RequestedMs
			waitResult.WaitTimeoutClamped = resolution.Clamped
		}
		if matched != nil {
			waitResult.Agent = matched
			waitResult.MatchedID = matched.ID
			waitResult.MatchedSessionID = matched.SessionID
			return toolbroker.FinalizeAgentWaitResult(waitResult, startedAt), nil
		}
		if args.Peek {
			return toolbroker.FinalizeAgentWaitResult(waitResult, startedAt), nil
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				// AC-P2-7e / AC-P2-4c：调用方被 steer/ESC/interrupt 打断 ⇒ 等待段立即
				// 结束并返回，且不得谎报为观测窗口超时。
				waitResult.Interrupted = true
				return toolbroker.FinalizeAgentWaitResult(waitResult, startedAt), nil
			}
			waitResult.TimedOut = true
			return toolbroker.FinalizeAgentWaitResult(waitResult, startedAt), nil
		case <-wakeCh:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// waitForMailboxEvent bounds the mailbox observation window, then delegates to
// the resolved implementation so the effective window is echoed back.
func (c *sessionAgentController) waitForMailboxEvent(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if args.Peek {
		return c.peekMailboxEvent(ctx, args)
	}
	resolution, err := agentcontrol.ResolveWaitTimeout(args.TimeoutMs, c.waitTimeoutPolicy())
	if err != nil {
		return nil, err
	}
	args.TimeoutMs = resolution.EffectiveMs
	result, err := c.waitForMailboxEventResolved(ctx, args)
	if err != nil {
		return nil, err
	}
	return toolbroker.ApplyAgentWaitTimeout(result, resolution.RequestedMs, resolution.EffectiveMs, resolution.Clamped), nil
}

// peekMailboxEvent performs one durable mailbox/event read without opening a
// wait window.
func (c *sessionAgentController) peekMailboxEvent(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("handler not configured")
	}
	sessionID := firstNonEmptyString(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	startedAt := time.Now()
	coordinator := c.handler.ParentCoordinator()
	if coordinator == nil {
		return nil, fmt.Errorf("agent mailbox is not configured")
	}
	afterSeq, err := c.apiMailboxAfterSeq(ctx, coordinator, sessionID, args.AfterSeq)
	if err != nil {
		return nil, err
	}
	wait, err := coordinator.ReadNew(ctx, sessionID, afterSeq, agentmailbox.DefaultWaitReadLimit)
	if err != nil {
		return nil, err
	}
	result, err := c.apiMailboxWaitResult(ctx, sessionID, wait)
	if err != nil {
		return nil, err
	}
	result.Peek = true
	return toolbroker.FinalizeAgentWaitResult(result, startedAt), nil
}

func (c *sessionAgentController) waitForMailboxEventResolved(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("handler not configured")
	}
	sessionID := firstNonEmptyString(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	startedAt := time.Now()
	coordinator := c.handler.ParentCoordinator()
	if coordinator == nil {
		return nil, fmt.Errorf("agent mailbox is not configured")
	}
	timeout := time.Duration(args.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		defaultWaitMs := c.agentsConfig().DefaultWaitTimeoutMs
		if defaultWaitMs <= 0 {
			defaultWaitMs = int((30 * time.Second).Milliseconds())
		}
		timeout = time.Duration(defaultWaitMs) * time.Millisecond
	}
	// 与主等待段同锚点（见 waitForAgentStatus）：waited_ms 与窗口同一把尺。
	waitCtx, cancel := context.WithDeadline(ctx, startedAt.Add(timeout))
	defer cancel()
	afterSeq, err := c.apiMailboxAfterSeq(ctx, coordinator, sessionID, args.AfterSeq)
	if err != nil {
		return nil, err
	}
	wait, err := coordinator.WaitNew(waitCtx, sessionID, afterSeq, agentmailbox.DefaultWaitReadLimit, 100*time.Millisecond)
	if err != nil {
		return nil, err
	}
	result, err := c.apiMailboxWaitResult(ctx, sessionID, wait)
	if err != nil {
		return nil, err
	}
	return toolbroker.FinalizeAgentWaitResult(result, startedAt), nil
}

func (c *sessionAgentController) apiMailboxAfterSeq(ctx context.Context, coordinator *agentcoord.ParentCoordinator, sessionID string, afterSeq int64) (int64, error) {
	if afterSeq > 0 {
		return afterSeq, nil
	}
	return coordinator.Cursor(ctx, sessionID)
}

func (c *sessionAgentController) apiMailboxWaitResult(ctx context.Context, sessionID string, wait agentcoord.WaitResult) (*toolbroker.AgentWaitResult, error) {
	result := &toolbroker.AgentWaitResult{
		MatchedSessionID: sessionID,
		TimedOut:         wait.TimedOut,
		Mailbox:          &wait,
	}
	var latest int64
	for _, msg := range wait.Messages {
		if msg.Seq > latest {
			latest = msg.Seq
		}
		result.ReadyIDs = append(result.ReadyIDs, msg.TaskID)
	}
	for _, msg := range wait.Attention {
		if msg.Seq > latest {
			latest = msg.Seq
		}
		result.PendingIDs = append(result.PendingIDs, msg.TaskID)
	}
	for _, msg := range wait.Progress {
		if msg.Seq > latest {
			latest = msg.Seq
		}
	}
	result.LatestSeq = latest
	result.ReadyCount = len(wait.Messages)
	result.PendingCount = len(wait.Attention)
	return result, nil
}

func (c *sessionAgentController) subscribeWaitEvents(ctx context.Context, sessionIDs []string) (<-chan struct{}, func()) {
	if c == nil || c.handler == nil || len(sessionIDs) == 0 {
		return nil, func() {}
	}
	targets := make(map[string]struct{}, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
			targets[sessionID] = struct{}{}
		}
	}
	if len(targets) == 0 {
		return nil, func() {}
	}
	wakeCh := make(chan struct{}, 1)
	wake := func() {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
	var unsubscribeStores []func()
	if store := c.handler.peekSessionEventStore(); store != nil {
		if watcher, ok := store.(chat.EventWatcherStore); ok && watcher != nil {
			for sessionID := range targets {
				eventCh, unwatch := watcher.WatchEvents(ctx, sessionID)
				unsubscribeStores = append(unsubscribeStores, unwatch)
				go func(target string, ch <-chan runtimeevents.Event) {
					for {
						select {
						case <-ctx.Done():
							return
						case event := <-ch:
							if !strings.EqualFold(strings.TrimSpace(event.SessionID), target) {
								continue
							}
							if !isAgentWaitWakeEvent(event.Type) {
								continue
							}
							wake()
						}
					}
				}(sessionID, eventCh)
			}
		}
	}
	bus := c.handler.getRuntimeEventBus()
	if bus == nil {
		return wakeCh, func() {
			for _, unwatch := range unsubscribeStores {
				if unwatch != nil {
					unwatch()
				}
			}
		}
	}
	handler := func(event runtimeevents.Event) {
		if _, ok := targets[strings.TrimSpace(event.SessionID)]; !ok {
			return
		}
		if !isAgentWaitWakeEvent(event.Type) {
			return
		}
		wake()
	}
	unsubscribeBus := bus.SubscribeCancelable("", handler)
	return wakeCh, func() {
		for _, unwatch := range unsubscribeStores {
			if unwatch != nil {
				unwatch()
			}
		}
		if unsubscribeBus != nil {
			unsubscribeBus()
		}
	}
}

// ReadEvents bounds wait_ms before delegating to the resolved implementation.
// wait_ms=0 keeps the non-blocking read semantics (it is not a default request).
func (c *sessionAgentController) ReadEvents(ctx context.Context, args toolbroker.ReadAgentEventsArgs) (*toolbroker.AgentEventsResult, error) {
	if args.WaitMs > 0 {
		resolution, err := agentcontrol.ResolveWaitTimeout(args.WaitMs, c.waitTimeoutPolicy())
		if err != nil {
			return nil, err
		}
		args.WaitMs = resolution.EffectiveMs
	}
	return c.readEventsResolved(ctx, args)
}

func (c *sessionAgentController) readEventsResolved(ctx context.Context, args toolbroker.ReadAgentEventsArgs) (*toolbroker.AgentEventsResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("handler not configured")
	}
	sessionID := firstNonEmptyString(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		sessionID = strings.TrimSpace(toolctx.SessionID(ctx))
	}
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	store := c.handler.peekSessionEventStore()
	if store == nil {
		return nil, fmt.Errorf("session event store not configured")
	}
	return (toolbroker.AgentEventsFlow{
		Resolve: c.resolveTargetSessionID,
		PendingTarget: func(err error) (toolbroker.AgentEventsPendingTarget, bool) {
			var unbound *taskUnboundError
			if !stderrors.As(err, &unbound) {
				return toolbroker.AgentEventsPendingTarget{}, false
			}
			return toolbroker.AgentEventsPendingTarget{
				TaskID:     unbound.taskID,
				TaskStatus: string(unbound.status),
				BatchID:    unbound.batchID,
			}, true
		},
		Subscribe: func(readCtx context.Context, sid string, mailboxOnly bool) (<-chan struct{}, func()) {
			if mailboxOnly {
				return c.subscribeMailboxEvents(readCtx, store, sid)
			}
			return c.subscribeReadEvents(readCtx, store, sid)
		},
		List: func(readCtx context.Context, sid string, after int64, limit int) ([]runtimeevents.Event, error) {
			return store.ListEvents(readCtx, sid, after, limit)
		},
		ListMailbox: func(readCtx context.Context, sid string, after int64, limit int) ([]runtimeevents.Event, bool, bool, error) {
			return listAPIMailboxEvents(readCtx, store, sid, after, limit)
		},
		FilterMailbox: filterAPIMailboxWaitEvents,
		Build:         buildAgentEventsResult,
		Unread: func(ctx context.Context, sid string, after int64) int {
			return apiAgentEventsUnreadCount(ctx, store, sid, after)
		},
	}).Run(ctx, sessionID, args)
}

func filterAPIMailboxWaitEvents(events []runtimeevents.Event) []runtimeevents.Event {
	filtered := make([]runtimeevents.Event, 0, len(events))
	for _, event := range events {
		if !isAPIMailboxWaitEvent(event) {
			continue
		}
		filtered = append(filtered, event)
	}
	return filtered
}

func listAPIMailboxEvents(ctx context.Context, store chat.EventStore, sessionID string, afterSeq int64, limit int) ([]runtimeevents.Event, bool, bool, error) {
	messages, ok, hasMailboxRows, err := chat.ListMailboxAgentControlFirst(ctx, store, sessionID, afterSeq, limit)
	if err != nil {
		return nil, ok, false, err
	}
	if !ok {
		return nil, false, false, nil
	}
	return apiMailboxMessagesToEvents(sessionID, messages), true, hasMailboxRows, nil
}

func apiMailboxMessagesToEvents(sessionID string, messages []team.MailMessage) []runtimeevents.Event {
	events := make([]runtimeevents.Event, 0, len(messages))
	for _, message := range messages {
		event := chat.NewMailboxReceivedEvent(sessionID, message)
		if event.Payload == nil {
			event.Payload = map[string]interface{}{}
		}
		presentationSeq := message.Seq
		if message.SessionMailboxSeq > 0 {
			presentationSeq = message.SessionMailboxSeq
		}
		event.Payload["seq"] = presentationSeq
		if message.ControlSeq > 0 {
			event.Payload["control_seq"] = message.ControlSeq
		}
		if message.SessionMailboxSeq > 0 {
			event.Payload["session_mailbox_seq"] = message.SessionMailboxSeq
			event.Payload["mailbox_seq"] = message.SessionMailboxSeq
		} else {
			event.Payload["mailbox_seq"] = message.Seq
		}
		events = append(events, event)
	}
	return events
}

func (c *sessionAgentController) subscribeMailboxEvents(ctx context.Context, store chat.EventStore, sessionID string) (<-chan struct{}, func()) {
	if c == nil || c.handler == nil {
		return nil, func() {}
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, func() {}
	}
	wakeCh := make(chan struct{}, 1)
	wake := func() {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
	unsubscribes := make([]func(), 0, 2)
	if mailCh, unwatch, ok := chat.WatchMailboxAgentControlFirst(ctx, store, sessionID); ok {
		unsubscribes = append(unsubscribes, unwatch)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case message, open := <-mailCh:
					if !open {
						return
					}
					if strings.TrimSpace(message.ToAgent) != "" || message.Seq > 0 {
						wake()
					}
				}
			}
		}()
	}
	if watcher, ok := store.(chat.EventWatcherStore); ok && watcher != nil {
		eventCh, unwatch := watcher.WatchEvents(ctx, sessionID)
		unsubscribes = append(unsubscribes, unwatch)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case event := <-eventCh:
					if strings.EqualFold(strings.TrimSpace(event.SessionID), sessionID) && isAPIMailboxWaitEvent(event) {
						wake()
					}
				}
			}
		}()
	}
	if len(unsubscribes) > 0 {
		return wakeCh, func() {
			for _, unsubscribe := range unsubscribes {
				if unsubscribe != nil {
					unsubscribe()
				}
			}
		}
	}
	return c.subscribeReadEvents(ctx, store, sessionID)
}

func (c *sessionAgentController) subscribeReadEvents(ctx context.Context, store chat.EventStore, sessionID string) (<-chan struct{}, func()) {
	if c == nil || c.handler == nil {
		return nil, func() {}
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, func() {}
	}
	wakeCh := make(chan struct{}, 1)
	wake := func() {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
	var unsubscribeStore func()
	if watcher, ok := store.(chat.EventWatcherStore); ok && watcher != nil {
		eventCh, unwatch := watcher.WatchEvents(ctx, sessionID)
		unsubscribeStore = unwatch
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case event := <-eventCh:
					if strings.EqualFold(strings.TrimSpace(event.SessionID), sessionID) {
						wake()
					}
				}
			}
		}()
	}
	bus := c.handler.getRuntimeEventBus()
	if bus == nil {
		return wakeCh, func() {
			if unsubscribeStore != nil {
				unsubscribeStore()
			}
		}
	}
	handler := func(event runtimeevents.Event) {
		if !strings.EqualFold(strings.TrimSpace(event.SessionID), sessionID) {
			return
		}
		wake()
	}
	unsubscribeBus := bus.SubscribeCancelable("", handler)
	return wakeCh, func() {
		if unsubscribeStore != nil {
			unsubscribeStore()
		}
		if unsubscribeBus != nil {
			unsubscribeBus()
		}
	}
}

func (c *sessionAgentController) Close(ctx context.Context, sessionID string) (*toolbroker.AgentStatusResult, error) {
	target := strings.TrimSpace(sessionID)
	if target == "" {
		return nil, fmt.Errorf("id is required")
	}
	caller := strings.TrimSpace(toolctx.SessionID(ctx))
	if c == nil || c.handler == nil || caller == "" {
		return nil, fmt.Errorf("caller session is required for subagent_close")
	}
	store := c.handler.peekSubagentBatchStore()
	primary, err := toolbroker.ResolveAgentBatchCloseTarget(ctx, store, caller, target)
	if err != nil {
		return nil, err
	}
	targetSessionID := target
	var closeIDs []string
	var batchTargets []toolbroker.AgentBatchCloseTarget
	if primary != nil {
		closeIDs = primary.SessionIDs
		batchTargets = append(batchTargets, *primary)
	} else {
		targetSessionID, closeIDs, err = c.resolveCloseTargets(ctx, target)
		if err != nil {
			return nil, err
		}
	}
	root := c.closeScopeSessionID(ctx)
	closeIDs, batchTargets, err = toolbroker.ExpandAgentBatchCloseSessions(ctx, store, c.handler.getAgentControlAgentStore(), root, closeIDs, batchTargets)
	if err != nil {
		return nil, err
	}
	// An allocated batch child id is not necessarily a materialized session.
	// Check address existence only, never child execution/lifecycle state, and
	// leave unmaterialized work to its scheduler's cancellation request.
	sessionAddresses := make(map[string]bool, len(closeIDs))
	mailboxIDs := make([]string, 0, len(closeIDs))
	for _, closeID := range closeIDs {
		closeID = strings.TrimSpace(closeID)
		if closeID == "" || sessionAddresses[closeID] {
			continue
		}
		materialized, err := c.apiBatchTaskSessionMaterialized(ctx, closeID)
		if err != nil {
			return nil, err
		}
		if materialized {
			sessionAddresses[closeID] = true
			mailboxIDs = append(mailboxIDs, closeID)
		}
	}
	closeIDs = mailboxIDs
	if len(closeIDs) == 0 && len(batchTargets) == 0 {
		return nil, fmt.Errorf("close target %q has no session or scheduler identity", target)
	}
	if len(batchTargets) > 0 {
		coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{Store: store})
		if err := toolbroker.RequestAgentBatchClose(ctx, coordinator, batchTargets); err != nil {
			return nil, err
		}
	}
	result := toolbroker.AgentSignalReceipt("", toolbroker.AgentMailboxSignalClose, false)
	result.ID = target
	if primary != nil {
		result.BatchID = primary.BatchID
		result.CurrentTaskID = primary.TaskID
		if len(primary.SessionIDs) == 1 {
			targetSessionID = primary.SessionIDs[0]
		}
	}
	if len(batchTargets) > 0 {
		result.NextAction = "scheduler cancellation request accepted; child mailbox recipients are listed in signal_targets; " + result.NextAction
	}
	for _, closeID := range closeIDs {
		closeID = strings.TrimSpace(closeID)
		if closeID == "" {
			continue
		}
		receipt, err := c.queueAgentSignal(ctx, caller, closeID, toolbroker.AgentMailboxSignalClose, "")
		if err != nil {
			if len(result.SignalTargets) == 0 && len(batchTargets) == 0 {
				return nil, fmt.Errorf("queue child close signal %s: %w", closeID, err)
			}
			// Earlier durable signals and scheduler requests remain accepted;
			// never claim acceptance for this failed recipient.
			result.Error = fmt.Sprintf("close signal for %s was not accepted: %v", closeID, err)
			result.NextAction = "mailbox_delivery_pending: only signal_targets and the scheduler cancellation request were accepted; retry the remaining close targets; " + result.NextAction
			return result, nil
		}
		result.SignalTargets = append(result.SignalTargets, closeID)
		if closeID == targetSessionID {
			result.SessionID = closeID
			result.ExecutionID = closeID
		}
		if strings.HasPrefix(receipt.NextAction, "mailbox_wake_pending") {
			result.NextAction = receipt.NextAction + "; " + result.NextAction
		}
	}
	return result, nil
}

func (c *sessionAgentController) resolveCloseTargets(ctx context.Context, target string) (string, []string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", nil, fmt.Errorf("id is required")
	}
	scope := c.closeScopeSessionID(ctx)
	if scope == "" {
		return "", nil, fmt.Errorf("caller session is required for subagent_close")
	}
	if targetSessionID, closeIDs, ok, err := c.resolveCloseTargetsFromRegistry(ctx, target); err != nil || ok {
		return targetSessionID, closeIDs, err
	}
	if targetSessionID, closeIDs, ok, err := c.resolveCloseTargetsFromBatch(ctx, target); err != nil || ok {
		return targetSessionID, closeIDs, err
	}
	sessions, err := c.listAgentMailboxSessions(ctx, strings.TrimSpace(toolctx.SessionID(ctx)))
	if err != nil {
		return "", nil, err
	}
	scoped := sessions[:0]
	for _, session := range sessions {
		if session != nil && apiAgentRootSessionID(session, "") == scope {
			scoped = append(scoped, session)
		}
	}
	sessions = scoped
	byID := make(map[string]*chat.Session, len(sessions))
	for _, session := range sessions {
		if session != nil && strings.TrimSpace(session.ID) != "" {
			byID[strings.TrimSpace(session.ID)] = session
		}
	}
	targetSessionID := target
	targetPath := ""
	for _, session := range sessions {
		if session == nil {
			continue
		}
		sessionID := strings.TrimSpace(session.ID)
		path := apiAgentSessionPath(session)
		if strings.EqualFold(target, path) {
			targetSessionID = sessionID
			targetPath = path
			break
		}
	}
	targetSession := byID[targetSessionID]
	if targetPath == "" && targetSession != nil {
		targetPath = apiAgentSessionPath(targetSession)
	}
	if targetSession == nil && !strings.HasPrefix(target, "/") {
		return "", nil, fmt.Errorf("close target %q is not in the caller's scope", target)
	}
	if targetSession == nil {
		return "", nil, fmt.Errorf("close target %q is not in the caller's scope", target)
	}
	closeIDs := make([]string, 0, len(sessions))
	seen := make(map[string]struct{}, len(sessions))
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		closeIDs = append(closeIDs, value)
	}
	add(targetSessionID)
	for _, session := range sessions {
		if session == nil || !isAPIAgentSession(session) {
			continue
		}
		sessionID := strings.TrimSpace(session.ID)
		if sessionID == "" || strings.EqualFold(sessionID, targetSessionID) {
			continue
		}
		if targetPath != "" && strings.HasPrefix(apiAgentSessionPath(session), strings.TrimRight(targetPath, "/")+"/") {
			add(sessionID)
			continue
		}
		if targetSessionID != "" && apiAgentHasAncestor(session, targetSessionID, byID) {
			add(sessionID)
		}
	}
	sort.SliceStable(closeIDs, func(i, j int) bool {
		if strings.EqualFold(closeIDs[i], targetSessionID) {
			return true
		}
		if strings.EqualFold(closeIDs[j], targetSessionID) {
			return false
		}
		return closeIDs[i] < closeIDs[j]
	})
	return targetSessionID, closeIDs, nil
}

// resolveCloseTargetsFromBatch resolves a subagent_spawn_batch batch id to every
// child session of that batch, so one subagent_close call converges the whole
// batch instead of N calls (F6). Unknown ids fall through; store errors propagate.
// Running children are included on purpose — closing a batch is an explicit
// request to stop it. peekSubagentBatchStore is intentional: a resolution
// lookup must not lazily create a batch database (a batch id can only exist
// once some batch path already created the store).
func (c *sessionAgentController) resolveCloseTargetsFromBatch(ctx context.Context, target string) (string, []string, bool, error) {
	if c == nil || c.handler == nil {
		return "", nil, false, nil
	}
	store := c.handler.peekSubagentBatchStore()
	resolved, err := toolbroker.ResolveAgentBatchCloseTarget(ctx, store, toolctx.SessionID(ctx), target)
	if err != nil || resolved == nil {
		return "", nil, false, err
	}
	if len(resolved.SessionIDs) == 0 {
		return target, nil, true, nil
	}
	return resolved.SessionIDs[0], resolved.SessionIDs, true, nil
}

func (c *sessionAgentController) resolveCloseTargetsFromRegistry(ctx context.Context, target string) (string, []string, bool, error) {
	if c == nil || c.handler == nil {
		return "", nil, false, nil
	}
	store := c.handler.getAgentControlAgentStore()
	if store == nil {
		return "", nil, false, nil
	}
	record, ok, err := toolbroker.ResolveScopedCloseAgentRecord(ctx, store, c.closeScopeSessionID(ctx), target)
	if err != nil || !ok {
		return "", nil, ok, err
	}
	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		RootSessionID: record.RootSessionID,
		PathPrefix:    record.AgentPath,
		IncludeClosed: true,
	})
	if err != nil {
		return "", nil, true, err
	}
	if len(records) == 0 {
		records = []agentcontrol.AgentRecord{record}
	}
	sort.SliceStable(records, func(i, j int) bool {
		if strings.EqualFold(records[i].AgentPath, record.AgentPath) {
			return true
		}
		if strings.EqualFold(records[j].AgentPath, record.AgentPath) {
			return false
		}
		return records[i].AgentPath < records[j].AgentPath
	})
	closeIDs := make([]string, 0, len(records))
	seen := map[string]struct{}{}
	for _, item := range records {
		itemPath := strings.TrimSpace(item.AgentPath)
		targetPath := strings.TrimRight(strings.TrimSpace(record.AgentPath), "/")
		if targetPath != "" && itemPath != targetPath && !strings.HasPrefix(itemPath, targetPath+"/") {
			continue
		}
		sessionID := strings.TrimSpace(item.SessionID)
		if sessionID == "" {
			continue
		}
		if _, exists := seen[strings.ToLower(sessionID)]; exists {
			continue
		}
		seen[strings.ToLower(sessionID)] = struct{}{}
		closeIDs = append(closeIDs, sessionID)
	}
	targetSessionID := firstNonEmptyString(record.SessionID, record.AgentID, target)
	if len(closeIDs) == 0 && targetSessionID != "" {
		closeIDs = append(closeIDs, targetSessionID)
	}
	return targetSessionID, closeIDs, true, nil
}

func (c *sessionAgentController) closeScopeSessionID(ctx context.Context) string {
	caller := strings.TrimSpace(toolctx.SessionID(ctx))
	if caller != "" && c != nil && c.handler != nil && c.handler.sessionManager != nil {
		if session, err := c.handler.sessionManager.Get(ctx, caller); err == nil && session != nil {
			return apiAgentRootSessionID(session, caller)
		}
	}
	return caller
}

// resolveAgentMailboxTarget resolves addresses and authorization only. A closed
// registry row is still an address; its receiving runtime owns the instruction's
// lifecycle semantics. Never use a child runtime snapshot to route a message.
func (c *sessionAgentController) resolveAgentMailboxTarget(ctx context.Context, fromSessionID, toolName, target string) (string, error) {
	if c == nil || c.handler == nil {
		return "", fmt.Errorf("handler not configured")
	}
	caller := firstNonEmptyString(strings.TrimSpace(toolctx.SessionID(ctx)), strings.TrimSpace(fromSessionID))
	if caller == "" {
		return "", fmt.Errorf("caller session is required for %s", toolName)
	}
	target = strings.TrimSpace(target)
	binding, err := toolbroker.ResolveAgentBatchCloseTarget(ctx, c.handler.peekSubagentBatchStore(), caller, target)
	if err != nil {
		return "", err
	}
	if binding != nil {
		if binding.TaskID == "" {
			return "", toolbroker.AgentBatchIDNotSessionError(binding.BatchID)
		}
		if len(binding.SessionIDs) == 0 {
			return "", toolbroker.AgentBatchTaskNotMessageableError(toolName, target, binding.BatchID, binding.TaskID)
		}
		sessionID := binding.SessionIDs[0]
		materialized, err := c.apiBatchTaskSessionMaterialized(ctx, sessionID)
		if err != nil {
			return "", err
		}
		if !materialized {
			return "", toolbroker.AgentBatchTaskNotMessageableError(toolName, target, binding.BatchID, binding.TaskID)
		}
		return sessionID, nil
	}
	callerSession, err := c.loadAgentMailboxSession(ctx, caller)
	if err != nil && !stderrors.Is(err, chat.ErrSessionNotFound) {
		return "", err
	}
	scope := apiAgentRootSessionID(callerSession, caller)
	record, found, err := toolbroker.ResolveScopedCloseAgentRecord(ctx, c.handler.getAgentControlAgentStore(), scope, target)
	if err != nil {
		return "", err
	}
	if found {
		if sessionID := strings.TrimSpace(record.SessionID); sessionID != "" {
			return sessionID, nil
		}
		return "", fmt.Errorf("agent target %q has no session identity", target)
	}
	if !strings.HasPrefix(target, "/") {
		session, err := c.loadAgentMailboxSession(ctx, target)
		if err != nil && !stderrors.Is(err, chat.ErrSessionNotFound) {
			return "", err
		}
		if session != nil && apiAgentRootSessionID(session, "") == scope {
			return strings.TrimSpace(session.ID), nil
		}
		return "", fmt.Errorf("agent target %q is not in the caller's scope", target)
	}
	sessions, err := c.listAgentMailboxSessions(ctx, caller)
	if err != nil {
		return "", err
	}
	for _, session := range sessions {
		if session != nil && apiAgentRootSessionID(session, "") == scope &&
			strings.EqualFold(target, apiAgentSessionPath(session)) && strings.TrimSpace(session.ID) != "" {
			return strings.TrimSpace(session.ID), nil
		}
	}
	return "", fmt.Errorf("agent target %q is not in the caller's scope", target)
}

func (c *sessionAgentController) loadAgentMailboxSession(ctx context.Context, sessionID string) (*chat.Session, error) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, chat.ErrSessionNotFound
	}
	storage := c.handler.sessionManager.GetStorage()
	if storage == nil {
		return nil, chat.ErrSessionNotFound
	}
	if reader, ok := storage.(chat.SessionStorageMetadataReader); ok {
		return reader.LoadMetadata(ctx, strings.TrimSpace(sessionID))
	}
	return storage.Load(ctx, strings.TrimSpace(sessionID))
}

// Address discovery reads existing identities without repairing child/team context.
func (c *sessionAgentController) listAgentMailboxSessions(ctx context.Context, caller string) ([]*chat.Session, error) {
	session, err := c.loadAgentMailboxSession(ctx, caller)
	if err != nil && !stderrors.Is(err, chat.ErrSessionNotFound) {
		return nil, err
	}
	if session != nil && strings.TrimSpace(session.UserID) != "" {
		return c.handler.sessionManager.List(ctx, strings.TrimSpace(session.UserID))
	}
	return c.listAllSessions(ctx)
}

func (c *sessionAgentController) resolveTargetSessionID(ctx context.Context, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return target, nil
	}
	if record, ok, err := c.resolveAgentRecord(ctx, target, false); err != nil || ok {
		if err != nil {
			return "", err
		}
		if sessionID := strings.TrimSpace(record.SessionID); sessionID != "" {
			return sessionID, nil
		}
	}
	// G4 / H7（解析侧）：批任务 id 不是会话 id，但它是父代理在运行期唯一握有的
	// 身份（派发回执只给 task id）。生产侧已在派发时把 child_session_id 早绑定写进
	// task 行，这里把 task id 映射回子会话，让 subagent_wait(task_id) /
	// subagent_events(task_id) 在运行期可用，而不是报 missing / 0 events。
	if childSessionID, ok, err := c.resolveTaskChildSessionID(ctx, target); err != nil || ok {
		if err != nil {
			return "", err
		}
		return childSessionID, nil
	}
	// batch_* 是批次句柄，不是单个会话。必须在 actor/会话创建前显式拒绝，
	// 否则 session-only 工具会把 batch_* 当成未知 session。
	if strings.HasPrefix(strings.ToLower(target), "batch") && c != nil && c.handler != nil {
		store := c.handler.peekSubagentBatchStore()
		parentSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
		if store != nil && parentSessionID != "" {
			if batch, ok, err := subagentbatch.FindBatchByIDInParentSession(ctx, store, parentSessionID, target); err != nil {
				return "", err
			} else if ok {
				return "", toolbroker.AgentBatchIDNotSessionError(batch.BatchID)
			}
		}
	}
	if !strings.HasPrefix(target, "/") {
		return target, nil
	}
	sessions, err := c.listSessions(ctx, target)
	if err != nil {
		return "", err
	}
	for _, session := range sessions {
		if session == nil {
			continue
		}
		if strings.EqualFold(target, apiAgentSessionPath(session)) {
			if sessionID := strings.TrimSpace(session.ID); sessionID != "" {
				return sessionID, nil
			}
		}
	}
	return "", fmt.Errorf("unknown agent path: %s", target)
}

func (c *sessionAgentController) resolveAgentRecord(ctx context.Context, target string, includeClosed bool) (agentcontrol.AgentRecord, bool, error) {
	if c == nil || c.handler == nil {
		return agentcontrol.AgentRecord{}, false, nil
	}
	store := c.handler.getAgentControlAgentStore()
	if store == nil {
		return agentcontrol.AgentRecord{}, false, nil
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return agentcontrol.AgentRecord{}, false, nil
	}
	filter := agentcontrol.AgentFilter{IncludeClosed: includeClosed, Limit: 1}
	if strings.HasPrefix(target, "/") {
		filter.AgentPath = target
	} else {
		filter.SessionID = target
	}
	records, err := store.ListAgentControlAgents(ctx, filter)
	if err != nil {
		return agentcontrol.AgentRecord{}, false, err
	}
	if len(records) == 0 && !strings.HasPrefix(target, "/") {
		records, err = store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
			AgentID:       target,
			IncludeClosed: includeClosed,
			Limit:         1,
		})
		if err != nil {
			return agentcontrol.AgentRecord{}, false, err
		}
	}
	if len(records) == 0 {
		return agentcontrol.AgentRecord{}, false, nil
	}
	return records[0].Normalize(), true, nil
}

// taskUnboundError 表示 durable 批任务已派发但尚未绑定子会话（绑定是异步的）。
// wait 类工具必须把它当 pending 继续等待，而不是硬失败把模型推去换 id 重试；
// read/send 类工具仍按硬错误处理——不存在的会话无法读写。
type taskUnboundError struct {
	taskID  string
	status  subagentbatch.TaskStatus
	batchID string
}

func (e *taskUnboundError) Error() string {
	return fmt.Sprintf(
		"batch task %s is %s but has no child session bound yet (batch %s); retry shortly or pass the child session id",
		e.taskID, e.status, e.batchID,
	)
}

// isTaskUnboundError 报告错误是否来自"批任务已派发但尚未绑定子会话"。
func isTaskUnboundError(err error) bool {
	var unbound *taskUnboundError
	return stderrors.As(err, &unbound)
}

// resolveTaskChildSessionID 把 durable 批任务 id 解析成子会话 id（G4 / H7）。
// 作用域只限调用方自己的父会话（模型不能借 task id 跨会话取身份）；任务已派发但
// 尚未绑定子会话时返回 *taskUnboundError（可执行状态，不是 missing——后者会把
// "身份未就绪"与"这个 id 根本不存在"混为一谈）。
func (c *sessionAgentController) resolveTaskChildSessionID(ctx context.Context, taskID string) (string, bool, error) {
	if c == nil || c.handler == nil {
		return "", false, nil
	}
	store := c.handler.peekSubagentBatchStore()
	if store == nil {
		return "", false, nil
	}
	parentSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
	if parentSessionID == "" {
		return "", false, nil
	}
	task, batchID, ok, err := subagentbatch.FindTaskByIDInParentSession(ctx, store, parentSessionID, taskID)
	if err != nil || !ok {
		return "", false, err
	}
	childSessionID := strings.TrimSpace(task.ChildSessionID)
	if childSessionID == "" {
		if task.Status.Terminal() {
			// 派发前失败（如 single-writer 策略拒绝）的任务永远不会绑定子会话。
			// 硬错 "retry shortly" 会把模型推入无意义的重试；按"未知 id"原样透传，
			// 让 snapshot 的账本投影给出可读的失败观测（状态/错误分类/结果胶囊）。
			return "", false, nil
		}
		return "", false, &taskUnboundError{taskID: taskID, status: task.Status, batchID: batchID}
	}
	return childSessionID, true, nil
}

// expandBatchWaitTargets 把 dispatch batch id 展开为其 task 的 child session，
// 与 CLI 宿主的 expandLocalBatchWaitTargets 同语义：非 batch id 原样保留（未知
// id 仍由 target_not_found 指引兜底）；批次已建但尚无任务绑定子会话时保留
// batch id，让上游给出"身份未就绪"的诚实状态而不是静默空等。只读取调用方父
// 会话自己的批次（作用域纪律与 resolveTaskChildSessionID 一致）。
func (c *sessionAgentController) expandBatchWaitTargets(ctx context.Context, ids []string) ([]string, error) {
	if c == nil || c.handler == nil || len(ids) == 0 {
		return ids, nil
	}
	store := c.handler.peekSubagentBatchStore()
	if store == nil {
		return ids, nil
	}
	parentSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
	if parentSessionID == "" {
		return ids, nil
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	for _, id := range ids {
		batch, ok, err := subagentbatch.FindBatchByIDInParentSession(ctx, store, parentSessionID, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			add(id)
			continue
		}
		tasks, err := store.ListTasks(ctx, batch.BatchID)
		if err != nil {
			return nil, err
		}
		bound := 0
		for _, task := range tasks {
			if childSessionID := strings.TrimSpace(task.ChildSessionID); childSessionID != "" {
				add(childSessionID)
				bound++
			}
		}
		if bound == 0 {
			add(batch.BatchID)
		}
	}
	return out, nil
}

// batchTaskSnapshot 把「子代理会话 id」或「批任务 id」投影成可等待 / 可读的账本行。
// 旧/未物化任务在会话库中不存在，subagent_wait(task_id) 解析出的子会话 id 会
// 落到这里；派发前失败（或无论何时都没有绑定）的任务没有 child_session_id，
// 再按 task id 兜一次，让父代理拿到失败观测而不是 target_not_found。已物化的
// worker 会话快照会在 enrichAPIBatchTaskProjection 中叠加同一账本字段。
func (c *sessionAgentController) batchTaskSnapshot(ctx context.Context, id string) (*toolbroker.AgentStatusResult, bool, error) {
	if c == nil || c.handler == nil {
		return nil, false, nil
	}
	store := c.handler.peekSubagentBatchStore()
	if store == nil {
		return nil, false, nil
	}
	parentSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
	if parentSessionID == "" {
		return nil, false, nil
	}
	task, batchID, ok, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, store, parentSessionID, id)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		task, batchID, ok, err = subagentbatch.FindTaskByIDInParentSession(ctx, store, parentSessionID, id)
		if err != nil || !ok {
			return nil, false, err
		}
	}
	item := apiBatchTaskStatusResult(id, batchID, task)
	materialized, err := c.apiBatchTaskSessionMaterialized(ctx, task.ChildSessionID)
	if err != nil {
		return nil, false, err
	}
	item.Messageable = &materialized
	return item, true, nil
}

// apiBatchTaskStatusResult 把账本行映射成 AgentStatusResult：终态任务映射到
// idle/stopped（wait 的就绪集合据此判定），非终态映射 running（继续等待）。
// 结果摘要走 Output，失败原因走 Error——与真实子会话快照的读取口径一致。
func apiBatchTaskStatusResult(childSessionID, batchID string, task subagentbatch.SubagentTaskRecord) *toolbroker.AgentStatusResult {
	execution := task.Status
	status := string(chat.SessionRunning)
	switch task.Status {
	case subagentbatch.TaskSucceeded:
		status = string(chat.SessionIdle)
	case subagentbatch.TaskFailed, subagentbatch.TaskFailedWithResult,
		subagentbatch.TaskCanceled, subagentbatch.TaskTimedOut, subagentbatch.TaskSkipped:
		status = string(chat.SessionStopped)
	}
	result := &toolbroker.AgentStatusResult{
		ID:                childSessionID,
		SessionID:         childSessionID,
		ExecutionID:       childSessionID,
		Status:            status,
		ExecutionStatus:   string(execution),
		Exists:            true,
		AgentType:         "subagent",
		TaskType:          strings.TrimSpace(task.TaskType),
		TaskSubject:       strings.TrimSpace(task.TaskSubject),
		CurrentTaskID:     strings.TrimSpace(task.TaskID),
		CurrentTaskStatus: string(task.Status),
		Attempt:           task.Attempt,
		ReadOnly:          task.ReadOnly,
		BatchID:           strings.TrimSpace(batchID),
	}
	if summary := strings.TrimSpace(string(task.ResultSummary)); summary != "" {
		result.Output = summary
	}
	parts := make([]string, 0, 2)
	if class := strings.TrimSpace(task.ErrorClass); class != "" {
		parts = append(parts, class)
	}
	if code := strings.TrimSpace(task.ErrorCode); code != "" {
		parts = append(parts, code)
	}
	if len(parts) > 0 {
		result.Error = strings.Join(parts, ": ")
	}
	return result
}

// apiAgentBatchItems 列出某个父会话自己的批任务账本行（subagent_spawn_batch 派发的
// 子代理），与 batchTaskSnapshot 同一作用域纪律：只扫该父会话的批次，不跨会话
// 取身份。它是 HTTP 宿主 subagent_list（sessionAgentController.List）的账本读取
// 面，保证 subagent_spawn 与 subagent_spawn_batch 的观测口径一致；未绑定的任务回退用
// 任务 id 呈现（派发前失败也要可见），终态行遵循 include_closed。
func (c *sessionAgentController) apiAgentBatchItems(ctx context.Context, parentSessionID string, includeClosed bool) ([]toolbroker.AgentStatusResult, error) {
	if c == nil || c.handler == nil {
		return nil, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return nil, nil
	}
	// peek：列表是读路径，不触发默认批库的惰性创建。
	store := c.handler.peekSubagentBatchStore()
	if store == nil {
		return nil, nil
	}
	rows, err := subagentbatch.ListTaskRowsForParent(ctx, store, parentSessionID, includeClosed)
	if err != nil {
		return nil, err
	}
	items := make([]toolbroker.AgentStatusResult, 0, len(rows))
	for _, row := range rows {
		id := firstNonEmptyString(strings.TrimSpace(row.Task.ChildSessionID), strings.TrimSpace(row.Task.TaskID))
		item := apiBatchTaskStatusResult(id, row.BatchID, row.Task)
		item.ParentSessionID = parentSessionID
		materialized, _ := c.apiBatchTaskSessionMaterialized(ctx, row.Task.ChildSessionID)
		item.Messageable = &materialized
		items = append(items, *item)
	}
	return items, nil
}

// rejectAPIBatchTaskMessageTarget guards session-scoped tools against batch
// task targets that have no materialized child session yet. Durable workers now
// run through real child sessions, so once that row exists normal session tools
// are allowed; rejecting only the unmaterialized case prevents fake rows or
// duplicate runs. Scope matches batchTaskSnapshot: only the caller's own
// batches (toolctx-stamped, never model-selected).
func (c *sessionAgentController) rejectAPIBatchTaskMessageTarget(ctx context.Context, toolName, target string) error {
	if c == nil || c.handler == nil {
		return nil
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil
	}
	store := c.handler.peekSubagentBatchStore()
	if store == nil {
		return nil
	}
	parentSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
	if parentSessionID == "" {
		return nil
	}
	task, batchID, ok, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, store, parentSessionID, target)
	if err != nil {
		return err
	}
	if !ok {
		// 未绑定的终态任务没有 child_session_id；task id 也必须拒绝，
		// 否则会继续落入会话/actor 创建路径。
		task, batchID, ok, err = subagentbatch.FindTaskByIDInParentSession(ctx, store, parentSessionID, target)
		if err != nil || !ok {
			return err
		}
	}
	childSessionID := strings.TrimSpace(task.ChildSessionID)
	if childSessionID == "" {
		return toolbroker.AgentBatchTaskNotMessageableError(toolName, target, batchID, task.TaskID)
	}
	if !strings.EqualFold(strings.TrimSpace(target), childSessionID) {
		return toolbroker.AgentBatchTaskNotMessageableError(toolName, target, batchID, task.TaskID)
	}
	materialized, err := c.apiBatchTaskSessionMaterialized(ctx, childSessionID)
	if err != nil {
		return err
	}
	if !materialized {
		return toolbroker.AgentBatchTaskNotMessageableError(toolName, target, batchID, task.TaskID)
	}
	return nil
}

func (c *sessionAgentController) apiBatchTaskSessionMaterialized(ctx context.Context, childSessionID string) (bool, error) {
	childSessionID = strings.TrimSpace(childSessionID)
	if childSessionID == "" || c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return false, nil
	}
	store := c.handler.sessionManager.GetStorage()
	if store == nil {
		return false, nil
	}
	var err error
	if reader, ok := store.(chat.SessionStorageMetadataReader); ok {
		_, err = reader.LoadMetadata(ctx, childSessionID)
	} else {
		_, err = store.Load(ctx, childSessionID)
	}
	if err == nil {
		return true, nil
	}
	if stderrors.Is(err, chat.ErrSessionNotFound) {
		return false, nil
	}
	return false, err
}

// resumeLineageSessionStore 是 cache lineage 打标需要的最小会话存储面。
type resumeLineageSessionStore interface {
	Get(ctx context.Context, sessionID string) (*chat.Session, error)
	Update(ctx context.Context, session *chat.Session) error
}

// stampResumeCacheLineageInSession 给「从持久化历史续接」的会话打 resume 标签
// （§8.4 窄读法）：只在确有对话历史时打标并回写——空会话没有可续接的前缀，贴
// resume 就是误导；批子代理会话不落 SessionStore 时读取失败自然跳过。标签不
// 改变任何行为（缓存键/epoch 不动）；回写失败只走 warn、不影响 resume。
func stampResumeCacheLineageInSession(ctx context.Context, store resumeLineageSessionStore, sessionID string, warn func(error)) {
	runtimehost.StampResumeCacheLineage(ctx, store, sessionID, warn)
}

func (c *sessionAgentController) Resume(ctx context.Context, sessionID string) (*toolbroker.AgentStatusResult, error) {
	if c == nil || c.handler == nil {
		return nil, fmt.Errorf("handler not configured")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	fromSessionID := strings.TrimSpace(toolctx.SessionID(ctx))
	resolvedSessionID, err := c.resolveAgentMailboxTarget(ctx, fromSessionID, toolbroker.ToolSubagentResume, sessionID)
	if err != nil {
		return nil, err
	}
	sessionID = resolvedSessionID
	// WakeMailbox restores the receiver's inbox listener. Resume is only an
	// instruction: it is never an approval, a run submission or registry revival.
	return c.queueAgentSignal(ctx, fromSessionID, sessionID, toolbroker.AgentMailboxSignalResume, "")
}

func (c *sessionAgentController) snapshot(ctx context.Context, sessionID string) (*toolbroker.AgentStatusResult, error) {
	return c.snapshotWithTerminalRead(ctx, sessionID, false)
}

func (c *sessionAgentController) snapshotWithTerminalRead(ctx context.Context, sessionID string, terminalRead bool) (*toolbroker.AgentStatusResult, error) {
	result := &toolbroker.AgentStatusResult{
		ID:          sessionID,
		SessionID:   sessionID,
		ExecutionID: sessionID,
		Status:      "missing",
	}
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return result, nil
	}
	session, err := c.handler.sessionManager.Get(ctx, sessionID)
	if err != nil {
		if stderrors.Is(err, chat.ErrSessionNotFound) || strings.Contains(strings.ToLower(err.Error()), "not found") {
			// 子代理会话不落 SessionStore：先回退到批任务账本行（真机 E2E 缺口）。
			if taskResult, ok, taskErr := c.batchTaskSnapshot(ctx, sessionID); taskErr != nil {
				return nil, taskErr
			} else if ok {
				return taskResult, nil
			}
			return result, nil
		}
		return nil, err
	}
	if session != nil {
		result.Exists = true
		result.MessageCount = len(session.GetMessages())
		result.SessionState = string(session.State)
		if value, ok := session.GetContext(toolbroker.AgentSessionContextParentSessionID); ok {
			if text, ok := value.(string); ok {
				result.ParentSessionID = strings.TrimSpace(text)
			}
		}
		result.ParentAgentID = agentcontrol.ContextString(session, toolbroker.AgentSessionContextParentAgentID)
		result.WorkspacePath = apiSessionWorkspacePath(session)
		sessionCtx := runtimehost.ExtractSessionContext(session)
		result.ExternalDirectoryPolicy = apiExternalDirectoryPolicy(sessionCtx.PermissionMode)
		if isolation := strings.TrimSpace(agentcontrol.ContextString(session, toolbroker.AgentSessionContextIsolation)); strings.EqualFold(isolation, worktree.ModeWorktree) {
			result.EffectiveSandbox = isolation
		} else if result.WorkspacePath != "" {
			result.EffectiveSandbox = "workspace"
		}
		result.AgentDefinitionSource = apiAgentDefinitionSource(sessionCtx, session)
		result.Path = apiAgentSessionPath(session)
		result.Depth = apiAgentSessionDepth(session)
		if value, ok := session.GetContext(toolbroker.AgentSessionContextAgentType); ok {
			if text, ok := value.(string); ok {
				result.AgentType = strings.TrimSpace(text)
			}
		}
		toolbroker.ApplySpawnAgentRouteStatusContext(result, session)
		if err := c.enrichAgentTeamProjection(ctx, session, result); err != nil {
			return nil, err
		}
		messages := session.GetMessages()
		for index := len(messages) - 1; index >= 0; index-- {
			if terminalRead && messages[index].Role == "user" {
				break // Never substitute a previous run's assistant report.
			}
			if result.LastMessageRole == "" {
				result.LastMessageRole = strings.TrimSpace(messages[index].Role)
				result.LastMessagePreview = truncateAgentStatusPreview(messages[index].Content)
			}
			if messages[index].Role == "assistant" {
				result.Output = strings.TrimSpace(messages[index].Content)
				break
			}
		}
		result.Status = string(chat.SessionIdle)
	}
	stateApplied := false
	c.handler.sessionRuntimeMu.RLock()
	hub := c.handler.sessionHub
	runtimeStore := c.handler.sessionRuntimeStore
	c.handler.sessionRuntimeMu.RUnlock()
	if hub != nil {
		if actor, ok := hub.Get(sessionID); ok && actor != nil {
			state, exists := actor.StateSummary()
			if exists {
				agentstatus.ApplyRuntimeState(result, state)
				stateApplied = true
			}
		}
	}
	if !stateApplied {
		// No live actor is not the same as no runtime state. After a process
		// restart the durable row still owns a parked approval/question; the
		// status projection must show it so callers do not submit a turn into
		// a pending decision.
		if runtimeStore != nil {
			state, stateErr := runtimeStore.LoadState(ctx, sessionID)
			if terminalRead && stateErr != nil {
				return nil, stateErr
			}
			if stateErr == nil && state != nil {
				// Observations preserve the owner's last durable evidence.
				// Recovery and attention expiry belong to the receiver runtime.
				agentstatus.ApplyRuntimeState(result, state.Summary())
			}
		}
	}
	if !terminalRead {
		c.enrichExecutionRunSupervision(ctx, result)
	}
	if session != nil && agentcontrol.IsBatchWorkerSession(session) {
		if err := c.enrichAPIBatchTaskProjection(ctx, session, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// enrichAPIBatchTaskProjection overlays durable batch-task fields (identity,
// status, summary/error and messageability) onto a materialized worker session
// snapshot so subagent_wait/subagent_list keep the same batch semantics they
// had before workers became real sessions.
func (c *sessionAgentController) enrichAPIBatchTaskProjection(ctx context.Context, session *chat.Session, result *toolbroker.AgentStatusResult) error {
	if c == nil || c.handler == nil || session == nil || result == nil {
		return nil
	}
	store := c.handler.peekSubagentBatchStore()
	if store == nil {
		return nil
	}
	parentSessionID := strings.TrimSpace(agentcontrol.ContextString(session, toolbroker.AgentSessionContextParentSessionID))
	if parentSessionID == "" {
		parentSessionID = strings.TrimSpace(toolctx.SessionID(ctx))
	}
	if parentSessionID == "" {
		return nil
	}
	task, batchID, ok, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, store, parentSessionID, session.ID)
	if err != nil || !ok {
		return err
	}
	ledger := apiBatchTaskStatusResult(strings.TrimSpace(session.ID), batchID, task)
	materialized := true
	ledger.Messageable = &materialized
	applyAPIBatchLedgerProjection(result, ledger)
	return nil
}

func applyAPIBatchLedgerProjection(dst, ledger *toolbroker.AgentStatusResult) {
	if dst == nil || ledger == nil {
		return
	}
	dst.BatchID = ledger.BatchID
	dst.CurrentTaskID = ledger.CurrentTaskID
	dst.CurrentTaskStatus = ledger.CurrentTaskStatus
	dst.Attempt = ledger.Attempt
	if strings.TrimSpace(ledger.TaskType) != "" {
		dst.TaskType = ledger.TaskType
	}
	if strings.TrimSpace(ledger.TaskSubject) != "" {
		dst.TaskSubject = ledger.TaskSubject
	}
	dst.ReadOnly = dst.ReadOnly || ledger.ReadOnly
	dst.Messageable = ledger.Messageable
	// A live actor turn (including an interactive follow-up on a finished
	// worker) keeps its runtime status; otherwise the ledger is authoritative
	// so non-terminal tasks remain pending and terminal tasks report their
	// mapped idle/stopped outcome.
	if !apiBatchWorkerRuntimeActive(dst.Status) {
		dst.Status = ledger.Status
		dst.ExecutionStatus = ledger.ExecutionStatus
	}
	if strings.TrimSpace(ledger.Output) != "" {
		dst.Output = ledger.Output
	}
	if strings.TrimSpace(ledger.Error) != "" {
		dst.Error = ledger.Error
	}
}

func apiBatchWorkerRuntimeActive(status string) bool {
	switch strings.TrimSpace(status) {
	case string(chat.SessionRunning), string(chat.SessionWaitingApproval),
		string(chat.SessionWaitingInput), string(chat.SessionRewinding):
		return true
	default:
		return false
	}
}

// enrichExecutionRunSupervision attaches the durable execution run supervision
// fields (P6-2) to a status snapshot: run status, attempt, deadlines, heartbeat
// and progress timestamps. Best-effort: an absent run store or run record
// leaves the fields empty without failing the snapshot.
func (c *sessionAgentController) enrichExecutionRunSupervision(ctx context.Context, result *toolbroker.AgentStatusResult) {
	if result == nil || result.SessionID == "" || c == nil || c.handler == nil {
		return
	}
	supervisor := c.handler.peekExecutionSupervisor()
	if supervisor == nil || supervisor.Store == nil {
		return
	}
	runs, err := supervisor.Store.ListExecutionRunsBySession(ctx, strings.TrimSpace(result.SessionID), 1)
	if err != nil || len(runs) == 0 {
		return
	}
	run := runs[0]
	result.RunID = strings.TrimSpace(run.RunID)
	result.RunStatus = strings.TrimSpace(run.Status)
	result.Attempt = run.Attempt
	result.MaxAttempts = run.MaxAttempts
	result.RunOwnerID = strings.TrimSpace(run.OwnerID)
	result.ExecutionDeadlineAt = formatSupervisionTimePtr(run.ExecutionDeadlineAt)
	result.ProgressDeadlineAt = formatSupervisionTimePtr(run.ProgressDeadlineAt)
	result.CancelDeadlineAt = formatSupervisionTimePtr(run.CancelDeadlineAt)
	result.LastHeartbeatAt = formatSupervisionTime(run.LastHeartbeatAt)
	result.LastProgressAt = formatSupervisionTime(run.LastProgressAt)
}

// formatSupervisionTime serializes a supervision timestamp for JSON status.
func formatSupervisionTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// formatSupervisionTimePtr serializes an optional supervision timestamp.
func formatSupervisionTimePtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (c *sessionAgentController) enrichAgentTeamProjection(ctx context.Context, session *chat.Session, result *toolbroker.AgentStatusResult) error {
	if session == nil || result == nil {
		return nil
	}
	if value, ok := session.GetContext(toolbroker.AgentSessionContextTeamID); ok {
		if text, ok := value.(string); ok {
			result.TeamID = strings.TrimSpace(text)
		}
	}
	if value, ok := session.GetContext(toolbroker.AgentSessionContextTeammateID); ok {
		if text, ok := value.(string); ok {
			result.TeammateID = strings.TrimSpace(text)
		}
	}
	if c == nil || c.handler == nil || c.handler.teamStore == nil {
		return nil
	}
	if result.TeamID == "" || result.TeammateID == "" {
		record, teammate, err := team.FindTeammateBySession(ctx, c.handler.teamStore, session.ID)
		if err != nil {
			return err
		}
		if record != nil {
			result.TeamID = strings.TrimSpace(record.ID)
		}
		if teammate != nil {
			result.TeammateID = strings.TrimSpace(teammate.ID)
		}
	}
	task, err := team.ActiveAgentControlTaskRecordForAssignee(ctx, c.handler.teamStore, result.TeamID, result.TeammateID)
	if err != nil {
		return err
	}
	if task != nil {
		result.CurrentTaskID = strings.TrimSpace(task.ID)
		result.CurrentTaskStatus = strings.TrimSpace(task.Status)
	}
	return nil
}

func normalizeAgentWaitIDs(args toolbroker.WaitAgentArgs) []string {
	seen := make(map[string]struct{})
	ordered := make([]string, 0, 1+len(args.IDs)+len(args.SessionIDs))
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		ordered = append(ordered, value)
	}
	add(args.ID)
	add(args.SessionID)
	for _, value := range args.IDs {
		add(value)
	}
	for _, value := range args.SessionIDs {
		add(value)
	}
	return ordered
}

// publishAgentReclaimEvent mirrors one quota eviction pass onto the runtime
// event bus (plan §P2-8 方案 4). The event is scoped to the parent session so it
// travels the stream the parent already observes; durable persistence into the
// parent session event stream is done by the handler event bridge
// (shouldPersistRuntimeSessionEvent), which keeps this call synchronous and
// side-effect free for callers that own no session event store.
func (c *sessionAgentController) publishAgentReclaimEvent(parentSessionID, rootSessionID, source string, outcome agentcontrol.ReclaimOutcome) {
	if c == nil || c.handler == nil || outcome.Reclaimed() == 0 {
		return
	}
	bus := c.handler.getRuntimeEventBus()
	if bus == nil {
		return
	}
	payload := agentcontrol.ReclaimEventPayload(source, outcome)
	if root := strings.TrimSpace(rootSessionID); root != "" {
		payload["root_session_id"] = root
	}
	bus.Publish(runtimeevents.Event{
		Type:      agentcontrol.EventAgentReclaimed,
		SessionID: strings.TrimSpace(parentSessionID),
		Payload:   payload,
	})
}

func (c *sessionAgentController) enforceSpawnLimits(ctx context.Context, parentSession *chat.Session, parentSessionID string, childDepth int) error {
	limits := c.agentsConfig()
	if limits.MaxDepth > 0 && childDepth > limits.MaxDepth {
		return runtimeerrors.Newf(
			runtimeerrors.ErrAgentSpawnDepthLimit,
			"agent spawn depth limit reached: max_depth=%d requested_depth=%d; next_action=complete_locally_or_use_team_run — continue the work in the current agent, reuse an existing child, or create a Team Run with team_run_create/team_run_start; do not retry the same subagent_spawn",
			limits.MaxDepth, childDepth,
		)
	}
	// P2-8 语义收敛：agents.maxThreads=0 表示“未设置”（回退内置默认 6），
	// 仅 -1 是显式不限；超限文案统一附带 next_action 与 active 子会话摘要。
	maxThreads, unlimited := agentcontrol.ResolveMaxThreads(limits.MaxThreads, runtimecfg.DefaultRuntimeConfig().Agents.MaxThreads)
	if unlimited {
		return nil
	}
	rootSessionID := apiAgentRootSessionID(parentSession, parentSessionID)
	if store := c.handler.getAgentControlAgentStore(); store != nil {
		records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
			RootSessionID: rootSessionID,
		})
		if err != nil {
			return err
		}
		children := agentcontrol.QuotaChildren(records)
		if len(children) < maxThreads {
			return nil
		}
		now := time.Now().UTC()
		observations := c.observeQuotaChildren(ctx, children)
		extras := make([]string, 0, 2)
		if reclaimStore, ok := store.(agentcontrol.AgentReclaimStore); ok && reclaimStore != nil {
			policy := agentcontrol.ReclaimPolicy{
				IdleTimeout: time.Duration(limits.ReclaimIdleMs) * time.Millisecond,
				Now:         now,
			}
			outcome, reclaimErr := agentcontrol.ReclaimAgentQuota(ctx, reclaimStore, rootSessionID, observations, policy)
			if err := ctx.Err(); err != nil {
				return err
			}
			// 与 CLI 闸门一致：拒付文案给人读句（机器计数留在
			// agent.reclaimed payload 与 /debug），否则每次被拦下的 spawn
			// 都会把同一串 `reclaimed=3 reclaimed_rows=3
			// reclaim_reasons=session_terminal` 复读进会话记录。
			if human := outcome.HumanSummary(); human != "" {
				extras = append(extras, human)
			}
			if reclaimErr != nil {
				extras = append(extras, "reclaim_error="+reclaimErr.Error())
			}
			if outcome.Reclaimed() > 0 {
				// P2-8 方案 4：回收动作进入产品事件流（父会话 runtime events），
				// 前端下钻与 /debug 据此解释“子会话为何消失、是谁回收的”。
				c.publishAgentReclaimEvent(parentSessionID, rootSessionID, agentcontrol.ReclaimSourceSpawnGate, outcome)
				records, err = store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
					RootSessionID: rootSessionID,
				})
				if err != nil {
					return err
				}
				if children = agentcontrol.QuotaChildren(records); len(children) < maxThreads {
					return nil
				}
			}
		} else {
			extras = append(extras, "reclaim=unavailable")
		}
		return runtimeerrors.New(runtimeerrors.ErrAgentThreadLimit, agentcontrol.ThreadLimitMessage(
			maxThreads, len(children), agentcontrol.ThreadOccupants(observations, now), extras...,
		))
	}
	count, err := c.countAgentTree(ctx, rootSessionID)
	if err != nil {
		return err
	}
	if count >= maxThreads {
		return runtimeerrors.New(runtimeerrors.ErrAgentThreadLimit, agentcontrol.ThreadLimitMessage(maxThreads, count, nil))
	}
	return nil
}

// observeQuotaChildren projects the durable child rows plus the host-observed
// session/actor liveness into the P2-8 eviction input. Only children whose
// container is provably gone/terminal (default) or idle beyond the opt-in
// timeout become reclaimable — running, waiting-approval and waiting-input
// children are explicitly protected. A container whose execution lease expired
// while its durable state still claims progress is marked stale (the crash
// signature) so the shared policy can release its quota instead of leaving a
// dead child occupying a thread slot forever.
func (c *sessionAgentController) observeQuotaChildren(ctx context.Context, records []agentcontrol.AgentRecord) []agentcontrol.ReclaimObservation {
	observations := make([]agentcontrol.ReclaimObservation, 0, len(records))
	var hub *chat.SessionHub
	if c != nil && c.handler != nil {
		hub = c.handler.getSessionHub()
	}
	for _, record := range records {
		observation := agentcontrol.ReclaimObservation{
			AgentID:           record.AgentID,
			AgentPath:         record.AgentPath,
			SessionID:         record.SessionID,
			Status:            record.Status,
			RegistryUpdatedAt: record.UpdatedAt,
		}
		sessionID := strings.TrimSpace(record.SessionID)
		if sessionID != "" && c != nil && c.handler != nil && c.handler.sessionManager != nil {
			session, err := c.handler.sessionManager.Get(ctx, sessionID)
			switch {
			case err != nil:
				if stderrors.Is(err, chat.ErrSessionNotFound) || strings.Contains(strings.ToLower(err.Error()), "not found") {
					observation.SessionMissing = true
				}
			case session == nil:
				observation.SessionMissing = true
			default:
				if session.State == chat.StateClosed || session.State == chat.StateArchived {
					observation.SessionTerminal = true
				}
				observation.SessionIdleSince = session.UpdatedAt
			}
		}
		actorLive := false
		if hub != nil && sessionID != "" {
			if actor, ok := hub.Get(sessionID); ok && actor != nil {
				// The actor owns the session inside this process and keeps its
				// lease renewed, so the container is never stale in that case.
				actorLive = true
				if state, exists := actor.StateSummary(); exists {
					if state.Busy() || state.PendingTool || state.ActiveJobCount > 0 {
						observation.SessionBusy = true
					}
				}
			}
		}
		if sessionID != "" && !actorLive && !observation.SessionMissing && !observation.SessionTerminal && c != nil && c.handler != nil {
			if store := c.handler.getSessionRuntimeStore(); store != nil {
				if state, err := chat.LoadRuntimeStateForInspection(ctx, store, sessionID); err == nil && state != nil && apiAgentRegistrySessionClaimsProgress(state.Status) {
					if staleLease, leaseErr := apiAgentRegistryHasExpiredLease(ctx, store, sessionID); leaseErr == nil && staleLease {
						observation.SessionStale = true
					}
				}
			}
		}
		observations = append(observations, observation)
	}
	return observations
}

func (c *sessionAgentController) agentsConfig() runtimecfg.AgentsConfig {
	if c == nil || c.handler == nil || c.handler.runtimeConfig == nil {
		return runtimecfg.NormalizeAgentsConfig(runtimecfg.AgentsConfig{})
	}
	// 单一「未设置即默认」解析点（runtimecfg.NormalizeAgentsConfig）：不要在这里重建
	// 「整个结构体全零才回退」的字段清单——新增字段会漏改，而且部分写入的 `agents:`
	// 配置块会绕过那份快照，把未设置字段交给各消费者各自解释。
	return runtimecfg.NormalizeAgentsConfig(c.handler.runtimeConfig.Agents)
}

// waitTimeoutPolicy maps the agents config onto the shared wait-window bounds
// resolver used by every wait path: subagent_wait and subagent_events here, and
// team_wait through brokerWaitTimeoutPolicy below.
func (c *sessionAgentController) waitTimeoutPolicy() agentcontrol.WaitTimeoutPolicy {
	cfg := c.agentsConfig()
	return agentcontrol.WaitTimeoutPolicy{
		DefaultMs: cfg.DefaultWaitTimeoutMs,
		MinMs:     cfg.MinWaitTimeoutMs,
		MaxMs:     cfg.MaxWaitTimeoutMs,
		Mode:      cfg.WaitTimeoutMode,
	}
}

// brokerWaitTimeoutPolicy hands the same mapping to the tool broker, which
// resolves the team_wait window on its own. Both consumers share this one
// mapper so a config change can never move only part of the wait paths
// (P2-11 目标：任何路径的等待时长都落在 [minWaitTimeoutMs, maxWaitTimeoutMs]).
func (h *Handler) brokerWaitTimeoutPolicy() agentcontrol.WaitTimeoutPolicy {
	return (&sessionAgentController{handler: h}).waitTimeoutPolicy()
}

func (c *sessionAgentController) countAgentTree(ctx context.Context, rootSessionID string) (int, error) {
	sessions, err := c.listSessions(ctx, rootSessionID)
	if err != nil {
		return 0, err
	}
	byID := make(map[string]*chat.Session, len(sessions))
	for _, session := range sessions {
		if session != nil && strings.TrimSpace(session.ID) != "" {
			byID[strings.TrimSpace(session.ID)] = session
		}
	}
	count := 0
	for _, session := range sessions {
		if session == nil || !isAPIAgentSession(session) || isClosedAPIAgentSession(session) {
			continue
		}
		if agentcontrol.IsBatchWorkerSession(session) {
			continue
		}
		if rootSessionID == "" || apiAgentRootSessionID(session, "") == rootSessionID || apiAgentHasAncestor(session, rootSessionID, byID) {
			count++
		}
	}
	return count, nil
}

func (c *sessionAgentController) listSessions(ctx context.Context, preferredSessionID string) ([]*chat.Session, error) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, nil
	}
	preferredSessionID = strings.TrimSpace(preferredSessionID)
	if strings.HasPrefix(preferredSessionID, "/") {
		return c.listAllSessions(ctx)
	}
	userID := "agent"
	if preferredSessionID != "" {
		if session, err := c.handler.sessionManager.Get(ctx, preferredSessionID); err == nil && session != nil && strings.TrimSpace(session.UserID) != "" {
			userID = strings.TrimSpace(session.UserID)
		}
	}
	return c.handler.sessionManager.List(ctx, userID)
}

func (c *sessionAgentController) applyTeamTeammateAgentContexts(ctx context.Context, sessions []*chat.Session, fallbackLeadSessionID string) ([]*chat.Session, error) {
	if c == nil || c.handler == nil || c.handler.teamStore == nil || c.handler.sessionManager == nil {
		return sessions, nil
	}
	for _, session := range sessions {
		changed, err := c.applyTeamTeammateAgentContext(ctx, session, fallbackLeadSessionID)
		if err != nil {
			return nil, err
		}
		if changed {
			if err := c.handler.sessionManager.Update(ctx, session); err != nil {
				return nil, err
			}
		}
	}
	return sessions, nil
}

func (c *sessionAgentController) applyTeamTeammateAgentContext(ctx context.Context, session *chat.Session, fallbackLeadSessionID string) (bool, error) {
	if c == nil || c.handler == nil || c.handler.teamStore == nil || session == nil {
		return false, nil
	}
	sessionID := strings.TrimSpace(session.ID)
	if sessionID == "" {
		return false, nil
	}
	teams, err := c.handler.teamStore.ListTeams(ctx, team.TeamFilter{})
	if err != nil {
		return false, err
	}
	for _, record := range teams {
		teamID := strings.TrimSpace(record.ID)
		if teamID == "" {
			continue
		}
		teammates, err := c.handler.teamStore.ListTeammates(ctx, teamID)
		if err != nil {
			return false, err
		}
		for _, mate := range teammates {
			if !strings.EqualFold(strings.TrimSpace(mate.SessionID), sessionID) {
				continue
			}
			leadSessionID := firstNonEmptyString(strings.TrimSpace(record.LeadSessionID), strings.TrimSpace(fallbackLeadSessionID))
			changed := false
			if leadSessionID != "" {
				changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextParentSessionID, leadSessionID) || changed
				changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextRootSessionID, leadSessionID) || changed
			}
			changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextTeamID, teamID) || changed
			changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextTeammateID, mate.ID) || changed
			path := agentcontrol.TeamTeammatePath(teamID, mate.ID, mate.Name, sessionID)
			changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextPath, path) || changed
			changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextDepth, 1) || changed
			if memberKey := strings.TrimSpace(mate.MemberKey); memberKey != "" {
				changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextAgentType, memberKey) || changed
				snapshot, snapshotErr := team.FrozenTeamRoleSnapshot(record, memberKey)
				if snapshotErr != nil {
					return false, snapshotErr
				}
				if snapshot != nil {
					if encoded, encodeErr := json.Marshal(snapshot); encodeErr == nil {
						changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextRoleSnapshot, string(encoded)) || changed
						changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextRolePromptExternal, true) || changed
					}
				} else {
					// Portable file-agent defaults are only a fallback for
					// legacy Teams without an embedded RoleSpec snapshot.
					changed = applyAPITeammateAgentdefSessionDefaults(session, memberKey) || changed
				}
			}
			if err := c.upsertTeamTeammateAgentRecord(ctx, record, mate, session, leadSessionID, path); err != nil {
				return false, err
			}
			return changed, nil
		}
	}
	return false, nil
}

// applyAPITeammateAgentdefSessionDefaults projects portable agentdef
// permission_mode / read_only onto a teammate session when not already set.
// Explicit session values win; task runs still force complete_task via RunMeta.
func applyAPITeammateAgentdefSessionDefaults(session *chat.Session, profile string) bool {
	if session == nil {
		return false
	}
	profile = strings.TrimSpace(profile)
	if !agentdef.IsPortableAgentName(profile) {
		return false
	}
	workspacePath := ""
	if session.Metadata.Context != nil {
		if path := sessionmeta.String(session.Metadata.Context, toolbroker.AgentSessionContextWorktreePath); path != "" {
			workspacePath = path
		} else if path := sessionmeta.String(session.Metadata.Context, sessionmeta.WorkspacePath); path != "" {
			workspacePath = path
		}
	}
	defaults, ok := agentdef.PortableSessionDefaults(profile, agentdef.DiscoverOptions{
		ProjectRoot: strings.TrimSpace(workspacePath),
	})
	if !ok {
		return false
	}
	changed := false
	if defaults.PermissionMode != "" {
		if existing := agentcontrol.ContextString(session, toolbroker.AgentSessionContextPermissionMode); strings.TrimSpace(existing) == "" {
			changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextPermissionMode, defaults.PermissionMode) || changed
		}
	}
	if defaults.HasReadOnly && defaults.ReadOnly {
		if _, ok := sessionmeta.Bool(session.Metadata.Context, toolbroker.AgentSessionContextReadOnly); !ok {
			changed = agentcontrol.SetContextIfChanged(session, toolbroker.AgentSessionContextReadOnly, true) || changed
		}
	}
	return changed
}

func (c *sessionAgentController) upsertTeamTeammateAgentRecord(ctx context.Context, record team.Team, mate team.Teammate, session *chat.Session, leadSessionID, path string) error {
	if c == nil || c.handler == nil || session == nil {
		return nil
	}
	store := c.handler.getAgentControlAgentStore()
	if store == nil {
		return nil
	}
	sessionID := strings.TrimSpace(session.ID)
	teamID := strings.TrimSpace(record.ID)
	rootSessionID := firstNonEmptyString(strings.TrimSpace(leadSessionID), strings.TrimSpace(record.LeadSessionID))
	rootSessionIDIsSynthetic := false
	if rootSessionID == "" {
		rootSessionID = "team:" + teamID
		rootSessionIDIsSynthetic = true
	}
	if rootSessionID == "" {
		return nil
	}
	rootSessionBinding := rootSessionID
	if rootSessionIDIsSynthetic {
		rootSessionBinding = ""
	}
	if _, err := store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID:       apiRootAgentID(rootSessionID),
		RootSessionID: rootSessionID,
		SessionID:     rootSessionBinding,
		AgentPath:     "/root",
		AgentType:     agentcontrol.AgentTypeRoot,
		Status:        agentcontrol.AgentStatusActive,
	}); err != nil {
		return err
	}
	agentID := "team:" + teamID + ":" + firstNonEmptyString(strings.TrimSpace(mate.ID), sessionID)
	_, err := store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID:         agentID,
		RootSessionID:   rootSessionID,
		ParentAgentID:   apiRootAgentID(rootSessionID),
		ParentSessionID: rootSessionID,
		SessionID:       sessionID,
		AgentPath:       path,
		Depth:           1,
		AgentType:       firstNonEmptyString(strings.TrimSpace(mate.MemberKey), agentcontrol.AgentTypeTeamTeammate),
		Nickname:        strings.TrimSpace(mate.Name),
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		TeamID:          teamID,
		TeammateID:      strings.TrimSpace(mate.ID),
		Status:          agentcontrol.AgentStatusActive,
	})
	return err
}

func (c *sessionAgentController) listAllSessions(ctx context.Context) ([]*chat.Session, error) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, nil
	}
	storage := c.handler.sessionManager.GetStorage()
	listAller, ok := storage.(chat.SessionStorageAllLister)
	if !ok {
		return nil, fmt.Errorf("session storage does not support listing all sessions")
	}
	return listAller.ListAll(ctx, sessionAgentAllSessionListLimit, 0)
}

func apiAgentChildDepth(parent *chat.Session) int {
	return agentcontrol.ChildDepth(parent)
}

func apiAgentSessionDepth(session *chat.Session) int {
	return agentcontrol.SessionDepth(session)
}

func apiAgentRootSessionID(session *chat.Session, fallback string) string {
	if session == nil {
		return strings.TrimSpace(fallback)
	}
	return agentcontrol.RootSessionID(session, session.ID, fallback)
}

func apiAgentChildPath(parent *chat.Session, sessionID string) string {
	parentID := ""
	if parent != nil {
		parentID = parent.ID
	}
	return agentcontrol.ChildPath(parent, parentID, sessionID, parent != nil && isAPIAgentSession(parent))
}

func apiAgentSessionPath(session *chat.Session) string {
	sessionID := ""
	if session != nil {
		sessionID = session.ID
	}
	return agentcontrol.SessionPath(session, sessionID, isAPIAgentSession(session))
}

func sanitizeAPIAgentPathSegment(value string) string {
	return agentcontrol.SanitizePathSegment(value)
}

func isAPIAgentSession(session *chat.Session) bool {
	if session == nil {
		return false
	}
	if value, ok := session.GetContext(toolbroker.AgentSessionContextParentSessionID); ok {
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return true
		}
	}
	if value, ok := session.GetContext(toolbroker.AgentSessionContextPath); ok {
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return true
		}
	}
	return false
}

func isClosedAPIAgentSession(session *chat.Session) bool {
	if session == nil {
		return false
	}
	return session.State == chat.StateClosed || session.State == chat.StateArchived
}

func apiAgentHasAncestor(session *chat.Session, ancestorID string, byID map[string]*chat.Session) bool {
	ancestorID = strings.TrimSpace(ancestorID)
	if session == nil || ancestorID == "" {
		return false
	}
	seen := map[string]struct{}{}
	current := session
	for current != nil {
		parentID := ""
		if value, ok := current.GetContext(toolbroker.AgentSessionContextParentSessionID); ok {
			if text, ok := value.(string); ok {
				parentID = strings.TrimSpace(text)
			}
		}
		if parentID == "" {
			return false
		}
		if strings.EqualFold(parentID, ancestorID) {
			return true
		}
		if _, ok := seen[parentID]; ok {
			return false
		}
		seen[parentID] = struct{}{}
		current = byID[parentID]
	}
	return false
}

func isAgentWaitReady(status string) bool {
	switch strings.TrimSpace(status) {
	case string(chat.SessionIdle), string(chat.SessionWaitingApproval), string(chat.SessionWaitingInput), string(chat.SessionStopped), "missing":
		return true
	default:
		return false
	}
}

func isAgentWaitWakeEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case chat.EventSessionEnd,
		chat.EventSessionInterrupted,
		chat.EventAssistantMessage,
		chat.EventApprovalRequested,
		chat.EventQuestionAsked,
		chat.EventMailboxReceived:
		return true
	default:
		return false
	}
}

func apiAgentActorBusy(state *chat.RuntimeState) bool {
	if state == nil {
		return false
	}
	switch state.Status {
	case chat.SessionRunning, chat.SessionRewinding, chat.SessionWaitingApproval, chat.SessionWaitingInput:
		return true
	default:
		return false
	}
}

func agentCompletionStatus(event runtimeevents.Event) string {
	return chat.ChildCompletionStatus(event)
}

func truncateAgentStatusPreview(content string) string {
	content = strings.Join(strings.Fields(strings.TrimSpace(content)), " ")
	if len(content) <= 160 {
		return content
	}
	return content[:157] + "..."
}

// apiAgentEventsUnreadCount probes how many events remain beyond a returned
// read window. Probe failures degrade to 0: has_more still tells the parent to
// advance after_seq, so a missing count never hides the pagination signal.
func apiAgentEventsUnreadCount(ctx context.Context, store chat.EventStore, sessionID string, afterSeq int64) int {
	if store == nil || afterSeq <= 0 {
		return 0
	}
	remaining, err := store.ListEvents(ctx, sessionID, afterSeq, toolbroker.AgentEventsUnreadProbeLimit+1)
	if err != nil {
		return 0
	}
	return toolbroker.CapAgentEventsUnread(len(remaining))
}

func buildAgentEventsResult(sessionID string, events []runtimeevents.Event) *toolbroker.AgentEventsResult {
	return toolbroker.BuildAgentEventsResult(sessionID, events)
}

func isAPIMailboxWaitEvent(event runtimeevents.Event) bool {
	switch strings.TrimSpace(event.Type) {
	case chat.EventMailboxReceived,
		"subagent.completed",
		"team.completed",
		"team.summary":
		return true
	default:
		return false
	}
}

func agentEventSeq(event runtimeevents.Event) int64 {
	if event.Payload == nil {
		return 0
	}
	switch value := event.Payload["seq"].(type) {
	case int64:
		return value
	case int:
		return int64(value)
	case float64:
		return int64(value)
	default:
		return 0
	}
}

func (h *Handler) getSessionHub() *chat.SessionHub {
	if h == nil {
		return nil
	}

	h.sessionRuntimeMu.RLock()
	hub := h.sessionHub
	closed := h.sessionHubClosed
	h.sessionRuntimeMu.RUnlock()
	if closed {
		return nil
	}
	if hub != nil {
		return hub
	}

	h.sessionRuntimeMu.Lock()
	defer h.sessionRuntimeMu.Unlock()
	if h.sessionHubClosed {
		return nil
	}
	if h.sessionHub == nil {
		h.sessionHub = chat.NewBoundedSessionHub(func(sessionID string) (*chat.SessionActor, error) {
			return h.buildSessionActor(sessionID)
		})
	}
	return h.sessionHub
}

// CloseSessionHub stops every actor owned by the handler and prevents a later
// lazy getSessionHub call from recreating the hub during shutdown. Host
// shutdown must call this after the HTTP server stops accepting requests and
// before event persistence/stores are closed, so actors cannot publish into a
// closed pipeline.
func (h *Handler) CloseSessionHub() {
	if h == nil {
		return
	}
	// Stop every supervision producer before the dispatcher/store/hub teardown.
	// The dispatcher is the only component allowed to enter parent actor
	// admission; producers must no longer enqueue after it is stopped.
	h.CloseSupervisionRuntime()
	// Team supervisor loops can still dispatch child runs while the HTTP host is
	// shutting down. Stop them before the session hub so no new actor is started
	// through a team tick after the hub is closed.
	h.teamStoreMu.Lock()
	teamLifecycle := h.teamLifecycle
	h.teamStoreMu.Unlock()
	if teamLifecycle != nil {
		teamLifecycle.StopAllLoops()
	}
	h.sessionRuntimeMu.Lock()
	hub := h.sessionHub
	h.sessionHub = nil
	h.sessionHubClosed = true
	h.sessionRuntimeMu.Unlock()
	if hub != nil {
		hub.StopAll()
	}
}

func (h *Handler) buildSessionActor(sessionID string) (*chat.SessionActor, error) {
	if h == nil {
		return nil, fmt.Errorf("handler is nil")
	}
	if h.sessionManager == nil {
		return nil, fmt.Errorf("session manager not configured")
	}
	// E3.1b-2b-iii：工厂主体已移入 runtimehost（见 actor_factory.go）；
	// Handler 只做依赖装配与转发。
	return runtimehost.BuildSessionActor(sessionID, h.SessionDeps(sessionID))
}

// apiAgentDepthCeiling resolves the effective child-depth ceiling for the config
// that governs this session. 直接读 `Agents.MaxDepth` 会把「部分写入的 agents 块」
// （例如只设了 maxThreads）里的 0 当成「无上限」，静默抬掉默认深度上限；归一化后
// 0 只有一个含义——未设置 → 默认上限（见 runtimecfg.NormalizeAgentsConfig）。
func apiAgentDepthCeiling(cfg *runtimecfg.RuntimeConfig) int {
	return runtimehost.AgentDepthCeiling(cfg)
}

func applyAPIAgentChildDepthPolicy(apiAgent *agent.Agent, depth, maxDepth int) {
	runtimehost.ApplyChildDepthPolicy(apiAgent, depth, maxDepth)
}

// applyAPIChildAgentdefToolPolicy overlays agentdef allow/deny/read-only/sandbox
// onto an API session actor when agent_type resolves to a portable definition.
// Mirrors applyLocalChildAgentdefToolPolicy for subagent_spawn / teammate parity.
// profileRoot is the profile configuration source directory; projectRoot is the
// session workspace. Both discovery scopes must match the CLI host.
func applyAPIChildAgentdefToolPolicy(apiAgent *agent.Agent, agentType, workspaceRoot, profileRoot string) {
	agentType = strings.TrimSpace(agentType)
	if !agentdef.IsPortableAgentName(agentType) {
		return
	}
	binding, err := agentdef.ResolvePortableBinding(agentType, agentdef.DiscoverOptions{
		ProjectRoot: strings.TrimSpace(workspaceRoot),
		ProfileRoot: strings.TrimSpace(profileRoot),
	})
	if err != nil || binding == nil {
		return
	}
	warnings, sandboxErr := runtimehost.ApplyChildAgentdefToolPolicy(apiAgent, binding, agentType, workspaceRoot, "")
	runtimehost.ApplyChildAgentdefSkillPolicy(apiAgent, binding)
	if sandboxErr != nil {
		logger.Warnf("api child agentdef sandbox materialize failed for %s: %v", agentType, sandboxErr)
	}
	for _, warning := range warnings {
		logger.Warnf("api child agentdef sandbox: %s", warning)
	}
}

func buildSessionLoopConfig(selectedConfig *runtimecfg.RuntimeConfig, requestedReasoningEffort ...string) *agent.LoopReActConfig {
	requested := ""
	if len(requestedReasoningEffort) > 0 {
		requested = requestedReasoningEffort[0]
	}
	return runtimehost.BuildLoopReActConfig(runtimehost.LoopConfigSpec{
		RuntimeConfig:            selectedConfig,
		RequestedReasoningEffort: requested,
	})
}

// resolveMainAgentRoutingForSession 按 §4.3 的读取顺序解析主 Agent 路由：
// 会话覆盖（§3.4 键）→ 工作区偏好（按会话绑定 workspace 路径）→ 配置快照，
// 五层合并与阶梯回退由 agentconfig.ResolveMainAgentRouting 统一完成（§4.1）。
//
// 快路径保证：零覆盖时返回的指针与 h.mainAgentRoutingConfig() 完全一致（M8），
// 既有指针同一断言与 gate 测试无需改动。覆盖层读取失败（非法 JSON / 偏好文件
// 解析失败）按「忽略该层」处理：解析恒非 nil，不因覆盖损坏而失败（B5）。
func (h *Handler) resolveMainAgentRoutingForSession(sessionOverrideRaw, workspacePath string) *agentconfig.AICLIMainAgentRoutingConfig {
	cfg := h.aicliConfigSnapshot()
	if cfg == nil {
		return nil
	}
	var override *agentconfig.AICLISessionRoutingOverride
	if decoded, err := agentconfig.DecodeSessionRoutingOverride(sessionOverrideRaw); err == nil {
		override = decoded
	}
	var workspacePrefs *agentconfig.AICLIWorkspaceRoutingPreferences
	if prefs, err := agentconfig.LoadWorkspaceRoutingPreferencesForPath(workspacePath); err == nil && prefs != nil {
		workspacePrefs = prefs
	}
	res := agentconfig.ResolveMainAgentRouting(cfg, override, workspacePrefs, nil)
	if res.Effective == nil || !res.Effective.Enabled {
		return nil
	}
	return res.Effective
}

// applyAPISessionMainAgentRouting 把主 Agent 动态路由接到**主会话**的 loop 配置上
// （方案 §6.1 宿主接线）。
//
// baseSession 为 false 时不接：子会话走 aicli.subagents.routing（scheduler 侧），
// 主 Agent 的开关不得改变子 Agent 行为（§6.3 配置隔离）。enabled=false 时同样不接，
// 保证关闭态是零行为变化。
func applyAPISessionMainAgentRouting(config *agent.LoopReActConfig, routing *agentconfig.AICLIMainAgentRoutingConfig, baseSession bool) {
	if config == nil || !baseSession || routing == nil || !routing.Enabled {
		return
	}
	config.MainAgentRouting = routing
}

// applyAPISessionCompletionRequirement sets loop completion from explicit session
// context, then profile agent id / child agent_type agentdef lookup.
func applyAPISessionCompletionRequirement(config *agent.LoopReActConfig, profileState *profileRuntimeState, agentType, explicitRequirement, workspacePath string) {
	if config == nil {
		return
	}
	requirement := strings.TrimSpace(explicitRequirement)
	profileRoot := ""
	profileAgent := ""
	if profileState != nil && profileState.Resolved != nil {
		profileRoot = strings.TrimSpace(profileState.Resolved.ProfileRoot)
		profileAgent = strings.TrimSpace(profileState.Resolved.AgentID)
	}
	if requirement == "" && profileAgent != "" {
		requirement = resolveAPIAgentdefCompletionRequirement(profileAgent, profileRoot, workspacePath)
	}
	if requirement == "" && strings.TrimSpace(agentType) != "" {
		requirement = resolveAPIAgentdefCompletionRequirement(agentType, profileRoot, workspacePath)
	}
	config.CompletionRequirement = agent.NormalizeCompletionRequirement(requirement)
}

// applyAPISessionToolObservation 接线知识层工具观察链：
//   - Phase 1 shadow 拦截（ADR-0003 §4.4）：grep/view 的最终结果旁路给
//     ShadowObserver（只读索引 + 旁路落库）；
//   - Phase 2 W2 探索记忆采集：同一份观察交给 ExplorationRecorder 写入
//     exploration_*（异步、有界、失败不冒泡）。
//
// W6：source 是宿主判定的观察来源（主会话 / 可写子代理 / 只读子代理 /
// 只读会话），taskID 是任务作用域（可空）。只读来源的观察不写 exploration
// memory；shadow 归因面不受门禁影响（它是观测/度量，不是探索记忆）。
//
// 宿主经 SetKnowledgeShadow / SetKnowledgeRecorder 注入；两者都未注入时 hook
// 保持 nil，agent loop 行为与无知识层逐字节一致。
func applyAPISessionToolObservation(config *agent.LoopReActConfig, h *Handler, sessionID string, source knowledge.ObservationSource, taskID string) {
	if config == nil || h == nil {
		return
	}
	observer := h.knowledgeShadow
	recorder := h.knowledgeRecorder
	if observer == nil && recorder == nil {
		return
	}
	config.OnToolObserved = func(ctx context.Context, sid string, call runtimetypes.ToolCall, output string, toolErr string) {
		if strings.TrimSpace(sid) == "" {
			sid = sessionID
		}
		observed := knowledge.ObservedCall{
			SessionID: sid,
			TaskID:    taskID,
			Tool:      call.Name,
			Args:      call.Args,
			Output:    output,
			Err:       toolErr,
			Source:    source,
		}
		if observer != nil {
			if _, err := observer.Observe(ctx, observed); err != nil {
				logger.Debugf("knowledge: shadow observe %s failed: %v", call.Name, err)
			}
		}
		// nil-safe：recorder 为 nil（off / reader / 未接线）时零写入。
		recorder.Record(ctx, observed)
	}
}

func resolveAPIAgentdefCompletionRequirement(agentName, profileRoot, projectRoot string) string {
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		return ""
	}
	def, err := agentdef.Resolve(agentName, agentdef.DiscoverOptions{
		ProjectRoot: strings.TrimSpace(projectRoot),
		ProfileRoot: strings.TrimSpace(profileRoot),
	})
	if err != nil || def == nil {
		return ""
	}
	return string(def.CompletionRequirement)
}

func (h *Handler) getSessionRuntimeStore() chat.RuntimeStateStore {
	if h == nil {
		return nil
	}

	h.sessionRuntimeMu.RLock()
	store := h.sessionRuntimeStore
	h.sessionRuntimeMu.RUnlock()
	if store != nil {
		return store
	}

	_, _ = h.refreshSessionRuntimeStore(h.runtimeConfig, h.runtimeConfigFile)
	h.sessionRuntimeMu.RLock()
	store = h.sessionRuntimeStore
	h.sessionRuntimeMu.RUnlock()
	if store != nil {
		return store
	}

	h.sessionRuntimeMu.Lock()
	defer h.sessionRuntimeMu.Unlock()
	if h.sessionRuntimeStore == nil {
		memoryStore := chat.NewInMemoryRuntimeStore(2048)
		h.sessionRuntimeStore = memoryStore
		if h.sessionEventStore == nil {
			h.sessionEventStore = memoryStore
		}
		if h.sessionLeaseStore == nil {
			h.sessionLeaseStore = memoryStore
		}
	}
	return h.sessionRuntimeStore
}

// getSessionLeaseStore returns the independent cross-process lease domain.
// Hosts that have not configured a lease store fall back to a lease-capable
// runtime store, preserving embedded/test behavior.
func (h *Handler) getSessionLeaseStore() chat.SessionLeaseStore {
	if h == nil {
		return nil
	}
	h.sessionRuntimeMu.RLock()
	leaseStore := h.sessionLeaseStore
	h.sessionRuntimeMu.RUnlock()
	if leaseStore != nil {
		return leaseStore
	}
	// Lazy runtime initialization may have installed an independent lease
	// store. Use the same authority on the first call as on subsequent calls.
	h.getSessionRuntimeStore()
	h.sessionRuntimeMu.RLock()
	defer h.sessionRuntimeMu.RUnlock()
	if h.sessionLeaseStore != nil {
		return h.sessionLeaseStore
	}
	leases, _ := h.sessionRuntimeStore.(chat.SessionLeaseStore)
	return leases
}

// CloseSessionLeaseStore closes the independent lease SQLite handle. Callers
// must already have stopped all actors; the runtime/event stores are closed
// separately and are not touched here.
func (h *Handler) CloseSessionLeaseStore() error {
	if h == nil {
		return nil
	}
	h.sessionRuntimeMu.Lock()
	leaseStore := h.sessionLeaseStore
	h.sessionLeaseStore = nil
	h.sessionLeaseStoreKey = ""
	runtimeStore := h.sessionRuntimeStore
	eventStore := h.sessionEventStore
	h.sessionRuntimeMu.Unlock()
	if leaseStore == nil || sameSessionLeaseStore(leaseStore, runtimeStore) || sameSessionLeaseStore(leaseStore, eventStore) {
		return nil
	}
	if closer, ok := leaseStore.(interface{ Close() error }); ok {
		return closer.Close()
	}
	return nil
}

// peekSessionEventStore reads already-configured evidence without provisioning
// stores or starting runtime services on an observation path.
func (h *Handler) peekSessionEventStore() chat.EventStore {
	if h == nil {
		return nil
	}
	h.sessionRuntimeMu.RLock()
	defer h.sessionRuntimeMu.RUnlock()
	if h.sessionEventStore != nil {
		return h.sessionEventStore
	}
	store, _ := h.sessionRuntimeStore.(chat.EventStore)
	return store
}

func (h *Handler) getSessionEventStore() chat.EventStore {
	if h == nil {
		return nil
	}

	h.sessionRuntimeMu.RLock()
	store := h.sessionEventStore
	h.sessionRuntimeMu.RUnlock()
	if store != nil {
		return store
	}

	_ = h.getSessionRuntimeStore()
	h.sessionRuntimeMu.RLock()
	store = h.sessionEventStore
	h.sessionRuntimeMu.RUnlock()
	if store != nil {
		return store
	}

	h.sessionRuntimeMu.Lock()
	defer h.sessionRuntimeMu.Unlock()
	if h.sessionEventStore == nil {
		if runtimeStore, ok := h.sessionRuntimeStore.(chat.EventStore); ok && runtimeStore != nil {
			h.sessionEventStore = runtimeStore
		} else {
			memoryStore := chat.NewInMemoryRuntimeStore(2048)
			h.sessionEventStore = memoryStore
			if h.sessionRuntimeStore == nil {
				h.sessionRuntimeStore = memoryStore
			}
		}
	}
	return h.sessionEventStore
}

func (h *Handler) getSessionToolReceiptStore() chat.ToolReceiptStore {
	if h == nil {
		return nil
	}
	store := h.getSessionRuntimeStore()
	if store == nil {
		return nil
	}
	receiptStore, _ := store.(chat.ToolReceiptStore)
	return receiptStore
}
