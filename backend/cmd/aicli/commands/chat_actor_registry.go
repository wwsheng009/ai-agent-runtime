package commands

import (
	"context"
	stderrors "errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentstatus"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/isolation/worktree"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelrouting"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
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

type localActorRegistry struct {
	Host *localChatRuntimeHost
	// reclaimReportMu guards reclaimReportKeys: one eviction pass must be
	// advertised to the event stream exactly once, even when several callers
	// (spawn gate, projection sweep, periodic reconcile) observe the same pass.
	reclaimReportMu   sync.Mutex
	reclaimReportKeys map[string]time.Time
	// materializeMu serializes projection refreshes: a pass scans every session,
	// so the spawn gate, list reads and the periodic reconcile must not overlap
	// (see materializeLocalAgentRegistry).
	materializeMu sync.Mutex
	// localWaitBudget bounds consecutive no-progress active wait segments per
	// parent turn (design §16.2/§16.3): once spent, the host refuses to open a
	// new wait window and returns next_action=suspend. The zero value is a
	// ready-to-use in-memory budget, so registries built directly in tests keep
	// working.
	localWaitBudget agentcontrol.WaitBudget
}

type localResumeLineageSessionStore struct {
	runtimechat.SessionStorage
}

func (s localResumeLineageSessionStore) Get(ctx context.Context, sessionID string) (*runtimechat.Session, error) {
	return s.Load(ctx, sessionID)
}

func newLocalActorRegistry(host *localChatRuntimeHost) *localActorRegistry {
	return &localActorRegistry{Host: host}
}

func (r *localActorRegistry) SubmitPrompt(ctx context.Context, sessionID, prompt string, runMeta *team.RunMeta) (*team.SessionResult, error) {
	return r.submitPrompt(ctx, sessionID, prompt, runMeta, nil)
}

// SubmitPromptWithRoute 是 SubmitPrompt 的回合级路由覆盖变体（D6 连接器级
// 模型路由，docs/bots/09 §7.4.2）：routeOverride 非空时仅本回合生效（与
// team 任务路由同一 RunRouteOverride 通道），nil 与 SubmitPrompt 等价。
func (r *localActorRegistry) SubmitPromptWithRoute(ctx context.Context, sessionID, prompt string, runMeta *team.RunMeta, routeOverride *runtimechat.RunRouteOverride) (*team.SessionResult, error) {
	return r.submitPrompt(ctx, sessionID, prompt, runMeta, routeOverride)
}

func (r *localActorRegistry) submitPrompt(ctx context.Context, sessionID, prompt string, runMeta *team.RunMeta, routeOverride *runtimechat.RunRouteOverride) (*team.SessionResult, error) {
	if r == nil || r.Host == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	if r.Host.Supervision != nil {
		var injectErr error
		prompt, injectErr = injectLocalSupervisionPreflight(ctx, r.Host, sessionID, prompt, runMeta)
		if injectErr != nil {
			return nil, injectErr
		}
	}
	if r.Host.SessionHub == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	if err := r.ensureSession(ctx, sessionID); err != nil {
		return nil, err
	}
	// P2（docs/plan/aicli-chat-submit-run-epoch-wedge-hardening.md §6.7）：
	// 从取 actor 到本回合返回持有会话级提交认领——运行期刷新遇到认领会登记
	// 延迟重建而不是驱逐，否则刚 GetOrCreate 的 actor 可能在 SubmitPrompt 前被
	// Stop（内部唤醒/子代理提交会拿到显式失败，但同样不该被刷新打断）。
	sessionID = strings.TrimSpace(sessionID)
	releaseSubmitClaim := r.Host.beginActorSubmitClaim(sessionID)
	defer releaseSubmitClaim()
	actor, err := r.Host.SessionHub.GetOrCreate(sessionID)
	if err != nil {
		return nil, err
	}
	var result *agent.Result
	if routeOverride != nil {
		result, err = actor.SubmitPrompt(ctx, prompt, runMeta, runtimechat.SubmitPromptOption{RouteOverride: routeOverride})
	} else {
		result, err = actor.SubmitPrompt(ctx, prompt, runMeta)
	}
	if result == nil && err == nil {
		return nil, fmt.Errorf("session result is nil")
	}
	if result == nil {
		return nil, err
	}
	sessionResult := &team.SessionResult{
		Success:      result.Success,
		Output:       result.Output,
		Error:        result.Error,
		TraceID:      result.TraceID,
		Steps:        result.Steps,
		ToolCalls:    result.ToolCalls,
		Usage:        result.Usage.Clone(),
		Duration:     result.Duration.GetDuration(),
		Observations: team.SessionObservationsFromRuntime(result.Observations),
	}
	if err != nil {
		return sessionResult, err
	}
	return sessionResult, nil
}

// submitPromptWithReceipt is the supervision variant of submitPrompt: it runs
// the normal preflight and actor-claim path, invokes afterAccepted only after
// the user prompt is persisted, then returns the eventual model result channel.
// A non-nil result channel is the durable acceptance receipt; an error alongside
// it is necessarily post-acceptance and must never retry the prompt.
func (r *localActorRegistry) submitPromptWithReceipt(ctx, runCtx context.Context, sessionID, prompt string, runMeta *team.RunMeta, afterAccepted func() error) (<-chan runtimechat.SubmitResult, error) {
	if r == nil || r.Host == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if r.Host.Supervision != nil {
		var injectErr error
		prompt, injectErr = injectLocalSupervisionPreflight(ctx, r.Host, sessionID, prompt, runMeta)
		if injectErr != nil {
			return nil, injectErr
		}
	}
	if r.Host.SessionHub == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	if err := r.ensureSession(ctx, sessionID); err != nil {
		return nil, err
	}
	sessionID = strings.TrimSpace(sessionID)
	releaseSubmitClaim := r.Host.beginActorSubmitClaim(sessionID)
	defer releaseSubmitClaim()
	actor, err := r.Host.SessionHub.GetOrCreate(sessionID)
	if err != nil {
		return nil, err
	}
	resultCh, err := actor.SubmitBackgroundPromptWithReceipt(ctx, runCtx, prompt, runMeta, runtimechat.SubmitPromptOption{})
	if err != nil {
		return nil, err
	}
	if afterAccepted != nil {
		if err := afterAccepted(); err != nil {
			return resultCh, supervision.NewAcceptedDeliveryError(err, true)
		}
	}
	return resultCh, nil
}

func (r *localActorRegistry) TriggerTask(ctx context.Context, request team.TaskTriggerRequest) (*team.SessionResult, error) {
	store := team.Store(nil)
	if r != nil && r.Host != nil {
		store = r.Host.TeamStore
	}
	_, _ = team.AppendTaskDispatchRequested(ctx, store, request)
	_ = r.deliverAgentMailboxEvent(ctx, request.SessionID, team.BuildTaskAssignmentMailboxMessage(request))
	_, _ = team.AppendTaskDispatchStarted(ctx, store, request)
	runCtx := team.DetachedTaskExecutionContext(ctx)
	result, err := r.submitPrompt(runCtx, request.SessionID, request.Prompt, request.RunMeta, localChatRunRouteOverrideFromTeamRoute(request.Route))
	_, _ = team.AppendTaskDispatchCompleted(runCtx, store, request, result, err)
	return result, err
}

func localChatRunRouteOverrideFromTeamRoute(route *team.TaskExecutionRoute) *runtimechat.RunRouteOverride {
	if route == nil {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(route.Source), modelrouting.SourceDisabled) {
		return nil
	}
	override := &runtimechat.RunRouteOverride{
		Provider:        strings.TrimSpace(route.Provider),
		Model:           strings.TrimSpace(route.Model),
		ReasoningEffort: strings.TrimSpace(route.ReasoningEffort),
	}
	if override.Provider == "" && override.Model == "" && override.ReasoningEffort == "" {
		return nil
	}
	return override
}

func (r *localActorRegistry) DispatchTeamMailboxMessage(ctx context.Context, message team.MailMessage) error {
	if r == nil || r.Host == nil || r.Host.TeamStore == nil {
		return nil
	}
	targets, err := r.resolveMailboxSessionTargets(ctx, message)
	if err != nil {
		return err
	}
	for _, sessionID := range targets {
		if err := r.ensureSession(ctx, sessionID); err != nil {
			return err
		}
		if err := r.deliverAgentMailboxEvent(ctx, sessionID, message); err != nil {
			return err
		}
	}
	return nil
}

func (r *localActorRegistry) SyncTeamTeammateAgent(ctx context.Context, previous *team.Teammate, mate team.Teammate) error {
	if r == nil || r.Host == nil || r.Host.TeamStore == nil {
		return nil
	}
	if err := r.closeStaleTeamTeammateAgentRecord(ctx, previous, mate); err != nil {
		return err
	}
	teamID := strings.TrimSpace(mate.TeamID)
	sessionID := strings.TrimSpace(mate.SessionID)
	if teamID == "" || sessionID == "" {
		return nil
	}
	record, err := r.Host.TeamStore.GetTeam(ctx, teamID)
	if err != nil || record == nil {
		return err
	}
	return r.upsertTeamTeammateAgentRecordByProjection(ctx, mate)
}

func (r *localActorRegistry) closeStaleTeamTeammateAgentRecord(ctx context.Context, previous *team.Teammate, mate team.Teammate) error {
	store := r.localAgentRegistryStore()
	if store == nil || r == nil || r.Host == nil || r.Host.TeamStore == nil || previous == nil {
		return nil
	}
	previousRecord, ok, err := r.teamTeammateAgentRecordProjection(ctx, *previous)
	if err != nil || !ok {
		return err
	}
	currentRecord, currentOK, err := r.teamTeammateAgentRecordProjection(ctx, mate)
	if err != nil {
		return err
	}
	if currentOK && strings.EqualFold(previousRecord.RootSessionID, currentRecord.RootSessionID) && strings.EqualFold(previousRecord.AgentPath, currentRecord.AgentPath) {
		return nil
	}
	_, err = store.CloseAgentControlAgentSubtree(ctx, previousRecord.RootSessionID, previousRecord.AgentPath, time.Now().UTC())
	return err
}

func (r *localActorRegistry) upsertTeamTeammateAgentRecordByProjection(ctx context.Context, mate team.Teammate) error {
	store := r.localAgentRegistryStore()
	if store == nil {
		return nil
	}
	teammate, ok, err := r.teamTeammateAgentRecordProjection(ctx, mate)
	if err != nil || !ok {
		return err
	}
	root := agentcontrol.AgentRecord{
		AgentID:       localRootAgentID(teammate.RootSessionID),
		RootSessionID: teammate.RootSessionID,
		SessionID:     localRootSessionBinding(teammate),
		AgentPath:     "/root",
		AgentType:     agentcontrol.AgentTypeRoot,
		Status:        agentcontrol.AgentStatusActive,
	}
	if _, err := store.UpsertAgentControlAgent(ctx, root); err != nil {
		return err
	}
	if existing, exists, err := r.existingLocalAgentRecord(ctx, store, teammate); err != nil {
		return err
	} else if exists && existing.Closed() {
		return nil
	}
	_, err = store.UpsertAgentControlAgent(ctx, teammate)
	return err
}

func (r *localActorRegistry) teamTeammateAgentRecordProjection(ctx context.Context, mate team.Teammate) (agentcontrol.AgentRecord, bool, error) {
	if r == nil || r.Host == nil || r.Host.TeamStore == nil {
		return agentcontrol.AgentRecord{}, false, nil
	}
	teamID := strings.TrimSpace(mate.TeamID)
	sessionID := strings.TrimSpace(mate.SessionID)
	if teamID == "" || sessionID == "" {
		return agentcontrol.AgentRecord{}, false, nil
	}
	record, err := r.Host.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return agentcontrol.AgentRecord{}, false, err
	}
	if record == nil {
		return agentcontrol.AgentRecord{}, false, nil
	}
	rootSessionID := firstNonEmptyChatValue(strings.TrimSpace(record.LeadSessionID), strings.TrimSpace(r.Host.baseRuntimeSessionID()))
	if rootSessionID == "" {
		rootSessionID = "team:" + teamID
	}
	if rootSessionID == "" {
		return agentcontrol.AgentRecord{}, false, nil
	}
	return agentcontrol.AgentRecord{
		AgentID:         "team:" + teamID + ":" + firstNonEmptyChatValue(strings.TrimSpace(mate.ID), sessionID),
		RootSessionID:   rootSessionID,
		ParentAgentID:   localRootAgentID(rootSessionID),
		ParentSessionID: rootSessionID,
		SessionID:       sessionID,
		AgentPath:       agentcontrol.TeamTeammatePath(teamID, mate.ID, mate.Name, sessionID),
		Depth:           1,
		AgentType:       firstNonEmptyChatValue(strings.TrimSpace(mate.Profile), agentcontrol.AgentTypeTeamTeammate),
		Nickname:        strings.TrimSpace(mate.Name),
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		TeamID:          teamID,
		TeammateID:      strings.TrimSpace(mate.ID),
		Status:          agentcontrol.AgentStatusActive,
		CreatedAt:       mate.CreatedAt,
		UpdatedAt:       mate.UpdatedAt,
	}, true, nil
}

func localRootSessionBinding(record agentcontrol.AgentRecord) string {
	rootSessionID := strings.TrimSpace(record.RootSessionID)
	if rootSessionID == "" || strings.EqualFold(rootSessionID, "team:"+strings.TrimSpace(record.TeamID)) {
		return ""
	}
	return rootSessionID
}

type localAgentForkMode int

const (
	localAgentForkNone localAgentForkMode = iota
	localAgentForkAll
	localAgentForkLastN
)

func resolveLocalAgentForkMode(args toolbroker.SpawnAgentArgs) (localAgentForkMode, int, error) {
	forkTurns := strings.ToLower(strings.TrimSpace(args.ForkTurns))
	if forkTurns != "" {
		switch forkTurns {
		case "none":
			return localAgentForkNone, 0, nil
		case "all":
			return localAgentForkAll, 0, nil
		default:
			n, err := strconv.Atoi(forkTurns)
			if err != nil || n <= 0 {
				return localAgentForkNone, 0, fmt.Errorf("fork_turns must be none, all, or a positive integer")
			}
			return localAgentForkLastN, n, nil
		}
	}
	if args.ForkContext != nil && *args.ForkContext {
		return localAgentForkAll, 0, nil
	}
	return localAgentForkNone, 0, nil
}

func (r *localActorRegistry) resolveSpawnAgentRoute(parentSession *runtimechat.Session, sessionID string, args toolbroker.SpawnAgentArgs) (toolbroker.SpawnAgentArgs, error) {
	if !args.RequestedRouteCaptured {
		args.RequestedProvider = strings.TrimSpace(args.Provider)
		args.RequestedModel = strings.TrimSpace(args.Model)
		args.RequestedReasoningEffort = firstNonEmptyChatValue(strings.TrimSpace(args.ReasoningEffort), strings.TrimSpace(args.ThinkingEffort))
		args.RequestedPermissionMode = strings.TrimSpace(args.PermissionMode)
		args.RequestedRouteCaptured = true
	}
	// The parent session's own mode is the session-level policy for its
	// children; the broker only sees the current run meta, which follow-up and
	// resumed runs may not carry. A --yolo parent must not silently spawn
	// approval-asking children, and a plan parent must not delegate writes.
	args = toolbroker.ResolveSpawnAgentPermissionPolicy(args, toolbroker.ParentSessionPermissionMode(parentSession))
	args.EffectivePermissionMode = strings.TrimSpace(args.PermissionMode)
	parent := r.spawnAgentParentDefaults(parentSession)
	routingConfig := localChatSubagentRoutingConfig(nil)
	if r != nil && r.Host != nil {
		routingConfig = localChatSubagentRoutingConfig(r.Host.BaseSession)
	}
	task := modelrouting.TaskHint{
		ID:                  strings.TrimSpace(sessionID),
		Role:                strings.TrimSpace(args.AgentType),
		Goal:                strings.TrimSpace(args.Message),
		Difficulty:          strings.TrimSpace(args.Difficulty),
		DifficultyRationale: strings.TrimSpace(args.DifficultyRationale),
		Provider:            strings.TrimSpace(args.Provider),
		Model:               strings.TrimSpace(args.Model),
		ReasoningEffort:     firstNonEmptyChatValue(strings.TrimSpace(args.ReasoningEffort), strings.TrimSpace(args.ThinkingEffort)),
		ReadOnly:            false,
		Warnings:            append([]string(nil), args.RouteWarnings...),
	}
	var catalog modelrouting.ProviderCatalog
	if r != nil && r.Host != nil && r.Host.Bootstrap != nil {
		catalog = modelrouting.NewRuntimeCatalog(r.Host.Bootstrap.LLMRuntime())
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
		// Drop the explicit child override only: without routing there is no
		// per-child route to store, and the inherited parent effort is applied
		// later by the child actor's loop-config fallback (buildSessionActor
		// builds from the base ChatSession). Persisting decision.ReasoningEffort
		// here would pin the inherited value as a child override, contradicting
		// the legacy model-only-override contract pinned by
		// TestLocalActorRegistrySpawnKeepsLegacyModelOverrideWhenRoutingDisabled.
		args.ReasoningEffort = ""
		args.ThinkingEffort = ""
		args.Difficulty = strings.TrimSpace(decision.Difficulty)
		args.DifficultySource = strings.TrimSpace(decision.DifficultySource)
		args.DifficultyRationale = strings.TrimSpace(decision.DifficultyRationale)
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
	args.RouteSource = strings.TrimSpace(decision.Source)
	args.RouteWarnings = append([]string(nil), decision.Warnings...)
	args.FallbackUsed = decision.FallbackUsed
	args.FallbackReason = strings.TrimSpace(decision.FallbackReason)
	return args, nil
}

func (r *localActorRegistry) spawnAgentParentDefaults(parentSession *runtimechat.Session) modelrouting.ParentDefaults {
	if r == nil {
		return localChatRouteParentDefaults(nil, parentSession)
	}
	return localChatRouteParentDefaults(r.Host, parentSession)
}

func localChatRouteParentDefaults(host *localChatRuntimeHost, parentSession *runtimechat.Session) modelrouting.ParentDefaults {
	parent := modelrouting.ParentDefaults{}
	if host != nil && host.BaseSession != nil {
		base := host.BaseSession
		parent.Provider = strings.TrimSpace(base.ProviderName)
		parent.Model = strings.TrimSpace(base.Model)
		parent.ReasoningEffort = strings.TrimSpace(base.ReasoningEffort)
		// Parent default request budget uses the capped model default, not
		// the full provider max_tokens_limit ceiling.
		protocol := base.Provider.GetProtocol()
		model := strings.TrimSpace(base.Model)
		providerLimit := base.Provider.GetMaxTokensLimit()
		capability, hasCapability := agentconfig.ModelCapabilitySpec{}, false
		if model != "" && len(base.Provider.ModelCapabilities) > 0 {
			if cap, ok := base.Provider.ModelCapabilities[model]; ok {
				capability, hasCapability = cap, true
			} else if cap, ok := base.Provider.ModelCapabilities["*"]; ok {
				capability, hasCapability = cap, true
			}
		}
		resolved := runtimellm.ResolveRequestMaxTokens(protocol, model, 0, capability, hasCapability, providerLimit)
		if resolved.Default > 0 {
			parent.MaxTokens = resolved.Default
		}
		parent.Timeout = base.Provider.Timeout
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
	if host != nil && host.Bootstrap != nil && host.Bootstrap.LLMRuntime() != nil {
		runtime := host.Bootstrap.LLMRuntime()
		if strings.TrimSpace(parent.Provider) == "" {
			parent.Provider = strings.TrimSpace(runtime.DefaultProvider())
		}
		if strings.TrimSpace(parent.Model) == "" {
			parent.Model = strings.TrimSpace(runtime.DefaultModel())
		}
	}
	return parent
}

type localTeamTaskRouteResolver struct {
	Host *localChatRuntimeHost
}

type localTeamTaskRouteAuditSink struct {
	Host *localChatRuntimeHost
}

func newLocalTeamTaskRouteResolver(host *localChatRuntimeHost) *localTeamTaskRouteResolver {
	return &localTeamTaskRouteResolver{Host: host}
}

func localChatTeamExpertConcurrencyLimit(session *ChatSession) int {
	routingConfig := localChatTeamRoutingConfig(session)
	if !modelrouting.RoutingEnabled(routingConfig) || routingConfig.MaxExpertConcurrency <= 0 {
		return 0
	}
	return routingConfig.MaxExpertConcurrency
}

func newLocalTeamTaskRouteAuditSink(host *localChatRuntimeHost) team.TaskRouteAuditSink {
	if host == nil || host.TeamStore == nil {
		return nil
	}
	return &localTeamTaskRouteAuditSink{Host: host}
}

func (r *localTeamTaskRouteResolver) ResolveTaskRoute(ctx context.Context, request team.TaskRouteRequest) (*team.TaskRouteResolution, error) {
	routingConfig := localChatTeamRoutingConfig(nil)
	if r != nil && r.Host != nil {
		routingConfig = localChatTeamRoutingConfig(r.Host.BaseSession)
	}
	disabled := !modelrouting.RoutingEnabled(routingConfig)
	strict := !disabled && modelrouting.StrictCompatibilityMode(routingConfig)
	resolution := &team.TaskRouteResolution{
		Disabled: disabled,
		Strict:   strict,
	}
	parent := modelrouting.ParentDefaults{}
	if r != nil {
		parent = r.parentDefaults(ctx, request)
	}
	task := modelrouting.TaskHint{
		ID:                  strings.TrimSpace(request.Task.ID),
		Role:                localTeamTaskRouteRole(request.Teammate, request.Task),
		Goal:                firstNonEmptyChatValue(strings.TrimSpace(request.Task.Goal), strings.TrimSpace(request.Task.Title)),
		Difficulty:          strings.TrimSpace(request.Task.Difficulty),
		DifficultyRationale: strings.TrimSpace(request.Task.DifficultyRationale),
		ReadOnly:            !localTeamTaskHasWritePaths(request.Task),
	}
	decision, err := (modelrouting.Resolver{
		Config:  routingConfig,
		Catalog: r.providerCatalog(),
		Health:  providerhealth.Default(),
	}).Resolve(parent, task)
	if err != nil {
		resolution.Route = localTeamTaskFallbackRoute(parent, request.Task, request.Attempt, routingConfig, err)
		return resolution, err
	}
	resolution.Route = localTeamTaskRouteFromDecision(decision, request.Task, request.Attempt)
	return resolution, nil
}

func (s *localTeamTaskRouteAuditSink) RecordTaskRouteAudit(ctx context.Context, audit team.TaskRouteAudit) error {
	if s == nil || s.Host == nil || s.Host.TeamStore == nil {
		return nil
	}
	err := team.NewAgentControlTaskRegistry(s.Host.TeamStore).RecordTaskRouteAudit(ctx, audit)
	if err == nil && s.Host.Orchestrator != nil && s.Host.Orchestrator.Events != nil {
		event := team.TaskRouteResolvedEventFromAudit(audit)
		if strings.TrimSpace(event.TeamID) != "" {
			s.Host.Orchestrator.Events.Publish(event)
		}
	}
	return err
}

func (r *localTeamTaskRouteResolver) parentDefaults(ctx context.Context, request team.TaskRouteRequest) modelrouting.ParentDefaults {
	if ctx == nil {
		ctx = context.Background()
	}
	var parentSession *runtimechat.Session
	parentSessionID := strings.TrimSpace(request.Team.LeadSessionID)
	if parentSessionID == "" && r != nil && r.Host != nil && r.Host.TeamStore != nil {
		teamID := firstNonEmptyChatValue(strings.TrimSpace(request.Team.ID), strings.TrimSpace(request.Task.TeamID))
		if teamID != "" {
			if record, err := r.Host.TeamStore.GetTeam(ctx, teamID); err == nil && record != nil {
				parentSessionID = strings.TrimSpace(record.LeadSessionID)
			}
		}
	}
	if parentSessionID == "" && r != nil && r.Host != nil {
		parentSessionID = r.Host.baseRuntimeSessionID()
	}
	if parentSessionID != "" && r != nil && r.Host != nil && r.Host.SessionStore != nil {
		var session *runtimechat.Session
		var err error
		if reader, ok := r.Host.SessionStore.(runtimechat.SessionStorageMetadataReader); ok {
			session, err = reader.LoadMetadata(ctx, parentSessionID)
		} else {
			session, err = r.Host.SessionStore.Load(ctx, parentSessionID)
		}
		if err == nil {
			parentSession = session
		}
	}
	if r == nil {
		return localChatRouteParentDefaults(nil, parentSession)
	}
	return localChatRouteParentDefaults(r.Host, parentSession)
}

func (r *localTeamTaskRouteResolver) providerCatalog() modelrouting.ProviderCatalog {
	if r == nil || r.Host == nil || r.Host.Bootstrap == nil || r.Host.Bootstrap.LLMRuntime() == nil {
		return nil
	}
	return modelrouting.NewRuntimeCatalog(r.Host.Bootstrap.LLMRuntime())
}

func localTeamTaskRouteRole(mate team.Teammate, task team.Task) string {
	if profile := strings.TrimSpace(mate.Profile); profile != "" {
		return profile
	}
	if localTeamTaskHasWritePaths(task) {
		return "writer"
	}
	return "researcher"
}

func localTeamTaskHasWritePaths(task team.Task) bool {
	for _, path := range task.WritePaths {
		if strings.TrimSpace(path) != "" {
			return true
		}
	}
	return false
}

func localTeamTaskRouteFromDecision(decision modelrouting.RouteDecision, task team.Task, attempt int) *team.TaskExecutionRoute {
	route := localTeamTaskRouteFromTask(task, attempt)
	route.Difficulty = strings.TrimSpace(decision.Difficulty)
	route.DifficultySource = strings.TrimSpace(decision.DifficultySource)
	route.DifficultyRationale = strings.TrimSpace(decision.DifficultyRationale)
	route.Provider = strings.TrimSpace(decision.Provider)
	route.Model = strings.TrimSpace(decision.Model)
	route.ReasoningEffort = strings.TrimSpace(decision.ReasoningEffort)
	route.Source = strings.TrimSpace(decision.Source)
	route.Warnings = append([]string(nil), decision.Warnings...)
	route.FallbackUsed = decision.FallbackUsed
	route.FallbackReason = strings.TrimSpace(decision.FallbackReason)
	return route
}

func localTeamTaskRouteFromTask(task team.Task, attempt int) *team.TaskExecutionRoute {
	if attempt <= 0 {
		attempt = task.RetryCount + 1
	}
	if attempt <= 0 {
		attempt = 1
	}
	return &team.TaskExecutionRoute{
		Difficulty:          strings.TrimSpace(task.Difficulty),
		DifficultyRationale: strings.TrimSpace(task.DifficultyRationale),
		ResolvedAt:          time.Now().UTC(),
		Attempt:             attempt,
	}
}

func localTeamTaskFallbackRoute(parent modelrouting.ParentDefaults, task team.Task, attempt int, routingConfig *agentconfig.AICLISubagentRoutingConfig, routeErr error) *team.TaskExecutionRoute {
	route := localTeamTaskRouteFromTask(task, attempt)
	if difficulty, ok := modelrouting.NormalizeDifficulty(task.Difficulty); ok && difficulty != "" {
		route.Difficulty = difficulty
		route.DifficultySource = "explicit"
	} else {
		route.Difficulty = modelrouting.DefaultDifficulty(routingConfig)
		route.DifficultySource = "default"
	}
	route.Provider = strings.TrimSpace(parent.Provider)
	route.Model = strings.TrimSpace(parent.Model)
	route.ReasoningEffort = strings.TrimSpace(parent.ReasoningEffort)
	route.Source = modelrouting.SourceFallback
	route.Warnings = []string{"route_resolution_failed_fallback_parent"}
	route.FallbackUsed = true
	route.FallbackReason = "route_resolution_error"
	if routeErr != nil {
		route.Error = truncateLocalRouteLine(routeErr.Error(), 240)
	}
	return route
}

func truncateLocalRouteLine(value string, limit int) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit]
}

