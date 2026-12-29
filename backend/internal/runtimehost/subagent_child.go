package runtimehost

import (
	"context"
	stderrors "errors"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// EnsureSubagentChildSession materializes the durable chat.Session row for one
// prepared batch task. The batch ledger still owns task scheduling/reporting;
// the session row is the execution container that lets the task run through the
// exact same SessionActor runtime (and later interactions) as a direct
// subagent_spawn child.
//
// The function is idempotent: an existing row for req.ChildSessionID is
// returned unchanged so retries and restart recovery address the same session.
func EnsureSubagentChildSession(ctx context.Context, store chat.SessionStorage, req agent.SubagentChildSessionRequest) (*chat.Session, bool, error) {
	if store == nil {
		return nil, false, fmt.Errorf("session storage is not configured")
	}
	childSessionID := strings.TrimSpace(req.ChildSessionID)
	if childSessionID == "" {
		return nil, false, fmt.Errorf("child session id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if existing, err := store.Load(ctx, childSessionID); err == nil && existing != nil {
		return existing, false, nil
	} else if err != nil && !stderrors.Is(err, chat.ErrSessionNotFound) {
		return nil, false, err
	}

	parentSessionID := strings.TrimSpace(req.ParentSessionID)
	if parentSessionID == "" {
		parentSessionID = strings.TrimSpace(req.RunOptions.ParentSessionID)
	}
	var parent *chat.Session
	if parentSessionID != "" {
		loaded, err := store.Load(ctx, parentSessionID)
		if err == nil {
			parent = loaded
		} else if err != nil && !stderrors.Is(err, chat.ErrSessionNotFound) {
			return nil, false, err
		}
	}
	userID := "agent"
	if parent != nil && strings.TrimSpace(parent.UserID) != "" {
		userID = strings.TrimSpace(parent.UserID)
	}

	child := chat.NewSession(userID)
	child.ID = childSessionID
	child.UpdateState(chat.StateActive)
	child.SetContext(chat.AllowedRootsContextKey, []string{})
	if parent != nil {
		sessionmeta.CopyParentWorkspaceBinding(&child.Metadata.Context, parent.Metadata.Context)
		sessionmeta.CopyProfileBinding(&child.Metadata.Context, parent.Metadata.Context)
	}
	if len(req.ForkHistory) > 0 {
		child.ReplaceHistory(req.ForkHistory)
	}

	task := req.Task
	taskID := strings.TrimSpace(task.ID)
	batchID := strings.TrimSpace(req.RunOptions.BatchID)
	parentWorkspace := ""
	if parent != nil {
		parentWorkspace = sessionmeta.String(parent.Metadata.Context, sessionmeta.WorkspacePath)
	}
	workspacePath := subagentAgentOptionString(req.Agent, "workspace_path")
	if workspacePath == "" {
		workspacePath = parentWorkspace
	}
	if workspacePath != "" {
		sessionmeta.Set(child.Metadata.Context, sessionmeta.WorkspacePath, workspacePath)
	}
	if parentWorkspace != "" {
		child.SetContext(toolbroker.AgentSessionContextParentWorkspacePath, parentWorkspace)
	}

	rootFallback := parentSessionID
	if rootFallback == "" {
		rootFallback = childSessionID
	}
	var parentCtx agentcontrol.ContextGetter
	if parent != nil {
		parentCtx = parent
	}
	rootSessionID := agentcontrol.RootSessionID(parentCtx, parentSessionID, rootFallback)
	parentIsAgent := isSubagentChildSession(parent)
	childPath := agentcontrol.ChildPath(parentCtx, parentSessionID, childSessionID, parentIsAgent)
	childDepth := req.RunOptions.Depth
	if childDepth <= 0 {
		childDepth = agentcontrol.ChildDepth(parentCtx)
	}

	child.SetContext(toolbroker.AgentSessionContextParentSessionID, parentSessionID)
	child.SetContext(toolbroker.AgentSessionContextAgentID, childSessionID)
	child.SetContext(toolbroker.AgentSessionContextParentAgentID, subagentParentAgentID(parent, parentSessionID, rootSessionID))
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, rootSessionID)
	child.SetContext(toolbroker.AgentSessionContextPath, childPath)
	child.SetContext(toolbroker.AgentSessionContextDepth, childDepth)

	if toolCallID := strings.TrimSpace(req.RunOptions.ParentToolCallID); toolCallID != "" {
		child.SetContext(toolbroker.AgentSessionContextParentToolCallID, toolCallID)
	}
	if turnID := strings.TrimSpace(req.RunOptions.ParentTurnID); turnID != "" {
		child.SetContext(toolbroker.AgentSessionContextParentTurnID, turnID)
	}
	if episodeID := strings.TrimSpace(req.RunOptions.ParentEpisodeID); episodeID != "" {
		child.SetContext(toolbroker.AgentSessionContextParentEpisodeID, episodeID)
	}
	if batchID != "" {
		child.SetContext(toolbroker.AgentSessionContextBatchID, batchID)
	}
	if taskID != "" {
		child.SetContext(toolbroker.AgentSessionContextBatchTaskID, taskID)
	}
	if batchID != "" && taskID != "" && req.SessionRunOptions != nil {
		// Bind only the verified turns that the first dispatch can actually
		// project, including a first-level task whose parent is the root.
		d := llm.SessionForTurn(childSessionID, agent.TurnIDFromContext(ctx), child, req.SessionRunOptions.Delegation)
		if d.ParentThreadID == parentSessionID && d.RootID != "" && d.RootID == rootSessionID &&
			d.ParentTurnID != "" && d.RootTurnID != "" && d.ParentTurnID == req.RunOptions.ParentTurnID {
			child.SetContext(agentcontrol.SessionContextBatchParentTurnID, d.ParentTurnID)
			child.SetContext(agentcontrol.SessionContextBatchRootTurnID, d.RootTurnID)
		}
	}
	if agentType := strings.TrimSpace(task.AgentType); agentType != "" {
		child.SetContext(toolbroker.AgentSessionContextAgentType, agentType)
	}
	if task.ReadOnly {
		child.SetContext(toolbroker.AgentSessionContextReadOnly, true)
	}
	if task.ShellDisabled {
		child.SetContext(toolbroker.AgentSessionContextShellDisabled, true)
	}

	if parentMode := toolbroker.ParentSessionPermissionMode(parentCtx); parentMode != "" {
		child.SetContext(toolbroker.AgentSessionContextPermissionMode, parentMode)
		child.SetContext(toolbroker.AgentSessionContextRequestedPermissionMode, parentMode)
		child.SetContext(toolbroker.AgentSessionContextEffectivePermissionMode, parentMode)
	}

	// Persist the effective task route so a rebuilt actor (hub eviction or
	// process restart) resolves the same provider/model/effort as the prepared
	// child agent used for the initial run.
	provider, model, reasoningEffort := "", "", ""
	if req.Agent != nil {
		if cfg := req.Agent.GetConfig(); cfg != nil {
			provider = strings.TrimSpace(cfg.Provider)
			model = strings.TrimSpace(cfg.Model)
		}
	}
	if req.LoopConfig != nil {
		if reasoningEffort == "" {
			reasoningEffort = strings.TrimSpace(req.LoopConfig.ReasoningEffort)
		}
	}
	if provider != "" {
		sessionmeta.Set(child.Metadata.Context, sessionmeta.ProviderName, provider)
	}
	if model != "" {
		sessionmeta.Set(child.Metadata.Context, sessionmeta.Model, model)
	}
	if requestedProvider := strings.TrimSpace(task.Provider); requestedProvider != "" {
		child.SetContext(toolbroker.AgentSessionContextRequestedProvider, requestedProvider)
	}
	if requestedModel := strings.TrimSpace(task.Model); requestedModel != "" {
		child.SetContext(toolbroker.AgentSessionContextRequestedModel, requestedModel)
	}
	if reasoningEffort != "" {
		child.SetContext(toolbroker.AgentSessionContextReasoningEffort, reasoningEffort)
	}
	if requestedEffort := strings.TrimSpace(task.ReasoningEffort); requestedEffort != "" {
		child.SetContext(toolbroker.AgentSessionContextRequestedReasoningEffort, requestedEffort)
	} else if reasoningEffort != "" {
		child.SetContext(toolbroker.AgentSessionContextRequestedReasoningEffort, reasoningEffort)
	}
	if difficulty := strings.TrimSpace(task.Difficulty); difficulty != "" {
		child.SetContext(toolbroker.AgentSessionContextDifficulty, difficulty)
	}
	if rationale := strings.TrimSpace(task.DifficultyRationale); rationale != "" {
		child.SetContext(toolbroker.AgentSessionContextDifficultyRationale, rationale)
	}
	if taskType := strings.TrimSpace(task.TaskType); taskType != "" {
		child.SetContext(toolbroker.AgentSessionContextTaskType, taskType)
	}
	if subject := strings.TrimSpace(task.TaskSubject); subject != "" {
		child.SetContext(toolbroker.AgentSessionContextTaskSubject, subject)
	}
	if source := strings.TrimSpace(task.RoutingSource); source != "" {
		child.SetContext(toolbroker.AgentSessionContextRouteSource, source)
	}
	if len(task.RouteWarnings) > 0 {
		child.SetContext(toolbroker.AgentSessionContextRouteWarnings, append([]string(nil), task.RouteWarnings...))
	}

	completionRequirement := ""
	if req.LoopConfig != nil {
		completionRequirement = strings.TrimSpace(req.LoopConfig.CompletionRequirement)
	}
	if completionRequirement == "" {
		completionRequirement = strings.TrimSpace(task.CompletionRequirement)
	}
	if completionRequirement == "" {
		completionRequirement = "none"
	}
	child.SetContext(toolbroker.AgentSessionContextCompletionRequirement, completionRequirement)

	title := strings.TrimSpace(task.TaskSubject)
	if title == "" {
		title = strings.TrimSpace(task.Role)
	}
	if title == "" {
		title = childSessionID
	}
	child.Metadata.Title = title

	if err := store.Save(ctx, child); err != nil {
		// Narrow race: another executor materialized the same durable task
		// session between Load and Save. Reuse that row if it now exists.
		if existing, loadErr := store.Load(ctx, childSessionID); loadErr == nil && existing != nil {
			return existing, false, nil
		}
		return nil, false, err
	}
	return child, true, nil
}

// BuildSubagentChildSessionActor builds a standard SessionActor around the
// scheduler-prepared child agent/loop config. Host deps supply the same
// storage, leases, events, progress and persistence wiring as direct children;
// task-specific agent/loop preparation stays on the scheduler side while all
// run lifecycle/commands/history live in SessionActor.
func BuildSubagentChildSessionActor(sessionID string, deps Deps, req agent.SubagentChildSessionRequest) (*chat.SessionActor, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("child session id is required")
	}
	if req.Agent == nil {
		return nil, fmt.Errorf("child agent is not prepared")
	}
	if req.LoopConfig == nil {
		return nil, fmt.Errorf("child loop config is not prepared")
	}
	if deps.SessionStorage == nil {
		return nil, fmt.Errorf("session storage is not configured")
	}
	loopConfig := *req.LoopConfig
	deps.PrepareAgent = func(context.Context, string, SessionContext) (*agent.Agent, *runtimecfg.RuntimeConfig, any) {
		return req.Agent, nil, nil
	}
	deps.BuildLoopConfig = func(string, SessionContext, *runtimecfg.RuntimeConfig, any) *agent.LoopReActConfig {
		return &loopConfig
	}
	// The child agent/loop config is already fully prepared by the scheduler;
	// host run-level refresh hooks point at the host's generic rebuild agent
	// rather than req.Agent, so they must not run against this prepared actor.
	deps.PrepareRun = nil
	deps.Cleanup = nil
	deps.LeaseMode = LeaseModeRunScoped
	if deps.TriggerTurnRunMeta == nil {
		deps.TriggerTurnRunMeta = func(_ context.Context, session *chat.Session) *team.RunMeta {
			return toolbroker.SpawnAgentRunMetaFromContext(session)
		}
	}
	return BuildSessionActor(sessionID, deps)
}

