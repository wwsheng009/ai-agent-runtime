package runtimeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Keep controller-only tests offline: routing may try to construct the inbox,
// but no recipient or host reconciler may obscure sender-side lifecycle writes.
func preserveSessionAgentControllerSessions(t *testing.T, f *apiMailboxSignalFixture) func() {
	t.Helper()
	before, err := f.storage.ListAll(f.ctx, 100, 0)
	require.NoError(t, err)
	guard := &apiInspectionSessionGuard{SessionStorage: f.storage}
	manager := chat.NewSessionManager(guard, nil)
	t.Cleanup(manager.Stop)
	f.handler.SetSessionManager(manager)
	return func() {
		t.Helper()
		require.Zero(t, guard.writes, "controller must not write child session lifecycle or origin")
		require.Zero(t, f.store.stateWrites.Load(), "controller must not write child runtime state")
		after, err := f.storage.ListAll(f.ctx, 100, 0)
		require.NoError(t, err)
		require.Equal(t, before, after)
		require.Empty(t, f.handler.sessionHub.ActiveSessionIDs(100))
		require.Nil(t, f.handler.peekExecutionSupervisor())
	}
}

type sessionAgentControllerRegistryGuard struct {
	agentcontrol.AgentRegistryStore
	writes int
}

func (s *sessionAgentControllerRegistryGuard) UpsertAgentControlAgent(context.Context, agentcontrol.AgentRecord) (agentcontrol.AgentRecord, error) {
	s.writes++
	return agentcontrol.AgentRecord{}, errors.New("controller must not materialize or change child registry state")
}

func (s *sessionAgentControllerRegistryGuard) CloseAgentControlAgentSubtree(context.Context, string, string, time.Time) (int64, error) {
	s.writes++
	return 0, errors.New("controller must not close child registry state")
}

func TestSessionAgentController_PathTargetsAndCloseSubtree(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	f.addSession(t, "signal-grandchild", "signal-child", "/root/child/grandchild", "signal-parent")
	f.addSession(t, "signal-sibling", "signal-parent", "/root/childish", "signal-parent")
	f.addSession(t, "foreign-child", "foreign-parent", "/root/foreign", "foreign-parent")
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))

	messageResult, err := f.controller.SendMessage(f.ctx, "signal-parent", toolbroker.AgentMessageArgs{
		Target:  "/root/child/grandchild",
		Message: "hello by path",
	})
	require.NoError(t, err)
	assert.Equal(t, "signal-grandchild", messageResult.TargetSessionID)

	waitResult, err := f.controller.Wait(f.ctx, toolbroker.WaitAgentArgs{
		ID:        "/root/child/grandchild",
		TimeoutMs: 100,
	})
	require.NoError(t, err)
	assert.Equal(t, "signal-grandchild", waitResult.MatchedSessionID)

	result, err := f.controller.Close(f.ctx, "/root/child")
	require.NoError(t, err)
	assert.True(t, result.Accepted)
	assert.True(t, result.Queued)
	assert.True(t, result.Delivered)
	assert.False(t, result.Triggered)
	assert.Equal(t, "signal_queued", result.Status)
	assert.Equal(t, toolbroker.AgentMailboxSignalClose, result.Signal)
	assert.Equal(t, []string{"signal-child", "signal-grandchild"}, result.SignalTargets)
	assert.Zero(t, result.ClosedCount)
	assert.Empty(t, result.ClosedSessionIDs)
	assert.Contains(t, result.NextAction, "subagent_wait")

	for _, id := range result.SignalTargets {
		mail, err := f.store.ListAgentControlMailbox(f.ctx, id, 0, 10)
		require.NoError(t, err)
		require.NotEmpty(t, mail)
		signal := mail[len(mail)-1]
		assert.Equal(t, toolbroker.AgentMailboxSignalKind, signal.Kind)
		assert.Equal(t, toolbroker.AgentMailboxSignalClose, signal.Metadata["signal"])
		assert.Equal(t, "signal-parent", signal.FromAgent)
		assert.Equal(t, id, signal.ToAgent)
		assert.Equal(t, "sender-turn", signal.Metadata["origin_turn_id"])
		assert.Equal(t, "sender-episode", signal.Metadata["origin_episode_id"])
	}
	for _, id := range []string{"signal-parent", "signal-sibling", "foreign-child"} {
		mail, err := f.store.ListAgentControlMailbox(f.ctx, id, 0, 10)
		require.NoError(t, err)
		assert.Empty(t, mail, "close must stay within both scope and path segments")
	}
	_, err = f.controller.Close(f.ctx, "/root/foreign")
	require.Error(t, err)

	listResult, err := f.controller.List(f.ctx, "signal-parent", toolbroker.ListAgentsArgs{
		IncludeClosed: true, PathPrefix: "/root/child",
	})
	require.NoError(t, err)
	assert.Equal(t, 2, listResult.Count)
	var listedIDs []string
	for _, child := range listResult.Agents {
		listedIDs = append(listedIDs, child.SessionID)
	}
	assert.ElementsMatch(t, []string{"signal-child", "signal-grandchild"}, listedIDs)
	assert.Equal(t, []string{"signal-grandchild", "signal-child", "signal-grandchild"}, f.wakes)
}

// TestSessionAgentControllerListScopeIsHostDerived pins the same contract for
// the HTTP host: the model cannot steer subagent_list, a subagent defaults to
// its main agent's tree, and an empty caller fails closed.
func TestSessionAgentControllerListScopeIsHostDerived(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)

	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agents.MaxDepth = 2
	handler.SetRuntimeConfig(cfg, "")

	const userID = "user-session-agent-controller-scope"
	rootA, err := sessionManager.Create(ctx, userID)
	require.NoError(t, err)
	rootB, err := sessionManager.Create(ctx, userID)
	require.NoError(t, err)

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	_, err = controller.Spawn(ctx, rootA.ID, toolbroker.SpawnAgentArgs{ID: "scope-api-a-child"})
	require.NoError(t, err)
	_, err = controller.Spawn(ctx, rootB.ID, toolbroker.SpawnAgentArgs{ID: "scope-api-b-child"})
	require.NoError(t, err)

	list, err := controller.List(ctx, "scope-api-a-child", toolbroker.ListAgentsArgs{ParentSessionID: rootB.ID})
	require.NoError(t, err)
	require.Equal(t, 1, list.Count)
	require.Equal(t, "scope-api-a-child", list.Agents[0].SessionID)
	_, err = controller.Close(toolctx.WithSessionID(ctx, rootA.ID), "scope-api-b-child")
	require.Error(t, err, "a shared user does not authorize closing another agent tree")
	foreign, err := sessionManager.Get(ctx, "scope-api-b-child")
	require.NoError(t, err)
	require.NotEqual(t, chat.StateClosed, foreign.State)

	list, err = controller.List(ctx, "", toolbroker.ListAgentsArgs{})
	require.NoError(t, err)
	require.Equal(t, 0, list.Count)
}

func TestSessionAgentControllerSpawnPersistsRouteContext(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	enabled := true
	handler.SetAICLIConfig(&agentconfig.Config{
		AICLI: &agentconfig.AICLIConfig{
			Subagents: &agentconfig.AICLISubagentsConfig{
				Routing: &agentconfig.AICLISubagentRoutingConfig{
					Enabled:           &enabled,
					DefaultDifficulty: "normal",
					// 必须显式声明：零值 0 与「键省略」在 Go 里不可区分，加载路径会把
					// 它当作「未声明」并追加启动告警 max_expert_concurrency_zero_means_unlimited
					// （task-difficulty-routing-audit-hardening §G6-P2 的有意为之）。
					// 本用例断言的是「干净 spawn 不产生任何路由告警」，所以取推荐写法
					// -1（显式不限），而不是改断言去容忍配置告警。
					MaxExpertConcurrency: -1,
					Levels: map[string]agentconfig.AICLISubagentRouteProfile{
						"hard": {
							Provider:        "codex",
							Model:           "gpt-5.4",
							ReasoningEffort: "high",
						},
					},
				},
			},
		},
	})

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-route")
	require.NoError(t, err)

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	result, err := controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:                  "api-route-child",
		AgentType:           "worker",
		Difficulty:          "hard",
		DifficultyRationale: "policy-sensitive",
		PermissionMode:      "bypass_permissions",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "codex", result.Provider)
	assert.Equal(t, "gpt-5.4", result.Model)
	assert.Equal(t, "high", result.ReasoningEffort)
	assert.Equal(t, "hard", result.Difficulty)
	assert.Equal(t, "bypass_permissions", result.PermissionMode)
	assert.Equal(t, "explicit", result.DifficultySource)
	assert.Equal(t, "policy-sensitive", result.DifficultyRationale)
	assert.Equal(t, "difficulty_level", result.RouteSource)
	assert.Empty(t, result.RouteWarnings)

	child, err := sessionManager.Get(ctx, "api-route-child")
	require.NoError(t, err)
	assert.Equal(t, "codex", agentcontrol.ContextString(child, sessionmeta.ProviderName))
	assert.Equal(t, "gpt-5.4", agentcontrol.ContextString(child, toolbroker.AgentSessionContextRequestedModel))
	assert.Equal(t, "gpt-5.4", agentcontrol.ContextString(child, sessionmeta.Model))
	assert.Equal(t, "high", agentcontrol.ContextString(child, sessionmeta.ReasoningEffort))
	assert.Equal(t, "hard", agentcontrol.ContextString(child, toolbroker.AgentSessionContextDifficulty))
	assert.Equal(t, "bypass_permissions", agentcontrol.ContextString(child, toolbroker.AgentSessionContextPermissionMode))
}