func (r *localActorRegistry) Spawn(ctx context.Context, parentSessionID string, args toolbroker.SpawnAgentArgs) (*toolbroker.AgentStatusResult, error) {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil || r.Host.SessionHub == nil {
		return nil, fmt.Errorf("session runtime host is not configured")
	}
	normalizedArgs, err := toolbroker.NormalizeOrdinarySpawnAgentArgs(args)
	if err != nil {
		return nil, err
	}
	args = normalizedArgs
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	// 外部传入的 ID 必须先证明可寻址：带路径分隔符（如 "/root/p26s3b"）或尾部
	// 分隔符的 ID 会被存储层在读取时规范化成另一个键，落库后立刻变成列表里
	// 可见、打开即 404 的孤儿记录。<nil> 是 nil 被渲染成字符串的脏数据。
	// 这里选择快速失败而不是静默改写，避免调用方拿到一个与预期不同的会话 ID。
	if sessionID != "" && !runtimechat.IsAddressableSessionID(sessionID) {
		return nil, fmt.Errorf("invalid session id %q: session ids must not contain path separators, trailing separators or nil placeholders", sessionID)
	}
	parentSessionID = firstNonEmptyChatValue(strings.TrimSpace(parentSessionID), r.Host.baseRuntimeSessionID())

	var parentSession *runtimechat.Session
	if parentSessionID != "" {
		// 必须用完整 Load：下方 fork 分支会调用
		// `parentSession.GetRecentMessages(forkTurns)` 复制父会话历史到子会话，
		// 元数据壳（History 为空）会让 fork 静默产出空历史。
		parent, err := r.Host.SessionStore.Load(ctx, parentSessionID)
		if err == nil {
			parentSession = parent
		} else if err != runtimechat.ErrSessionNotFound {
			return nil, err
		}
	}
	childDepth := localAgentChildDepth(parentSession)
	if err := r.enforceLocalAgentSpawnLimits(ctx, parentSession, parentSessionID, childDepth); err != nil {
		return nil, err
	}
	if strings.TrimSpace(args.ForkTurns) == "" && args.ForkContext == nil {
		args.ForkTurns = strings.TrimSpace(r.localAgentsConfig().DefaultForkTurns)
	}
	forkMode, forkTurns, err := resolveLocalAgentForkMode(args)
	if err != nil {
		return nil, err
	}

	if sessionID != "" {
		existing, err := r.loadLocalAgentSessionMetadata(ctx, sessionID)
		if err == nil && existing != nil {
			return nil, fmt.Errorf("session already exists: %s", sessionID)
		}
		if err != nil && err != runtimechat.ErrSessionNotFound {
			return nil, err
		}
	}

	userID := firstNonEmptyChatValue(strings.TrimSpace(r.Host.SessionUser), "agent")
	var childSession *runtimechat.Session
	if forkMode != localAgentForkNone && parentSession != nil {
		childSession = parentSession.Clone()
		if forkMode == localAgentForkLastN {
			childSession.ReplaceHistory(parentSession.GetRecentMessages(forkTurns))
		}
		if sessionID == "" {
			sessionID = runtimechat.NewSession(userID).ID
		}
		childSession.ID = sessionID
		childSession.UserID = userID
		childSession.UpdateState(runtimechat.StateActive)
	} else {
		childSession = runtimechat.NewSession(userID)
		if sessionID == "" {
			sessionID = childSession.ID
		} else {
			childSession.ID = sessionID
		}
	}
	// Forked history is not a transfer of session-owned directory approvals.
	childSession.SetContext(runtimechat.AllowedRootsContextKey, []string{})
	args, err = r.resolveSpawnAgentRoute(parentSession, childSession.ID, args)
	if err != nil {
		return nil, err
	}
	childSession.SetContext(toolbroker.AgentSessionContextParentSessionID, parentSessionID)
	// §6.5/§6.4：direct spawn 的 context receipt——与 batch 路径同字段名同语义；
	// 请求/生效模式、父历史注入事实、快照条数/指纹与父会话 prompt-cache key
	// 落子会话上下文（完成镜像与分析侧据此复用同一组字段）。
	for key, value := range localSpawnContextReceipt(parentSession, parentSessionID, forkMode, childSession.GetMessages()) {
		childSession.SetContext(key, value)
	}
	// 子代理身份：创建时铸造唯一 agent id 并落进子会话上下文，使 agent 身份成为
	// 显式可读的一等字段，而不是靠「agent_id == session_id」的隐式约定反推；
	// 同时把父代理的 agent 身份带进子会话（父 session id 只标识执行容器，
	// 子代理需要能直接读回父 agent 身份来自报家门、按 agent 身份归位）。
	childSession.SetContext(toolbroker.AgentSessionContextAgentID, localChildAgentID(childSession))
	childSession.SetContext(toolbroker.AgentSessionContextParentAgentID, localAgentIDForSession(parentSession, parentSessionID))
	// 工作目录继承：子代理必须落在父代理绑定的工作目录上，否则它会落到
	// runtime 进程的兜底目录，在错误的仓库里读写文件。必须在
	// applyLocalSpawnIsolation 之前继承，worktree 模式才能以父目录为 repoRoot
	// 建树；反过来 isolation=worktree 会在继承完成后用 worktree 路径覆盖
	// workspace_path，符合「子已绑定目录优先」的继承语义。
	if parentSession != nil {
		// 出处快照：真正生效的是继承后的 workspace_path（可能已被 worktree 覆盖），
		// 此键保留「从哪继承而来」，两者不可互相替代。
		childSession.SetContext(toolbroker.AgentSessionContextParentWorkspacePath, sessionmeta.String(parentSession.Metadata.Context, sessionmeta.WorkspacePath))
		sessionmeta.CopyParentWorkspaceBinding(&childSession.Metadata.Context, parentSession.Metadata.Context)
	}
	// 父侧工具调用归位（D）：broker 在 subagent_spawn 执行上下文注入
	// ParentToolCallID，宿主落进子会话上下文，进度镜像据此回填
	// parent_tool_call_id（见 subscribeLocalAgentCompletion）。
	if parentToolCallID := strings.TrimSpace(args.ParentToolCallID); parentToolCallID != "" {
		childSession.SetContext(toolbroker.AgentSessionContextParentToolCallID, parentToolCallID)
	}
	if turnID := strings.TrimSpace(agent.TurnIDFromContext(ctx)); turnID != "" {
		childSession.SetContext(toolbroker.AgentSessionContextParentTurnID, turnID)
	}
	if episodeID := strings.TrimSpace(agent.EpisodeIDFromContext(ctx)); episodeID != "" {
		childSession.SetContext(toolbroker.AgentSessionContextParentEpisodeID, episodeID)
	}
	childSession.SetContext(toolbroker.AgentSessionContextRootSessionID, localAgentRootSessionID(parentSession, parentSessionID))
	childSession.SetContext(toolbroker.AgentSessionContextPath, localAgentChildPath(parentSession, sessionID))
	childSession.SetContext(toolbroker.AgentSessionContextDepth, childDepth)
	if agentType := strings.TrimSpace(args.AgentType); agentType != "" {
		childSession.SetContext(toolbroker.AgentSessionContextAgentType, agentType)
	}
	// FR-9/D8：与 API 侧同一机制——子会话快照父会话的 profile 绑定，使子会话在
	// 独立加载（重启恢复/独立构建 actor）时仍能解析出父级 profile 并只收窄。
	// 本地路径同时天然共享父 ChatSession 的 ProfileRoot/ToolPolicy；父未绑定 profile
	// 时此处不写任何键（零变化）。
	if parentSession != nil {
		sessionmeta.CopyProfileBinding(&childSession.Metadata.Context, parentSession.Metadata.Context)
	}
	toolbroker.ApplySpawnAgentRouteContext(childSession, args)
	if err := r.applyLocalSpawnIsolation(ctx, childSession, args); err != nil {
		return nil, err
	}
	if err := r.Host.SessionStore.Save(ctx, childSession); err != nil {
		r.cleanupLocalSpawnIsolation(ctx, childSession)
		return nil, err
	}
	if err := r.reserveOrRegisterLocalAgentSpawn(ctx, parentSession, parentSessionID, childSession, args, childDepth); err != nil {
		r.cleanupLocalSpawnIsolation(ctx, childSession)
		_ = r.Host.SessionStore.Delete(ctx, childSession.ID)
		return nil, err
	}
	r.subscribeLocalAgentCompletion(parentSessionID, childSession)

	// The durable reservation exists from this point on. Any failure that
	// leaves the child unusable must compensate it, otherwise the row stays
	// active and keeps counting against agents.maxThreads until a manual audit.
	rollbackSpawnFailure := func(cause error) error {
		r.cleanupLocalSpawnIsolation(ctx, childSession)
		if releaseErr := r.releaseLocalAgentSpawnReservation(ctx, childSession, cause.Error()); releaseErr != nil {
			cause = fmt.Errorf("%w (spawn reservation release failed: %v)", cause, releaseErr)
		}
		if r.Host.SessionHub != nil {
			r.Host.SessionHub.Stop(sessionID)
		}
		if deleteErr := r.Host.SessionStore.Delete(ctx, childSession.ID); deleteErr != nil && !stderrors.Is(deleteErr, runtimechat.ErrSessionNotFound) {
			cause = fmt.Errorf("%w (spawn session cleanup failed: %v)", cause, deleteErr)
		}
		return cause
	}

	actor, err := r.Host.SessionHub.GetOrCreate(sessionID)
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
	result, err := r.agentSnapshot(ctx, sessionID)
	if err != nil {
		if !queued {
			// 与 API 宿主同一口径（P0-3）：没有排队任何 prompt，因此不存在会把这笔预约
			// 推到终态的 run，不回滚等于留下一条永久 active 的僵尸行，持续占用
			// agents.maxThreads（与 N1 同类）。
			return nil, rollbackSpawnFailure(fmt.Errorf("snapshot child session: %w", err))
		}
		// 已有 prompt 在跑：此时删除子会话等于杀掉一个活着的 agent，只上报诊断原因，
		// 让正常的完成回调（subscribeLocalAgentCompletion）去收敛预约。
		return nil, err
	}
	result.Created = true
	result.Queued = queued
	// §6.12：派发即把轻量子代理登记为本 turn 的挂起义务（与批次派发
	// parkBackgroundTurn 同语义）。子代理在父 turn 结束前完成时，settle 会在
	// run 收尾清账并补发 turn.resumed(settled)；否则父 turn 保持挂起，子代理
	// 终态经既有 wake/resume 链路续跑。失败只降级为未挂起，不影响派发结果。
	if queued && r.Host != nil {
		if r.Host.parkLocalAgentChildObligation(ctx, parentSessionID, childSession.ID) {
			// 模型感知：只有义务真的落账才宣告 wait/finalize 语义，避免对模型
			// 承诺一个不会发生的挂起。
			result.NextAction = localAgentObligationSpawnNextAction
		}
	}
	r.dispatchLocalAgentHook(runtimehooks.EventSubagentStart, localSpawnAgentHookPayload(parentSessionID, childSession, map[string]interface{}{
		"queued": queued,
	}))
	return result, nil
}