// SubmitSubagentChildPrompt submits the scheduler's task prompt to the child
// actor and waits for its terminal result. Batch run overrides (budget,
// whitelist, report schema, fork audit, attempt) travel via context and are
// consumed by SessionActor.runLoop through RunWithSessionOptions.
func SubmitSubagentChildPrompt(ctx context.Context, actor *chat.SessionActor, childSession *chat.Session, req agent.SubagentChildSessionRequest) (*agent.Result, error) {
	if actor == nil {
		return nil, fmt.Errorf("child session actor is not configured")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, fmt.Errorf("child prompt is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx := agent.WithSessionRunOptions(ctx, batchChildRunOptions(ctx, childSession, req))
	runMeta := toolbroker.SpawnAgentRunMetaFromContext(childSession)
	return actor.SubmitPrompt(runCtx, req.Prompt, runMeta, chat.SubmitPromptOption{
		// Preserve the scheduler's deterministic task turn id from ctx when
		// supplied; ordinary follow-up turns keep actor-allocated identities.
		TurnIDSelected: func(string) {},
	})
}

// Only a scheduler dispatch for the same durable task can recover its turn
// chain. A later mailbox instruction can change agent_parent_turn_id; neither
// it nor an ordinary follow-up is evidence for replaying this delegation.
func batchChildRunOptions(ctx context.Context, child *chat.Session, req agent.SubagentChildSessionRequest) *agent.SessionRunOptions {
	opts := req.SessionRunOptions
	if child == nil || opts == nil || opts.Delegation.RootTurnID != "" {
		return opts
	}
	d := opts.Delegation
	get := func(key string) string { return agentcontrol.ContextString(child, key) }
	parentTurn, rootTurn := get(agentcontrol.SessionContextBatchParentTurnID), get(agentcontrol.SessionContextBatchRootTurnID)
	root := get(agentcontrol.SessionContextRootSessionID)
	if parentTurn == "" || rootTurn == "" || root == "" ||
		d.ThreadID != child.ID || d.TurnID == "" || d.TurnID != agent.TurnIDFromContext(ctx) ||
		d.ParentThreadID == "" || d.ParentThreadID != get(agentcontrol.SessionContextParentSessionID) ||
		(d.RootID != "" && d.RootID != root) || (d.ParentTurnID != "" && d.ParentTurnID != parentTurn) ||
		req.RunOptions.BatchID == "" || req.RunOptions.BatchID != get(agentcontrol.SessionContextBatchID) ||
		req.Task.ID == "" || req.Task.ID != get(agentcontrol.SessionContextBatchTaskID) {
		return opts
	}
	restored := *opts
	restored.Delegation.RootID = root
	restored.Delegation.ParentTurnID = parentTurn
	restored.Delegation.RootTurnID = rootTurn
	return &restored
}

func subagentAgentOptionString(apiAgent *agent.Agent, key string) string {
	if apiAgent == nil {
		return ""
	}
	cfg := apiAgent.GetConfig()
	if cfg == nil || cfg.Options == nil {
		return ""
	}
	value, ok := cfg.Options[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

func isSubagentChildSession(session *chat.Session) bool {
	if session == nil {
		return false
	}
	if value := agentcontrol.ContextString(session, toolbroker.AgentSessionContextParentSessionID); value != "" {
		return true
	}
	return agentcontrol.ContextString(session, toolbroker.AgentSessionContextPath) != ""
}

func subagentParentAgentID(parent *chat.Session, parentSessionID, rootSessionID string) string {
	if parent != nil {
		if id := strings.TrimSpace(agentcontrol.ContextString(parent, toolbroker.AgentSessionContextAgentID)); id != "" {
			return id
		}
		if isSubagentChildSession(parent) && strings.TrimSpace(parent.ID) != "" {
			return strings.TrimSpace(parent.ID)
		}
	}
	rootSessionID = strings.TrimSpace(rootSessionID)
	if rootSessionID == "" {
		rootSessionID = strings.TrimSpace(parentSessionID)
	}
	if rootSessionID == "" {
		return "root"
	}
	return "root:" + rootSessionID
}