func TestSessionAgentControllerSpawnRejectsCompleteTaskCompletionRequirement(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-complete-reject")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:                    "api-reject-complete-child",
		Message:               "inspect",
		CompletionRequirement: "complete_task",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "team_run_create/team_run_start")

	_, getErr := sessionManager.Get(ctx, "api-reject-complete-child")
	require.Error(t, getErr)
}

func TestSessionAgentController_ForkedChildDropsParentCompleteTaskContext(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-complete-fork")
	require.NoError(t, err)
	rootSession.SetContext(toolbroker.AgentSessionContextCompletionRequirement, "complete_task")
	rootSession.SetContext(toolbroker.AgentSessionContextPermissionMode, "bypass_permissions")
	parentRoots := []string{t.TempDir()}
	rootSession.SetContext(chat.AllowedRootsContextKey, parentRoots)
	require.NoError(t, sessionManager.Update(ctx, rootSession))

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	forkAll := true

	result, err := controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:          "api-fork-none-complete-child",
		ForkContext: &forkAll,
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	child, err := sessionManager.Get(ctx, "api-fork-none-complete-child")
	require.NoError(t, err)
	assert.Equal(t, "none", agentcontrol.ContextString(child, toolbroker.AgentSessionContextCompletionRequirement))
	assert.Equal(t, "bypass_permissions", agentcontrol.ContextString(child, toolbroker.AgentSessionContextPermissionMode))
	raw, present := child.GetContext(chat.AllowedRootsContextKey)
	require.True(t, present)
	require.Empty(t, raw, "forked child must not inherit the parent's directory approvals")
	restoredParent, err := sessionManager.Get(ctx, rootSession.ID)
	require.NoError(t, err)
	raw, present = restoredParent.GetContext(chat.AllowedRootsContextKey)
	require.True(t, present)
	require.Equal(t, parentRoots, raw)

	runMeta := controller.apiAgentRunMeta(ctx, child.ID)
	require.NotNil(t, runMeta)
	assert.Equal(t, "none", runMeta.CompletionRequirement)
}

func TestSessionAgentControllerSpawnIgnoresProviderAndReasoningWhenRoutingDisabled(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-route-disabled")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	result, err := controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:              "api-route-disabled-child",
		Provider:        "untrusted-provider",
		Model:           "legacy-child-model",
		ReasoningEffort: "high",
		Difficulty:      "hard",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Empty(t, result.Provider)
	assert.Equal(t, "legacy-child-model", result.Model)
	assert.Empty(t, result.ReasoningEffort)
	assert.Equal(t, "hard", result.Difficulty)
	assert.Equal(t, "explicit", result.DifficultySource)
	assert.Equal(t, "disabled", result.RouteSource)

	child, err := sessionManager.Get(ctx, "api-route-disabled-child")
	require.NoError(t, err)
	assert.Empty(t, agentcontrol.ContextString(child, sessionmeta.ProviderName))
	assert.Equal(t, "legacy-child-model", agentcontrol.ContextString(child, toolbroker.AgentSessionContextRequestedModel))
	assert.Empty(t, agentcontrol.ContextString(child, sessionmeta.ReasoningEffort))
}

func TestSessionAgentController_WritesAndReadsAgentRegistry(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agents.MaxDepth = 2
	handler.SetRuntimeConfig(cfg, "")
	enabled := true
	handler.SetAICLIConfig(&agentconfig.Config{
		AICLI: &agentconfig.AICLIConfig{
			Subagents: &agentconfig.AICLISubagentsConfig{
				Routing: &agentconfig.AICLISubagentRoutingConfig{
					Enabled:           &enabled,
					DefaultDifficulty: "normal",
					Levels: map[string]agentconfig.AICLISubagentRouteProfile{
						"hard": {
							Provider:        "remote",
							Model:           "strong-model",
							ReasoningEffort: "high",
						},
					},
				},
			},
		},
	})
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/agents.db",
	})
	require.NoError(t, err)
	defer store.Close()
	handler.SetAgentControlAgentStore(store)

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-registry")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-registry-child", AgentType: "worker", Difficulty: "hard"})
	require.NoError(t, err)
	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		RootSessionID: rootSession.ID,
		IncludeClosed: true,
	})
	require.NoError(t, err)
	require.Len(t, records, 2)
	assert.Equal(t, agentcontrol.AgentTypeRoot, records[0].AgentType)
	assert.Equal(t, "api-registry-child", records[1].SessionID)
	assert.Equal(t, "/root/api-registry-child", records[1].AgentPath)
	assert.Equal(t, agentcontrol.WorkflowSpawnAgent, records[1].Workflow)

	require.NoError(t, sessionManager.GetStorage().Delete(ctx, "api-registry-child"))
	listResult, err := controller.List(ctx, rootSession.ID, toolbroker.ListAgentsArgs{})
	require.NoError(t, err)
	require.Equal(t, 1, listResult.Count)
	agent := listResult.Agents[0]
	assert.Equal(t, "api-registry-child", agent.SessionID)
	assert.Equal(t, "/root/api-registry-child", agent.Path)
	assert.Equal(t, "worker", agent.AgentType)
	assert.Equal(t, "remote", agent.Provider)
	assert.Equal(t, "strong-model", agent.Model)
	assert.Equal(t, "high", agent.ReasoningEffort)
	assert.Equal(t, "hard", agent.Difficulty)
	assert.Equal(t, "difficulty_level", agent.RouteSource)
	assert.False(t, agent.Exists)
	assert.Equal(t, "missing", agent.Status)
}

func TestSessionAgentController_RegistryCloseUsesSegmentSafePath(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	f.addSession(t, "signal-grandchild", "signal-child", "/root/child/grandchild", "signal-parent")
	f.addSession(t, "signal-sibling", "signal-parent", "/root/childish", "signal-parent")
	f.addSession(t, "foreign-child", "foreign-parent", "/root/child/foreign", "foreign-parent")
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/agents.db",
	})
	require.NoError(t, err)
	defer store.Close()
	for _, record := range []agentcontrol.AgentRecord{
		{AgentID: "child-alias", SessionID: "signal-child", RootSessionID: "signal-parent", AgentPath: "/root/child"},
		{AgentID: "grandchild-alias", SessionID: "signal-grandchild", RootSessionID: "signal-parent", AgentPath: "/root/child/grandchild"},
		{AgentID: "sibling-alias", SessionID: "signal-sibling", RootSessionID: "signal-parent", AgentPath: "/root/childish"},
		{AgentID: "foreign-alias", SessionID: "foreign-child", RootSessionID: "foreign-parent", AgentPath: "/root/child/foreign"},
	} {
		_, err = store.UpsertAgentControlAgent(f.ctx, record)
		require.NoError(t, err)
	}
	before, err := store.ListAgentControlAgents(f.ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	require.NoError(t, err)
	guard := &sessionAgentControllerRegistryGuard{AgentRegistryStore: store}
	f.handler.agentControlAgentStore = guard // No host reconciler in a sender-only test.

	result, err := f.controller.Close(f.ctx, "/root/child")
	require.NoError(t, err)
	assert.True(t, result.Accepted)
	assert.Equal(t, []string{"signal-child", "signal-grandchild"}, result.SignalTargets)
	assert.Zero(t, result.ClosedCount)
	assert.Empty(t, result.ClosedSessionIDs)
	assert.Equal(t, result.SignalTargets, f.wakes)
	for _, id := range []string{"signal-child", "signal-grandchild", "signal-sibling", "foreign-child"} {
		mail, err := f.store.ListAgentControlMailbox(f.ctx, id, 0, 10)
		require.NoError(t, err)
		if id == "signal-child" || id == "signal-grandchild" {
			require.Len(t, mail, 1)
			assert.Equal(t, toolbroker.AgentMailboxSignalClose, mail[0].Metadata["signal"])
		} else {
			assert.Empty(t, mail, "registry prefix must be scoped and segment-safe")
		}
	}
	after, err := store.ListAgentControlAgents(f.ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	require.NoError(t, err)
	assert.Equal(t, before, after, "accepting close must not synchronously close registry rows")
	assert.Zero(t, guard.writes)
	assert.Zero(t, f.store.stateReads.Load())
}

func TestSessionAgentController_RegistrySpawnLimitUsesDurableStore(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Agents.MaxThreads = 1
	handler.SetRuntimeConfig(cfg, "")
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/agents.db",
	})
	require.NoError(t, err)
	defer store.Close()
	handler.SetAgentControlAgentStore(store)

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-registry-limit")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-limit-child-1"})
	require.NoError(t, err)
	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-limit-child-2"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "agent spawn thread limit reached")
	_, err = sessionManager.Get(ctx, "api-limit-child-2")
	require.Error(t, err)
}