// applyLocalSpawnIsolation creates a git worktree when isolation=worktree and
// binds workspace_path / worktree_* context for the child actor. Failures are
// returned as-is (no main-tree fallback).
func (r *localActorRegistry) applyLocalSpawnIsolation(ctx context.Context, childSession *runtimechat.Session, args toolbroker.SpawnAgentArgs) error {
	if r == nil || childSession == nil {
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
	repoRoot := ""
	if r.Host != nil {
		repoRoot = resolveLocalWorkspacePath(r.Host.RuntimeConfig, r.Host.BaseSession)
	}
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
	// Default claim/write scope: isolation root. Downstream team write_paths /
	// path-claim flows can inherit this without re-discovering the worktree.
	childSession.SetContext(toolbroker.AgentSessionContextWritePaths, []string{handle.Path})
	return nil
}

// cleanupLocalSpawnIsolation removes a child worktree when isolation=worktree.
// Safe when isolation is none, already applied/discarded, or context is incomplete.
func (r *localActorRegistry) cleanupLocalSpawnIsolation(ctx context.Context, childSession *runtimechat.Session) error {
	if childSession == nil {
		return nil
	}
	// Prefer live session context if available (may include path after reload).
	session := childSession
	if r != nil && r.Host != nil && r.Host.SessionStore != nil {
		if loaded, err := r.loadLocalAgentSessionMetadata(ctx, childSession.ID); err == nil && loaded != nil {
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
	// §2.4-1 产物保全：close / 强杀路径不得静默销毁未提交产物。脏 worktree
	// 保留给父代理显式 subagent_apply_worktree / subagent_discard_worktree，并记录
	// disposition；干净 worktree 照旧移除。脏检查失败按旧行为移除——worktree
	// 已不存在时 git status 必然失败，此时删除是安全且必要的收尾。
	if dirty, statusErr := handle.DiffStat(ctx); statusErr == nil && strings.TrimSpace(dirty) != "" {
		// 同时写给调用方持有的对象：close 路径随后会用它整体写回 session 行，
		// 只改重载副本会被那次写回覆盖。
		if childSession != nil {
			childSession.SetContext(toolbroker.AgentSessionContextWorktreeDisposition, toolbroker.WorktreeDispositionKeptUncommitted)
		}
		session.SetContext(toolbroker.AgentSessionContextWorktreeDisposition, toolbroker.WorktreeDispositionKeptUncommitted)
		if r != nil && r.Host != nil && r.Host.SessionStore != nil {
			_ = r.Host.SessionStore.Update(ctx, session)
		}
		return nil
	}
	if err := handle.Remove(ctx); err != nil {
		return err
	}
	clearLocalSpawnWorktreeContext(session, "")
	if r != nil && r.Host != nil && r.Host.SessionStore != nil {
		_ = r.Host.SessionStore.Update(ctx, session)
	}
	return nil
}

func clearLocalSpawnWorktreeContext(session *runtimechat.Session, disposition string) {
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

func localSpawnWorktreeHandle(session *runtimechat.Session) (*worktree.Handle, error) {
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

func (r *localActorRegistry) ApplyWorktree(ctx context.Context, args toolbroker.ApplyAgentWorktreeArgs) (*toolbroker.AgentWorktreeResult, error) {
	sessionRef := strings.TrimSpace(firstNonEmptyTrimmed(args.ID, args.SessionID))
	if sessionRef == "" {
		return nil, fmt.Errorf("id is required")
	}
	sessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionRef)
	if err != nil {
		return nil, err
	}
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return nil, fmt.Errorf("session store is not configured")
	}
	session, err := r.loadLocalAgentSessionMetadata(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	handle, err := localSpawnWorktreeHandle(session)
	if err != nil {
		return nil, err
	}
	if r.localAgentSessionBusy(ctx, sessionID) {
		// Landing a worktree while its session still holds a turn races the
		// child's remaining writes (2026-09-27 incident: a child applied its own
		// worktree mid-turn). Wait or close first; no evidence never blocks.
		return nil, fmt.Errorf(
			"apply refused: session %s is still executing; wait for it to finish (subagent_wait) or close it (subagent_close) before landing its worktree",
			sessionID,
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
		clearLocalSpawnWorktreeContext(session, toolbroker.WorktreeDispositionApplied)
		result.Removed = true
		result.WorktreePath = ""
	} else {
		session.SetContext(toolbroker.AgentSessionContextWorktreeDisposition, toolbroker.WorktreeDispositionApplied)
	}
	if err := r.Host.SessionStore.Update(ctx, session); err != nil {
		return nil, err
	}
	if status, statusErr := r.agentSnapshot(ctx, sessionID); statusErr == nil {
		result.Status = status
	}
	return result, nil
}

func (r *localActorRegistry) DiscardWorktree(ctx context.Context, args toolbroker.DiscardAgentWorktreeArgs) (*toolbroker.AgentWorktreeResult, error) {
	sessionRef := strings.TrimSpace(firstNonEmptyTrimmed(args.ID, args.SessionID))
	if sessionRef == "" {
		return nil, fmt.Errorf("id is required")
	}
	sessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionRef)
	if err != nil {
		return nil, err
	}
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return nil, fmt.Errorf("session store is not configured")
	}
	session, err := r.loadLocalAgentSessionMetadata(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	handle, err := localSpawnWorktreeHandle(session)
	if err != nil {
		return nil, err
	}
	if r.localAgentSessionBusy(ctx, sessionID) {
		// Removing a worktree under a session that still holds a turn deletes
		// the child's workspace while it may still be writing.
		return nil, fmt.Errorf(
			"discard refused: session %s is still executing; wait for it to finish (subagent_wait) or close it (subagent_close) before discarding its worktree",
			sessionID,
		)
	}
	diffStat, _ := handle.DiffStat(ctx)
	if err := handle.Remove(ctx); err != nil {
		return nil, err
	}
	clearLocalSpawnWorktreeContext(session, toolbroker.WorktreeDispositionDiscarded)
	if err := r.Host.SessionStore.Update(ctx, session); err != nil {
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
	if status, statusErr := r.agentSnapshot(ctx, sessionID); statusErr == nil {
		result.Status = status
	}
	return result, nil
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func annotateLocalSpawnWorktreeCompletion(ctx context.Context, r *localActorRegistry, childSession *runtimechat.Session, payload map[string]interface{}) {
	if payload == nil || childSession == nil {
		return
	}
	session := childSession
	if r != nil && r.Host != nil && r.Host.SessionStore != nil {
		if loaded, err := r.loadLocalAgentSessionMetadata(ctx, childSession.ID); err == nil && loaded != nil {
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
		payload["next_action"] = "Call subagent_apply_worktree to land changes in the main repo, or subagent_discard_worktree to drop them. subagent_close removes a clean worktree; one with uncommitted changes is kept for this explicit choice."
		return
	}
	if disposition != "" {
		payload["worktree_disposition"] = disposition
		payload["worktree_pending"] = false
		payload["isolation"] = mode
	}
}

// subagentProgressMirror 返回 per-host 长生命周期的 live-only 进度镜像。
// 与 API 宿主一致使用 DefaultSubagentProgressWindow（2s）；同一实例同时服务
// 子会话事件订阅与 BatchProgressSource.Messages 富化，绝不为单次调用新建。
func (h *localChatRuntimeHost) subagentProgressMirror() *supervision.SubagentProgressMirror {
	if h == nil {
		return nil
	}
	h.subagentProgressMirrorOnce.Do(func() {
		h.subagentProgressMirrorValue = supervision.NewSubagentProgressMirror(supervision.DefaultSubagentProgressWindow)
	})
	return h.subagentProgressMirrorValue
}

// trackChildEventSubscription 登记一个 per-child 事件订阅句柄。登记本身不
// 改变订阅语义：子会话结束走 releaseChildEventSubscription 立即释放，
// host.Close() 用 releaseAllChildEventSubscriptions 兜底。
func (h *localChatRuntimeHost) trackChildEventSubscription(childSessionID string, unsubscribe func()) {
	if h == nil || unsubscribe == nil {
		return
	}
	childSessionID = strings.TrimSpace(childSessionID)
	if childSessionID == "" {
		return
	}
	h.childEventUnsubsMu.Lock()
	if h.childEventUnsubs == nil {
		h.childEventUnsubs = make(map[string]func())
	}
	// 重建订阅（重启/恢复重绑定）会覆盖同 id 的旧句柄：先取旧句柄，替换后释放，
	// 否则重复登记会把前一个订阅泄漏到 EventBus 上。
	previous := h.childEventUnsubs[childSessionID]
	h.childEventUnsubs[childSessionID] = unsubscribe
	h.childEventUnsubsMu.Unlock()
	if previous != nil {
		previous()
	}
}

// releaseChildEventSubscription 释放并注销一个子会话的订阅（幂等）。
func (h *localChatRuntimeHost) releaseChildEventSubscription(childSessionID string) {
	if h == nil {
		return
	}
	childSessionID = strings.TrimSpace(childSessionID)
	if childSessionID == "" {
		return
	}
	h.childEventUnsubsMu.Lock()
	unsubscribe := h.childEventUnsubs[childSessionID]
	delete(h.childEventUnsubs, childSessionID)
	h.childEventUnsubsMu.Unlock()
	if unsubscribe != nil {
		unsubscribe()
	}
}

// releaseAllChildEventSubscriptions 是 host.Close() 的兜底收敛：释放所有
// 尚未随 session_end 释放的子会话事件订阅。
func (h *localChatRuntimeHost) releaseAllChildEventSubscriptions() {
	if h == nil {
		return
	}
	h.childEventUnsubsMu.Lock()
	pending := make([]func(), 0, len(h.childEventUnsubs))
	for childSessionID, unsubscribe := range h.childEventUnsubs {
		if unsubscribe != nil {
			pending = append(pending, unsubscribe)
		}
		delete(h.childEventUnsubs, childSessionID)
	}
	h.childEventUnsubsMu.Unlock()
	for _, unsubscribe := range pending {
		unsubscribe()
	}
}

func (r *localActorRegistry) subscribeLocalAgentCompletion(parentSessionID string, childSession *runtimechat.Session) {
	if r == nil || r.Host == nil || r.Host.EventBus == nil || r.Host.EventStore == nil || childSession == nil {
		return
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID := strings.TrimSpace(childSession.ID)
	if parentSessionID == "" || childSessionID == "" {
		return
	}
	childPath := localAgentSessionPath(childSession)
	childDepth := localAgentSessionDepth(childSession)
	childType := ""
	if value, ok := childSession.GetContext(toolbroker.AgentSessionContextAgentType); ok {
		if text, ok := value.(string); ok {
			childType = strings.TrimSpace(text)
		}
	}

	// P0-1c: 子会话 tool.progress → live-only 父侧镜像（与 API 宿主
	// session_runtime_support.go 的接线对等）。目标身份与完成投影同一口径。
	// 父侧工具调用归位（D）：subagent_spawn 的 tool_call_id 由 broker 注入 spawn 参数，
	// 宿主写入子会话上下文；镜像回填后前端/ACP 能把进度挂到对应 subagent_spawn 行。
	parentToolCallID := ""
	if value, ok := childSession.GetContext(toolbroker.AgentSessionContextParentToolCallID); ok {
		if text, ok := value.(string); ok {
			parentToolCallID = strings.TrimSpace(text)
		}
	}
	progressTarget := supervision.SubagentProgressTarget{
		ParentSessionID:  parentSessionID,
		ChildSessionID:   childSessionID,
		Path:             childPath,
		Depth:            childDepth,
		AgentType:        childType,
		ParentToolCallID: parentToolCallID,
	}

	var unsubscribe func()
	handler := func(event runtimeevents.Event) {
		if !strings.EqualFold(strings.TrimSpace(event.SessionID), childSessionID) {
			return
		}
		eventType := strings.TrimSpace(event.Type)
		// Keep the latest tool/approval lifecycle stamp for the parked-turn
		// dynamic status. This is a bounded in-memory read model; it neither
		// publishes an event nor touches the child's transcript.
		r.Host.subagentProgressMirror().ObserveActivity(progressTarget, event, time.Now().UTC())
		// P0-2: mirror the API host projection so a child blocked on an
		// approval/question reaches the parent inbox on both hosts.
		switch eventType {
		case runtimechat.EventApprovalRequested, runtimechat.EventQuestionAsked:
			r.projectLocalAgentApproval(context.Background(), parentSessionID, childSessionID, childPath, eventType, event.Payload)
			return
		case runtimechat.EventApprovalResolved, runtimechat.EventQuestionAnswered:
			r.resolveLocalAgentApproval(context.Background(), parentSessionID, childSessionID, childPath, eventType, event.Payload)
			return
		case toolprotocol.EventTypeProgress:
			// P0-1c: 只发父侧 live 通道。mirror 不写 event store；
			// subagent.progress 在 events/contract.go 登记为 ChannelLiveOnly，
			// A 通道桥也不会把它落盘。
			if mirrored, ok := r.Host.subagentProgressMirror().Observe(progressTarget, event, time.Now().UTC()); ok {
				r.Host.EventBus.Publish(mirrored)
			}
			return
		}
		if eventType != runtimechat.EventSessionEnd && eventType != runtimechat.EventSessionInterrupted {
			return
		}
		// 子会话终态：丢弃该子会话的节流状态并释放 per-child 订阅。
		r.Host.subagentProgressMirror().Forget(childSessionID)
		r.Host.releaseChildEventSubscription(childSessionID)
		r.handleLocalChildTerminal(context.Background(), parentSessionID, childSession, event, localChildEventMeta{path: childPath, depth: childDepth, kind: childType}, false)
	}
	unsubscribe = r.Host.EventBus.SubscribeCancelable("", handler)
	r.Host.trackChildEventSubscription(childSessionID, unsubscribe)
}

// localChildEventMeta 是子会话终态投影所需的静态身份（路径/深度/类型）。spawn
// 时写入子会话 context 并随 SessionStore 持久化，因此重启后独立加载的子会话
// 也能解析出同一身份（FR-9/D8 同源）。
type localChildEventMeta struct {
	path  string
	depth int
	kind  string
}

// localChildEventMetaFor 从子会话上下文解析身份。实时订阅与启动重放共用，
// 保证两条路径拿到逐字节一致的 path/depth/agent_type。
func localChildEventMetaFor(childSession *runtimechat.Session) localChildEventMeta {
	meta := localChildEventMeta{}
	if childSession == nil {
		return meta
	}
	meta.path = localAgentSessionPath(childSession)
	meta.depth = localAgentSessionDepth(childSession)
	if value, ok := childSession.GetContext(toolbroker.AgentSessionContextAgentType); ok {
		if text, ok := value.(string); ok {
			meta.kind = strings.TrimSpace(text)
		}
	}
	return meta
}

// handleLocalChildTerminal 是子会话终态的统一投影入口：实时订阅回调与启动期
// 重放（replayLocalChildCompletions）共用同一条路径，载荷、幂等键与副作用保持
// 一致。所有写入都设计为幂等——registry close 只动 active 行、completion 投影按
// subject 版本 upsert、mailbox 以确定性 message id 去重——因此重放不会重复记账
// （父侧 subagent.completed 镜像事件由调用方的"已投影"闸门保证不重复）。
//
// 返回值表示控制面是否已收敛到「completion mailbox 已持久化 + lifecycle
// projection/wake 已完成或被 durable deferred」。mailbox 写入失败时必须停止，
// 不能让后续 projection/wake 把一个尚未可读的结果标记成已完成。
func (r *localActorRegistry) handleLocalChildTerminal(ctx context.Context, parentSessionID string, childSession *runtimechat.Session, event runtimeevents.Event, meta localChildEventMeta, replay bool) bool {
	if r == nil || r.Host == nil || childSession == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID := strings.TrimSpace(childSession.ID)
	if parentSessionID == "" || childSessionID == "" {
		return false
	}
	eventType := strings.TrimSpace(event.Type)
	if eventType == "" {
		eventType = runtimechat.EventSessionEnd
	}
	childPath := meta.path
	childDepth := meta.depth
	childType := meta.kind
	payload := map[string]interface{}{
		"agent_id":              childSessionID,
		"session_id":            childSessionID,
		"parent_session_id":     parentSessionID,
		"path":                  childPath,
		"source_event_type":     eventType,
		"source_event_trace_id": strings.TrimSpace(event.TraceID),
		"status":                localAgentCompletionStatus(event),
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
	copyLocalAgentCompletionPayload(payload, event.Payload)
	// 方案 §2.1 / D4：本地镜像载荷补齐规范化字段（success 权威、status
	// 兼容别名），与 runtime-server 侧共用同一归一化实现。
	payload["source"] = "agent_controller"
	// v8：把批次维度带给分析侧（同一父会话的第二个 subagent_spawn_batch 批次会复用
	// 合成 id，缺 batch_id 时两次独立运行会被 usage_subagents 并成一行）。查不到
	// （非批次 subagent_spawn / 非 durable 宿主）保持缺省空串，不影响既有合并语义。
	if r.Host.SubagentBatches != nil {
		if _, batchID, ok, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, childSessionID); err == nil && ok {
			if trimmed := strings.TrimSpace(batchID); trimmed != "" {
				payload["batch_id"] = trimmed
			}
		}
	}
	usageanalytics.NormalizeSubagentCompletionPayload(payload, localAgentCompletionStatus(event))
	// The result mailbox is the first durable acceptance point. In particular,
	// do not let a live actor fallback or a bus-only event make the parent
	// runnable before the completion can be recovered after a restart.
	// Keep worktree after completion so parent can apply/discard explicitly.
	// subagent_close still cleans remaining worktrees.
	annotateLocalSpawnWorktreeCompletion(ctx, r, childSession, payload)
	// §6.5/§6.4：spawn 时的 context receipt 转发进完成镜像载荷（direct 路径与
	// batch 路径在分析侧同字段可查）。
	copyLocalSpawnReceiptToPayload(childSession, payload)
	completionMessage, mailboxErr := r.deliverSubagentCompletionMailbox(ctx, parentSessionID, childSessionID, childPath, childType, eventType, payload)
	if mailboxErr != nil {
		logpkg.Warnf("local child completion mailbox persistence failed: parent=%s child=%s: %v", parentSessionID, childSessionID, mailboxErr)
		return false
	}
	if store := r.localAgentRegistryStore(); store != nil && childPath != "" {
		rootSessionID := localAgentRootSessionID(childSession, parentSessionID)
		if _, closeErr := store.CloseAgentControlAgentSubtree(ctx, rootSessionID, childPath, time.Now().UTC()); closeErr != nil {
			payload["lifecycle_close_error"] = closeErr.Error()
		}
	}
	payload = toolbroker.AnnotateSubagentCompletionDisplayMirror(payload, completionMessage, nil)
	// The registry close is only a lifecycle projection; the mailbox above is
	// deliberately written first so a retry can always find the child result.
	completionIdentity := localAgentCompletionIdentity(childSession, event)
	completionIdentity.CompletionRef = completionMessage.ID
	if projectErr := r.projectLocalAgentCompletion(ctx, parentSessionID, childSessionID, localAgentCompletionStatus(event), eventType, completionIdentity); projectErr != nil {
		logpkg.Warnf("local child completion supervision projection will be retried: parent=%s child=%s: %v", parentSessionID, childSessionID, projectErr)
		return false
	}
	// 启动重放只收敛 durable 账本：用户 hook 是 live 副作用，重放不得二次触发。
	if !replay {
		r.dispatchLocalAgentHook(runtimehooks.EventSubagentStop, cloneRuntimeEventPayload(payload))
	}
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
	if seq, err := r.Host.EventStore.AppendEvent(ctx, mirrored); err == nil {
		if mirrored.Payload == nil {
			mirrored.Payload = map[string]interface{}{}
		}
		mirrored.Payload["seq"] = seq
	} else {
		// The mailbox and lifecycle projection are already durable, so a
		// display-mirror append failure must not roll back the safe completion
		// or cause a second wake attempt on replay.
		logpkg.Warnf("local child completion display mirror append failed: parent=%s child=%s: %v", parentSessionID, childSessionID, err)
	}
	r.Host.EventBus.Publish(mirrored)
	return true
}

// projectLocalAgentCompletion mirrors the API host bridge. It never turns an
// otherwise successful completion/mailbox delivery into a runtime failure.
func (r *localActorRegistry) projectLocalAgentCompletion(ctx context.Context, parentSessionID, childSessionID, status, sourceEventType string, identities ...supervision.AgentCompletionIdentity) error {
	if r == nil || r.Host == nil || r.Host.Supervision == nil || r.Host.Supervision.Store == nil {
		return nil
	}
	var identity supervision.AgentCompletionIdentity
	if len(identities) > 0 {
		identity = identities[0]
	}
	rootScopeID := strings.TrimSpace(parentSessionID)
	if r.Host.SessionStore != nil {
		if session, err := r.loadLocalAgentSessionMetadata(ctx, childSessionID); err == nil && session != nil {
			rootScopeID = localAgentRootSessionID(session, parentSessionID)
			if turnID := localSessionContextString(session, toolbroker.AgentSessionContextParentTurnID); turnID != "" {
				identity.ParentTurnID = turnID
			}
			if episodeID := localSessionContextString(session, toolbroker.AgentSessionContextParentEpisodeID); episodeID != "" {
				identity.ParentEpisodeID = episodeID
			}
		}
	}
	if rootScopeID == "" {
		return nil
	}
	notification, projectErr := supervision.ProjectAgentCompletionWithIdentityAndDelivery(
		ctx,
		r.Host.Supervision.Store,
		rootScopeID,
		parentSessionID,
		childSessionID,
		status,
		sourceEventType,
		identity,
		r.Host.deliverCriticalLifecycle,
	)
	if projectErr != nil {
		return projectErr
	}
	var settlementErr error
	if !supervision.LifecycleWakeScheduled(notification) &&
		!(notification.Severity == supervision.SeverityCritical && !notification.ActionRequired()) {
		// 成功（info/closed）终态不排生命周期 wake（projection 只在 critical +
		// action_required 时排），而结算谓词只在 run 结束跑：没有这一笔，
		// "全部义务成功"的挂起 turn 会永久停放，与 subagent_spawn 的
		// "auto-resumes it on the child's terminal event" 契约相悖。
		// 结清判定以 durable 账本为准（ListTurnSuspensions + settle 谓词），
		// 不依赖派生缓存；排出的 wake 由下面的 wakeSupervisedParent 立即排空。
		_, settlementErr = supervision.NudgeSession(ctx, r.Host.turnResumeHost(rootScopeID), parentSessionID)
	}
	// Child terminal callbacks may run inside EventBus.Publish on the child's
	// actor stack. Enqueue only; the independent dispatcher performs parent
	// admission/delivery after this lifecycle event has fully unwound.
	r.Host.requestSupervisedWakeDrain(rootScopeID, parentSessionID)
	return settlementErr
}

// localAgentCompletionIdentity binds a terminal child event to the parent
// turn/episode snapshot stored on the child session and gives the notification
// a per-terminal-event identity. A resumed child session that later terminates
// again must not reuse the first completion's notification row / wake key.
func localAgentCompletionIdentity(childSession *runtimechat.Session, event runtimeevents.Event) supervision.AgentCompletionIdentity {
	return supervision.AgentCompletionIdentity{
		ParentTurnID:    localSessionContextString(childSession, toolbroker.AgentSessionContextParentTurnID),
		ParentEpisodeID: localSessionContextString(childSession, toolbroker.AgentSessionContextParentEpisodeID),
		TerminalEventID: completionTerminalEventID(event),
	}
}

func completionTerminalEventID(event runtimeevents.Event) string {
	traceID := strings.TrimSpace(event.TraceID)
	if traceID != "" && !event.Timestamp.IsZero() {
		return "trace:" + traceID + "|at:" + event.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	if traceID != "" {
		// Trace id is stable across the live bus event and the durable replay;
		// list/replay may additionally inject payload.seq, which the live event
		// does not necessarily carry.
		return "trace:" + traceID
	}
	if !event.Timestamp.IsZero() {
		return "at:" + event.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	return "type:" + strings.TrimSpace(event.Type)
}

// projectLocalAgentApproval mirrors the API host P0-2 bridge: a child
// approval/question edge becomes a durable parent inbox item, and an approval
// requests one bounded parent wake.
func (r *localActorRegistry) projectLocalAgentApproval(ctx context.Context, parentSessionID, childSessionID, childPath, eventType string, payload map[string]interface{}) {
	if r == nil || r.Host == nil || r.Host.Supervision == nil || r.Host.Supervision.Store == nil {
		return
	}
	rootScopeID := strings.TrimSpace(parentSessionID)
	if r.Host.SessionStore != nil {
		if session, err := r.loadLocalAgentSessionMetadata(ctx, childSessionID); err == nil && session != nil {
			rootScopeID = localAgentRootSessionID(session, parentSessionID)
		}
	}
	if rootScopeID == "" {
		return
	}
	notice, ok := supervision.ApprovalNoticeFromEvent(
		rootScopeID,
		parentSessionID,
		"",
		childSessionID,
		childPath,
		eventType,
		payload,
		time.Now().UTC(),
	)
	if !ok {
		return
	}
	if snapshot, err := r.Host.localParentTurnSnapshot(ctx, parentSessionID); err == nil && snapshot != nil {
		notice.ParentTurnID, notice.ParentEpisodeID = snapshot.WakeIdentity()
	}
	_, _ = supervision.ProjectApprovalRequestWithDelivery(ctx, r.Host.Supervision.Store, notice, r.Host.deliverCriticalLifecycle)
	r.Host.requestSupervisedWakeDrain(rootScopeID, parentSessionID)
}

// resolveLocalAgentApproval closes the inbox entry once the child received
// its decision.
func (r *localActorRegistry) resolveLocalAgentApproval(ctx context.Context, parentSessionID, childSessionID, childPath, eventType string, payload map[string]interface{}) {
	if r == nil || r.Host == nil || r.Host.Supervision == nil || r.Host.Supervision.Store == nil {
		return
	}
	rootScopeID := strings.TrimSpace(parentSessionID)
	if r.Host.SessionStore != nil {
		if session, err := r.loadLocalAgentSessionMetadata(ctx, childSessionID); err == nil && session != nil {
			rootScopeID = localAgentRootSessionID(session, parentSessionID)
		}
	}
	if rootScopeID == "" {
		return
	}
	notice, ok := supervision.ApprovalNoticeFromEvent(
		rootScopeID,
		parentSessionID,
		"",
		childSessionID,
		childPath,
		supervision.ApprovalRequestEventType(eventType),
		payload,
		time.Now().UTC(),
	)
	if !ok {
		return
	}
	_, _ = supervision.ResolveApprovalRequest(ctx, r.Host.Supervision.Store, notice, supervision.ApprovalResolutionFromPayload(payload))
}

func (r *localActorRegistry) dispatchLocalAgentHook(event runtimehooks.Event, payload map[string]interface{}) {
	if r == nil || r.Host == nil || r.Host.RuntimeConfig == nil || len(payload) == 0 {
		return
	}
	projectRoot := ""
	projectAllowed := projectScopeAllowed()
	if r.Host.BaseSession != nil {
		projectRoot = strings.TrimSpace(r.Host.BaseSession.WorkspaceAnchor)
		projectAllowed = sessionProjectScopeAllowed(r.Host.BaseSession)
	}
	merged := mergeActivePluginHooksForRoot(r.Host.RuntimeConfig.Hooks, projectRoot, projectAllowed)
	if len(merged) == 0 {
		return
	}
	runtimehooks.NewManager(merged).DispatchAsync(context.Background(), event, payload)
}

func localSpawnAgentHookPayload(parentSessionID string, childSession *runtimechat.Session, extra map[string]interface{}) map[string]interface{} {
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
		"path":              localAgentSessionPath(childSession),
	}
	if depth := localAgentSessionDepth(childSession); depth > 0 {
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

func (r *localActorRegistry) deliverSubagentCompletionMailbox(ctx context.Context, parentSessionID, childSessionID, childPath, childType, sourceEventType string, payload map[string]interface{}) (team.MailMessage, error) {
	if r == nil || r.Host == nil {
		return team.MailMessage{}, nil
	}
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	if parentSessionID == "" || childSessionID == "" {
		return team.MailMessage{}, nil
	}
	message := toolbroker.BuildSubagentCompletionMailboxMessage(parentSessionID, childSessionID, childPath, childType, sourceEventType, payload)
	_, err := runtimechat.DeliverMailboxEventFirstDurable(ctx, r.Host.EventStore, r.Host.EventBus, parentSessionID, message)
	return message, err
}

func (r *localActorRegistry) localAgentRegistryStore() agentcontrol.AgentRegistryStore {
	if r == nil || r.Host == nil {
		return nil
	}
	return r.Host.AgentRegistryStore
}

func (r *localActorRegistry) reserveOrRegisterLocalAgentSpawn(ctx context.Context, parentSession *runtimechat.Session, parentSessionID string, childSession *runtimechat.Session, args toolbroker.SpawnAgentArgs, childDepth int) error {
	store := r.localAgentRegistryStore()
	if store == nil || childSession == nil {
		return nil
	}
	childSessionID := strings.TrimSpace(childSession.ID)
	if childSessionID == "" {
		return fmt.Errorf("child session id is required")
	}
	rootRecord := localRootAgentRecord(parentSession, parentSessionID)
	childRecord := localChildAgentRecord(parentSession, parentSessionID, childSession, args, childDepth)
	if err := r.closeStaleLocalAgentSessionBinding(ctx, store, rootRecord); err != nil {
		return err
	}
	if err := r.closeStaleLocalAgentSessionBinding(ctx, store, childRecord); err != nil {
		return err
	}
	if reserver, ok := store.(agentcontrol.AgentSpawnReservationStore); ok && reserver != nil {
		_, err := reserver.ReserveAgentControlAgentSpawn(ctx, rootRecord, childRecord, r.localAgentsConfig().MaxThreads)
		return err
	}
	if _, err := store.UpsertAgentControlAgent(ctx, rootRecord); err != nil {
		return err
	}
	_, err := store.UpsertAgentControlAgent(ctx, childRecord)
	return err
}

// releaseLocalAgentSpawnReservation compensates a durable spawn reservation
// whose child never became runnable. Stores implementing
// agentcontrol.AgentSpawnReservationReleaser move the row to stale in one
// step; older stores degrade to the stale-marker/close path.
func (r *localActorRegistry) releaseLocalAgentSpawnReservation(ctx context.Context, childSession *runtimechat.Session, reason string) error {
	if r == nil || r.Host == nil || childSession == nil {
		return nil
	}
	store := r.localAgentRegistryStore()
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

func localRootAgentRecord(parentSession *runtimechat.Session, parentSessionID string) agentcontrol.AgentRecord {
	parentSessionID = strings.TrimSpace(parentSessionID)
	rootSessionID := localAgentRootSessionID(parentSession, parentSessionID)
	if rootSessionID == "" {
		rootSessionID = parentSessionID
	}
	return agentcontrol.AgentRecord{
		AgentID:       localRootAgentID(rootSessionID),
		RootSessionID: rootSessionID,
		SessionID:     rootSessionID,
		AgentPath:     "/root",
		AgentType:     agentcontrol.AgentTypeRoot,
		Status:        agentcontrol.AgentStatusActive,
		WorkspacePath: localSessionWorkspacePath(parentSession),
	}
}

// localChildAgentID resolves the unique control-plane agent id of a child
// session. The id is minted once at spawn time and persisted in the session
// context; the session-id fallback keeps pre-existing child sessions (and
// callers that only hold a session) addressable under the same value.
func localChildAgentID(childSession *runtimechat.Session) string {
	if childSession == nil {
		return ""
	}
	if agentID := agentcontrol.ContextString(childSession, toolbroker.AgentSessionContextAgentID); agentID != "" {
		return agentID
	}
	return strings.TrimSpace(childSession.ID)
}

// localSessionWorkspacePath returns the directory a session is bound to.
// Sessions without a bound path return "" (they fall back to the runtime
// process directory), which keeps the control-plane row honest instead of
// recording a directory nobody works in.
func localSessionWorkspacePath(session *runtimechat.Session) string {
	if session == nil {
		return ""
	}
	return strings.TrimSpace(sessionmeta.String(session.Metadata.Context, sessionmeta.WorkspacePath))
}

func localChildAgentRecord(parentSession *runtimechat.Session, parentSessionID string, childSession *runtimechat.Session, args toolbroker.SpawnAgentArgs, childDepth int) agentcontrol.AgentRecord {
	childSessionID := ""
	if childSession != nil {
		childSessionID = strings.TrimSpace(childSession.ID)
	}
	rootSessionID := localAgentRootSessionID(parentSession, strings.TrimSpace(parentSessionID))
	agentType := firstNonEmptyChatValue(strings.TrimSpace(args.AgentType), agentcontrol.AgentTypeChild)
	record := agentcontrol.AgentRecord{
		AgentID:         localChildAgentID(childSession),
		RootSessionID:   rootSessionID,
		ParentAgentID:   localAgentIDForSession(parentSession, strings.TrimSpace(parentSessionID)),
		ParentSessionID: strings.TrimSpace(parentSessionID),
		SessionID:       childSessionID,
		AgentPath:       localAgentChildPath(parentSession, childSessionID),
		Depth:           childDepth,
		AgentType:       agentType,
		Workflow:        agentcontrol.WorkflowSpawnAgent,
		Status:          agentcontrol.AgentStatusActive,
		// Built after applyLocalSpawnIsolation, so this is the directory the child
		// actually runs in: the inherited parent directory, or the worktree path
		// when isolation=worktree replaced it.
		WorkspacePath: localSessionWorkspacePath(childSession),
	}
	toolbroker.ApplySpawnAgentRouteRecord(&record, args)
	return record
}

func localAgentIDForSession(session *runtimechat.Session, sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if session == nil || !isLocalAgentSession(session) {
		return localRootAgentID(localAgentRootSessionID(session, sessionID))
	}
	// Prefer the agent id minted at this session's own spawn so the
	// parent_agent_id chain matches AgentRecord.AgentID layer by layer instead of
	// re-deriving an id from the execution container.
	if agentID := agentcontrol.ContextString(session, toolbroker.AgentSessionContextAgentID); agentID != "" {
		return agentID
	}
	return sessionID
}

func localRootAgentID(rootSessionID string) string {
	rootSessionID = strings.TrimSpace(rootSessionID)
	if rootSessionID == "" {
		return "root"
	}
	return "root:" + rootSessionID
}

func firstNonZeroChatInt(values ...int) int {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func (r *localActorRegistry) listLocalAgentsFromRegistry(ctx context.Context, parentSessionID string, args toolbroker.ListAgentsArgs, store agentcontrol.AgentRegistryStore) (*toolbroker.AgentListResult, error) {
	if store == nil {
		return nil, nil
	}
	rootSessionID, parentPath, err := r.localAgentRegistryRootAndPath(ctx, parentSessionID)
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
		if record.AgentPath == "/root" || strings.EqualFold(record.AgentType, agentcontrol.AgentTypeRoot) {
			continue
		}
		status, err := r.localAgentStatusFromRecord(ctx, record)
		if err != nil {
			return nil, err
		}
		agents = append(agents, status)
	}
	sort.SliceStable(agents, func(i, j int) bool {
		left := firstNonEmptyChatValue(agents[i].Path, agents[i].SessionID, agents[i].ID)
		right := firstNonEmptyChatValue(agents[j].Path, agents[j].SessionID, agents[j].ID)
		return left < right
	})
	return &toolbroker.AgentListResult{Agents: agents, Count: len(agents)}, nil
}

func (r *localActorRegistry) localAgentRegistryRootAndPath(ctx context.Context, parentSessionID string) (string, string, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	if parentSessionID == "" {
		return "", "", nil
	}
	if strings.HasPrefix(parentSessionID, "/") {
		if store := r.localAgentRegistryStore(); store != nil {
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
	parent, err := r.loadLocalAgentSessionMetadata(ctx, parentSessionID)
	if err != nil {
		if err == runtimechat.ErrSessionNotFound {
			return parentSessionID, "", nil
		}
		return "", "", err
	}
	return localAgentRootSessionID(parent, parentSessionID), localAgentSessionPath(parent), nil
}

func (r *localActorRegistry) localAgentStatusFromRecord(ctx context.Context, record agentcontrol.AgentRecord) (toolbroker.AgentStatusResult, error) {
	sessionID := strings.TrimSpace(record.SessionID)
	var result *toolbroker.AgentStatusResult
	if sessionID != "" {
		snapshot, err := r.agentSnapshot(ctx, sessionID)
		if err != nil {
			return toolbroker.AgentStatusResult{}, err
		}
		result = snapshot
	}
	if result == nil {
		result = &toolbroker.AgentStatusResult{
			ID:        firstNonEmptyChatValue(record.AgentID, record.SessionID),
			SessionID: sessionID,
			Status:    "missing",
		}
	}
	result.ID = firstNonEmptyChatValue(strings.TrimSpace(result.ID), record.AgentID, sessionID)
	result.SessionID = firstNonEmptyChatValue(strings.TrimSpace(result.SessionID), sessionID)
	result.ExecutionID = firstNonEmptyChatValue(strings.TrimSpace(result.ExecutionID), record.ExecutionID(), result.SessionID)
	result.ParentSessionID = firstNonEmptyChatValue(strings.TrimSpace(result.ParentSessionID), record.ParentSessionID)
	result.Path = firstNonEmptyChatValue(strings.TrimSpace(result.Path), record.AgentPath)
	result.Depth = firstNonZeroChatInt(result.Depth, record.Depth)
	result.AgentType = firstNonEmptyChatValue(strings.TrimSpace(result.AgentType), record.AgentType)
	result.TeamID = firstNonEmptyChatValue(strings.TrimSpace(result.TeamID), record.TeamID)
	result.TeammateID = firstNonEmptyChatValue(strings.TrimSpace(result.TeammateID), record.TeammateID)
	toolbroker.ApplySpawnAgentRouteStatusRecord(result, record)
	// AgentControl is identity/routing metadata, not an execution-state writer.
	// A terminal registry row must never overwrite a live canonical runtime
	// snapshot; stale close/reclaim records were previously rendered as a closed
	// child while its actor was still running. Only fall back to the registry
	// status when no canonical runtime status exists at all.
	if record.Closed() && agentStatusNeedsIdentityFallback(*result) {
		result.Status = strings.TrimSpace(record.Status)
		if result.Status == "" {
			result.Status = string(runtimechat.SessionStopped)
		}
		if result.SessionState == "" {
			result.SessionState = string(runtimechat.StateClosed)
		}
	}
	return *result, nil
}

func agentStatusNeedsIdentityFallback(result toolbroker.AgentStatusResult) bool {
	status := strings.ToLower(strings.TrimSpace(result.Status))
	if status == "" || status == "missing" || status == "unknown" {
		return true
	}
	// Any observed runtime status, including a terminal outcome or idle,
	// belongs to the execution owner. Identity closure cannot replace it.
	return false
}

func (r *localActorRegistry) materializeLocalAgentRegistry(ctx context.Context) error {
	store := r.localAgentRegistryStore()
	if store == nil {
		return nil
	}
	// Materialization scans every session, and the spawn gate, list reads and the
	// periodic reconcile all trigger it; keep one pass in flight at a time.
	r.materializeMu.Lock()
	defer r.materializeMu.Unlock()
	records, err := r.projectLocalAgentRecords(ctx)
	if err != nil {
		return err
	}
	// One listing feeds both the stale sweep and the upsert index, avoiding a
	// second full-table scan of the registry (was 3 scans per materialize:
	// sweep, index, and the List callback). The sweep only closes/stales rows
	// that are already terminal, and the upsert loop re-confirms those statuses
	// from the projected session state, so a slightly stale index entry for a
	// swept row is always corrected by the follow-up UpsertAgentControlAgent.
	existing, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	if err != nil {
		return err
	}
	if err := r.sweepStaleLocalAgentRegistry(ctx, store, existing); err != nil {
		return err
	}
	// 逆漂移：重启恢复 / 显式 resume 会把会话重新跑起来，sweep 判死过的行必须
	// 复位（sweep 与 revival 用同一份 listing、同一份 lease 时钟，方向相反）。
	if _, err := r.reviveLiveLocalAgentRegistryRows(ctx, store, existing); err != nil {
		return err
	}
	// One listing answers every existence check below (was one point query per
	// projected record).
	index, err := newLocalAgentRecordIndex(ctx, store, existing)
	if err != nil {
		return err
	}
	for _, record := range records {
		record = record.Normalize()
		if record.AgentID == "" || record.RootSessionID == "" || record.AgentPath == "" {
			continue
		}
		existing, exists := index.lookup(record)
		if exists && existing.Closed() && !record.Closed() {
			continue
		}
		if err := r.closeStaleLocalAgentSessionBinding(ctx, store, record); err != nil {
			return err
		}
		if _, err := store.UpsertAgentControlAgent(ctx, record); err != nil {
			return err
		}
		index.store(record)
	}
	return nil
}

// localAgentRecordIndex answers "does this identity already exist?" from one
// registry listing instead of one query per projected record. The API host
// keeps the same shape (internal/api/runtimeapi/agent_control_agent_handlers.go);
// identities are keyed exactly like the previous point lookups: agent id first,
// then the root-session + path binding, so the closed-row guard keeps its
// semantics.
type localAgentRecordIndex struct {
	byAgentID map[string]agentcontrol.AgentRecord
	byPath    map[string]agentcontrol.AgentRecord
}

func newLocalAgentRecordIndex(ctx context.Context, store agentcontrol.AgentRegistryStore, existing []agentcontrol.AgentRecord) (*localAgentRecordIndex, error) {
	index := &localAgentRecordIndex{
		byAgentID: map[string]agentcontrol.AgentRecord{},
		byPath:    map[string]agentcontrol.AgentRecord{},
	}
	if len(existing) == 0 && store != nil {
		var err error
		existing, err = store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
		if err != nil {
			return nil, err
		}
	}
	for _, record := range existing {
		index.store(record)
	}
	return index, nil
}

func (i *localAgentRecordIndex) store(record agentcontrol.AgentRecord) {
	if i == nil {
		return
	}
	record = record.Normalize()
	if agentID := strings.TrimSpace(record.AgentID); agentID != "" {
		i.byAgentID[agentID] = record
	}
	if key := localAgentBindingKey(record.RootSessionID, record.AgentPath); key != "" {
		i.byPath[key] = record
	}
}

func (i *localAgentRecordIndex) lookup(record agentcontrol.AgentRecord) (agentcontrol.AgentRecord, bool) {
	if i == nil {
		return agentcontrol.AgentRecord{}, false
	}
	record = record.Normalize()
	if agentID := strings.TrimSpace(record.AgentID); agentID != "" {
		if existing, ok := i.byAgentID[agentID]; ok {
			return existing, true
		}
	}
	if key := localAgentBindingKey(record.RootSessionID, record.AgentPath); key != "" {
		if existing, ok := i.byPath[key]; ok {
			return existing, true
		}
	}
	return agentcontrol.AgentRecord{}, false
}

func localAgentBindingKey(rootSessionID, agentPath string) string {
	rootSessionID = strings.TrimSpace(rootSessionID)
	agentPath = strings.TrimSpace(agentPath)
	if rootSessionID == "" || agentPath == "" {
		return ""
	}
	return rootSessionID + "\x00" + agentPath
}

func (r *localActorRegistry) auditLocalAgentRegistry(ctx context.Context) (agentcontrol.ConsistencyAuditReport, error) {
	store := r.localAgentRegistryStore()
	if store == nil {
		return agentcontrol.ConsistencyAuditReport{}, nil
	}
	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	if err != nil {
		return agentcontrol.ConsistencyAuditReport{}, err
	}
	return agentcontrol.AuditAgentSessionConsistency(ctx, records, r.localAgentSessionBindingLookup())
}

// localAgentSessionBindingLookup resolves one durable registry row's session
// into the minimal snapshot shared by the read-only audit and the P2-9
// reconcile pass. The session store plus the runtime state store are the same
// sources the agent panel uses, so drift surfaced by `/debug` and drift
// converged by the periodic pass cannot disagree.
func (r *localActorRegistry) localAgentSessionBindingLookup() agentcontrol.SessionBindingLookup {
	return func(ctx context.Context, sessionID string) (agentcontrol.SessionBindingSnapshot, error) {
		result := agentcontrol.SessionBindingSnapshot{SessionID: strings.TrimSpace(sessionID)}
		if r == nil || r.Host == nil || r.Host.SessionStore == nil {
			return result, nil
		}
		// 只需要「存在性 + 状态」：优先走元数据读取。完整 Load 会反序列化整段
		// prompt 历史，而会话库连接池恒为单连接——审计/对账每轮都要为每个 agent
		// 记录调用一次，用 Load 会把启动期历史分页和 /web/api/status 快照一起拖住。
		var session *runtimechat.Session
		var loadErr error
		if reader, ok := r.Host.SessionStore.(runtimechat.SessionStorageMetadataReader); ok {
			session, loadErr = reader.LoadMetadata(ctx, result.SessionID)
		} else {
			session, loadErr = r.Host.SessionStore.Load(ctx, result.SessionID)
		}
		if loadErr == runtimechat.ErrSessionNotFound || session == nil {
			return result, nil
		}
		if loadErr != nil {
			return result, loadErr
		}
		result.Exists = true
		result.Closed = isClosedLocalAgentSession(session)
		if result.Closed {
			result.Status = string(runtimechat.SessionStopped)
		}
		if r.Host.RuntimeStore == nil {
			return result, nil
		}
		state, stateErr := r.loadLocalAgentRuntimeStatus(ctx, result.SessionID)
		if stateErr != nil || state == nil {
			return result, stateErr
		}
		result.Status = string(state.Status)
		if stale, leaseErr := localAgentRegistryHasExpiredLease(ctx, r.Host.RuntimeStore, result.SessionID); leaseErr != nil {
			return result, leaseErr
		} else if stale && (state.Status == runtimechat.SessionRunning || state.Status == runtimechat.SessionRewinding || state.Status == runtimechat.SessionStopped) {
			result.Stale = true
		}
		return result, nil
	}
}

func (r *localActorRegistry) sweepStaleLocalAgentRegistry(ctx context.Context, store agentcontrol.AgentRegistryStore, existing []agentcontrol.AgentRecord) error {
	if store == nil {
		return nil
	}
	if existing == nil {
		var err error
		existing, err = store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
		if err != nil {
			return err
		}
	}
	markedRoots := map[string]bool{}
	terminalChildren := make([]agentcontrol.AgentRecord, 0, len(existing))
	for _, record := range existing {
		record = record.Normalize()
		if record.Closed() || record.RootSessionID == "" || record.AgentPath == "" || record.SessionID == "" {
			continue
		}
		terminal, stale, err := r.localAgentRegistryTerminalState(ctx, record.SessionID)
		if err != nil {
			return err
		}
		if !terminal {
			continue
		}
		rootKey := strings.ToLower(record.RootSessionID + "|" + record.AgentPath)
		if markedRoots[rootKey] {
			continue
		}
		if stale {
			if err := markLocalAgentSubtreeStale(ctx, store, record, time.Now().UTC()); err != nil {
				return err
			}
			markedRoots[rootKey] = true
			continue
		}
		// 终态容器不再静默 close：改走 P2-8 驱逐口径（reclaimed:session_terminal
		// + agent.reclaimed 产品事件），与 spawn 闸门、/agents cleanup 及周期
		// 对账一致，父流/前端下钻因此能解释"子会话为何消失"。
		terminalChildren = append(terminalChildren, record)
		markedRoots[rootKey] = true
	}
	if len(terminalChildren) == 0 {
		return nil
	}
	reclaimStore, ok := store.(agentcontrol.AgentReclaimStore)
	if !ok || reclaimStore == nil {
		// store 不支持按回收原因关闭：保持旧行为，直接收敛终态行。
		now := time.Now().UTC()
		for _, record := range terminalChildren {
			if _, err := store.CloseAgentControlAgentSubtree(ctx, record.RootSessionID, record.AgentPath, now); err != nil {
				return err
			}
		}
		return nil
	}
	outcome, err := agentcontrol.SweepAgentQuotaReclaim(
		ctx,
		reclaimStore,
		terminalChildren,
		func(_ context.Context, children []agentcontrol.AgentRecord) []agentcontrol.ReclaimObservation {
			// 这些行是 sweep 刚判定为"容器终态"的对象：直接以 SessionTerminal
			// 交给共享策略判定，不重复做一次容器查询（同一轮内状态不会变）。
			observations := make([]agentcontrol.ReclaimObservation, 0, len(children))
			for _, child := range children {
				observations = append(observations, agentcontrol.ReclaimObservation{
					AgentID:           child.AgentID,
					AgentPath:         child.AgentPath,
					SessionID:         child.SessionID,
					Status:            child.Status,
					RegistryUpdatedAt: child.UpdatedAt,
					SessionTerminal:   true,
				})
			}
			return observations
		},
		agentcontrol.ReclaimPolicy{Now: time.Now().UTC()},
		true,
		func(ctx context.Context, rootSessionID string, pass agentcontrol.ReclaimOutcome) {
			r.recordLocalAgentReclaim(ctx, rootSessionID, rootSessionID, agentcontrol.ReclaimSourceReconcile, pass)
		},
	)
	if err != nil {
		return err
	}
	if first := strings.TrimSpace(outcome.FirstError); first != "" {
		return fmt.Errorf("sweep terminal agent rows: %s", first)
	}
	return nil
}

// localAgentReviveWindow bounds the revival scan to recently terminal rows: a
// session that comes back to life does so inside the restart/resume window, and
// an unbounded scan would pay one lease point query per historical row on every
// materialize (the spawn gate, list reads and the periodic reconcile all call
// it).
const localAgentReviveWindow = 24 * time.Hour

// reviveLiveLocalAgentRegistryRows converges the inverse drift of
// sweepStaleLocalAgentRegistry: a stale/closed row whose session is owned and
// running again must return to active, or /agents、web 面板和父会话把运行中的
// 子代理报成已结束（真机 2026-09-30：03:04:16 sweep 标 stale，03:04:2x 恢复运行
// 后行未复位）。它只动 stale/closed 行，active 行由 store 侧 SQL 守卫保护。
func (r *localActorRegistry) reviveLiveLocalAgentRegistryRows(ctx context.Context, store agentcontrol.AgentRegistryStore, existing []agentcontrol.AgentRecord) (int64, error) {
	reactivator, ok := store.(agentcontrol.AgentReactivator)
	if !ok || reactivator == nil {
		return 0, nil
	}
	now := time.Now().UTC()
	var revived int64
	for _, record := range existing {
		record = record.Normalize()
		if !record.Closed() || record.AgentID == "" || record.SessionID == "" {
			continue
		}
		if record.ClosedAt != nil && now.Sub(*record.ClosedAt) > localAgentReviveWindow {
			continue
		}
		live, err := r.localAgentSessionLiveAgain(ctx, record.SessionID)
		if err != nil {
			return revived, err
		}
		if !live {
			continue
		}
		if _, changed, err := reactivator.ReactivateAgentControlAgent(ctx, record.AgentID); err != nil {
			return revived, err
		} else if changed {
			revived++
		}
	}
	return revived, nil
}

// localAgentSessionLiveAgain reports whether a terminal registry row's session
// is owned and running again. Restart recovery / explicit resume re-acquires
// the execution lease and moves the runtime state back to running; the registry
// row keeps its terminal status until the host revives it.
func (r *localActorRegistry) localAgentSessionLiveAgain(ctx context.Context, sessionID string) (bool, error) {
	if r == nil || r.Host == nil || r.Host.RuntimeStore == nil {
		return false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, nil
	}
	live, err := localAgentRegistryLeaseLive(ctx, r.Host.RuntimeStore, sessionID)
	if err != nil || !live {
		return false, err
	}
	state, err := r.loadLocalAgentRuntimeStatus(ctx, sessionID)
	if err != nil || state == nil {
		return false, err
	}
	switch state.Status {
	case runtimechat.SessionRunning, runtimechat.SessionRewinding:
		return true, nil
	default:
		return false, nil
	}
}

func (r *localActorRegistry) localAgentRegistryTerminalState(ctx context.Context, sessionID string) (terminal bool, stale bool, err error) {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return false, false, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	// 只需要「存在性 + state」：优先走元数据读取。
	//
	// 完整 Load 会把整段 prompt 投影反序列化进内存，而本函数每个对账轮次都要
	// 为注册表里的每条记录调用一次。pprof 实测（生产实例，运行 14h）把
	// 129 GB ScanColumn + 78 GB json.makeString 记在这条链上 —— 也就是
	// `Load → loadPromptMessages`，占该进程累计分配的 42.7%。
	//
	// 同包的 localAgentSessionBindingLookup（下方约 30 行）早已采用同一范式，
	// 这里补齐即可；未实现 SessionStorageMetadataReader 的存储自动回落。
	var session *runtimechat.Session
	if reader, ok := r.Host.SessionStore.(runtimechat.SessionStorageMetadataReader); ok {
		session, err = reader.LoadMetadata(ctx, sessionID)
	} else {
		session, err = r.Host.SessionStore.Load(ctx, sessionID)
	}
	if err == runtimechat.ErrSessionNotFound || session == nil {
		return true, true, nil
	}
	if err != nil {
		return false, false, err
	}
	if isClosedLocalAgentSession(session) {
		return true, false, nil
	}
	if r.Host.RuntimeStore == nil {
		return false, false, nil
	}
	state, err := r.loadLocalAgentRuntimeStatus(ctx, sessionID)
	if err != nil || state == nil {
		return false, false, err
	}
	if state.Status == runtimechat.SessionStopped {
		if staleLease, leaseErr := localAgentRegistryHasExpiredLease(ctx, r.Host.RuntimeStore, sessionID); leaseErr != nil {
			return false, false, leaseErr
		} else if staleLease {
			return true, true, nil
		}
		return true, false, nil
	}
	if state.Status != runtimechat.SessionRunning && state.Status != runtimechat.SessionRewinding {
		return false, false, nil
	}
	staleLease, err := localAgentRegistryHasExpiredLease(ctx, r.Host.RuntimeStore, sessionID)
	return staleLease, staleLease, err
}

func localAgentRegistryHasExpiredLease(ctx context.Context, runtimeStore runtimechat.RuntimeStateStore, sessionID string) (bool, error) {
	leaseStore, ok := runtimeStore.(runtimechat.SessionLeaseStore)
	if !ok || leaseStore == nil {
		return false, nil
	}
	lease, err := leaseStore.GetLease(ctx, strings.TrimSpace(sessionID))
	if err != nil || lease == nil {
		return false, err
	}
	return !lease.ExpiresAt.After(time.Now().UTC()), nil
}

// localAgentRegistryLeaseLive is the positive counterpart of
// localAgentRegistryHasExpiredLease: that helper reports "not expired" both for
// a valid lease and for no lease at all, while revival must prove the session is
// owned right now.
func localAgentRegistryLeaseLive(ctx context.Context, runtimeStore runtimechat.RuntimeStateStore, sessionID string) (bool, error) {
	leaseStore, ok := runtimeStore.(runtimechat.SessionLeaseStore)
	if !ok || leaseStore == nil {
		return false, nil
	}
	lease, err := leaseStore.GetLease(ctx, strings.TrimSpace(sessionID))
	if err != nil || lease == nil {
		return false, err
	}
	return lease.ExpiresAt.After(time.Now().UTC()), nil
}

// localAgentRuntimeStateClaimsProgress reports whether a durable runtime state
// still claims a live owner. Only then does an expired execution lease prove the
// owner is gone: an idle session legitimately holds no lease, so treating every
// lease-less state as abandoned would evict healthy children (G1 keeps the
// distinction).
func localAgentRuntimeStateClaimsProgress(status runtimechat.SessionStatus) bool {
	switch status {
	case runtimechat.SessionRunning, runtimechat.SessionRewinding, runtimechat.SessionStopped:
		return true
	default:
		return false
	}
}

func markLocalAgentSubtreeStale(ctx context.Context, store agentcontrol.AgentRegistryStore, record agentcontrol.AgentRecord, staleAt time.Time) error {
	if marker, ok := store.(agentcontrol.AgentStaleMarker); ok && marker != nil {
		_, err := marker.MarkAgentControlAgentSubtreeStale(ctx, record.RootSessionID, record.AgentPath, staleAt)
		return err
	}
	_, err := store.CloseAgentControlAgentSubtree(ctx, record.RootSessionID, record.AgentPath, staleAt)
	return err
}

func (r *localActorRegistry) closeStaleLocalAgentSessionBinding(ctx context.Context, store agentcontrol.AgentRegistryStore, record agentcontrol.AgentRecord) error {
	// Shared with the API runtime so both hosts resolve stale session bindings
	// identically (N2).
	return agentcontrol.CloseStaleAgentSessionBindings(ctx, store, record)
}

func sameLocalAgentBinding(left, right agentcontrol.AgentRecord) bool {
	return agentcontrol.SameAgentBinding(left, right)
}

func (r *localActorRegistry) existingLocalAgentRecord(ctx context.Context, store agentcontrol.AgentRegistryStore, record agentcontrol.AgentRecord) (agentcontrol.AgentRecord, bool, error) {
	if store == nil {
		return agentcontrol.AgentRecord{}, false, nil
	}
	if agentID := strings.TrimSpace(record.AgentID); agentID != "" {
		records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
			AgentID:       agentID,
			IncludeClosed: true,
			Limit:         1,
		})
		if err != nil {
			return agentcontrol.AgentRecord{}, false, err
		}
		if len(records) > 0 {
			return records[0].Normalize(), true, nil
		}
	}
	if rootSessionID, agentPath := strings.TrimSpace(record.RootSessionID), strings.TrimSpace(record.AgentPath); rootSessionID != "" && agentPath != "" {
		records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
			RootSessionID: rootSessionID,
			AgentPath:     agentPath,
			IncludeClosed: true,
			Limit:         1,
		})
		if err != nil {
			return agentcontrol.AgentRecord{}, false, err
		}
		if len(records) > 0 {
			return records[0].Normalize(), true, nil
		}
	}
	return agentcontrol.AgentRecord{}, false, nil
}

func (r *localActorRegistry) projectLocalAgentRecords(ctx context.Context) ([]agentcontrol.AgentRecord, error) {
	records := make([]agentcontrol.AgentRecord, 0)
	sessionRecords, err := r.projectLocalSessionAgentRecords(ctx)
	if err != nil {
		return nil, err
	}
	records = append(records, sessionRecords...)
	teamRecords, err := r.projectLocalTeamAgentRecords(ctx)
	if err != nil {
		return nil, err
	}
	records = append(records, teamRecords...)
	return dedupeLocalAgentRecords(records), nil
}

func (r *localActorRegistry) projectLocalSessionAgentRecords(ctx context.Context) ([]agentcontrol.AgentRecord, error) {
	sessions, err := r.listLocalAgentSessions(ctx)
	if err != nil {
		return nil, err
	}
	records := make([]agentcontrol.AgentRecord, 0, len(sessions)+1)
	roots := map[string]agentcontrol.AgentRecord{}
	for _, session := range sessions {
		if session == nil {
			continue
		}
		if changed, applyErr := r.applyTeamTeammateAgentContext(ctx, session); applyErr != nil {
			return nil, applyErr
		} else if changed && r.Host != nil && r.Host.SessionStore != nil {
			if err := r.Host.SessionStore.Update(ctx, session); err != nil {
				return nil, err
			}
		}
		sessionID := strings.TrimSpace(session.ID)
		if sessionID == "" {
			continue
		}
		rootID := localAgentRootSessionID(session, sessionID)
		if rootID == "" {
			continue
		}
		if _, exists := roots[rootID]; !exists {
			roots[rootID] = agentcontrol.AgentRecord{
				AgentID:       localRootAgentID(rootID),
				RootSessionID: rootID,
				SessionID:     rootID,
				AgentPath:     "/root",
				AgentType:     agentcontrol.AgentTypeRoot,
				Status:        agentcontrol.AgentStatusActive,
			}
		}
		if !isLocalAgentSession(session) {
			continue
		}
		parentSessionID := ""
		if value, ok := session.GetContext(toolbroker.AgentSessionContextParentSessionID); ok {
			if text, ok := value.(string); ok {
				parentSessionID = strings.TrimSpace(text)
			}
		}
		agentID := sessionID
		record := agentcontrol.AgentRecord{
			AgentID:         agentID,
			RootSessionID:   rootID,
			ParentAgentID:   localRootAgentID(rootID),
			ParentSessionID: parentSessionID,
			SessionID:       sessionID,
			AgentPath:       localAgentSessionPath(session),
			Depth:           localAgentSessionDepth(session),
			AgentType:       agentcontrol.AgentTypeChild,
			Workflow:        agentcontrol.WorkflowSpawnAgent,
			Status:          agentcontrol.AgentStatusActive,
		}
		if parentSessionID != "" && !strings.EqualFold(parentSessionID, rootID) {
			record.ParentAgentID = parentSessionID
		}
		if agentType := agentcontrol.ContextString(session, toolbroker.AgentSessionContextAgentType); agentType != "" {
			record.AgentType = agentType
		}
		toolbroker.ApplySpawnAgentRouteRecordContext(&record, session)
		if teamID := agentcontrol.ContextString(session, toolbroker.AgentSessionContextTeamID); teamID != "" {
			record.TeamID = teamID
			record.Workflow = agentcontrol.WorkflowSpawnTeam
		}
		if teammateID := agentcontrol.ContextString(session, toolbroker.AgentSessionContextTeammateID); teammateID != "" {
			record.TeammateID = teammateID
			record.Workflow = agentcontrol.WorkflowSpawnTeam
		}
		if record.TeamID != "" {
			record.AgentID = "team:" + record.TeamID + ":" + firstNonEmptyChatValue(record.TeammateID, sessionID)
			record.ParentAgentID = localRootAgentID(rootID)
		}
		if isClosedLocalAgentSession(session) {
			record.Status = agentcontrol.AgentStatusClosed
			closedAt := time.Now().UTC()
			record.ClosedAt = &closedAt
		}
		records = append(records, record)
	}
	for _, root := range roots {
		records = append(records, root)
	}
	return records, nil
}

func (r *localActorRegistry) projectLocalTeamAgentRecords(ctx context.Context) ([]agentcontrol.AgentRecord, error) {
	if r == nil || r.Host == nil || r.Host.TeamStore == nil {
		return nil, nil
	}
	teams, err := r.Host.TeamStore.ListTeams(ctx, team.TeamFilter{})
	if err != nil {
		return nil, err
	}
	records := make([]agentcontrol.AgentRecord, 0)
	for _, teamRecord := range teams {
		teamID := strings.TrimSpace(teamRecord.ID)
		if teamID == "" {
			continue
		}
		rootSessionID := firstNonEmptyChatValue(strings.TrimSpace(teamRecord.LeadSessionID), strings.TrimSpace(r.Host.baseRuntimeSessionID()))
		rootSessionIDIsSynthetic := false
		if rootSessionID == "" {
			rootSessionID = "team:" + teamID
			rootSessionIDIsSynthetic = true
		}
		rootSessionBinding := rootSessionID
		if rootSessionIDIsSynthetic {
			rootSessionBinding = ""
		}
		records = append(records, agentcontrol.AgentRecord{
			AgentID:       localRootAgentID(rootSessionID),
			RootSessionID: rootSessionID,
			SessionID:     rootSessionBinding,
			AgentPath:     "/root",
			AgentType:     agentcontrol.AgentTypeRoot,
			Status:        agentcontrol.AgentStatusActive,
		})
		teammates, err := r.Host.TeamStore.ListTeammates(ctx, teamID)
		if err != nil {
			return nil, err
		}
		for _, mate := range teammates {
			sessionID := strings.TrimSpace(mate.SessionID)
			if sessionID == "" {
				continue
			}
			path := agentcontrol.TeamTeammatePath(teamID, mate.ID, mate.Name, sessionID)
			agentID := "team:" + teamID + ":" + firstNonEmptyChatValue(strings.TrimSpace(mate.ID), sessionID)
			records = append(records, agentcontrol.AgentRecord{
				AgentID:         agentID,
				RootSessionID:   rootSessionID,
				ParentAgentID:   localRootAgentID(rootSessionID),
				ParentSessionID: rootSessionID,
				SessionID:       sessionID,
				AgentPath:       path,
				Depth:           1,
				AgentType:       firstNonEmptyChatValue(strings.TrimSpace(mate.Profile), agentcontrol.AgentTypeTeamTeammate),
				Nickname:        strings.TrimSpace(mate.Name),
				Workflow:        agentcontrol.WorkflowSpawnTeam,
				TeamID:          teamID,
				TeammateID:      strings.TrimSpace(mate.ID),
				Status:          agentcontrol.AgentStatusActive,
			})
		}
	}
	return records, nil
}

func dedupeLocalAgentRecords(records []agentcontrol.AgentRecord) []agentcontrol.AgentRecord {
	if len(records) == 0 {
		return nil
	}
	byID := make(map[string]agentcontrol.AgentRecord, len(records))
	ordered := make([]string, 0, len(records))
	for _, record := range records {
		record = record.Normalize()
		if record.AgentID == "" {
			continue
		}
		key := record.AgentID
		if _, exists := byID[key]; !exists {
			ordered = append(ordered, key)
		}
		if existing, exists := byID[key]; exists {
			if existing.Workflow == agentcontrol.WorkflowSpawnTeam && record.Workflow != agentcontrol.WorkflowSpawnTeam {
				continue
			}
			if existing.Closed() && !record.Closed() {
				continue
			}
		}
		byID[key] = record
	}
	out := make([]agentcontrol.AgentRecord, 0, len(ordered))
	for _, key := range ordered {
		out = append(out, byID[key])
	}
	return out
}

func (r *localActorRegistry) List(ctx context.Context, parentSessionID string, args toolbroker.ListAgentsArgs) (*toolbroker.AgentListResult, error) {
	baseSessionID := ""
	if r != nil && r.Host != nil {
		baseSessionID = r.Host.baseRuntimeSessionID()
	}
	parentSessionID = firstNonEmptyChatValue(strings.TrimSpace(parentSessionID), baseSessionID)
	// Scope is host-derived: resolve the caller to its main agent (the root
	// session of its tree) so a subagent defaults to its root's tree. The
	// model cannot name a scope (broker dispatch drops parent_session_id) and
	// an unresolvable caller fails closed instead of scanning every session.
	scopeSessionID := r.localAgentScopeSessionID(ctx, parentSessionID)
	if scopeSessionID == "" {
		return &toolbroker.AgentListResult{}, nil
	}
	agents, err := r.listLocalAgentStatusItems(ctx, scopeSessionID, args)
	if err != nil {
		return nil, err
	}
	// 统一观测面（2026-10-14）：subagent_spawn_batch 的子代理只写批任务账本、不落
	// SessionStore/注册表，subagent_list 此前对该派发方式恒为空；与 /agents
	// 选择器、subagent_wait 快照（batchTaskSnapshot）同一作用域纪律，把本会话的
	// 批任务行并入列表。path_prefix 收窄到子树时批任务行（无 agent 路径）不
	// 参与过滤命中，避免用合成路径误导 target 解析；终态行遵循 include_closed。
	if toolbroker.PathPrefixCoversWholeAgentTree(args.PathPrefix) {
		batchAgents, err := listLocalBatchAgentItems(ctx, r.Host, scopeSessionID, args.IncludeClosed)
		if err != nil {
			return nil, err
		}
		agents = toolbroker.MergeAgentStatusResults(agents, batchAgents)
	}
	return &toolbroker.AgentListResult{Agents: agents, Count: len(agents)}, nil
}

// listLocalAgentStatusItems 读取会话/注册表来源的子代理行（subagent_spawn 派发的
// 轻量会话）。subagent_spawn_batch 的账本来源由 List 统一合并，两种派发方式共用同一
// 去重与排序口径。
func (r *localActorRegistry) listLocalAgentStatusItems(ctx context.Context, scopeSessionID string, args toolbroker.ListAgentsArgs) ([]toolbroker.AgentStatusResult, error) {
	if store := r.localAgentRegistryStore(); store != nil {
		if err := r.materializeLocalAgentRegistry(ctx); err != nil {
			return nil, err
		}
		result, err := r.listLocalAgentsFromRegistry(ctx, scopeSessionID, args, store)
		if err != nil {
			return nil, err
		}
		if result != nil {
			return result.Agents, nil
		}
	}
	sessions, err := r.listLocalAgentSessions(ctx)
	if err != nil {
		return nil, err
	}
	for _, session := range sessions {
		changed, applyErr := r.applyTeamTeammateAgentContext(ctx, session)
		if applyErr != nil {
			return nil, applyErr
		}
		if changed {
			if err := r.Host.SessionStore.Update(ctx, session); err != nil {
				return nil, err
			}
		}
	}
	byID := make(map[string]*runtimechat.Session, len(sessions))
	for _, session := range sessions {
		if session != nil && strings.TrimSpace(session.ID) != "" {
			byID[strings.TrimSpace(session.ID)] = session
		}
	}

	rootSessionID := scopeSessionID
	if parent := byID[scopeSessionID]; parent != nil {
		rootSessionID = localAgentRootSessionID(parent, scopeSessionID)
	}
	if rootSessionID == "" {
		return nil, nil
	}
	pathPrefix := strings.TrimSpace(args.PathPrefix)
	agents := make([]toolbroker.AgentStatusResult, 0)
	for _, session := range sessions {
		if session == nil || !isLocalAgentSession(session) {
			continue
		}
		if !args.IncludeClosed && isClosedLocalAgentSession(session) {
			continue
		}
		if localAgentRootSessionID(session, "") != rootSessionID && !localAgentHasAncestor(session, scopeSessionID, byID) {
			continue
		}
		path := localAgentSessionPath(session)
		// 边界语义与 API 宿主（agentcontrol.AgentPathMatchesPrefix）一致：
		// /root/alpha 不匹配兄弟路径 /root/alpha2。
		if pathPrefix != "" && !agentcontrol.AgentPathMatchesPrefix(path, pathPrefix) {
			continue
		}
		snapshot, err := r.agentSnapshot(ctx, strings.TrimSpace(session.ID))
		if err != nil {
			return nil, err
		}
		if snapshot != nil {
			agents = append(agents, *snapshot)
		}
	}
	sort.SliceStable(agents, func(i, j int) bool {
		left := firstNonEmptyChatValue(agents[i].Path, agents[i].SessionID, agents[i].ID)
		right := firstNonEmptyChatValue(agents[j].Path, agents[j].SessionID, agents[j].ID)
		return left < right
	})
	return agents, nil
}

func (r *localActorRegistry) SendMessage(ctx context.Context, fromSessionID string, args toolbroker.AgentMessageArgs) (*toolbroker.AgentMessageResult, error) {
	return r.deliverAgentMessage(ctx, fromSessionID, args, false)
}

func (r *localActorRegistry) FollowupTask(ctx context.Context, fromSessionID string, args toolbroker.AgentMessageArgs) (*toolbroker.AgentMessageResult, error) {
	return r.deliverAgentMessage(ctx, fromSessionID, args, true)
}

func (r *localActorRegistry) deliverAgentMessage(ctx context.Context, fromSessionID string, args toolbroker.AgentMessageArgs, trigger bool) (*toolbroker.AgentMessageResult, error) {
	if r == nil || r.Host == nil {
		return nil, fmt.Errorf("runtime host not configured")
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(args.Target), strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("target is required")
	}
	resolvedSessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	sessionID = resolvedSessionID
	message := strings.TrimSpace(args.Message)
	if message == "" {
		return nil, fmt.Errorf("message is required")
	}
	// P0-3a/M5: v2 语义（默认关，关闭时本函数与灰度前逐字段一致）。
	v2 := r.Host.supervisionConfig.MessageSemanticsV2Enabled()
	toolName := toolbroker.ToolSubagentSend
	if trigger {
		toolName = toolbroker.ToolSubagentFollowup
	}
	if err := r.rejectLocalBatchTaskMessageTarget(ctx, toolName, sessionID); err != nil {
		return nil, err
	}
	if v2 && r.localAgentSessionTerminal(ctx, sessionID) {
		closedErr := toolbroker.AgentSessionClosedError(toolName, sessionID)
		r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
			FromSessionID:   fromSessionID,
			TargetSessionID: sessionID,
			Tool:            toolName,
			Status:          runtimechat.MailboxDeliveryStatusFailed,
			Error:           closedErr.Error(),
		})
		return nil, closedErr
	}
	if err := r.ensureSession(ctx, sessionID); err != nil {
		return nil, err
	}
	if trigger {
		r.bindLocalChildParentTurn(ctx, sessionID)
	}
	delivered := false
	triggered := false
	queued := false
	duplicate := false
	if trigger && !r.localAgentSessionBusy(ctx, sessionID) {
		if actor := r.localAgentActor(ctx, sessionID); actor != nil {
			state, ok := actor.StateSummary()
			if !ok || !state.Busy() {
				// 触发型投递同样是对目标会话的委派：调用方回合干净收尾（含挂起）
				// 不应取消目标会话刚启动的 run；显式中断/失败/deadline 仍传播。
				if err := actor.SubmitChildPromptAsync(ctx, message, r.localAgentRunMeta(ctx, sessionID)); err != nil {
					if v2 {
						r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
							FromSessionID:   fromSessionID,
							TargetSessionID: sessionID,
							Tool:            toolName,
							Status:          runtimechat.MailboxDeliveryStatusFailed,
							Error:           err.Error(),
						})
					}
					return nil, err
				}
				triggered = true
				// §6.12：触发型投递同样是把一次新 run 交给既有子会话——与
				// subagent_spawn 派发同语义，调用者的 turn 必须能在子会话终态前挂起
				// 等待；否则回合结束只会冻结 "Worked for …"，而子代理仍在跑
				// （真机 2026-09-30：subagent_resume + subagent_followup 的 turn 无挂起记录，
				// 状态行停在完成摘要）。仅对调用者自己树内的子会话登记义务。
				r.parkTriggeredChildObligation(ctx, fromSessionID, sessionID)
			}
		}
	}
	messageID := ""
	if !triggered {
		mail := toolbroker.BuildAgentMailboxMessage(fromSessionID, sessionID, message, trigger)
		if v2 {
			status := runtimechat.MailboxDeliveryStatusDelivered
			if trigger {
				status = runtimechat.MailboxDeliveryStatusQueued
			}
			runtimechat.AnnotateAgentMailboxDelivery(&mail, status, nil, false)
		}
		delivery, err := r.deliverLocalAgentMailboxEventResult(ctx, sessionID, mail)
		if err != nil {
			if v2 {
				r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
					FromSessionID:   fromSessionID,
					TargetSessionID: sessionID,
					Tool:            toolName,
					Status:          runtimechat.MailboxDeliveryStatusFailed,
					Error:           err.Error(),
				})
			}
			return nil, err
		}
		delivered = true
		duplicate = delivery.Duplicate
		messageID = localAgentMailboxEventMessageID(delivery)
		if v2 {
			queued = !triggered
		}
	}
	status, err := r.agentSnapshot(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if status != nil && triggered {
		status.Queued = true
	}
	result := &toolbroker.AgentMessageResult{
		TargetSessionID: sessionID,
		Delivered:       delivered || triggered,
		Triggered:       triggered,
		Status:          status,
	}
	if v2 {
		result.Queued = queued
		result.Duplicate = duplicate
		auditStatus := runtimechat.MailboxDeliveryStatusDelivered
		if queued {
			auditStatus = runtimechat.MailboxDeliveryStatusQueued
		}
		r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
			FromSessionID:   fromSessionID,
			TargetSessionID: sessionID,
			Tool:            toolName,
			MessageID:       messageID,
			Status:          auditStatus,
			Delivered:       result.Delivered,
			Queued:          result.Queued,
			Triggered:       result.Triggered,
			Duplicate:       result.Duplicate,
		})
	}
	return result, nil
}

// parkTriggeredChildObligation registers a triggered delivery (subagent_followup /
// subagent_send with trigger) as a durable obligation of the caller's current
// turn when the target is a child session inside the caller's own tree. It
// mirrors the dispatch-time park in Spawn (§6.12): a parent that hands new work
// to an existing child and then ends its turn must park instead of showing a
// frozen "Worked for …" while the child is still running.
//
// Cross-tree and team targets are never parked: their completion is not this
// turn's obligation, and the durable agent_session obligation would never
// settle on the caller's resume path. Best-effort by contract: a missing store,
// a missing identity row or a failed park write simply leaves the turn
// unparked (the I9 in-flight signal still covers the observable side).
func (r *localActorRegistry) parkTriggeredChildObligation(ctx context.Context, callerSessionID, targetSessionID string) {
	if r == nil || r.Host == nil {
		return
	}
	callerSessionID = strings.TrimSpace(callerSessionID)
	targetSessionID = strings.TrimSpace(targetSessionID)
	if callerSessionID == "" || targetSessionID == "" || strings.EqualFold(callerSessionID, targetSessionID) {
		return
	}
	store := r.localAgentRegistryStore()
	if store == nil {
		return
	}
	// IncludeClosed: a resumed child (subagent_resume + subagent_followup) keeps its
	// terminal identity row until the host revives it; the row is still the tree
	// evidence that this target is the caller's own child.
	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		AgentID:       targetSessionID,
		IncludeClosed: true,
		Limit:         1,
	})
	if err != nil || len(records) == 0 {
		return
	}
	record := records[0].Normalize()
	if record.Depth <= 0 {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(record.ParentSessionID), callerSessionID) {
		return
	}
	if record.IsTeamTeammate() {
		return
	}
	r.Host.markLocalAgentChildRunning(ctx, callerSessionID, targetSessionID)
	r.Host.parkLocalAgentChildObligationWithRestart(ctx, callerSessionID, targetSessionID, true)
}

// bindLocalChildParentTurn snapshots the caller's logical turn/episode onto the
// target child session before a triggered follow-up/input run starts. Completion
// projection can then route the terminal notification back to the exact parked
// episode instead of scanning every suspension by child id, and the terminal
// notification identity stays unique across child-session reuse.
func (r *localActorRegistry) bindLocalChildParentTurn(ctx context.Context, childSessionID string) {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return
	}
	turnID := strings.TrimSpace(agent.TurnIDFromContext(ctx))
	episodeID := strings.TrimSpace(agent.EpisodeIDFromContext(ctx))
	if turnID == "" && episodeID == "" {
		return
	}
	childSessionID = strings.TrimSpace(childSessionID)
	if childSessionID == "" {
		return
	}
	session, err := r.loadLocalAgentSessionMetadata(ctx, childSessionID)
	if err != nil || session == nil {
		return
	}
	changed := false
	if turnID != "" && strings.TrimSpace(localSessionContextString(session, toolbroker.AgentSessionContextParentTurnID)) != turnID {
		session.SetContext(toolbroker.AgentSessionContextParentTurnID, turnID)
		changed = true
	}
	if episodeID != "" && strings.TrimSpace(localSessionContextString(session, toolbroker.AgentSessionContextParentEpisodeID)) != episodeID {
		session.SetContext(toolbroker.AgentSessionContextParentEpisodeID, episodeID)
		changed = true
	}
	if changed {
		_ = r.Host.SessionStore.Update(ctx, session)
	}
}

func localSessionContextString(session *runtimechat.Session, key string) string {
	if session == nil {
		return ""
	}
	value, ok := session.GetContext(key)
	if !ok || value == nil {
		return ""
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

// deliverLocalAgentMailboxEventResult is deliverAgentMailboxEvent with the
// durable idempotency result, so callers can report duplicate=true (P0-3a).
func (r *localActorRegistry) deliverLocalAgentMailboxEventResult(ctx context.Context, sessionID string, mail team.MailMessage) (runtimechat.MailboxDeliveryResult, error) {
	if r == nil || r.Host == nil {
		return runtimechat.MailboxDeliveryResult{}, fmt.Errorf("runtime host not configured")
	}
	return runtimechat.DeliverMailboxEventFirstResult(ctx, r.Host.EventStore, r.Host.EventBus, r.deliverMailboxToActor, sessionID, mail)
}

// recordLocalAgentMailboxDeliveryAudit writes the best-effort parent-side
// delivery record (agent mailbox_delivery event). It never fails the delivery.
func (r *localActorRegistry) recordLocalAgentMailboxDeliveryAudit(ctx context.Context, audit runtimechat.MailboxDeliveryAudit) {
	if r == nil || r.Host == nil {
		return
	}
	// subagent_input 没有调用方会话身份（控制器接口不带 from），审计落在目标会话
	// 事件流；subagent_send/subagent_followup 落在发起方会话。
	sessionID := strings.TrimSpace(audit.FromSessionID)
	if sessionID == "" {
		sessionID = audit.TargetSessionID
	}
	runtimechat.AppendMailboxDeliveryAudit(ctx, r.Host.EventStore, r.Host.EventBus, sessionID, audit)
}

// localAgentMailboxEventMessageID extracts the durable message id assigned by
// the mailbox store (empty when the fallback live path was used).
func localAgentMailboxEventMessageID(delivery runtimechat.MailboxDeliveryResult) string {
	if delivery.Event.Payload == nil {
		return ""
	}
	value, _ := delivery.Event.Payload["message_id"].(string)
	return strings.TrimSpace(value)
}

// localAgentSessionTerminal reports whether the target child session is
// terminal (closed/archived). Terminal targets must return an explicit error
// instead of silently dropping the instruction (ADR-3).
func (r *localActorRegistry) localAgentSessionTerminal(ctx context.Context, sessionID string) bool {
	if r == nil || r.Host == nil {
		return false
	}
	if r.Host.SessionStore != nil {
		if session, err := r.loadLocalAgentSessionMetadata(ctx, sessionID); err == nil && session != nil {
			return isClosedLocalAgentSession(session)
		}
	}
	if snapshot, err := r.agentSnapshot(ctx, sessionID); err == nil && snapshot != nil {
		state := strings.ToLower(strings.TrimSpace(snapshot.SessionState))
		return state == string(runtimechat.StateClosed) || state == string(runtimechat.StateArchived)
	}
	return false
}

func (r *localActorRegistry) localAgentSessionBusy(ctx context.Context, sessionID string) bool {
	if r == nil || r.Host == nil {
		return false
	}
	if r.Host.SessionHub != nil {
		if actor, exists := r.Host.SessionHub.Get(strings.TrimSpace(sessionID)); exists && actor != nil {
			if state, ok := actor.StateSummary(); ok && state.Busy() {
				return true
			}
		}
	}
	if r.Host.RuntimeStore != nil {
		state, err := runtimechat.LoadRuntimeStateForInspection(ctx, r.Host.RuntimeStore, strings.TrimSpace(sessionID))
		if err == nil && localAgentActorBusy(state) {
			return true
		}
	}
	return false
}

func (r *localActorRegistry) localAgentActor(ctx context.Context, sessionID string) *runtimechat.SessionActor {
	if r == nil || r.Host == nil || r.Host.SessionHub == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if actor, ok := r.Host.SessionHub.Get(sessionID); ok && actor != nil {
		return actor
	}
	actor, err := r.Host.SessionHub.GetOrCreate(sessionID)
	if err != nil {
		return nil
	}
	return actor
}

func (r *localActorRegistry) localAgentRunMeta(ctx context.Context, sessionID string) *team.RunMeta {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return nil
	}
	session, err := r.loadLocalAgentSessionMetadata(ctx, sessionID)
	if err != nil || session == nil {
		return nil
	}
	// Child follow-up/resume must rebuild RunMeta from the child session only.
	// SpawnAgentRunMetaFromContext forces completion_requirement=none for
	// ordinary subagent_spawn children so a legacy complete_task context value
	// cannot re-enter the run.
	return toolbroker.SpawnAgentRunMetaFromContext(session)
}

func (r *localActorRegistry) deliverAgentMailboxEvent(ctx context.Context, sessionID string, mail team.MailMessage) error {
	if r == nil || r.Host == nil {
		return fmt.Errorf("runtime host not configured")
	}
	return runtimechat.DeliverMailboxEventFirst(ctx, r.Host.EventStore, r.Host.EventBus, r.deliverMailboxToActor, sessionID, mail)
}

func (r *localActorRegistry) deliverMailboxToActor(ctx context.Context, sessionID string, mail team.MailMessage) error {
	actor := r.localAgentActor(ctx, sessionID)
	if actor == nil {
		return fmt.Errorf("session hub not configured")
	}
	return actor.DeliverMailboxMessage(ctx, mail)
}

func (r *localActorRegistry) SendInput(ctx context.Context, args toolbroker.SendAgentInputArgs) (*toolbroker.AgentStatusResult, error) {
	if r == nil || r.Host == nil || r.Host.SessionHub == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	resolvedSessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	sessionID = resolvedSessionID
	message := strings.TrimSpace(args.Message)
	if message == "" {
		return nil, fmt.Errorf("message is required")
	}
	if err := r.rejectLocalBatchTaskMessageTarget(ctx, toolbroker.ToolSubagentInput, sessionID); err != nil {
		return nil, err
	}
	// P0-3a/M5: v2 语义（默认关）。关闭时保持灰度前的 busy 报错与立即提交行为。
	v2 := r.Host.supervisionConfig.MessageSemanticsV2Enabled()
	if v2 && r.localAgentSessionTerminal(ctx, sessionID) {
		closedErr := toolbroker.AgentSessionClosedError(toolbroker.ToolSubagentInput, sessionID)
		r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
			TargetSessionID: sessionID,
			Tool:            toolbroker.ToolSubagentInput,
			Status:          runtimechat.MailboxDeliveryStatusFailed,
			Error:           closedErr.Error(),
		})
		return nil, closedErr
	}
	if err := r.ensureSession(ctx, sessionID); err != nil {
		return nil, err
	}
	actor, err := r.Host.SessionHub.GetOrCreate(sessionID)
	if err != nil {
		return nil, err
	}
	busy := false
	busyStatus := ""
	if state, ok := actor.StateSummary(); ok {
		busy = state.Busy()
		busyStatus = string(state.Status)
	}
	// v2 的 busy 判定对齐 subagent_followup（hub 或 durable state 任一为 busy）。
	if v2 && !busy {
		busy = r.localAgentSessionBusy(ctx, sessionID)
	}
	if busy {
		interrupt := args.Interrupt != nil && *args.Interrupt
		if !interrupt {
			if v2 {
				// ADR-3: busy + interrupt=false 与 subagent_followup 同语义，
				// 排队投递（trigger_turn=true）而不是直接报错。
				mail := toolbroker.BuildAgentMailboxMessage("", sessionID, message, true)
				runtimechat.AnnotateAgentMailboxDelivery(&mail, runtimechat.MailboxDeliveryStatusQueued, nil, false)
				delivery, deliverErr := r.deliverLocalAgentMailboxEventResult(ctx, sessionID, mail)
				if deliverErr != nil {
					r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
						TargetSessionID: sessionID,
						Tool:            toolbroker.ToolSubagentInput,
						Status:          runtimechat.MailboxDeliveryStatusFailed,
						Error:           deliverErr.Error(),
					})
					return nil, deliverErr
				}
				result, snapshotErr := r.agentSnapshot(ctx, sessionID)
				if snapshotErr != nil {
					return nil, snapshotErr
				}
				if result != nil {
					result.Queued = true
					result.Delivered = true
					result.Duplicate = delivery.Duplicate
					// C3-7/AC-P2-7b：目标卡在审批上时 steer 不得绕过审批闸门——
					// 消息保持排队（审批解决、当前 run 结束后才注入），回执指向审批。
					if state, ok := actor.StateSummary(); ok && state.PendingApproval {
						result.NextAction = toolbroker.AgentSteerApprovalFirstNextAction(state.PendingApprovalID, state.PendingApprovalReason)
					}
				}
				r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
					TargetSessionID: sessionID,
					Tool:            toolbroker.ToolSubagentInput,
					MessageID:       localAgentMailboxEventMessageID(delivery),
					Status:          runtimechat.MailboxDeliveryStatusQueued,
					Delivered:       true,
					Queued:          true,
					Duplicate:       delivery.Duplicate,
				})
				return result, nil
			}
			return nil, fmt.Errorf("session is busy (%s)", busyStatus)
		}
		if err := actor.Interrupt(ctx); err != nil {
			return nil, err
		}
		if v2 {
			// 双宿主统一超时上限：等待旧 run 退出后再提交新 prompt。
			waited, waitErr := r.Wait(ctx, toolbroker.WaitAgentArgs{SessionID: sessionID, TimeoutMs: 5000})
			if waitErr != nil {
				return nil, waitErr
			}
			if waited != nil && waited.Agent != nil && waited.Agent.Status == string(runtimechat.SessionRunning) {
				return nil, fmt.Errorf("session is still running")
			}
		}
	}
	// 触发型 subagent_input/subagent_followup：目标会话的新 run 与调用方回合解耦，理由同上。
	if err := actor.SubmitChildPromptAsync(ctx, message, r.localAgentRunMeta(ctx, sessionID)); err != nil {
		if v2 {
			r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
				TargetSessionID: sessionID,
				Tool:            toolbroker.ToolSubagentInput,
				Status:          runtimechat.MailboxDeliveryStatusFailed,
				Error:           err.Error(),
			})
		}
		return nil, err
	}
	result, err := r.agentSnapshot(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	result.Queued = true
	if v2 {
		result.Delivered = true
		result.Triggered = true
		r.recordLocalAgentMailboxDeliveryAudit(ctx, runtimechat.MailboxDeliveryAudit{
			TargetSessionID: sessionID,
			Tool:            toolbroker.ToolSubagentInput,
			Status:          runtimechat.MailboxDeliveryStatusDelivered,
			Delivered:       true,
			Triggered:       true,
		})
	}
	return result, nil
}