func TestSessionAgentController_ProjectsTeamTeammatesIntoAgentList(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	ctx, handler, sessionManager := f.ctx, f.handler, f.handler.sessionManager

	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: t.TempDir() + "/team.db"})
	require.NoError(t, err)
	defer teamStore.Close()
	handler.teamStore = teamStore

	rootSession, err := sessionManager.Get(ctx, "signal-parent")
	require.NoError(t, err)
	teamID, err := teamStore.CreateRun(ctx, team.RunRecord{
		ID:            "team-alpha",
		LeadSessionID: rootSession.ID,
	})
	require.NoError(t, err)
	_, err = teamStore.UpsertRunWorker(ctx, team.RunWorker{
		ID:        "member-1",
		TeamID:    teamID,
		Name:      "Documentation Reviewer",
		MemberKey: "documentation-reviewer",
		SessionID: "api-mate-session",
		State:     team.RunWorkerStateIdle,
	})
	require.NoError(t, err)
	assignee := "member-1"
	_, err = teamStore.CreateTask(ctx, team.Task{
		ID:       "api-task-docs",
		TeamID:   teamID,
		Title:    "Review docs",
		Status:   team.TaskStatusReady,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	mateSession := chat.NewSession(rootSession.UserID)
	mateSession.ID = "api-mate-session"
	require.NoError(t, sessionManager.GetStorage().Save(ctx, mateSession))

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	assertUnmaterializedReadOnly := preserveSessionAgentControllerSessions(t, f)
	unmaterialized, err := controller.List(ctx, rootSession.ID, toolbroker.ListAgentsArgs{PathPrefix: "/root/teams/team-alpha"})
	require.NoError(t, err)
	require.Zero(t, unmaterialized.Count, "inspection must not initialize teammate context")
	unchanged, err := f.storage.Load(ctx, mateSession.ID)
	require.NoError(t, err)
	require.Equal(t, mateSession, unchanged)
	assertUnmaterializedReadOnly()

	// Explicit host maintenance belongs to arrange, never to List.
	handler.SetSessionManager(sessionManager)
	_, err = controller.applyTeamTeammateAgentContexts(ctx, []*chat.Session{mateSession}, rootSession.ID)
	require.NoError(t, err)
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))
	listResult, err := controller.List(ctx, rootSession.ID, toolbroker.ListAgentsArgs{PathPrefix: "/root/teams/team-alpha"})
	require.NoError(t, err)
	require.Equal(t, 1, listResult.Count)
	agent := listResult.Agents[0]
	assert.Equal(t, "api-mate-session", agent.SessionID)
	assert.Equal(t, rootSession.ID, agent.ParentSessionID)
	assert.Equal(t, "/root/teams/team-alpha/member-1", agent.Path)
	assert.Equal(t, 1, agent.Depth)
	assert.Equal(t, "documentation-reviewer", agent.AgentType)
	assert.Equal(t, teamID, agent.TeamID)
	assert.Equal(t, "member-1", agent.TeammateID)
	assert.Equal(t, "api-task-docs", agent.CurrentTaskID)
	assert.Equal(t, string(team.TaskStatusReady), agent.CurrentTaskStatus)

	reloaded, err := sessionManager.Get(ctx, "api-mate-session")
	require.NoError(t, err)
	parent, ok := reloaded.GetContext(toolbroker.AgentSessionContextParentSessionID)
	require.True(t, ok)
	assert.Equal(t, rootSession.ID, parent)
	path, ok := reloaded.GetContext(toolbroker.AgentSessionContextPath)
	require.True(t, ok)
	assert.Equal(t, "/root/teams/team-alpha/member-1", path)
	assert.Empty(t, f.wakes, "inspection must not wake a recipient")
}

func TestSessionAgentController_ProjectsTeamTeammatesIntoAgentRegistry(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	ctx, handler, sessionManager := f.ctx, f.handler, f.handler.sessionManager
	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: t.TempDir() + "/agents.db",
	})
	require.NoError(t, err)
	defer store.Close()
	handler.agentControlAgentStore = store // Host maintenance is explicit below, not a background loop.

	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: t.TempDir() + "/team.db"})
	require.NoError(t, err)
	defer teamStore.Close()
	handler.teamStore = teamStore

	rootSession, err := sessionManager.Get(ctx, "signal-parent")
	require.NoError(t, err)
	teamID, err := teamStore.CreateRun(ctx, team.RunRecord{
		ID:            "team-registry",
		LeadSessionID: rootSession.ID,
	})
	require.NoError(t, err)
	_, err = teamStore.UpsertRunWorker(ctx, team.RunWorker{
		ID:        "member-registry",
		TeamID:    teamID,
		Name:      "Registry Reviewer",
		MemberKey: "documentation-reviewer",
		SessionID: "api-mate-registry-session",
		State:     team.RunWorkerStateIdle,
	})
	require.NoError(t, err)
	mateSession := chat.NewSession(rootSession.UserID)
	mateSession.ID = "api-mate-registry-session"
	require.NoError(t, sessionManager.GetStorage().Save(ctx, mateSession))

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	unmaterializedGuard := &sessionAgentControllerRegistryGuard{AgentRegistryStore: store}
	handler.agentControlAgentStore = unmaterializedGuard
	assertUnmaterializedReadOnly := preserveSessionAgentControllerSessions(t, f)
	unmaterialized, err := controller.List(ctx, rootSession.ID, toolbroker.ListAgentsArgs{PathPrefix: "/root/teams/team-registry"})
	require.NoError(t, err)
	require.Zero(t, unmaterialized.Count)
	unmaterializedRecords, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	require.NoError(t, err)
	require.Empty(t, unmaterializedRecords, "query must not materialize Team registry rows")
	require.Zero(t, unmaterializedGuard.writes)
	assertUnmaterializedReadOnly()

	// Arrange canonical session bindings and durable identities through explicit
	// host maintenance. The subsequent query may read them but cannot repair them.
	handler.SetSessionManager(sessionManager)
	handler.agentControlAgentStore = store
	_, err = controller.applyTeamTeammateAgentContexts(ctx, []*chat.Session{mateSession}, rootSession.ID)
	require.NoError(t, err)
	require.NoError(t, handler.materializeAgentControlAgentProjections(ctx, store, agentcontrol.AgentFilter{RootSessionID: rootSession.ID}))
	before, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	require.NoError(t, err)
	guard := &sessionAgentControllerRegistryGuard{AgentRegistryStore: store}
	handler.agentControlAgentStore = guard
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))
	listResult, err := controller.List(ctx, rootSession.ID, toolbroker.ListAgentsArgs{PathPrefix: "/root/teams/team-registry"})
	require.NoError(t, err)
	require.Equal(t, 1, listResult.Count)

	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		RootSessionID: rootSession.ID,
		PathPrefix:    "/root/teams/team-registry",
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	record := records[0]
	assert.Equal(t, "api-mate-registry-session", record.SessionID)
	assert.Equal(t, agentcontrol.WorkflowSpawnTeam, record.Workflow)
	assert.Equal(t, "team-registry", record.TeamID)
	assert.Equal(t, "member-registry", record.TeammateID)
	assert.Equal(t, "/root/teams/team-registry/member-registry", record.AgentPath)
	after, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{IncludeClosed: true})
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Zero(t, guard.writes)
	assert.Empty(t, f.wakes, "inspection must not wake a recipient")
}

func TestSessionAgentController_SendMessagePersistsMailboxWithoutTargetActor(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))

	result, err := f.controller.SendMessage(f.ctx, "route-fallback-must-not-win", toolbroker.AgentMessageArgs{
		Target:  "/root/child",
		Message: "durable api hello",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "signal-child", result.TargetSessionID)
	assert.True(t, result.Delivered)
	assert.True(t, result.Queued)
	assert.False(t, result.Triggered)
	assert.True(t, result.Status.Accepted)
	assert.Contains(t, result.Status.NextAction, "mailbox_wake_pending")
	// WakeMailbox may build an inbox actor; this offline recipient is unavailable.
	// Its factory verifies persistence preceded routing, without running a command.
	assert.Equal(t, []string{"signal-child"}, f.wakes)
	assert.Zero(t, f.store.stateReads.Load())

	events, err := f.store.ListEvents(f.ctx, "signal-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	event := events[0]
	assert.Equal(t, chat.EventMailboxReceived, event.Type)
	assert.Equal(t, "agent_message", event.Payload["kind"])
	assert.Equal(t, "durable api hello", event.Payload["body"])
	metadata, ok := event.Payload["metadata"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "signal-child", metadata["target_session_id"])
	assert.Equal(t, false, metadata["trigger_turn"])
	assert.Equal(t, toolbroker.AgentMailboxMessageType, metadata["message_type"])
	assert.Equal(t, toolbroker.AgentMailboxMessageAction, metadata["control_action"])
	assert.Equal(t, toolbroker.AgentMailboxWorkflow, metadata["workflow"])
	assert.Equal(t, toolbroker.AgentMailboxMessageKind, metadata["mailbox_kind"])
	assert.Equal(t, "sender-turn", metadata["origin_turn_id"])
	assert.Equal(t, "sender-episode", metadata["origin_episode_id"])
	mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, mail, 1)
	assert.Equal(t, "signal-parent", mail[0].FromAgent)
	assert.Equal(t, "signal-child", mail[0].ToAgent)

	t.Run("durable_failure_never_falls_back_to_actor", func(t *testing.T) {
		f := newAPIMailboxSignalFixture(t)
		t.Cleanup(preserveSessionAgentControllerSessions(t, f))
		f.store.appendErr = errors.New("durable inbox unavailable")
		result, err := f.controller.SendMessage(f.ctx, "signal-parent", toolbroker.AgentMessageArgs{
			Target: "/root/child", Message: "must not reach an actor",
		})
		require.ErrorIs(t, err, f.store.appendErr)
		require.Nil(t, result)
		require.Empty(t, f.wakes)
		require.Zero(t, f.store.stateReads.Load())
		mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 10)
		require.NoError(t, err)
		require.Empty(t, mail)
	})
}