func (r *localActorRegistry) ResolveApproval(ctx context.Context, args toolbroker.ResolveAgentApprovalArgs) (*toolbroker.AgentApprovalResult, error) {
	if r == nil || r.Host == nil || r.Host.SessionHub == nil {
		return nil, fmt.Errorf("session hub not configured")
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	requestID := strings.TrimSpace(args.RequestID)
	if requestID == "" {
		return nil, fmt.Errorf("request_id is required")
	}
	resolvedSessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	sessionID = resolvedSessionID
	if err := r.ensureSession(ctx, sessionID); err != nil {
		return nil, err
	}
	if session, loadErr := r.loadLocalAgentSessionMetadata(ctx, sessionID); loadErr == nil && isClosedLocalAgentSession(session) {
		return nil, fmt.Errorf("agent session %s is closed", sessionID)
	}
	actor, err := r.Host.SessionHub.GetOrCreate(sessionID)
	if err != nil {
		return nil, err
	}
	approveErr := actor.ApproveToolWithArgs(ctx, requestID, args.Allow, args.PatchedArgs)
	resolution, resumed := actor.ApprovalOutcome(requestID)
	// Expiry is a recorded outcome (tool result/event were settled) and must be
	// reported as resolution=expired rather than failing the command.
	if approveErr != nil && resolution != runtimechat.ApprovalResolutionExpired {
		return nil, approveErr
	}
	status, err := r.agentSnapshot(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	// A decision against an already-terminated run is recorded but never applied,
	// so it is reported as not allowed (P0-3).
	resolved := strings.TrimSpace(resolution) != ""
	allowed := args.Allow && resolved
	if toolbroker.ApprovalResolutionNotApplied(resolution) {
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

// Wait 是 subagent_wait 的账本外壳（plan §C3-4 统一返回契约）：等待前先读一次调用方
// （父会话）本 turn 的 obligation 账本，账本非空且已无待办时立即返回结果
// （AC-P2-4e，不空等）；否则按旧语义等待，并在返回结果上附账本视图与
// terminal_delta。mailbox-only 与状态快照两条分支共用这一外壳，返回契约一致。
func (r *localActorRegistry) Wait(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	return (toolbroker.AgentWaitFlow{
		Budget:          &r.localWaitBudget,
		BudgetLimit:     r.localAgentsConfig().MaxConsecutiveWaitWithoutProgress,
		Ledger:          r.localWaitLedger,
		TargetLedger:    r.localWaitTargetObligations,
		Wait:            r.waitForLocalAgentObserved,
		TerminalRead:    r.localTerminalWaitResults,
		TerminalJobRead: r.localTerminalWaitJob,
	}).Run(ctx, args)
}

func (r *localActorRegistry) waitForLocalAgentObserved(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if args.MailboxOnly {
		return r.waitForLocalAgentMailbox(ctx, args)
	}
	startedAt := time.Now()
	sessionIDs := normalizeLocalAgentWaitIDs(args)
	if len(sessionIDs) == 0 {
		return nil, fmt.Errorf("id is required")
	}
	// 2026-09-26 真机 E2E：派发回执最显眼的 id 是 batch id，父模型会直接
	// subagent_wait(batch_id)，而 batch id 既不是会话也不是 task id，旧路径只能
	// 报 target_not_found。先把 batch id 展开成它已早绑定 child_session_id 的
	// task 子会话，再走既有的解析/快照路径。
	expandedIDs, err := r.expandLocalBatchWaitTargets(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	sessionIDs = expandedIDs
	// 未绑定子会话的 durable 批任务：wait 的正确语义是继续等（绑定是异步的），
	// 而不是硬失败把模型推去换 id 重试。每轮重试解析；窗口内绑定即转入正常
	// 快照路径，始终解析不出的按 pending 返回（pending_count 不漏报）。
	unresolved := make(map[int]string)
	for index, sessionID := range sessionIDs {
		resolvedSessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionID)
		if err != nil {
			if isLocalTaskUnboundError(err) {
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
		resolution, err = agentcontrol.ResolveWaitTimeout(args.TimeoutMs, r.localWaitTimeoutPolicy())
		if err != nil {
			return nil, err
		}
		timeout = time.Duration(resolution.EffectiveMs) * time.Millisecond
	}
	// 2026-09-26 真机：startedAt 在入口就打，而窗口从 WithTimeout 起算，目标解析/
	// 订阅的 ~2.6s 被算进 waited_ms（请求 90000 → waited_ms 92617）。以 startedAt
	// 作 deadline 锚点：观测窗口与 waited_ms 同一把尺，"最多等 timeout_ms" 真实成立。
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
	wakeCh, unsubscribe := r.subscribeLocalAgentWaitEvents(waitCtx, sessionIDs)
	defer unsubscribe()
	for {
		// 未绑定任务每轮重试一次：绑定完成后当轮即转入正常快照路径。
		for index, target := range unresolved {
			resolvedSessionID, err := r.resolveLocalAgentTargetSessionID(waitCtx, target)
			if err != nil {
				if isLocalTaskUnboundError(err) {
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
			result, err := r.agentSnapshot(waitCtx, sessionID)
			if err != nil {
				return nil, err
			}
			if result == nil {
				continue
			}
			snapshots = append(snapshots, *result)
			if isLocalAgentWaitReady(result.Status) {
				readyCount++
				readyIDs = append(readyIDs, firstNonEmptyChatValue(result.ID, result.SessionID, sessionID))
				if matched == nil {
					cloned := *result
					matched = &cloned
				}
			} else {
				pendingIDs = append(pendingIDs, firstNonEmptyChatValue(result.ID, result.SessionID, sessionID))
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
		if r.localAgentSteerPendingInput() {
			// AC-P2-7e / AC-P2-4c：用户 steer/新输入到达 ⇒ 等待段立即结束并返回，
			// 交由父回合处理新输入；观测中的子代理继续运行（不取消、不谎报超时）。
			waitResult.Interrupted = true
			return toolbroker.FinalizeAgentWaitResult(waitResult, startedAt), nil
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				// AC-P2-7e / AC-P2-4c：调用方被 steer/ESC/interrupt 打断 ⇒ 立即返回，
				// 且不得谎报为观测窗口超时。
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

// localAgentSteerPendingInput reports whether the interactive caller has queued
// new input (a steer) while a wait segment is active. C3-4 constraint ③ /
// AC-P2-7e: new user input ends the wait segment instead of blocking on it.
func (r *localActorRegistry) localAgentSteerPendingInput() bool {
	if r == nil || r.Host == nil || r.Host.BaseSession == nil {
		return false
	}
	return chatInputQueueHasQueuedLines(r.Host.BaseSession)
}

// waitForLocalAgentMailbox bounds the mailbox observation window, then delegates
// to the resolved implementation so the effective window is echoed back.
func (r *localActorRegistry) waitForLocalAgentMailbox(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if args.Peek {
		return r.peekLocalAgentMailbox(ctx, args)
	}
	resolution, err := agentcontrol.ResolveWaitTimeout(args.TimeoutMs, r.localWaitTimeoutPolicy())
	if err != nil {
		return nil, err
	}
	args.TimeoutMs = resolution.EffectiveMs
	result, err := r.waitForLocalAgentMailboxResolved(ctx, args)
	if err != nil {
		return nil, err
	}
	return toolbroker.ApplyAgentWaitTimeout(result, resolution.RequestedMs, resolution.EffectiveMs, resolution.Clamped), nil
}

// peekLocalAgentMailbox performs one durable mailbox read without opening a wait
// window. It mirrors the first pass of waitForLocalAgentMailboxResolved so the
// peek contract uses the same mailbox substrate precedence and event filter.
func (r *localActorRegistry) peekLocalAgentMailbox(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if r == nil || r.Host == nil || r.Host.EventStore == nil {
		return nil, fmt.Errorf("event store not configured")
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID), r.Host.baseRuntimeSessionID())
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	startedAt := time.Now()
	if events, ok, _, err := r.listLocalAgentMailboxEvents(ctx, sessionID, args.AfterSeq, 64); err != nil {
		return nil, err
	} else if ok {
		if result := buildLocalAgentMailboxWaitResult(sessionID, events); result != nil {
			result.Peek = true
			return toolbroker.FinalizeAgentWaitResult(result, startedAt), nil
		}
	}
	events, err := r.Host.EventStore.ListEvents(ctx, sessionID, args.AfterSeq, 64)
	if err != nil {
		return nil, err
	}
	if result := buildLocalAgentMailboxWaitResult(sessionID, events); result != nil {
		result.Peek = true
		return toolbroker.FinalizeAgentWaitResult(result, startedAt), nil
	}
	return toolbroker.FinalizeAgentWaitResult(&toolbroker.AgentWaitResult{
		Peek: true,
	}, startedAt), nil
}

// localWaitLedger 读回**调用方自己**（父会话）本 turn 的 obligation 账本视图
// （plan §C3-4）：模型可见的行、等待段开始时的终态基线（terminal_delta 只报等待
// 期间完成的 obligation）、以及账本是否仍有非终态行。账本以宿主绑定的会话为准，
// 不能用等待参数里的 id——那是被等待的子会话。没有挂起记录、宿主未装配 durable
// 批次库或状态库、或读失败时一律返回空账本，等待退化为旧 mailbox 语义
// （plan §13.8：判读失败 fail-open，按"未挂起"处理，绝不丢输入也绝不谎报账本）。
// The fourth return value is the wait-budget key (session + parked turn id);
// it is empty whenever the ledger could not be read, in which case the budget
// stays disarmed (fail-open, same as the legacy mailbox semantics).
func (r *localActorRegistry) localWaitLedger(ctx context.Context) ([]toolbroker.AgentWaitObligation, []string, bool, string) {
	if r == nil || r.Host == nil || r.Host.SubagentBatches == nil || r.Host.RuntimeStore == nil {
		return nil, nil, false, ""
	}
	sessionID := strings.TrimSpace(r.Host.baseRuntimeSessionID())
	if sessionID == "" {
		return nil, nil, false, ""
	}
	state, err := r.Host.RuntimeStore.LoadState(ctx, sessionID)
	if err != nil || state == nil {
		return nil, nil, false, ""
	}
	// 挂起记录可能在 run 仍未结束时由派发方写入（subagent_spawn 派发即挂起、
	// 批次派发同理），所以先看挂起 turn，再回落到运行中的 CurrentTurnID：
	// 这样等待同一 turn 的 subagent_wait 在 run 内就能看到账本（否则只能等收尾）。
	turnID := strings.TrimSpace(state.SuspendedTurnID)
	if turnID == "" {
		turnID = strings.TrimSpace(state.CurrentTurnID)
	}
	if turnID == "" {
		return nil, nil, false, ""
	}
	record, ok, err := r.Host.SubagentBatches.GetTurnSuspension(ctx, sessionID, turnID)
	if err != nil || !ok || record == nil {
		return nil, nil, false, ""
	}
	rows, err := subagentbatch.BuildWaitLedgerWithResolvers(ctx, r.Host.SubagentBatches, record, r.Host.obligationResolvers())
	if err != nil || len(rows) == 0 {
		return nil, nil, false, ""
	}
	obligations, baseline, pending := localWaitObligationsFromRows(rows)
	return obligations, baseline, pending, sessionID + "|" + turnID
}

// localWaitObligationsFromRows 把账本行渲染成工具面契约的 obligations[] 视图；
// 挂起路径与"直出"路径共用同一渲染（与 API 宿主同口径）。
func localWaitObligationsFromRows(rows []subagentbatch.WaitLedgerRow) ([]toolbroker.AgentWaitObligation, []string, bool) {
	obligations := make([]toolbroker.AgentWaitObligation, 0, len(rows))
	baseline := make([]string, 0, len(rows))
	pending := false
	for _, row := range rows {
		obligation := toolbroker.AgentWaitObligation{
			ObligationID: row.ObligationID,
			SubjectKind:  row.SubjectKind,
			SubjectID:    row.SubjectID,
			State:        row.State,
			Terminal:     row.Terminal,
		}
		if !row.DeadlineAt.IsZero() {
			obligation.DeadlineAt = row.DeadlineAt.UTC().Format(time.RFC3339)
		}
		obligations = append(obligations, obligation)
		if row.Terminal {
			baseline = append(baseline, row.ObligationID)
		} else {
			pending = true
		}
	}
	return obligations, baseline, pending
}

// localWaitTargetObligations 在"无挂起记录"场景下把调用方显式等待的目标直接投影
// 成 obligations[]（doc1 §7.9 剩余②）：目标（batch id / task id / 子会话 id）先
// 映射到所属批次，再走与挂起路径同源的 BuildWaitLedger；只覆盖调用方 wait 的
// 目标，不扫描会话全部批次。预算键保持为空（直出行没有挂起 turn 可挂靠，预算
// 仍 fail-open 不武装）；账本读失败同样 fail-open，不改变等待窗口的可用性。
func (r *localActorRegistry) localWaitTargetObligations(ctx context.Context, args toolbroker.WaitAgentArgs) ([]toolbroker.AgentWaitObligation, []string, bool) {
	if r == nil || r.Host == nil || r.Host.SubagentBatches == nil {
		return nil, nil, false
	}
	ids := normalizeLocalAgentWaitIDs(args)
	if len(ids) == 0 {
		return nil, nil, false
	}
	parentSessionID := strings.TrimSpace(r.Host.baseRuntimeSessionID())
	if parentSessionID == "" {
		return nil, nil, false
	}
	batchIDs := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	add := func(batchID string) {
		batchID = strings.TrimSpace(batchID)
		if batchID == "" {
			return
		}
		if _, exists := seen[batchID]; exists {
			return
		}
		seen[batchID] = struct{}{}
		batchIDs = append(batchIDs, batchID)
	}
	for _, id := range ids {
		if batch, ok, err := subagentbatch.FindBatchByIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, id); err != nil {
			return nil, nil, false
		} else if ok {
			add(batch.BatchID)
			continue
		}
		if _, batchID, ok, err := subagentbatch.FindTaskByIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, id); err != nil {
			return nil, nil, false
		} else if ok {
			add(batchID)
			continue
		}
		if _, batchID, ok, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, id); err != nil {
			return nil, nil, false
		} else if ok {
			add(batchID)
		}
	}
	if len(batchIDs) == 0 {
		return nil, nil, false
	}
	rows, err := subagentbatch.BuildWaitLedger(ctx, r.Host.SubagentBatches, &subagentbatch.TurnSuspension{
		SessionID:     parentSessionID,
		ObligationIDs: batchIDs,
	})
	if err != nil || len(rows) == 0 {
		return nil, nil, false
	}
	return localWaitObligationsFromRows(rows)
}

// localWaitBudgetKey returns the calling turn's active-wait budget key (session
// + parked turn id). Unlike localWaitLedger it does not require a batch
// suspension record: the key belongs to the parked turn, and a turn can be
// parked on team obligations as well — team_wait shares this counter and key
// with subagent_wait (plan §16.3 同口径). Fail-open: an unreadable store or an
// unparked turn yields an empty key, which leaves the budget disarmed.
func (r *localActorRegistry) localWaitBudgetKey(ctx context.Context) (string, int) {
	if r == nil || r.Host == nil || r.Host.RuntimeStore == nil {
		return "", 0
	}
	sessionID := strings.TrimSpace(r.Host.baseRuntimeSessionID())
	if sessionID == "" {
		return "", 0
	}
	state, err := r.Host.RuntimeStore.LoadState(ctx, sessionID)
	if err != nil || state == nil {
		return "", 0
	}
	turnID := strings.TrimSpace(state.SuspendedTurnID)
	if turnID == "" {
		return "", 0
	}
	return sessionID + "|" + turnID, r.localAgentsConfig().MaxConsecutiveWaitWithoutProgress
}

// BudgetVerdict implements toolbroker.WaitSegmentBudget for the broker-side
// team_wait path: same key and counter as the subagent_wait ledger shell above.
func (r *localActorRegistry) BudgetVerdict(ctx context.Context) (consecutive, limit int, active, exhausted bool) {
	key, limit := r.localWaitBudgetKey(ctx)
	if key == "" {
		return 0, limit, false, false
	}
	consecutive, exhausted = r.localWaitBudget.Exhausted(key, limit)
	return consecutive, limit, true, exhausted
}

// ObserveWaitSegment implements toolbroker.WaitSegmentBudget for team_wait.
func (r *localActorRegistry) ObserveWaitSegment(ctx context.Context, progress bool) (consecutive, limit int, active, exhausted bool) {
	key, limit := r.localWaitBudgetKey(ctx)
	if key == "" {
		return 0, limit, false, false
	}
	consecutive, exhausted = r.localWaitBudget.Observe(key, progress, limit)
	return consecutive, limit, true, exhausted
}

func (r *localActorRegistry) waitForLocalAgentMailboxResolved(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	if r == nil || r.Host == nil || r.Host.EventStore == nil {
		return nil, fmt.Errorf("event store not configured")
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID), r.Host.baseRuntimeSessionID())
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	startedAt := time.Now()
	timeout := time.Duration(args.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		defaultWaitMs := r.localAgentsConfig().DefaultWaitTimeoutMs
		if defaultWaitMs <= 0 {
			defaultWaitMs = int((30 * time.Second).Milliseconds())
		}
		timeout = time.Duration(defaultWaitMs) * time.Millisecond
	}
	// 与主等待段同锚点（见 waitForLocalAgentObserved）：waited_ms 与窗口同一把尺。
	waitCtx, cancel := context.WithDeadline(ctx, startedAt.Add(timeout))
	defer cancel()
	wakeCh, unsubscribe := r.subscribeLocalAgentMailboxEvents(waitCtx, sessionID)
	defer unsubscribe()
	for {
		if events, ok, hasMailboxRows, err := r.listLocalAgentMailboxEvents(waitCtx, sessionID, args.AfterSeq, 64); err != nil {
			return nil, err
		} else if ok {
			if result := buildLocalAgentMailboxWaitResult(sessionID, events); result != nil {
				return toolbroker.FinalizeAgentWaitResult(result, startedAt), nil
			}
			if hasMailboxRows {
				select {
				case <-waitCtx.Done():
					return toolbroker.FinalizeAgentWaitResult(&toolbroker.AgentWaitResult{TimedOut: true}, startedAt), nil
				case <-wakeCh:
				case <-time.After(500 * time.Millisecond):
				}
				continue
			}
		}
		events, err := r.Host.EventStore.ListEvents(waitCtx, sessionID, args.AfterSeq, 64)
		if err != nil {
			return nil, err
		}
		if result := buildLocalAgentMailboxWaitResult(sessionID, events); result != nil {
			return toolbroker.FinalizeAgentWaitResult(result, startedAt), nil
		}
		select {
		case <-waitCtx.Done():
			return toolbroker.FinalizeAgentWaitResult(&toolbroker.AgentWaitResult{TimedOut: true}, startedAt), nil
		case <-wakeCh:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (r *localActorRegistry) subscribeLocalAgentWaitEvents(ctx context.Context, sessionIDs []string) (<-chan struct{}, func()) {
	if r == nil || r.Host == nil || len(sessionIDs) == 0 {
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
	if watcher, ok := r.Host.EventStore.(runtimechat.EventWatcherStore); ok && watcher != nil {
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
						if !isLocalAgentWaitWakeEvent(event.Type) {
							continue
						}
						wake()
					}
				}
			}(sessionID, eventCh)
		}
	}
	if r.Host.EventBus == nil {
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
		if !isLocalAgentWaitWakeEvent(event.Type) {
			return
		}
		wake()
	}
	unsubscribeBus := r.Host.EventBus.SubscribeCancelable("", handler)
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
func (r *localActorRegistry) ReadEvents(ctx context.Context, args toolbroker.ReadAgentEventsArgs) (*toolbroker.AgentEventsResult, error) {
	if args.WaitMs > 0 {
		resolution, err := agentcontrol.ResolveWaitTimeout(args.WaitMs, r.localWaitTimeoutPolicy())
		if err != nil {
			return nil, err
		}
		args.WaitMs = resolution.EffectiveMs
	}
	return r.readEventsResolved(ctx, args)
}

func (r *localActorRegistry) readEventsResolved(ctx context.Context, args toolbroker.ReadAgentEventsArgs) (*toolbroker.AgentEventsResult, error) {
	if r == nil || r.Host == nil || r.Host.EventStore == nil {
		return nil, fmt.Errorf("event store not configured")
	}
	sessionID := firstNonEmptyChatValue(strings.TrimSpace(args.ID), strings.TrimSpace(args.SessionID))
	if sessionID == "" {
		sessionID = r.Host.baseRuntimeSessionID()
	}
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	if !args.MailboxOnly {
		resolvedSessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		sessionID = resolvedSessionID
	}
	return (toolbroker.AgentEventsFlow{
		Resolve: r.resolveLocalAgentTargetSessionID,
		Subscribe: func(readCtx context.Context, sid string, mailboxOnly bool) (<-chan struct{}, func()) {
			if mailboxOnly {
				return r.subscribeLocalAgentMailboxEvents(readCtx, sid)
			}
			return r.subscribeLocalAgentReadEvents(readCtx, sid)
		},
		List: func(readCtx context.Context, sid string, after int64, limit int) ([]runtimeevents.Event, error) {
			return r.Host.EventStore.ListEvents(readCtx, sid, after, limit)
		},
		ListMailbox: func(readCtx context.Context, sid string, after int64, limit int) ([]runtimeevents.Event, bool, bool, error) {
			return r.listLocalAgentMailboxEvents(readCtx, sid, after, limit)
		},
		FilterMailbox: filterLocalAgentMailboxWaitEvents,
		Build:         buildLocalAgentEventsResult,
		Unread: func(ctx context.Context, sid string, after int64) int {
			return r.localAgentEventsUnreadCount(ctx, sid, after)
		},
	}).Run(ctx, sessionID, args)
}

func filterLocalAgentMailboxWaitEvents(events []runtimeevents.Event) []runtimeevents.Event {
	filtered := make([]runtimeevents.Event, 0, len(events))
	for _, event := range events {
		if !isLocalAgentMailboxWaitEvent(event) {
			continue
		}
		filtered = append(filtered, event)
	}
	return filtered
}

func (r *localActorRegistry) listLocalAgentMailboxEvents(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]runtimeevents.Event, bool, bool, error) {
	if r == nil || r.Host == nil || r.Host.EventStore == nil {
		return nil, false, false, nil
	}
	messages, ok, hasMailboxRows, err := runtimechat.ListMailboxAgentControlFirst(ctx, r.Host.EventStore, sessionID, afterSeq, limit)
	if err != nil {
		return nil, ok, false, err
	}
	if !ok {
		return nil, false, false, nil
	}
	return localAgentMailboxMessagesToEvents(sessionID, messages), true, hasMailboxRows, nil
}

func localAgentMailboxMessagesToEvents(sessionID string, messages []team.MailMessage) []runtimeevents.Event {
	events := make([]runtimeevents.Event, 0, len(messages))
	for _, message := range messages {
		event := runtimechat.NewMailboxReceivedEvent(sessionID, message)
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

func (r *localActorRegistry) subscribeLocalAgentMailboxEvents(ctx context.Context, sessionID string) (<-chan struct{}, func()) {
	if r == nil || r.Host == nil {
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
	if mailCh, unwatch, ok := runtimechat.WatchMailboxAgentControlFirst(ctx, r.Host.EventStore, sessionID); ok {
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
	if watcher, ok := r.Host.EventStore.(runtimechat.EventWatcherStore); ok && watcher != nil {
		eventCh, unwatch := watcher.WatchEvents(ctx, sessionID)
		unsubscribes = append(unsubscribes, unwatch)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case event := <-eventCh:
					if strings.EqualFold(strings.TrimSpace(event.SessionID), sessionID) && isLocalAgentMailboxWaitEvent(event) {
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
	return r.subscribeLocalAgentReadEvents(ctx, sessionID)
}

func (r *localActorRegistry) subscribeLocalAgentReadEvents(ctx context.Context, sessionID string) (<-chan struct{}, func()) {
	if r == nil || r.Host == nil {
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
	if watcher, ok := r.Host.EventStore.(runtimechat.EventWatcherStore); ok && watcher != nil {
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
	if r.Host.EventBus == nil {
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
	unsubscribeBus := r.Host.EventBus.SubscribeCancelable("", handler)
	return wakeCh, func() {
		if unsubscribeStore != nil {
			unsubscribeStore()
		}
		if unsubscribeBus != nil {
			unsubscribeBus()
		}
	}
}

func (r *localActorRegistry) Close(ctx context.Context, sessionID string) (*toolbroker.AgentStatusResult, error) {
	target := strings.TrimSpace(sessionID)
	if target == "" {
		return nil, fmt.Errorf("id is required")
	}
	if r == nil || r.Host == nil || r.closeCallerSessionID(ctx) == "" {
		return nil, fmt.Errorf("caller session is required for subagent_close")
	}
	caller := r.closeCallerSessionID(ctx)
	primary, err := toolbroker.ResolveAgentBatchCloseTarget(ctx, r.Host.SubagentBatches, caller, target)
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
		targetSessionID, closeIDs, err = r.resolveLocalAgentCloseTargets(ctx, target)
		if err != nil {
			return nil, err
		}
	}
	root := r.localAgentScopeSessionID(ctx, caller)
	closeIDs, batchTargets, err = toolbroker.ExpandAgentBatchCloseSessions(ctx, r.Host.SubagentBatches, r.localAgentRegistryStore(), root, closeIDs, batchTargets)
	if err != nil {
		return nil, err
	}
	if len(batchTargets) > 0 {
		coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
			Store: r.Host.SubagentBatches, Emitter: localSubagentBatchEmitter(r.Host),
			TerminalSink: localSubagentBatchTerminalSink(r.Host), LifecycleProjector: localSubagentBatchLifecycleProjector(r.Host),
		})
		if err := toolbroker.RequestAgentBatchClose(ctx, coordinator, batchTargets); err != nil {
			return nil, err
		}
	}
	closedIDs := make([]string, 0, len(closeIDs))
	for _, closeID := range closeIDs {
		closeID = strings.TrimSpace(closeID)
		if closeID == "" {
			continue
		}
		var runtimeSession *runtimechat.Session
		if r != nil && r.Host != nil && r.Host.SessionStore != nil {
			if session, loadErr := r.Host.SessionStore.Load(ctx, closeID); loadErr == nil && session != nil {
				runtimeSession = session
			}
		}
		// Retire pending decisions and stop the actor (self-stop safe) before
		// marking the durable session closed. This also disarms supervision
		// monitors and wakes whose delivery target is about to disappear.
		r.stopLocalAgentForTerminalState(ctx, closeID, runtimeSession)
		if runtimeSession != nil {
			// Best-effort isolation cleanup before marking closed.
			_ = r.cleanupLocalSpawnIsolation(ctx, runtimeSession)
			runtimeSession.UpdateState(runtimechat.StateClosed)
			_ = r.Host.SessionStore.Update(ctx, runtimeSession)
		}
		closedIDs = append(closedIDs, closeID)
	}
	result := &toolbroker.AgentStatusResult{ID: target, Status: string(runtimechat.SessionStopped)}
	if primary == nil {
		result, err = r.agentSnapshot(ctx, targetSessionID)
		if err != nil {
			return nil, err
		}
	}
	result.ClosedCount = len(closedIDs)
	result.ClosedSessionIDs = closedIDs
	if err := toolbroker.ApplyAgentBatchCloseReceipt(ctx, r.Host.SubagentBatches, batchTargets, primary, result); err != nil {
		return nil, err
	}
	if err := toolbroker.CloseScopedAgentSessionIdentities(ctx, r.localAgentRegistryStore(), root, closedIDs); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *localActorRegistry) resolveLocalAgentCloseTargets(ctx context.Context, target string) (string, []string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", nil, fmt.Errorf("id is required")
	}
	if r == nil || r.Host == nil || r.closeCallerSessionID(ctx) == "" {
		return "", nil, fmt.Errorf("caller session is required for subagent_close")
	}
	scope := r.localAgentScopeSessionID(ctx, r.closeCallerSessionID(ctx))
	if targetSessionID, closeIDs, ok, err := r.resolveLocalAgentCloseTargetsFromRegistry(ctx, target); err != nil || ok {
		return targetSessionID, closeIDs, err
	}
	if targetSessionID, closeIDs, ok, err := r.resolveLocalAgentCloseTargetsFromBatch(ctx, target); err != nil || ok {
		return targetSessionID, closeIDs, err
	}
	var sessions []*runtimechat.Session
	var err error
	userID := ""
	if r.Host.SessionStore != nil {
		caller, loadErr := r.Host.SessionStore.Load(ctx, r.closeCallerSessionID(ctx))
		if loadErr != nil && !stderrors.Is(loadErr, runtimechat.ErrSessionNotFound) {
			return "", nil, loadErr
		}
		if caller != nil {
			userID = strings.TrimSpace(caller.UserID)
		}
	}
	if userID != "" {
		sessions, err = r.Host.SessionStore.List(ctx, userID)
	} else {
		sessions, err = r.listLocalAgentSessions(ctx)
	}
	if err != nil {
		return "", nil, err
	}
	for _, session := range sessions {
		changed, applyErr := r.applyTeamTeammateAgentContext(ctx, session)
		if applyErr != nil {
			return "", nil, applyErr
		}
		if changed {
			if err := r.Host.SessionStore.Update(ctx, session); err != nil {
				return "", nil, err
			}
		}
	}
	scoped := sessions[:0]
	for _, session := range sessions {
		if session != nil && localAgentRootSessionID(session, "") == scope {
			scoped = append(scoped, session)
		}
	}
	sessions = scoped
	byID := make(map[string]*runtimechat.Session, len(sessions))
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
		path := localAgentSessionPath(session)
		if strings.EqualFold(target, path) {
			targetSessionID = sessionID
			targetPath = path
			break
		}
	}
	targetSession := byID[targetSessionID]
	if targetPath == "" && targetSession != nil {
		targetPath = localAgentSessionPath(targetSession)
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
		if session == nil || !isLocalAgentSession(session) {
			continue
		}
		sessionID := strings.TrimSpace(session.ID)
		if sessionID == "" || strings.EqualFold(sessionID, targetSessionID) {
			continue
		}
		if targetPath != "" && strings.HasPrefix(localAgentSessionPath(session), strings.TrimRight(targetPath, "/")+"/") {
			add(sessionID)
			continue
		}
		if targetSessionID != "" && localAgentHasAncestor(session, targetSessionID, byID) {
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

func (r *localActorRegistry) resolveLocalAgentCloseTargetsFromRegistry(ctx context.Context, target string) (string, []string, bool, error) {
	if r == nil || r.Host == nil {
		return "", nil, false, nil
	}
	if err := r.materializeLocalAgentRegistry(ctx); err != nil {
		return "", nil, false, err
	}
	scope := r.localAgentScopeSessionID(ctx, r.closeCallerSessionID(ctx))
	record, ok, err := toolbroker.ResolveScopedCloseAgentRecord(ctx, r.localAgentRegistryStore(), scope, target)
	if err != nil || !ok {
		return "", nil, ok, err
	}
	store := r.localAgentRegistryStore()
	if store == nil {
		return "", nil, false, nil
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
	targetPath := strings.TrimRight(strings.TrimSpace(record.AgentPath), "/")
	for _, item := range records {
		itemPath := strings.TrimSpace(item.AgentPath)
		if targetPath != "" && itemPath != targetPath && !strings.HasPrefix(itemPath, targetPath+"/") {
			continue
		}
		sessionID := strings.TrimSpace(item.SessionID)
		if sessionID == "" {
			continue
		}
		key := strings.ToLower(sessionID)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		closeIDs = append(closeIDs, sessionID)
	}
	targetSessionID := firstNonEmptyChatValue(record.SessionID, record.AgentID, target)
	if len(closeIDs) == 0 && targetSessionID != "" {
		closeIDs = append(closeIDs, targetSessionID)
	}
	return targetSessionID, closeIDs, true, nil
}

// resolveLocalAgentCloseTargetsFromBatch resolves a subagent_spawn_batch batch id
// (the `batch_*` receipt) to every child session of that batch, so one
// subagent_close call converges the whole batch instead of N calls (F6).
//
// Unknown ids fall through; store errors propagate. An unbound task/batch is
// still a valid durable close target even when no session can be stopped yet.
func (r *localActorRegistry) resolveLocalAgentCloseTargetsFromBatch(ctx context.Context, target string) (string, []string, bool, error) {
	if r == nil || r.Host == nil || r.Host.SubagentBatches == nil {
		return "", nil, false, nil
	}
	resolved, err := toolbroker.ResolveAgentBatchCloseTarget(ctx, r.Host.SubagentBatches, r.closeCallerSessionID(ctx), target)
	if err != nil || resolved == nil {
		return "", nil, false, err
	}
	if len(resolved.SessionIDs) == 0 {
		return target, nil, true, nil
	}
	return resolved.SessionIDs[0], resolved.SessionIDs, true, nil
}

func (r *localActorRegistry) closeCallerSessionID(ctx context.Context) string {
	if caller := strings.TrimSpace(toolctx.SessionID(ctx)); caller != "" {
		return caller // runtime-stamped, never a model argument
	}
	if r != nil && r.Host != nil {
		return strings.TrimSpace(r.Host.baseRuntimeSessionID())
	}
	return ""
}

func (r *localActorRegistry) resolveLocalAgentRecord(ctx context.Context, target string, includeClosed bool) (agentcontrol.AgentRecord, bool, error) {
	store := r.localAgentRegistryStore()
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

func (r *localActorRegistry) resolveLocalAgentTargetSessionID(ctx context.Context, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return target, nil
	}
	if r.localAgentRegistryStore() != nil {
		if err := r.materializeLocalAgentRegistry(ctx); err != nil {
			return "", err
		}
		if record, ok, err := r.resolveLocalAgentRecord(ctx, target, false); err != nil || ok {
			if err != nil {
				return "", err
			}
			if sessionID := strings.TrimSpace(record.SessionID); sessionID != "" {
				return sessionID, nil
			}
		}
	}
	// G4 / H7（解析侧）：批任务 id → 子会话。派发回执只给 task id，生产侧已在运行期
	// 把 child_session_id 早绑定写进 task 行；没有这一步，`subagent_wait(task_id)` /
	// `subagent_events(task_id)` 在运行期只能报 missing / 0 events。
	if childSessionID, ok, err := r.resolveLocalTaskChildSessionID(ctx, target); err != nil || ok {
		if err != nil {
			return "", err
		}
		return childSessionID, nil
	}
	if !strings.HasPrefix(target, "/") {
		return target, nil
	}
	sessions, err := r.listLocalAgentSessions(ctx)
	if err != nil {
		return "", err
	}
	for _, session := range sessions {
		changed, applyErr := r.applyTeamTeammateAgentContext(ctx, session)
		if applyErr != nil {
			return "", applyErr
		}
		if changed {
			if err := r.Host.SessionStore.Update(ctx, session); err != nil {
				return "", err
			}
		}
	}
	for _, session := range sessions {
		if session == nil {
			continue
		}
		if strings.EqualFold(target, localAgentSessionPath(session)) {
			if sessionID := strings.TrimSpace(session.ID); sessionID != "" {
				return sessionID, nil
			}
		}
	}
	return "", fmt.Errorf("unknown agent path: %s", target)
}

// localTaskUnboundError 表示 durable 批任务已派发但尚未绑定子会话（绑定是异步的）。
// wait 类工具必须把它当 pending 继续等待，而不是硬失败把模型推去换 id 重试；
// read/send 类工具仍按硬错误处理——不存在的会话无法读写。
type localTaskUnboundError struct {
	taskID  string
	status  subagentbatch.TaskStatus
	batchID string
}

func (e *localTaskUnboundError) Error() string {
	return fmt.Sprintf(
		"batch task %s is %s but has no child session bound yet (batch %s); retry shortly or pass the child session id",
		e.taskID, e.status, e.batchID,
	)
}

// isLocalTaskUnboundError 报告错误是否来自"批任务已派发但尚未绑定子会话"。
func isLocalTaskUnboundError(err error) bool {
	var unbound *localTaskUnboundError
	return stderrors.As(err, &unbound)
}

// resolveLocalTaskChildSessionID 把 durable 批任务 id 解析成子会话 id（G4 / H7）。
// 只查调用方父会话自己的批次（不得由模型指定会话、不得跨会话取身份）；任务已派发
// 但尚未绑定子会话时返回 *localTaskUnboundError（可执行状态，不是 missing）。
func (r *localActorRegistry) resolveLocalTaskChildSessionID(ctx context.Context, taskID string) (string, bool, error) {
	if r == nil || r.Host == nil || r.Host.SubagentBatches == nil {
		return "", false, nil
	}
	parentSessionID := strings.TrimSpace(r.Host.baseRuntimeSessionID())
	if parentSessionID == "" {
		return "", false, nil
	}
	task, batchID, ok, err := subagentbatch.FindTaskByIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, taskID)
	if err != nil || !ok {
		return "", false, err
	}
	childSessionID := strings.TrimSpace(task.ChildSessionID)
	if childSessionID == "" {
		if task.Status.Terminal() {
			// 派发前失败（如 single-writer 策略拒绝）的任务永远不会绑定子会话。
			// 硬错 "retry shortly" 会把模型推入无意义的重试；按"未知 id"原样透传，
			// 让 snapshot 的账本投影给出可读的失败观测（与 API 宿主同口径）。
			return "", false, nil
		}
		return "", false, &localTaskUnboundError{taskID: taskID, status: task.Status, batchID: batchID}
	}
	return childSessionID, true, nil
}

// expandLocalBatchWaitTargets 把 dispatch batch id 展开为其 task 的 child
// session。非 batch id 原样保留（未知 id 仍由既有 target_not_found 指引兜底）；
// 批次存在但尚无任务绑定子会话时也保留 batch id，让上游给出"批次还没派发"的
// 诚实状态，而不是静默空等。只读取调用方父会话自己的批次。
func (r *localActorRegistry) expandLocalBatchWaitTargets(ctx context.Context, ids []string) ([]string, error) {
	if r == nil || r.Host == nil || r.Host.SubagentBatches == nil || len(ids) == 0 {
		return ids, nil
	}
	parentSessionID := strings.TrimSpace(r.Host.baseRuntimeSessionID())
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
		batch, ok, err := subagentbatch.FindBatchByIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			add(id)
			continue
		}
		tasks, err := r.Host.SubagentBatches.ListTasks(ctx, batch.BatchID)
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

// rejectLocalBatchTaskMessageTarget 拒绝把 send 类工具（subagent_send /
// subagent_followup / subagent_input）对准 durable 批任务子会话：批任务 worker 没有
// mailbox/输入通道，放行只会让 ensureSession 伪造会话行、或为 followup 起一次
// 重复运行。作用域与 batchTaskSnapshot 一致：只扫本会话自己的批次，不跨会话取身份。
func (r *localActorRegistry) rejectLocalBatchTaskMessageTarget(ctx context.Context, toolName, target string) error {
	if r == nil || r.Host == nil || r.Host.SubagentBatches == nil {
		return nil
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil
	}
	parentSessionID := strings.TrimSpace(r.Host.baseRuntimeSessionID())
	if parentSessionID == "" {
		return nil
	}
	task, batchID, ok, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, target)
	if err != nil || !ok {
		return err
	}
	return toolbroker.AgentBatchTaskNotMessageableError(toolName, target, batchID, task.TaskID)
}

// batchTaskSnapshot 把「子代理会话 id」或「批任务 id」投影成可等待 / 可读的状态行
// （2026-09-26 真机 E2E）：生产里子代理运行**不落 SessionStore**——身份
// （child_session_id 早绑定）与结果只写在批任务行上，因此 subagent_wait(task_id)
// 解析出的子会话 id 在会话库里永远是 missing。回退到账本行才是权威；派发前失败
// （或无论何时都没有绑定）的任务没有 child_session_id，再按 task id 兜一次，
// 让父代理拿到失败观测而不是 target_not_found。
func (r *localActorRegistry) batchTaskSnapshot(ctx context.Context, id string) (*toolbroker.AgentStatusResult, bool, error) {
	if r == nil || r.Host == nil || r.Host.SubagentBatches == nil {
		return nil, false, nil
	}
	parentSessionID := strings.TrimSpace(r.Host.baseRuntimeSessionID())
	if parentSessionID == "" {
		return nil, false, nil
	}
	task, batchID, ok, err := subagentbatch.FindTaskByChildSessionIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, id)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		task, batchID, ok, err = subagentbatch.FindTaskByIDInParentSession(ctx, r.Host.SubagentBatches, parentSessionID, id)
		if err != nil || !ok {
			return nil, false, err
		}
	}
	return localBatchTaskStatusResult(id, batchID, task), true, nil
}

// localBatchTaskStatusResult 把账本行映射成 AgentStatusResult：终态任务映射到
// idle/stopped（wait 的就绪集合据此判定），非终态映射 running（继续等待）。
// 结果摘要走 Output，失败原因走 Error——与真实子会话快照的读取口径一致。
func localBatchTaskStatusResult(childSessionID, batchID string, task subagentbatch.SubagentTaskRecord) *toolbroker.AgentStatusResult {
	execution := subagentbatch.ExecutionStatusFromTask(task.Status)
	status := string(runtimechat.SessionRunning)
	switch execution {
	case subagentbatch.ExecutionSucceeded:
		status = string(runtimechat.SessionIdle)
	case subagentbatch.ExecutionFailed, subagentbatch.ExecutionCanceled,
		subagentbatch.ExecutionTimedOut, subagentbatch.ExecutionOrphaned:
		status = string(runtimechat.SessionStopped)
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

func (r *localActorRegistry) Resume(ctx context.Context, sessionID string) (*toolbroker.AgentStatusResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("id is required")
	}
	resolvedSessionID, err := r.resolveLocalAgentTargetSessionID(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	sessionID = resolvedSessionID
	if err := r.ensureSession(ctx, sessionID); err != nil {
		return nil, err
	}
	// Resume from durable history carries the same prompt-cache lineage marker
	// as the API controller. Empty/child sessions without stored history are a
	// no-op inside the shared helper.
	if r.Host != nil && r.Host.SessionStore != nil {
		runtimehost.StampResumeCacheLineage(ctx, localResumeLineageSessionStore{SessionStorage: r.Host.SessionStore}, sessionID, func(err error) {
			logpkg.Warnf("local agent resume: persist cache lineage resume stamp for %s failed: %v", sessionID, err)
		})
	}
	if _, err := r.Host.SessionHub.GetOrCreate(sessionID); err != nil {
		return nil, err
	}
	// 恢复即复位：会话重新被持有后，stale/closed 行必须回到 active，否则
	// /agents 与父会话把运行中的子代理报成已结束。账本写入失败不回滚已经生效
	// 的 resume；下一次 materialize 的 revival sweep 会再次收敛该行。
	if store := r.localAgentRegistryStore(); store != nil {
		if reactivator, ok := store.(agentcontrol.AgentReactivator); ok && reactivator != nil {
			_, _, _ = reactivator.ReactivateAgentControlAgent(ctx, sessionID)
		}
	}
	// 完成订阅是进程内存态、只在 spawn 时登记：重启后 resume 的子会话必须重建，
	// 否则它再次结束时 mailbox/通知/wake 都不会产生（2026-09-30 现场缺口）。
	if r.Host.SessionStore != nil {
		if session, loadErr := r.loadLocalAgentSessionMetadata(ctx, sessionID); loadErr == nil && session != nil {
			if parentSessionID := localChildParentSessionID(session); parentSessionID != "" {
				r.subscribeLocalAgentCompletion(parentSessionID, session)
			}
		}
	}
	return r.agentSnapshot(ctx, sessionID)
}

func (r *localActorRegistry) agentSnapshot(ctx context.Context, sessionID string) (*toolbroker.AgentStatusResult, error) {
	return r.agentSnapshotWithTerminalRead(ctx, sessionID, false)
}

func (r *localActorRegistry) agentSnapshotWithTerminalRead(ctx context.Context, sessionID string, terminalRead bool) (*toolbroker.AgentStatusResult, error) {
	result := &toolbroker.AgentStatusResult{
		ID:          sessionID,
		SessionID:   sessionID,
		ExecutionID: sessionID,
		Status:      "missing",
	}
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return result, nil
	}
	session, err := r.loadLocalAgentSessionMetadata(ctx, sessionID)
	if err != nil {
		if err == runtimechat.ErrSessionNotFound {
			// 子代理会话不落 SessionStore：先回退到批任务账本行（真机 E2E 缺口）。
			if taskResult, ok, taskErr := r.batchTaskSnapshot(ctx, sessionID); taskErr != nil {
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
		result.Path = localAgentSessionPath(session)
		result.Depth = localAgentSessionDepth(session)
		if value, ok := session.GetContext(toolbroker.AgentSessionContextAgentType); ok {
			if text, ok := value.(string); ok {
				result.AgentType = strings.TrimSpace(text)
			}
		}
		toolbroker.ApplySpawnAgentRouteStatusContext(result, session)
		if err := r.enrichAgentTeamProjection(ctx, session, result); err != nil {
			return nil, err
		}
		messages := session.GetMessages()
		for i := len(messages) - 1; i >= 0; i-- {
			if terminalRead && messages[i].Role == "user" {
				break
			}
			if result.LastMessageRole == "" {
				result.LastMessageRole = strings.TrimSpace(messages[i].Role)
				result.LastMessagePreview = truncateLocalAgentStatusPreview(messages[i].Content)
			}
			if messages[i].Role == "assistant" {
				result.Output = strings.TrimSpace(messages[i].Content)
				break
			}
		}
		result.Status = string(runtimechat.SessionIdle)
	}
	hasActorState := false
	if r.Host.SessionHub != nil {
		if actor, ok := r.Host.SessionHub.Get(sessionID); ok && actor != nil {
			state, exists := actor.StateSummary()
			if exists {
				applyLocalAgentRuntimeState(result, state)
				hasActorState = true
			}
		}
	}
	if !hasActorState && r.Host.RuntimeStore != nil {
		var state *runtimechat.RuntimeState
		var err error
		if terminalRead {
			state, err = r.Host.RuntimeStore.LoadState(ctx, sessionID)
		} else {
			state, err = runtimechat.LoadRuntimeStateForInspection(ctx, r.Host.RuntimeStore, sessionID)
		}
		if err != nil {
			return nil, err
		}
		if state != nil {
			applyLocalAgentRuntimeState(result, state.Summary())
		}
	}
	// The runtime record is the canonical execution state. A stale
	// session.State=closed or idle fallback must never relabel a still-running
	// actor; once runtime evidence exists it wins.
	result.ExecutionID = firstNonEmptyChatValue(strings.TrimSpace(result.ExecutionID), sessionID)
	return result, nil
}

func applyLocalAgentRuntimeState(result *toolbroker.AgentStatusResult, state runtimechat.RuntimeStateSummary) {
	agentstatus.ApplyRuntimeState(result, state)
}

func (r *localActorRegistry) enrichAgentTeamProjection(ctx context.Context, session *runtimechat.Session, result *toolbroker.AgentStatusResult) error {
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
	if r == nil || r.Host == nil || r.Host.TeamStore == nil {
		return nil
	}
	if result.TeamID == "" || result.TeammateID == "" {
		record, teammate, err := team.FindTeammateBySession(ctx, r.Host.TeamStore, session.ID)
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
	task, err := team.ActiveAgentControlTaskRecordForAssignee(ctx, r.Host.TeamStore, result.TeamID, result.TeammateID)
	if err != nil {
		return err
	}
	if task != nil {
		result.CurrentTaskID = strings.TrimSpace(task.ID)
		result.CurrentTaskStatus = strings.TrimSpace(task.Status)
	}
	return nil
}

func normalizeLocalAgentWaitIDs(args toolbroker.WaitAgentArgs) []string {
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

func (r *localActorRegistry) enforceLocalAgentSpawnLimits(ctx context.Context, parentSession *runtimechat.Session, parentSessionID string, childDepth int) error {
	limits := r.localAgentsConfig()
	if limits.MaxDepth > 0 && childDepth > limits.MaxDepth {
		parentDepth := childDepth - 1
		return runtimeerrors.Newf(
			runtimeerrors.ErrAgentSpawnDepthLimit,
			"agent spawn depth limit reached before child creation: parent_session_id=%q parent_depth=%d requested_child_depth=%d max_depth=%d; next_action=complete_locally_or_use_team_run — continue the work in the current agent, reuse an existing child, or create a Team Run; do not retry the same subagent_spawn",
			strings.TrimSpace(parentSessionID), parentDepth, childDepth, limits.MaxDepth,
		)
	}
	// P2-8 语义收敛：agents.maxThreads=0 表示“未设置”（回退内置默认 6），
	// 仅 -1 是显式不限；超限文案统一附带 next_action 与 active 子会话摘要。
	maxThreads, unlimited := agentcontrol.ResolveMaxThreads(limits.MaxThreads, runtimecfg.DefaultRuntimeConfig().Agents.MaxThreads)
	if unlimited {
		return nil
	}
	rootSessionID := localAgentRootSessionID(parentSession, parentSessionID)
	if store := r.localAgentRegistryStore(); store != nil {
		if err := r.materializeLocalAgentRegistry(ctx); err != nil {
			return err
		}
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
		observations := r.observeLocalQuotaChildren(ctx, children)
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
			// 释放口径的人读面：闸门拒付文案是操作者/模型直接读到的一行，
			// 因此给中文结论而不是 `reclaimed=3 reclaimed_rows=3
			// reclaim_reasons=session_terminal` 这样的机器计数；计数仍在
			// agent.reclaimed payload 与 /debug 里（见 reclaim.go Summary）。
			if human := outcome.HumanSummary(); human != "" {
				extras = append(extras, human)
			}
			if reclaimErr != nil {
				extras = append(extras, "reclaim_error="+reclaimErr.Error())
			}
			if outcome.Reclaimed() > 0 {
				// P2-8 方案 4：回收动作进入产品事件流（父会话），/debug 与
				// 前端下钻据此解释“子会话为何消失、是谁回收的”。
				r.recordLocalAgentReclaim(ctx, parentSessionID, rootSessionID, agentcontrol.ReclaimSourceSpawnGate, outcome)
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
	count, err := r.countLocalAgentTree(ctx, rootSessionID)
	if err != nil {
		return err
	}
	if count >= maxThreads {
		return runtimeerrors.New(runtimeerrors.ErrAgentThreadLimit, agentcontrol.ThreadLimitMessage(maxThreads, count, nil))
	}
	return nil
}

// observeLocalQuotaChildren mirrors the API host projection: durable child rows
// plus this host's session/actor liveness. Children parked on approval, input
// or background jobs are protected; only provably gone/terminal containers (or,
// with the opt-in policy, long-idle ones) become reclaimable. A container whose
// execution lease expired while its durable state still claims progress — the
// crash signature — is marked stale so the shared policy can reclaim it instead
// of leaving a dead child holding quota forever.
func (r *localActorRegistry) observeLocalQuotaChildren(ctx context.Context, records []agentcontrol.AgentRecord) []agentcontrol.ReclaimObservation {
	observations := make([]agentcontrol.ReclaimObservation, 0, len(records))
	for _, record := range records {
		observation := agentcontrol.ReclaimObservation{
			AgentID:           record.AgentID,
			AgentPath:         record.AgentPath,
			SessionID:         record.SessionID,
			Status:            record.Status,
			RegistryUpdatedAt: record.UpdatedAt,
		}
		sessionID := strings.TrimSpace(record.SessionID)
		if sessionID != "" && r != nil && r.Host != nil && r.Host.SessionStore != nil {
			session, err := r.loadLocalAgentSessionMetadata(ctx, sessionID)
			switch {
			case err != nil:
				if stderrors.Is(err, runtimechat.ErrSessionNotFound) || strings.Contains(strings.ToLower(err.Error()), "not found") {
					observation.SessionMissing = true
				}
			case session == nil:
				observation.SessionMissing = true
			default:
				if session.State == runtimechat.StateClosed || session.State == runtimechat.StateArchived {
					observation.SessionTerminal = true
				}
				observation.SessionIdleSince = session.ActivityAt()
			}
		}
		if sessionID != "" {
			actorLive := false
			if r.Host != nil && r.Host.SessionHub != nil {
				if actor, ok := r.Host.SessionHub.Get(sessionID); ok && actor != nil {
					// An actor live in this process owns the session; its lease is
					// renewed by the owner, so the container is never stale.
					actorLive = true
					if state, exists := actor.StateSummary(); exists {
						if state.Busy() || state.PendingTool || state.ActiveJobCount > 0 {
							observation.SessionBusy = true
						}
					}
				}
			}
			if r.Host != nil && r.Host.RuntimeStore != nil {
				if state, err := runtimechat.LoadRuntimeStateForInspection(ctx, r.Host.RuntimeStore, sessionID); err == nil && state != nil {
					summary := state.Summary()
					if summary.Busy() || summary.PendingTool || summary.ActiveJobCount > 0 {
						observation.SessionBusy = true
					}
					if !actorLive && !observation.SessionMissing && !observation.SessionTerminal && localAgentRuntimeStateClaimsProgress(state.Status) {
						if staleLease, leaseErr := localAgentRegistryHasExpiredLease(ctx, r.Host.RuntimeStore, sessionID); leaseErr == nil && staleLease {
							observation.SessionStale = true
						}
					}
				}
			}
		}
		observations = append(observations, observation)
	}
	return observations
}

func (r *localActorRegistry) localAgentsConfig() runtimecfg.AgentsConfig {
	if r == nil || r.Host == nil {
		return runtimecfg.NormalizeAgentsConfig(runtimecfg.AgentsConfig{})
	}
	runtimeConfig := r.Host.RuntimeConfig
	if runtimeConfig == nil && r.Host.Bootstrap != nil {
		runtimeConfig = r.Host.Bootstrap.Config()
	}
	if runtimeConfig == nil {
		return runtimecfg.NormalizeAgentsConfig(runtimecfg.AgentsConfig{})
	}
	// 与 API 宿主同口径、同解析点（runtimecfg.NormalizeAgentsConfig）：本函数不再持有
	// 「全零才回退」的字段清单，避免两宿主清单漂移与新增字段漏改。
	return runtimecfg.NormalizeAgentsConfig(runtimeConfig.Agents)
}

// localWaitTimeoutPolicy maps the agents config onto the shared wait-window
// bounds resolver used by the local subagent_wait / subagent_events paths.
func (r *localActorRegistry) localWaitTimeoutPolicy() agentcontrol.WaitTimeoutPolicy {
	cfg := r.localAgentsConfig()
	return agentcontrol.WaitTimeoutPolicy{
		DefaultMs: cfg.DefaultWaitTimeoutMs,
		MinMs:     cfg.MinWaitTimeoutMs,
		MaxMs:     cfg.MaxWaitTimeoutMs,
		Mode:      cfg.WaitTimeoutMode,
	}
}

func (r *localActorRegistry) countLocalAgentTree(ctx context.Context, rootSessionID string) (int, error) {
	sessions, err := r.listLocalAgentSessions(ctx)
	if err != nil {
		return 0, err
	}
	byID := make(map[string]*runtimechat.Session, len(sessions))
	for _, session := range sessions {
		if session != nil && strings.TrimSpace(session.ID) != "" {
			byID[strings.TrimSpace(session.ID)] = session
		}
	}
	count := 0
	for _, session := range sessions {
		if session == nil || !isLocalAgentSession(session) || isClosedLocalAgentSession(session) {
			continue
		}
		if rootSessionID == "" || localAgentRootSessionID(session, "") == rootSessionID || localAgentHasAncestor(session, rootSessionID, byID) {
			count++
		}
	}
	return count, nil
}

func (r *localActorRegistry) listLocalAgentSessions(ctx context.Context) ([]*runtimechat.Session, error) {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return nil, nil
	}
	userID := strings.TrimSpace(r.Host.SessionUser)
	if userID == "" && r.Host.BaseSession != nil {
		userID = strings.TrimSpace(r.Host.BaseSession.SessionUserID)
	}
	if userID == "" {
		userID = "agent"
	}
	return r.Host.SessionStore.List(ctx, userID)
}

func localAgentChildDepth(parent *runtimechat.Session) int {
	return agentcontrol.ChildDepth(parent)
}

func localAgentSessionDepth(session *runtimechat.Session) int {
	return agentcontrol.SessionDepth(session)
}

func localAgentRootSessionID(session *runtimechat.Session, fallback string) string {
	sessionID := ""
	if session != nil {
		sessionID = session.ID
	}
	return agentcontrol.RootSessionID(session, sessionID, fallback)
}

// localAgentScopeSessionID resolves a host-supplied caller session id to the
// main agent (tree root) it belongs to, so a subagent's default scope is its
// root session's tree instead of its own container id. The root is read from
// the durable session context (agent_root_session_id); when the session cannot
// be loaded the caller id is used as-is, and an empty caller id returns "" so
// callers fail closed.
func (r *localActorRegistry) localAgentScopeSessionID(ctx context.Context, sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return sessionID
	}
	session, err := r.loadLocalAgentSessionMetadata(ctx, sessionID)
	if err != nil || session == nil {
		return sessionID
	}
	return localAgentRootSessionID(session, sessionID)
}

func localAgentChildPath(parent *runtimechat.Session, sessionID string) string {
	parentID := ""
	if parent != nil {
		parentID = parent.ID
	}
	return agentcontrol.ChildPath(parent, parentID, sessionID, parent != nil && isLocalAgentSession(parent))
}

func localAgentSessionPath(session *runtimechat.Session) string {
	sessionID := ""
	if session != nil {
		sessionID = session.ID
	}
	return agentcontrol.SessionPath(session, sessionID, isLocalAgentSession(session))
}

func (r *localActorRegistry) applyTeamTeammateAgentContext(ctx context.Context, session *runtimechat.Session) (bool, error) {
	if r == nil || r.Host == nil || r.Host.TeamStore == nil || session == nil {
		return false, nil
	}
	sessionID := strings.TrimSpace(session.ID)
	if sessionID == "" {
		return false, nil
	}
	teams, err := r.Host.TeamStore.ListTeams(ctx, team.TeamFilter{})
	if err != nil {
		return false, err
	}
	for _, record := range teams {
		teamID := strings.TrimSpace(record.ID)
		if teamID == "" {
			continue
		}
		teammates, err := r.Host.TeamStore.ListTeammates(ctx, teamID)
		if err != nil {
			return false, err
		}
		for _, mate := range teammates {
			if !strings.EqualFold(strings.TrimSpace(mate.SessionID), sessionID) {
				continue
			}
			leadSessionID := strings.TrimSpace(record.LeadSessionID)
			if leadSessionID == "" {
				leadSessionID = strings.TrimSpace(r.Host.baseRuntimeSessionID())
			}
			changed := false
			if leadSessionID != "" {
				changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextParentSessionID, leadSessionID) || changed
				changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextRootSessionID, leadSessionID) || changed
			}
			changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextTeamID, teamID) || changed
			changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextTeammateID, mate.ID) || changed
			path := agentcontrol.TeamTeammatePath(teamID, mate.ID, mate.Name, sessionID)
			changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextPath, path) || changed
			changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextDepth, 1) || changed
			if profile := strings.TrimSpace(mate.Profile); profile != "" {
				changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextAgentType, profile) || changed
				changed = applyLocalTeammateAgentdefSessionDefaults(session, profile) || changed
			}
			if err := r.upsertTeamTeammateAgentRecord(ctx, record, mate, session, leadSessionID, path); err != nil {
				return false, err
			}
			return changed, nil
		}
	}
	return false, nil
}

// applyLocalTeammateAgentdefSessionDefaults projects portable agentdef
// permission_mode / read_only onto a teammate session when not already set.
// Explicit session values win; task runs still force complete_task via RunMeta.
func applyLocalTeammateAgentdefSessionDefaults(session *runtimechat.Session, profile string) bool {
	if session == nil {
		return false
	}
	profile = strings.TrimSpace(profile)
	if !agentdef.IsPortableAgentName(profile) {
		return false
	}
	workspaceRoot := ""
	if path := agentcontrol.ContextString(session, toolbroker.AgentSessionContextWorktreePath); path != "" {
		workspaceRoot = path
	} else if path := agentcontrol.ContextString(session, sessionmeta.WorkspacePath); path != "" {
		workspaceRoot = path
	}
	profileRoot := ""
	// ChatSession-backed sessions may store ProfileRoot only on the host session;
	// discovery still works from project/user/builtin roots.
	defaults, ok := agentdef.PortableSessionDefaults(profile, agentdefDiscoverOptions(workspaceRoot, profileRoot, nil))
	if !ok {
		return false
	}
	changed := false
	if defaults.PermissionMode != "" {
		if existing := strings.TrimSpace(agentcontrol.ContextString(session, toolbroker.AgentSessionContextPermissionMode)); existing == "" {
			changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextPermissionMode, defaults.PermissionMode) || changed
		}
	}
	if defaults.HasReadOnly && defaults.ReadOnly {
		if _, ok := runtimeSessionContextBool(session, toolbroker.AgentSessionContextReadOnly); !ok {
			changed = setLocalAgentSessionContextIfChanged(session, toolbroker.AgentSessionContextReadOnly, true) || changed
		}
	}
	return changed
}

func (r *localActorRegistry) upsertTeamTeammateAgentRecord(ctx context.Context, record team.Team, mate team.Teammate, session *runtimechat.Session, leadSessionID, path string) error {
	store := r.localAgentRegistryStore()
	if store == nil || session == nil {
		return nil
	}
	sessionID := strings.TrimSpace(session.ID)
	teamID := strings.TrimSpace(record.ID)
	rootSessionID := firstNonEmptyChatValue(strings.TrimSpace(leadSessionID), strings.TrimSpace(record.LeadSessionID))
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
		AgentID:       localRootAgentID(rootSessionID),
		RootSessionID: rootSessionID,
		SessionID:     rootSessionBinding,
		AgentPath:     "/root",
		AgentType:     agentcontrol.AgentTypeRoot,
		Status:        agentcontrol.AgentStatusActive,
	}); err != nil {
		return err
	}
	agentID := "team:" + teamID + ":" + firstNonEmptyChatValue(strings.TrimSpace(mate.ID), sessionID)
	_, err := store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID:         agentID,
		RootSessionID:   rootSessionID,
		ParentAgentID:   localRootAgentID(rootSessionID),
		ParentSessionID: rootSessionID,
		SessionID:       sessionID,
		AgentPath:       path,
		Depth:           1,
		AgentType:       firstNonEmptyChatValue(strings.TrimSpace(mate.Profile), agentcontrol.AgentTypeTeamTeammate),
		Nickname:        strings.TrimSpace(mate.Name),
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		TeamID:          teamID,
		TeammateID:      strings.TrimSpace(mate.ID),
		Status:          agentcontrol.AgentStatusActive,
	})
	return err
}

func setLocalAgentSessionContextIfChanged(session *runtimechat.Session, key string, value interface{}) bool {
	return agentcontrol.SetContextIfChanged(session, key, value)
}

func sanitizeLocalAgentPathSegment(value string) string {
	return agentcontrol.SanitizePathSegment(value)
}

func isLocalAgentSession(session *runtimechat.Session) bool {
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

func isClosedLocalAgentSession(session *runtimechat.Session) bool {
	if session == nil {
		return false
	}
	return session.State == runtimechat.StateClosed || session.State == runtimechat.StateArchived
}

// loadLocalAgentSessionMetadata 只读会话元数据（状态 + Metadata.Context），
// **不解码历史**。
//
// 存在的理由：本文件的 agent registry 有一大批调用点只需要 State、root/parent
// 身份、depth 或 Metadata.Context 里的 worktree/isolation 键，却使用了完整
// `SessionStore.Load`。`Load` 会把整段 prompt 投影 `json.Unmarshal` 进内存，
// 而实测（compact 后的大会话，投影仅 1.66 MB / 528 行）这条链在**单次启动**
// 就吃掉 1.36 GB / 98.25% 的累计分配 —— 因为它被对账轮次 × registry 记录数
// 反复调用，每次重新解码同一批会话。
//
// 语义：LoadMetadata 与 Load 的「存在性 + 状态 + 元数据」完全一致，只是
// History 为空、HistoryLoaded=false（见 sqlite_storage.go LoadMetadata 注释）。
// 因此**只能用于不读 History 的调用点**；要改写历史（Update）时必须用 Load。
//
// 未实现 SessionStorageMetadataReader 的存储自动回退到 Load，行为不变。
func (r *localActorRegistry) loadLocalAgentSessionMetadata(ctx context.Context, sessionID string) (*runtimechat.Session, error) {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return nil, runtimechat.ErrSessionNotFound
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, runtimechat.ErrSessionNotFound
	}
	if reader, ok := r.Host.SessionStore.(runtimechat.SessionStorageMetadataReader); ok {
		return reader.LoadMetadata(ctx, sessionID)
	}
	return r.Host.SessionStore.Load(ctx, sessionID)
}

// loadLocalAgentRuntimeStatus 只读运行时状态的标量投影（status / turn / head）。
//
// 存在的理由：`LoadState` 会解码 9 个 JSON 列，其中 `stable_tool_surface_json`
// 平均 70 KB、最大 131 KB（全库 117.5 MB）。注册表对账、lease 存活判定、
// 终态判定**只关心 state.Status**，却为每 session 付一次工具面解码。
//
// pprof 实测（compact 会话冷启动）：`LoadState` 占 188.9 MB / 28.5%。
//
// 未实现 RuntimeStateStatusReader 的 store 自动回退 LoadState，行为不变。
func (r *localActorRegistry) loadLocalAgentRuntimeStatus(ctx context.Context, sessionID string) (*runtimechat.RuntimeState, error) {
	if r == nil || r.Host == nil || r.Host.RuntimeStore == nil {
		return nil, nil
	}
	return loadRuntimeStatusFrom(r.Host.RuntimeStore, ctx, sessionID)
}

// loadRuntimeStatus 是 host 侧的同义封装（与 localActorRegistry 版本共用实现）。
func (h *localChatRuntimeHost) loadRuntimeStatus(ctx context.Context, sessionID string) (*runtimechat.RuntimeState, error) {
	if h == nil || h.RuntimeStore == nil {
		return nil, nil
	}
	return loadRuntimeStatusFrom(h.RuntimeStore, ctx, sessionID)
}

// loadSessionMetadata 是 host 侧的元数据读取封装（与 localActorRegistry 版本同义）。
func (h *localChatRuntimeHost) loadSessionMetadata(ctx context.Context, sessionID string) (*runtimechat.Session, error) {
	if h == nil || h.SessionStore == nil {
		return nil, runtimechat.ErrSessionNotFound
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, runtimechat.ErrSessionNotFound
	}
	if reader, ok := h.SessionStore.(runtimechat.SessionStorageMetadataReader); ok {
		return reader.LoadMetadata(ctx, sessionID)
	}
	return h.SessionStore.Load(ctx, sessionID)
}

// loadRuntimeStatusFrom 是标量投影读取的单一实现。
func loadRuntimeStatusFrom(store runtimechat.RuntimeStateStore, ctx context.Context, sessionID string) (*runtimechat.RuntimeState, error) {
	if store == nil {
		return nil, nil
	}
	if reader, ok := store.(runtimechat.RuntimeStateStatusReader); ok {
		return reader.LoadStateStatus(ctx, sessionID)
	}
	return store.LoadState(ctx, sessionID)
}

func localAgentHasAncestor(session *runtimechat.Session, ancestorID string, byID map[string]*runtimechat.Session) bool {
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

func isLocalAgentWaitReady(status string) bool {
	switch strings.TrimSpace(status) {
	case string(runtimechat.SessionIdle), string(runtimechat.SessionWaitingApproval), string(runtimechat.SessionWaitingInput), string(runtimechat.SessionStopped), "missing":
		return true
	default:
		return false
	}
}

func isLocalAgentWaitWakeEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case runtimechat.EventSessionEnd,
		runtimechat.EventSessionInterrupted,
		runtimechat.EventAssistantMessage,
		runtimechat.EventApprovalRequested,
		runtimechat.EventQuestionAsked,
		runtimechat.EventMailboxReceived:
		return true
	default:
		return false
	}
}

func localAgentCompletionStatus(event runtimeevents.Event) string {
	if strings.TrimSpace(event.Type) == runtimechat.EventSessionInterrupted {
		return string(runtimechat.SessionStopped)
	}
	if event.Payload != nil {
		// A cancelled run (subagent_close / interrupt / deadline) reports
		// success=false together with status=stopped. The stop status is
		// authoritative for that case and must win over the failure
		// heuristic, or a requested close surfaces as a critical child
		// failure (F2: subagent_close interruption classification).
		if text, ok := event.Payload["status"].(string); ok && isStoppedSessionStatusText(text) {
			return string(runtimechat.SessionStopped)
		}
		if success, ok := event.Payload["success"].(bool); ok && !success {
			return "failed"
		}
		if text, ok := event.Payload["status"].(string); ok && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return string(runtimechat.SessionIdle)
}

// isStoppedSessionStatusText reports whether a terminal payload status denotes
// a requested stop/interruption rather than a failure.
func isStoppedSessionStatusText(text string) bool {
	return subagentbatch.ClassifyChildCompletion(text) == subagentbatch.ChildCompletionCanceled
}

func copyLocalAgentCompletionPayload(target map[string]interface{}, payload map[string]interface{}) {
	if len(target) == 0 || len(payload) == 0 {
		return
	}
	for _, key := range []string{
		"success",
		"error",
		"duration",
		"steps",
		"trace_id",
		"turn_id",
		"usage_prompt_tokens",
		"usage_completion_tokens",
		"usage_total_tokens",
		"usage_cached_tokens",
		"usage_cache_read_tokens",
		"usage_cache_creation_tokens",
		"usage_uncached_input_tokens",
		"usage_input_total_tokens",
		"usage_cache_read_reported",
		"usage_cache_miss_tokens",
		"usage_cache_miss_reported",
		"usage_cache_status",
		"usage_reasoning_tokens",
	} {
		if value, ok := payload[key]; ok {
			target[key] = value
		}
	}
	if value, ok := payload["seq"]; ok {
		target["source_event_seq"] = value
	}
}

func localAgentActorBusy(state *runtimechat.RuntimeState) bool {
	if state == nil {
		return false
	}
	switch state.Status {
	case runtimechat.SessionRunning, runtimechat.SessionRewinding, runtimechat.SessionWaitingApproval, runtimechat.SessionWaitingInput:
		return true
	default:
		return false
	}
}

func truncateLocalAgentStatusPreview(content string) string {
	content = strings.Join(strings.Fields(strings.TrimSpace(content)), " ")
	if len(content) <= 160 {
		return content
	}
	return content[:157] + "..."
}

// isLocalAgentReadWaitInterrupted reports wait-budget cancellation or SQLite
// interrupt/lock errors that should surface as soft TimedOut results instead of
// hard tool failures during subagent_events waits.
func isLocalAgentReadWaitInterrupted(ctx context.Context, err error) bool {
	return toolbroker.IsAgentEventsWaitInterrupted(ctx, err)
}

// localAgentEventsUnreadCount probes how many events remain beyond a returned
// read window. Probe failures degrade to 0: has_more still tells the parent to
// advance after_seq, so a missing count never hides the pagination signal.
func (r *localActorRegistry) localAgentEventsUnreadCount(ctx context.Context, sessionID string, afterSeq int64) int {
	if r == nil || r.Host == nil || r.Host.EventStore == nil || afterSeq <= 0 {
		return 0
	}
	remaining, err := r.Host.EventStore.ListEvents(ctx, sessionID, afterSeq, toolbroker.AgentEventsUnreadProbeLimit+1)
	if err != nil {
		return 0
	}
	return toolbroker.CapAgentEventsUnread(len(remaining))
}

func buildLocalAgentEventsResult(sessionID string, events []runtimeevents.Event) *toolbroker.AgentEventsResult {
	return toolbroker.BuildAgentEventsResult(sessionID, events)
}

func buildLocalAgentMailboxWaitResult(sessionID string, events []runtimeevents.Event) *toolbroker.AgentWaitResult {
	filtered := filterLocalAgentMailboxWaitEvents(events)
	if len(filtered) == 0 {
		return nil
	}
	agentEvents := buildLocalAgentEventsResult(sessionID, filtered)
	result := &toolbroker.AgentWaitResult{
		Events:    agentEvents.Events,
		LatestSeq: agentEvents.LatestSeq,
	}
	if len(agentEvents.Events) > 0 {
		event := agentEvents.Events[0]
		result.Event = &event
		result.MatchedSessionID = event.SessionID
		result.ReadyCount = 1
	}
	return result
}

func isLocalAgentMailboxWaitEvent(event runtimeevents.Event) bool {
	switch strings.TrimSpace(event.Type) {
	case runtimechat.EventMailboxReceived,
		"subagent.completed",
		"team.completed",
		"team.summary":
		return true
	default:
		return false
	}
}

func cloneRuntimeEventPayload(payload map[string]interface{}) map[string]interface{} {
	if len(payload) == 0 {
		return nil
	}
	cloned := make(map[string]interface{}, len(payload))
	for key, value := range payload {
		cloned[key] = value
	}
	return cloned
}

func (r *localActorRegistry) ensureSession(ctx context.Context, sessionID string) error {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("session id is required")
	}
	existing, err := r.Host.SessionStore.Load(ctx, sessionID)
	if err == nil && existing != nil {
		if changed, applyErr := r.applyTeamTeammateAgentContext(ctx, existing); applyErr != nil {
			return applyErr
		} else if changed {
			return r.Host.SessionStore.Update(ctx, existing)
		}
		return nil
	}
	if err != nil && err != runtimechat.ErrSessionNotFound {
		return err
	}

	runtimeSession := runtimechat.NewSession(strings.TrimSpace(r.Host.SessionUser))
	runtimeSession.ID = sessionID
	if r.Host.BaseSession != nil {
		if prompt := strings.TrimSpace(r.Host.BaseSession.SystemPromptText); prompt != "" {
			runtimeSession.AddMessage(*runtimetypes.NewSystemMessage(prompt))
		}
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ProviderName, strings.TrimSpace(r.Host.BaseSession.ProviderName), chatRuntimeContextProviderName)
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ProviderProtocol, strings.TrimSpace(r.Host.BaseSession.Provider.GetProtocol()), chatRuntimeContextProtocol)
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.Model, strings.TrimSpace(r.Host.BaseSession.Model), chatRuntimeContextModel)
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.ReasoningEffort, strings.TrimSpace(r.Host.BaseSession.ReasoningEffort), chatRuntimeContextReasoningEffort)
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.Stream, r.Host.BaseSession.Stream, chatRuntimeContextStream)
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.FastMode, r.Host.BaseSession.FastMode, chatRuntimeContextFastMode)
		sessionmeta.Set(runtimeSession.Metadata.Context, sessionmeta.DisableTools, r.Host.BaseSession.DisableTools, chatRuntimeContextDisableTools)
	}
	if _, err := r.applyTeamTeammateAgentContext(ctx, runtimeSession); err != nil {
		return err
	}
	return r.Host.SessionStore.Save(ctx, runtimeSession)
}

func (r *localActorRegistry) resolveMailboxSessionTargets(ctx context.Context, message team.MailMessage) ([]string, error) {
	teamID := strings.TrimSpace(message.TeamID)
	if teamID == "" {
		return nil, nil
	}
	record, err := r.Host.TeamStore.GetTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}
	targets := make(map[string]struct{})
	addTarget := func(sessionID string) {
		sessionID = strings.TrimSpace(sessionID)
		if sessionID == "" {
			return
		}
		targets[sessionID] = struct{}{}
	}

	switch toAgent := strings.TrimSpace(message.ToAgent); toAgent {
	case "", "*":
		if record != nil {
			addTarget(record.LeadSessionID)
		}
		teammates, err := r.Host.TeamStore.ListTeammates(ctx, teamID)
		if err != nil {
			return nil, err
		}
		for _, mate := range teammates {
			addTarget(mate.SessionID)
		}
	case "lead":
		if record != nil {
			addTarget(record.LeadSessionID)
		}
	default:
		mate, err := r.Host.TeamStore.GetTeammate(ctx, toAgent)
		if err != nil {
			return nil, err
		}
		if mate != nil && strings.TrimSpace(mate.TeamID) == teamID {
			addTarget(mate.SessionID)
		}
	}

	resolved := make([]string, 0, len(targets))
	for sessionID := range targets {
		resolved = append(resolved, sessionID)
	}
	sort.Strings(resolved)
	return resolved, nil
}

var localSessionSegmentPattern = regexp.MustCompile(`[^a-z0-9]+`)

func normalizeLocalSessionSegment(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	value = localSessionSegmentPattern.ReplaceAllString(value, "_")
	return strings.Trim(value, "_")
}