func TestSessionAgentController_FollowupTaskPersistsMailboxWhenTargetBusy(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-busy-followup")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-busy-followup-child"})
	require.NoError(t, err)
	_, err = handler.getSessionHub().GetOrCreate("api-busy-followup-child")
	require.NoError(t, err)
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID: "api-busy-followup-child",
		Status:    chat.SessionRunning,
		UpdatedAt: time.Now().UTC(),
	}))

	result, err := controller.FollowupTask(ctx, rootSession.ID, toolbroker.AgentMessageArgs{
		Target:  "/root/api-busy-followup-child",
		Message: "queue api while busy",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "api-busy-followup-child", result.TargetSessionID)
	assert.True(t, result.Delivered)
	assert.False(t, result.Triggered)

	events, err := handler.getSessionEventStore().ListEvents(ctx, "api-busy-followup-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	event := events[0]
	assert.Equal(t, chat.EventMailboxReceived, event.Type)
	assert.Equal(t, "followup_task", event.Payload["kind"])
	assert.Equal(t, "queue api while busy", event.Payload["body"])
	metadata, ok := event.Payload["metadata"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "api-busy-followup-child", metadata["target_session_id"])
	assert.Equal(t, true, metadata["trigger_turn"])
	assert.Equal(t, toolbroker.AgentMailboxFollowupMessageType, metadata["message_type"])
	assert.Equal(t, toolbroker.AgentMailboxFollowupAction, metadata["control_action"])
	assert.Equal(t, toolbroker.AgentMailboxWorkflow, metadata["workflow"])
	assert.Equal(t, toolbroker.AgentMailboxFollowupKind, metadata["mailbox_kind"])
}

func TestSessionAgentController_WaitUsesRuntimeEventWakeup(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	// The sender's durable inbox and the real actor must use the same stores.
	store := chat.NewInMemoryRuntimeStore(128)
	handler.sessionRuntimeStore = store
	handler.sessionEventStore = store
	handler.supervisionConfig = supervision.Config{MessageSemanticsV2: true}
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	provider := newSessionAgentBlockingProvider("test-session-agent-event-model")
	defer provider.releaseCall()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: provider.Name(),
		MaxRetries:   0,
	})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	handler.SetLLMRuntime(runtime)

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-event")
	require.NoError(t, err)
	callerCtx := agent.WithEpisodeID(
		agent.WithTurnID(toolctx.WithSessionID(ctx, rootSession.ID), "event-origin-turn"),
		"event-origin-episode",
	)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-event-child"})
	require.NoError(t, err)
	receipt, err := controller.SendInput(callerCtx, toolbroker.SendAgentInputArgs{
		ID:      "/root/api-event-child",
		Message: "finish after release",
	})
	require.NoError(t, err)
	require.True(t, receipt.Accepted)
	require.True(t, receipt.Queued)
	require.False(t, receipt.Triggered)
	mail, err := store.ListAgentControlMailbox(ctx, "api-event-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, mail, 1)
	assert.Equal(t, rootSession.ID, mail[0].FromAgent)
	assert.Equal(t, "event-origin-turn", mail[0].Metadata["origin_turn_id"])
	assert.Equal(t, "event-origin-episode", mail[0].Metadata["origin_episode_id"])

	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("child agent did not enter provider call")
	}

	resultCh := make(chan *toolbroker.AgentWaitResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, waitErr := controller.Wait(callerCtx, toolbroker.WaitAgentArgs{
			ID:        "/root/api-event-child",
			TimeoutMs: 2000,
		})
		if waitErr != nil {
			errCh <- waitErr
			return
		}
		resultCh <- result
	}()

	time.Sleep(100 * time.Millisecond)
	provider.releaseCall()

	select {
	case waitErr := <-errCh:
		t.Fatalf("wait failed: %v", waitErr)
	case result := <-resultCh:
		require.NotNil(t, result)
		assert.Equal(t, "api-event-child", result.MatchedSessionID)
		assert.Equal(t, 1, result.ReadyCount)
	case <-time.After(450 * time.Millisecond):
		t.Fatal("wait did not wake from runtime event")
	}
	terminal := apiDirectTerminalEvent(t, store, "api-event-child")
	assert.Equal(t, true, terminal.Payload["success"])
	assert.Equal(t, "event-origin-turn", terminal.Payload["origin_turn_id"])
	assert.Equal(t, "event-origin-episode", terminal.Payload["origin_episode_id"])
}

func TestSessionAgentController_WaitUsesEventStoreWakeup(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-event-store-wait")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-event-store-wait-child"})
	require.NoError(t, err)
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID: "api-event-store-wait-child",
		Status:    chat.SessionRunning,
		UpdatedAt: time.Now().UTC(),
	}))

	resultCh := make(chan *toolbroker.AgentWaitResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, waitErr := controller.Wait(context.Background(), toolbroker.WaitAgentArgs{
			ID:        "/root/api-event-store-wait-child",
			TimeoutMs: 2000,
		})
		if waitErr != nil {
			errCh <- waitErr
			return
		}
		resultCh <- result
	}()

	time.Sleep(100 * time.Millisecond)
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID: "api-event-store-wait-child",
		Status:    chat.SessionIdle,
		UpdatedAt: time.Now().UTC(),
	}))
	_, err = handler.getSessionEventStore().AppendEvent(ctx, runtimeevents.Event{
		Type:      chat.EventSessionEnd,
		SessionID: "api-event-store-wait-child",
		Payload:   map[string]interface{}{"success": true},
	})
	require.NoError(t, err)

	select {
	case readErr := <-errCh:
		t.Fatalf("wait failed: %v", readErr)
	case result := <-resultCh:
		require.NotNil(t, result)
		assert.Equal(t, "api-event-store-wait-child", result.MatchedSessionID)
		assert.Equal(t, 1, result.ReadyCount)
		assert.Equal(t, []string{"api-event-store-wait-child"}, result.ReadyIDs)
		assert.True(t, strings.HasPrefix(result.NextAction, "consume_ready_outputs"), "next_action=%q", result.NextAction)
		assert.Positive(t, result.WaitedMs)
	case <-time.After(450 * time.Millisecond):
		t.Fatal("subagent_wait did not wake from event store append")
	}
}

func TestSessionAgentController_ReadEventsUsesEventStoreWakeup(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-read-event")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-read-event-child"})
	require.NoError(t, err)

	resultCh := make(chan *toolbroker.AgentEventsResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, readErr := controller.ReadEvents(context.Background(), toolbroker.ReadAgentEventsArgs{
			ID:       "/root/api-read-event-child",
			AfterSeq: 0,
			Limit:    20,
			WaitMs:   2000,
		})
		if readErr != nil {
			errCh <- readErr
			return
		}
		resultCh <- result
	}()

	time.Sleep(100 * time.Millisecond)
	store := handler.getSessionEventStore()
	require.NotNil(t, store)
	event := runtimeevents.Event{
		Type:      chat.EventAssistantMessage,
		SessionID: "api-read-event-child",
		Payload:   map[string]interface{}{"content": "event read done"},
	}
	_, err = store.AppendEvent(ctx, event)
	require.NoError(t, err)

	select {
	case readErr := <-errCh:
		t.Fatalf("read events failed: %v", readErr)
	case result := <-resultCh:
		require.NotNil(t, result)
		assert.Equal(t, "api-read-event-child", result.SessionID)
		assert.Equal(t, 1, result.Count)
		if assert.Len(t, result.Events, 1) {
			assert.Equal(t, chat.EventAssistantMessage, result.Events[0].Type)
		}
	case <-time.After(450 * time.Millisecond):
		t.Fatal("subagent_events did not wake from event store append")
	}
}

func TestAPIMailboxPreviewAndWaitUseDifferentCursors(t *testing.T) {
	ctx := context.Background()
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	s := agentmailbox.NewMemoryStore()
	h.SetAgentMailboxStore(s)
	defer h.SetAgentMailboxStore(nil)
	c := &sessionAgentController{handler: h}
	for _, id := range []string{"first", "second"} {
		_, _, err := s.Append(ctx, agentmailbox.Message{MessageID: id, ParentSessionID: "parent", TaskID: id, Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted, Summary: id})
		require.NoError(t, err)
	}
	args := toolbroker.WaitAgentArgs{SessionID: "parent", MailboxOnly: true, Peek: true, AfterSeq: 1, MailboxPreview: true}
	preview, err := c.Wait(ctx, args)
	require.NoError(t, err)
	require.Equal(t, int64(2), preview.LatestSeq)
	args.MailboxPreview = false
	for _, peek := range []bool{true, false} {
		args.Peek = peek
		page, err := c.Wait(ctx, args)
		require.NoError(t, err)
		require.Equal(t, int64(1), page.LatestSeq)
	}
}

func TestSessionAgentController_WaitWithoutTargetUsesParentMailbox(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	mailbox := agentmailbox.NewMemoryStore()
	handler.SetAgentMailboxStore(mailbox)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-parent-mailbox")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	resultCh := make(chan *toolbroker.AgentWaitResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, waitErr := controller.Wait(context.Background(), toolbroker.WaitAgentArgs{
			SessionID:   rootSession.ID,
			MailboxOnly: true,
			TimeoutMs:   2000,
		})
		if waitErr != nil {
			errCh <- waitErr
			return
		}
		resultCh <- result
	}()

	time.Sleep(100 * time.Millisecond)
	_, _, err = mailbox.Append(ctx, agentmailbox.Message{
		MessageID:       "msg-api-parent-mailbox",
		ParentSessionID: rootSession.ID,
		TaskID:          "task-api-parent-mailbox",
		ChildID:         "child-1",
		Kind:            agentmailbox.KindTerminal,
		Status:          agentmailbox.StatusCompleted,
		Summary:         "api parent mailbox hello",
	})
	require.NoError(t, err)

	select {
	case waitErr := <-errCh:
		t.Fatalf("wait failed: %v", waitErr)
	case result := <-resultCh:
		require.NotNil(t, result)
		require.NotNil(t, result.Mailbox)
		require.Len(t, result.Mailbox.Messages, 1)
		assert.Equal(t, int64(1), result.LatestSeq)
		assert.Equal(t, int64(1), result.Mailbox.Messages[0].Seq)
		assert.Equal(t, "api parent mailbox hello", result.Mailbox.Messages[0].Summary)
		assert.Contains(t, result.NextAction, "consume_mailbox_messages")
		assert.Positive(t, result.WaitedMs)
	case <-time.After(450 * time.Millisecond):
		t.Fatal("subagent_wait did not wake from parent mailbox event")
	}
}

func TestSessionAgentController_ApprovalEdgeAppendsAttentionMailbox(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	mailbox := agentmailbox.NewMemoryStore()
	handler.SetAgentMailboxStore(mailbox)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler.SetSessionManager(sessionManager)

	child := chat.NewSession("api-approval-user")
	child.ID = "api-approval-child"
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, "api-approval-parent")
	require.NoError(t, sessionManager.GetStorage().Save(ctx, child))

	controller := &sessionAgentController{handler: handler}
	controller.projectAgentApproval(ctx, "api-approval-parent", child.ID, "/root/api-approval-child", chat.EventApprovalRequested, map[string]interface{}{
		"request_id": "api-approval-request",
		"tool_name":  "write_file",
		"reason":     "test approval",
	})

	messages, err := mailbox.ReadAfter(ctx, "api-approval-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, agentmailbox.KindAttention, messages[0].Kind)
	assert.Equal(t, agentmailbox.StatusNeedsAttention, messages[0].Status)
	assert.Equal(t, child.ID, messages[0].TaskID)
	assert.Equal(t, "approval_required", messages[0].ErrorClass)

	controller.resolveAgentApproval(ctx, "api-approval-parent", child.ID, "/root/api-approval-child", chat.EventApprovalResolved, map[string]interface{}{
		"request_id": "api-approval-request",
		"allowed":    true,
	})
	resolution, err := mailbox.ReadAfter(ctx, "api-approval-parent", agentmailbox.ConsumerParent, messages[0].Seq, 10)
	require.NoError(t, err)
	require.Len(t, resolution, 1)
	assert.Equal(t, agentmailbox.KindProgress, resolution[0].Kind)
	assert.Equal(t, agentmailbox.StatusRunning, resolution[0].Status)
	assert.Equal(t, child.ID, resolution[0].TaskID)
	assert.Contains(t, resolution[0].Summary, "resolved")
}

func TestSessionAgentController_ReadEventsWithoutTargetUsesParentMailbox(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-parent-events")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	resultCh := make(chan *toolbroker.AgentEventsResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, readErr := controller.ReadEvents(context.Background(), toolbroker.ReadAgentEventsArgs{
			SessionID:   rootSession.ID,
			MailboxOnly: true,
			AfterSeq:    0,
			Limit:       20,
			WaitMs:      2000,
		})
		if readErr != nil {
			errCh <- readErr
			return
		}
		resultCh <- result
	}()

	time.Sleep(100 * time.Millisecond)
	store := handler.getSessionEventStore()
	require.NotNil(t, store)
	_, err = store.AppendEvent(ctx, runtimeevents.Event{
		Type:      chat.EventAssistantMessage,
		SessionID: rootSession.ID,
		Payload:   map[string]interface{}{"content": "not mailbox"},
	})
	require.NoError(t, err)
	err = controller.deliverAgentMailboxEvent(ctx, rootSession.ID, team.MailMessage{
		FromAgent: "child-1",
		ToAgent:   "parent",
		Kind:      "agent_message",
		Body:      "api parent mailbox event read hello",
	})
	require.NoError(t, err)

	select {
	case readErr := <-errCh:
		t.Fatalf("read failed: %v", readErr)
	case result := <-resultCh:
		require.NotNil(t, result)
		assert.Equal(t, rootSession.ID, result.SessionID)
		assert.Equal(t, 1, result.Count)
		assert.Equal(t, int64(1), result.LatestSeq)
		if assert.Len(t, result.Events, 1) {
			assert.Equal(t, chat.EventMailboxReceived, result.Events[0].Type)
			assert.Equal(t, int64(1), result.Events[0].Seq)
			assert.Equal(t, int64(1), result.Events[0].Payload["mailbox_seq"])
			assert.Equal(t, "api parent mailbox event read hello", result.Events[0].Payload["body"])
		}
	case <-time.After(450 * time.Millisecond):
		t.Fatal("subagent_events did not wake from parent mailbox event")
	}
}

func TestSessionAgentController_ReadEventsWithoutTargetMergesAgentControlMailbox(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-parent-merged-events")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	err = controller.deliverAgentMailboxEvent(ctx, rootSession.ID, team.MailMessage{
		FromAgent: "child-1",
		ToAgent:   "parent",
		Kind:      "info",
		Body:      "api legacy mailbox",
	})
	require.NoError(t, err)
	err = controller.deliverAgentMailboxEvent(ctx, rootSession.ID, toolbroker.BuildAgentMailboxMessage("child-2", "parent", "api control mailbox", false))
	require.NoError(t, err)

	result, err := controller.ReadEvents(ctx, toolbroker.ReadAgentEventsArgs{
		SessionID:   rootSession.ID,
		MailboxOnly: true,
		AfterSeq:    0,
		Limit:       20,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, rootSession.ID, result.SessionID)
	assert.Equal(t, 2, result.Count)
	assert.Equal(t, int64(2), result.LatestSeq)
	if assert.Len(t, result.Events, 2) {
		assert.Equal(t, "api legacy mailbox", result.Events[0].Payload["body"])
		assert.Equal(t, "api control mailbox", result.Events[1].Payload["body"])
		assert.NotNil(t, result.Events[1].Payload["metadata"])
	}
}

func TestSessionAgentController_MirrorsChildCompletionToParentEvents(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetAgentMailboxStore(agentmailbox.NewMemoryStore())
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	hookPayloads := make(chan map[string]interface{}, 2)
	hookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode hook payload: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hookPayloads <- payload
		_, _ = w.Write([]byte(`{"action":"continue"}`))
	}))
	defer hookServer.Close()
	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	runtimeConfig.Hooks = []runtimehooks.HookConfig{
		{
			ID:    "api-spawn-agent-start",
			Event: runtimehooks.EventSubagentStart,
			Exec:  runtimehooks.ExecConfig{Type: "http", URL: hookServer.URL},
		},
		{
			ID:    "api-spawn-agent-stop",
			Event: runtimehooks.EventSubagentStop,
			Exec:  runtimehooks.ExecConfig{Type: "http", URL: hookServer.URL},
		},
	}
	handler.SetRuntimeConfig(runtimeConfig, "")
	enabled := true
	handler.SetAICLIConfig(&agentconfig.Config{
		AICLI: &agentconfig.AICLIConfig{
			Subagents: &agentconfig.AICLISubagentsConfig{
				Routing: &agentconfig.AICLISubagentRoutingConfig{
					Enabled:                        &enabled,
					AllowExplicitProviderOverride:  true,
					AllowExplicitModelOverride:     true,
					AllowExplicitReasoningOverride: true,
				},
			},
		},
	})

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-completion")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{
		ID:                  "api-completion-child",
		AgentType:           "worker",
		Provider:            "codex",
		Model:               "gpt-5.4",
		ReasoningEffort:     "high",
		Difficulty:          "hard",
		DifficultySource:    "explicit",
		DifficultyRationale: "completion audit",
		RouteSource:         "explicit_override",
	})
	require.NoError(t, err)
	startHook := waitAPIHookPayload(t, hookPayloads)
	assert.Equal(t, "api-completion-child", startHook["session_id"])
	assert.Equal(t, rootSession.ID, startHook["parent_session_id"])
	assert.Equal(t, "/root/api-completion-child", startHook["path"])
	assert.Equal(t, "worker", startHook["agent_type"])
	assert.Equal(t, "hard", startHook["difficulty"])
	assert.Equal(t, "codex", startHook["route_provider"])
	assert.Equal(t, "gpt-5.4", startHook["route_model"])
	assert.Equal(t, "high", startHook["route_reasoning_effort"])
	assert.Equal(t, "explicit_override", startHook["route_source"])

	childEnd := runtimeevents.Event{
		Type:      chat.EventSessionEnd,
		SessionID: "api-completion-child",
		TraceID:   "trace-api-child-complete",
		Payload: map[string]interface{}{
			"final":              true,
			"success":            true,
			"output_present":     true,
			"steps":              5,
			"seq":                int64(55),
			"usage_total_tokens": 1200,
		},
	}
	completionChild, err := sessionManager.Get(ctx, "api-completion-child")
	require.NoError(t, err)
	completionChild.AddMessage(*runtimetypes.NewAssistantMessage("API_DIRECT_FINAL"))
	require.NoError(t, sessionManager.Update(ctx, completionChild))
	handler.getRuntimeEventBus().Publish(childEnd)
	stopHook := waitAPIHookPayload(t, hookPayloads)
	assert.Equal(t, "api-completion-child", stopHook["session_id"])
	assert.Equal(t, chat.EventSessionEnd, stopHook["source_event_type"])
	assert.Equal(t, string(chat.SessionIdle), stopHook["status"])
	assert.Equal(t, true, stopHook["success"])
	assert.Equal(t, "worker", stopHook["agent_type"])
	assert.Equal(t, "hard", stopHook["difficulty"])
	assert.Equal(t, "gpt-5.4", stopHook["route_model"])
	assert.Equal(t, float64(5), stopHook["steps"])
	assert.Equal(t, float64(1200), stopHook["usage_total_tokens"])

	mailboxMessages, err := handler.AgentMailboxStore().ReadAfter(ctx, rootSession.ID, agentmailbox.ConsumerParent, 0, 20)
	require.NoError(t, err)
	require.Len(t, mailboxMessages, 1)
	report := mailboxMessages[0]
	require.Equal(t, agentmailbox.KindTerminal, report.Kind)
	require.Equal(t, agentmailbox.StatusCompleted, report.Status)
	require.Equal(t, "api-completion-child", report.TaskID)
	require.Equal(t, "api-completion-child", report.ChildID)
	require.Contains(t, report.Summary, "API_DIRECT_FINAL")

	store := handler.getSessionEventStore()
	require.NotNil(t, store)
	events, err := store.ListEvents(ctx, rootSession.ID, 0, 20)
	require.NoError(t, err)
	require.Len(t, events, 1)
	event := events[0]
	assert.Equal(t, "subagent.completed", event.Type)
	assert.Equal(t, rootSession.ID, event.SessionID)
	assert.Equal(t, "api-completion-child", event.Payload["session_id"])
	assert.Equal(t, "/root/api-completion-child", event.Payload["path"])
	assert.Equal(t, "worker", event.Payload["agent_type"])
	assert.Equal(t, string(chat.SessionIdle), event.Payload["status"])
	assert.Equal(t, true, event.Payload["success"])
	assert.Equal(t, 5, event.Payload["steps"])
	assert.Equal(t, int64(55), event.Payload["source_event_seq"])
	assert.Equal(t, true, event.Payload["display_mirror"])
	assert.Equal(t, toolbroker.SubagentCompletionMirrorSource, event.Payload["mirror_source"])
	assert.Equal(t, "delivered", event.Payload["mailbox_delivery_status"])
	assert.Equal(t, agentcontrol.MessageTypeSubagentCompleted, event.Payload["message_type"])
	assert.Equal(t, agentcontrol.ActionAgentCompleted, event.Payload["control_action"])
	assert.Equal(t, "hard", event.Payload["difficulty"])
	assert.Equal(t, "explicit", event.Payload["difficulty_source"])
	assert.Equal(t, "completion audit", event.Payload["difficulty_rationale"])
	assert.Equal(t, "codex", event.Payload["route_provider"])
	assert.Equal(t, "gpt-5.4", event.Payload["route_model"])
	assert.Equal(t, "high", event.Payload["route_reasoning_effort"])
	assert.Equal(t, "explicit_override", event.Payload["route_source"])
	assert.Equal(t, 1200, event.Payload["usage_total_tokens"])
}

func waitAPIHookPayload(t *testing.T, payloads <-chan map[string]interface{}) map[string]interface{} {
	t.Helper()
	select {
	case payload := <-payloads:
		return payload
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for API hook payload")
		return nil
	}
}

type sessionAgentBlockingProvider struct {
	name        string
	entered     chan struct{}
	release     chan struct{}
	enterOnce   sync.Once
	releaseOnce sync.Once
}

func newSessionAgentBlockingProvider(name string) *sessionAgentBlockingProvider {
	return &sessionAgentBlockingProvider{
		name:    name,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (p *sessionAgentBlockingProvider) Name() string {
	return p.name
}

func (p *sessionAgentBlockingProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.enterOnce.Do(func() {
		close(p.entered)
	})
	select {
	case <-p.release:
		return &llm.LLMResponse{
			Content: "event done",
			Model:   p.name,
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *sessionAgentBlockingProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, nil
}

func (p *sessionAgentBlockingProvider) CountTokens(text string) int {
	return len(text) / 4
}

func (p *sessionAgentBlockingProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		MaxContextTokens:  128000,
		MaxOutputTokens:   4096,
		SupportsTools:     true,
		SupportsStreaming: true,
		SupportsJSONMode:  true,
	}
}

func (p *sessionAgentBlockingProvider) CheckHealth(ctx context.Context) error {
	return nil
}

func (p *sessionAgentBlockingProvider) releaseCall() {
	p.releaseOnce.Do(func() {
		close(p.release)
	})
}

var _ llm.Provider = (*sessionAgentBlockingProvider)(nil)

func TestAPIControllerCompleteSupervisedRunMarksTerminalAndOutbox(t *testing.T) {
	ctx := context.Background()
	handler, store, _ := newAPIWakeTestHandler(t, "api-sup-complete")
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler.SetSessionManager(sessionManager)
	supervisor := handler.getExecutionSupervisor()
	require.NotNil(t, supervisor, "supervision store configured, watchdog must be built")

	run, err := supervisor.StartRun(ctx, supervision.RunSpec{
		SessionID:       "child-run-1",
		ParentSessionID: "parent-1",
	})
	require.NoError(t, err)

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	controller.completeSupervisedRun(ctx, "parent-1", "child-run-1", string(chat.SessionIdle), chat.EventSessionEnd)

	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, supervision.RunStatusSucceeded, got.Status)
	require.NotNil(t, got.FinishedAt)

	entries, err := store.ListUndeliveredOutbox(ctx, 10)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, run.RunID, entries[0].RunID)
	require.Equal(t, "parent-1", entries[0].ParentSessionID)
}

func TestAPIControllerCompleteSupervisedRunInterruptedMapsCanceled(t *testing.T) {
	ctx := context.Background()
	handler, store, _ := newAPIWakeTestHandler(t, "api-sup-complete-interrupted")
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler.SetSessionManager(sessionManager)
	supervisor := handler.getExecutionSupervisor()
	require.NotNil(t, supervisor)

	run, err := supervisor.StartRun(ctx, supervision.RunSpec{
		SessionID:       "child-run-2",
		ParentSessionID: "parent-2",
	})
	require.NoError(t, err)

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	controller.completeSupervisedRun(ctx, "parent-2", "child-run-2", string(chat.SessionStopped), chat.EventSessionInterrupted)

	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, supervision.RunStatusCanceled, got.Status)
}

// TestAPIWaitAgentSnapshotAttachesExecutionRunSupervision verifies P6-2:
// subagent_wait/subagent_list status snapshots expose the durable execution run
// supervision fields (run status, attempt, deadlines, heartbeat, progress)
// so operators can distinguish "still healthy", "waiting approval", "no
// progress" and "being canceled" from a single view.
func TestAPIWaitAgentSnapshotAttachesExecutionRunSupervision(t *testing.T) {
	ctx := context.Background()
	handler, _, _ := newAPIWakeTestHandler(t, "api-wait-run-sup")
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler.SetSessionManager(sessionManager)
	supervisor := handler.getExecutionSupervisor()
	require.NotNil(t, supervisor)

	// The child session must exist for snapshot() to reach the supervision
	// enrichment path. GetOrCreate ignores the requested sessionID when the
	// session is missing, so create the child with an explicit ID instead.
	root, err := sessionManager.Create(ctx, "parent-sup-1")
	require.NoError(t, err)
	child := chat.NewSession(root.UserID)
	child.ID = "child-sup-1"
	require.NoError(t, sessionManager.GetStorage().Save(ctx, child))

	run, err := supervisor.StartRun(ctx, supervision.RunSpec{
		SessionID:       "child-sup-1",
		ParentSessionID: "parent-sup-1",
	})
	require.NoError(t, err)

	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	result, err := controller.snapshot(ctx, "child-sup-1")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, run.RunID, result.RunID)
	assert.Equal(t, supervision.RunStatusQueued, result.RunStatus,
		"a freshly started run is queued until the supervisor scan activates it")
	assert.Equal(t, 1, result.Attempt)
	assert.GreaterOrEqual(t, result.MaxAttempts, 1)
	assert.NotEmpty(t, result.ExecutionDeadlineAt,
		"default policy must set an execution deadline on the run")

	// Progress is reflected in the snapshot after RecordExecutionProgress.
	updated, err := supervisor.RecordProgress(ctx, supervision.RunProgressEvent{
		RunID: run.RunID,
		Kind:  "progress",
	})
	require.NoError(t, err)
	require.True(t, updated)
	result, err = controller.snapshot(ctx, "child-sup-1")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.NotEmpty(t, result.LastProgressAt, "progress must be visible in the snapshot")
	assert.NotEmpty(t, result.LastHeartbeatAt)
}

func TestAPIControllerCompleteSupervisedRunNoopWithoutRun(t *testing.T) {
	ctx := context.Background()
	handler, store, _ := newAPIWakeTestHandler(t, "api-sup-complete-noop")
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	handler.SetSessionManager(sessionManager)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)
	controller.completeSupervisedRun(ctx, "parent-3", "never-spawned-child", string(chat.SessionIdle), chat.EventSessionEnd)
	entries, err := store.ListUndeliveredOutbox(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestSessionAgentController_ReadEventsReportsPagination(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	defer sessionManager.Stop()
	defer handler.getSessionHub().StopAll()
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	rootSession, err := sessionManager.Create(ctx, "user-session-agent-controller-read-page")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-read-page-child"})
	require.NoError(t, err)

	store := handler.getSessionEventStore()
	require.NotNil(t, store)
	for _, content := range []string{"page event 1", "page event 2", "page event 3", "page event 4", "page event 5"} {
		_, err = store.AppendEvent(ctx, runtimeevents.Event{
			Type:      chat.EventAssistantMessage,
			SessionID: "api-read-page-child",
			Payload:   map[string]interface{}{"content": content},
		})
		require.NoError(t, err)
	}

	result, err := controller.ReadEvents(ctx, toolbroker.ReadAgentEventsArgs{
		ID:       "/root/api-read-page-child",
		AfterSeq: 0,
		Limit:    2,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 2, result.Count)
	require.True(t, result.HasMore)
	require.Equal(t, 3, result.UnreadCount)
	require.Contains(t, result.NextAction, "after_seq=2")

	// The follow-up page drains the remaining events and stops advertising more.
	next, err := controller.ReadEvents(ctx, toolbroker.ReadAgentEventsArgs{
		ID:       "/root/api-read-page-child",
		AfterSeq: result.LatestSeq,
		Limit:    10,
	})
	require.NoError(t, err)
	require.NotNil(t, next)
	require.Equal(t, 3, next.Count)
	require.False(t, next.HasMore)
	require.Zero(t, next.UnreadCount)
}

// MessageSemanticsV2 controls audit/drain wiring, not parent lifecycle authority:
// both versions enqueue instructions; the recipient owns admission and terminal results.
func newSessionAgentSemanticsV2Host(t *testing.T, v2 bool) (*Handler, *chat.SessionManager) {
	t.Helper()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(sessionManager.Stop)
	t.Cleanup(handler.getSessionHub().StopAll)
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")
	cfg := supervision.Config{}
	if v2 {
		cfg.MessageSemanticsV2 = true
	}
	handler.SetSupervisionConfig(cfg)
	t.Cleanup(func() { handler.SetSupervisionConfig(supervision.Config{}) })
	return handler, sessionManager
}

func markSessionAgentBusy(t *testing.T, handler *Handler, sessionID string) {
	t.Helper()
	actor, err := handler.getSessionHub().GetOrCreate(sessionID)
	require.NoError(t, err)
	require.NoError(t, actor.UpdateStateForTest(context.Background(), func(state *chat.RuntimeState) error {
		state.Status = chat.SessionRunning
		state.UpdatedAt = time.Now().UTC()
		return nil
	}))
	require.NoError(t, handler.getSessionRuntimeStore().SaveState(context.Background(), &chat.RuntimeState{
		SessionID: sessionID,
		Status:    chat.SessionRunning,
		UpdatedAt: time.Now().UTC(),
	}))
}

func TestSessionAgentControllerV2SendInputBusyQueuesWithAudit(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	f.handler.supervisionConfig = supervision.Config{MessageSemanticsV2: true}
	state := &chat.RuntimeState{
		SessionID: "signal-child", Status: chat.SessionRunning,
		CurrentTurnID: "child-turn", CurrentEpisodeID: "child-episode",
		UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, state))
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))

	result, err := f.controller.SendInput(f.ctx, toolbroker.SendAgentInputArgs{
		ID:      "/root/child",
		Message: "queue input while busy",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Accepted)
	assert.True(t, result.Queued)
	assert.True(t, result.Delivered)
	assert.False(t, result.Triggered)
	assert.Equal(t, "message_queued", result.Status)
	assert.Empty(t, result.SessionState)
	assert.Empty(t, result.ExecutionStatus)
	assert.Contains(t, result.NextAction, "subagent_wait")

	mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, mail, 1)
	assert.Equal(t, toolbroker.AgentMailboxFollowupKind, mail[0].Kind)
	assert.Equal(t, "queue input while busy", mail[0].Body)
	assert.Equal(t, "signal-parent", mail[0].FromAgent)
	assert.Equal(t, "signal-child", mail[0].ToAgent)
	assert.Equal(t, true, mail[0].Metadata["trigger_turn"])
	assert.Equal(t, chat.MailboxDeliveryStatusQueued, mail[0].Metadata["mailbox_delivery_status"])
	assert.Equal(t, "sender-turn", mail[0].Metadata["origin_turn_id"])
	assert.Equal(t, "sender-episode", mail[0].Metadata["origin_episode_id"])

	// Delivery audit belongs to the trusted caller, not the recipient.
	parentEvents, err := f.store.ListEvents(f.ctx, "signal-parent", 0, 10)
	require.NoError(t, err)
	require.Len(t, parentEvents, 1)
	audit := parentEvents[0]
	assert.Equal(t, chat.EventMailboxDelivery, audit.Type)
	assert.Equal(t, chat.MailboxDeliveryStatusQueued, audit.Payload["mailbox_delivery_status"])
	assert.Equal(t, "signal-child", audit.Payload["target_session_id"])
	assert.Equal(t, toolbroker.ToolSubagentInput, audit.Payload["tool"])
	assert.Equal(t, mail[0].ID, audit.Payload["message_id"])
	targetEvents, err := f.store.ListEvents(f.ctx, "signal-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, targetEvents, 1)
	assert.Equal(t, chat.EventMailboxReceived, targetEvents[0].Type)
	assert.Equal(t, []string{"signal-child"}, f.wakes)
	assert.Zero(t, f.store.stateReads.Load(), "sender must not inspect or stop the busy run")
	afterState, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, "signal-child")
	require.NoError(t, err)
	assert.Equal(t, state, afterState)
}

func TestSessionAgentControllerV2SendInputApprovalKeepsRecipientDecision(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	f.handler.supervisionConfig = supervision.Config{MessageSemanticsV2: true}
	state := &chat.RuntimeState{
		SessionID: "signal-child", Status: chat.SessionWaitingApproval,
		CurrentTurnID: "child-turn", CurrentEpisodeID: "child-episode",
		PendingApproval: &chat.ApprovalRequest{
			ID: "apr-api-1", Reason: "write a file", ExpiresAt: time.Now().Add(-time.Hour),
		},
		UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, state))
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))

	result, err := f.controller.SendInput(f.ctx, toolbroker.SendAgentInputArgs{
		ID:      "/root/child",
		Message: "steer while blocked on approval",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Accepted)
	assert.True(t, result.Queued)
	assert.True(t, result.Delivered)
	assert.False(t, result.Triggered, "only the recipient may admit work across its approval gate")
	assert.Equal(t, "message_queued", result.Status)
	assert.Empty(t, result.PendingApprovalID)
	assert.Empty(t, result.SessionState)
	assert.Empty(t, result.ExecutionStatus)
	assert.Contains(t, result.NextAction, "subagent_wait")
	assert.NotContains(t, result.NextAction, "approval_first")
	assert.NotContains(t, result.NextAction, "apr-api-1")

	mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, mail, 1)
	assert.Equal(t, toolbroker.AgentMailboxFollowupKind, mail[0].Kind)
	assert.Equal(t, "signal-parent", mail[0].FromAgent)
	assert.Equal(t, "signal-child", mail[0].ToAgent)
	assert.Equal(t, true, mail[0].Metadata["trigger_turn"])
	assert.Equal(t, "sender-turn", mail[0].Metadata["origin_turn_id"])
	assert.Equal(t, "sender-episode", mail[0].Metadata["origin_episode_id"])
	assert.Equal(t, []string{"signal-child"}, f.wakes)
	assert.Zero(t, f.store.stateReads.Load(), "sender must not inspect or repair even an expired approval")
	afterState, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, "signal-child")
	require.NoError(t, err)
	assert.Equal(t, state, afterState)
}

func TestSessionAgentControllerWaitEndsOnCallerSteerInterrupt(t *testing.T) {
	ctx := context.Background()
	handler, sessionManager := newSessionAgentSemanticsV2Host(t, true)
	rootSession, err := sessionManager.Create(ctx, "user-v2-steer-wait")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()
	require.NotNil(t, controller)

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-steer-wait-child"})
	require.NoError(t, err)
	markSessionAgentBusy(t, handler, "api-steer-wait-child")

	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	resultCh := make(chan *toolbroker.AgentWaitResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, waitErr := controller.Wait(waitCtx, toolbroker.WaitAgentArgs{ID: "api-steer-wait-child", TimeoutMs: 30000})
		if waitErr != nil {
			errCh <- waitErr
			return
		}
		resultCh <- result
	}()

	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case waitErr := <-errCh:
		t.Fatalf("AC-P2-7e: steer 打断后等待段应返回可读结果而不是硬失败: %v", waitErr)
	case result := <-resultCh:
		require.NotNil(t, result)
		assert.True(t, result.Interrupted, "AC-P2-7e: 调用方被 steer/打断 ⇒ 等待段立即结束")
		assert.False(t, result.TimedOut, "被打断的等待不得谎报为观测窗口超时")
		assert.True(t, result.ExecutionContinues, "子代理继续运行，不被取消")
		assert.Contains(t, result.NextAction, "steer_pending")
	case <-time.After(10 * time.Second):
		t.Fatal("AC-P2-7e: steer 打断后等待段必须立即返回")
	}
}

func TestSessionAgentControllerV1SendInputBusyQueuesWithoutV2Audit(t *testing.T) {
	f := newAPIMailboxSignalFixture(t)
	require.False(t, f.handler.supervisionConfig.MessageSemanticsV2Enabled())
	state := &chat.RuntimeState{
		SessionID: "signal-child", Status: chat.SessionRunning,
		CurrentTurnID: "child-turn", CurrentEpisodeID: "child-episode",
		UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, state))
	t.Cleanup(preserveSessionAgentControllerSessions(t, f))

	result, err := f.controller.SendInput(f.ctx, toolbroker.SendAgentInputArgs{
		ID:      "/root/child",
		Message: "queue input with v2 audit disabled",
	})
	require.NoError(t, err, "lifecycle ownership is not conditional on the v2 audit flag")
	require.NotNil(t, result)
	assert.True(t, result.Accepted)
	assert.True(t, result.Delivered)
	assert.True(t, result.Queued)
	assert.False(t, result.Triggered)
	assert.Equal(t, "message_queued", result.Status)
	assert.Empty(t, result.SessionState)
	assert.Empty(t, result.ExecutionStatus)
	assert.Contains(t, result.NextAction, "subagent_wait")

	mail, err := f.store.ListAgentControlMailbox(f.ctx, "signal-child", 0, 10)
	require.NoError(t, err)
	require.Len(t, mail, 1)
	assert.Equal(t, toolbroker.AgentMailboxFollowupKind, mail[0].Kind)
	assert.Equal(t, "signal-parent", mail[0].FromAgent)
	assert.Equal(t, "signal-child", mail[0].ToAgent)
	assert.Equal(t, true, mail[0].Metadata["trigger_turn"])
	assert.Equal(t, "sender-turn", mail[0].Metadata["origin_turn_id"])
	assert.Equal(t, "sender-episode", mail[0].Metadata["origin_episode_id"])
	for _, id := range []string{"signal-parent", "signal-child"} {
		events, err := f.store.ListEvents(f.ctx, id, 0, 10)
		require.NoError(t, err)
		for _, event := range events {
			assert.NotEqual(t, chat.EventMailboxDelivery, event.Type, "v1 must not write v2 audit events")
		}
	}
	assert.Equal(t, []string{"signal-child"}, f.wakes)
	assert.Zero(t, f.store.stateReads.Load())
	afterState, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, "signal-child")
	require.NoError(t, err)
	assert.Equal(t, state, afterState)
}

func TestSessionAgentControllerV2TerminalTargetQueuesBeforeRecipientRejection(t *testing.T) {
	for _, operation := range apiMailboxSignalOperations() {
		if operation.name != "send" && operation.name != "followup" && operation.name != "input-followup" {
			continue
		}
		t.Run(operation.name, func(t *testing.T) {
			f := newAPIMailboxSignalFixture(t)
			f.handler.supervisionConfig = supervision.Config{MessageSemanticsV2: true}
			child, err := f.storage.Load(f.ctx, "signal-child")
			require.NoError(t, err)
			child.State = chat.StateClosed
			child.SetContext(toolbroker.AgentSessionContextParentTurnID, "original-child-turn")
			child.SetContext(toolbroker.AgentSessionContextParentEpisodeID, "original-child-episode")
			require.NoError(t, f.storage.Save(f.ctx, child))
			state := &chat.RuntimeState{
				SessionID: child.ID, Status: chat.SessionStopped, UpdatedAt: time.Now().UTC(),
			}
			require.NoError(t, f.store.InMemoryRuntimeStore.SaveState(f.ctx, state))
			assertSenderUnchanged := preserveSessionAgentControllerSessions(t, f)

			receipt, err := operation.call(f.ctx, f.controller, "/root/child")
			require.NoError(t, err, "even a closed address must accept durable mail before recipient admission")
			require.NotNil(t, receipt)
			assert.True(t, receipt.Accepted)
			assert.True(t, receipt.Delivered)
			assert.True(t, receipt.Queued)
			assert.False(t, receipt.Triggered)
			assert.Equal(t, "message_queued", receipt.Status)
			assert.Empty(t, receipt.SessionState)
			assert.Empty(t, receipt.ExecutionStatus)
			assert.Contains(t, receipt.NextAction, "subagent_wait")
			mail, err := f.store.ListAgentControlMailbox(f.ctx, child.ID, 0, 10)
			require.NoError(t, err)
			require.Len(t, mail, 1)
			assert.Equal(t, operation.kind, mail[0].Kind)
			assert.Equal(t, operation.trigger, mail[0].Metadata["trigger_turn"])
			assert.Equal(t, "signal-parent", mail[0].FromAgent)
			assert.Equal(t, child.ID, mail[0].ToAgent)
			assert.Equal(t, "sender-turn", mail[0].Metadata["origin_turn_id"])
			assert.Equal(t, "sender-episode", mail[0].Metadata["origin_episode_id"])
			parentEvents, err := f.store.ListEvents(f.ctx, "signal-parent", 0, 10)
			require.NoError(t, err)
			require.Len(t, parentEvents, 1)
			assert.Equal(t, chat.EventMailboxDelivery, parentEvents[0].Type)
			assert.Equal(t, chat.MailboxDeliveryStatusQueued, parentEvents[0].Payload["mailbox_delivery_status"])
			assert.Equal(t, []string{child.ID}, f.wakes)
			assert.Zero(t, f.store.stateReads.Load())
			afterState, err := f.store.InMemoryRuntimeStore.LoadState(f.ctx, child.ID)
			require.NoError(t, err)
			assert.Equal(t, state, afterState)
			assertSenderUnchanged()

			// Start the real recipient only after verifying sender-only effects.
			// It shares the durable inbox and owns the admission/rejection decision.
			recipientHub := chat.NewSessionHub(func(id string) (*chat.SessionActor, error) {
				return chat.NewSessionActor(id, chat.SessionActorConfig{
					Agent:            agent.NewAgent(&agent.Config{Name: "closed-recipient"}, nil),
					SessionStore:     f.storage,
					StateStore:       f.store,
					EventStore:       f.store,
					TriggerTurnDrain: true,
				})
			})
			t.Cleanup(recipientHub.StopAll)
			recipient, err := recipientHub.GetOrCreate(child.ID)
			require.NoError(t, err)
			require.NoError(t, recipientHub.WakeMailbox(child.ID))
			require.Eventually(t, recipient.IsStopped, 3*time.Second, 10*time.Millisecond,
				"closed recipient must finish consuming without reopening")
			events, err := f.store.ListEvents(f.ctx, child.ID, 0, 20)
			require.NoError(t, err)
			var terminals []runtimeevents.Event
			for _, event := range events {
				assert.NotEqual(t, chat.EventSessionStart, event.Type, "closed recipient must never start a run")
				if event.Type == chat.EventSessionEnd {
					terminals = append(terminals, event)
				}
			}
			if operation.trigger {
				require.Len(t, terminals, 1, "required dispatch must have a real durable rejection")
				terminal := terminals[0]
				assert.Equal(t, "mailbox:"+mail[0].ID, terminal.Payload["turn_id"])
				assert.Equal(t, []string{mail[0].ID}, terminal.Payload["message_ids"])
				assert.Equal(t, false, terminal.Payload["success"])
				assert.EqualValues(t, chat.SessionStopped, terminal.Payload["status"])
				assert.Equal(t, "session closed before dispatch admission", terminal.Payload["error"])
				assert.Equal(t, "agent_session_closed", terminal.Payload["cancel_reason"])
				assert.Equal(t, true, terminal.Payload["trigger_turn_rejected"])
				assert.Equal(t, "sender-turn", terminal.Payload["origin_turn_id"])
				assert.Equal(t, "sender-episode", terminal.Payload["origin_episode_id"])
			} else {
				assert.Empty(t, terminals, "a plain note is not a required execution")
			}
			afterChild, err := f.storage.Load(f.ctx, child.ID)
			require.NoError(t, err)
			assert.Equal(t, chat.StateClosed, afterChild.State)
			assert.Equal(t, "original-child-turn", runtimeSessionContextString(afterChild, toolbroker.AgentSessionContextParentTurnID))
			assert.Equal(t, "original-child-episode", runtimeSessionContextString(afterChild, toolbroker.AgentSessionContextParentEpisodeID))
		})
	}
}

func TestSessionAgentControllerV2FollowupBusyReportsQueued(t *testing.T) {
	ctx := context.Background()
	handler, sessionManager := newSessionAgentSemanticsV2Host(t, true)
	rootSession, err := sessionManager.Create(ctx, "user-v2-followup-busy")
	require.NoError(t, err)
	controller := handler.getAgentSessionController()

	_, err = controller.Spawn(ctx, rootSession.ID, toolbroker.SpawnAgentArgs{ID: "api-v2-followup-child"})
	require.NoError(t, err)
	markSessionAgentBusy(t, handler, "api-v2-followup-child")

	result, err := controller.FollowupTask(ctx, rootSession.ID, toolbroker.AgentMessageArgs{
		Target:  "api-v2-followup-child",
		Message: "queued followup",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Delivered)
	assert.True(t, result.Queued)
	assert.False(t, result.Triggered)
}
