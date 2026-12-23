package commands

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Team Run is the only product entry point now. The legacy team_spawn
// orchestration fixtures were removed with the tool; the host-level drift
// behaviors that do not depend on that entry point stay covered here.
func TestAwaitNoInteractiveLocalTeamDrainResolvesActiveTeamFromStore(t *testing.T) {
	manager, userID, dir, err := newChatSessionManager(t.TempDir())
	if err != nil {
		t.Fatalf("newChatSessionManager: %v", err)
	}
	defer manager.Stop()

	runtimeSession, err := manager.Create(context.Background(), userID)
	if err != nil {
		t.Fatalf("manager.Create: %v", err)
	}
	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: t.TempDir() + "/team.db"})
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer teamStore.Close()
	if _, err := teamStore.CreateRun(context.Background(), team.RunRecord{
		ID:            "team-drain",
		LeadSessionID: runtimeSession.ID,
		Status:        team.RunStatusActive,
	}); err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(16)
	if err := runtimeStore.SaveState(context.Background(), &runtimechat.RuntimeState{
		SessionID: runtimeSession.ID,
		Status:    runtimechat.SessionRunning,
		AmbientRunMeta: &team.RunMeta{
			Team: &team.TeamRunMeta{TeamID: "team-drain", AgentID: "lead"},
		},
	}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	lifecycle := &recordingTeamLifecycleService{}
	session := &ChatSession{
		SessionManager: manager,
		RuntimeSession: runtimeSession,
		SessionUserID:  userID,
		SessionDir:     dir,
		NoInteractive:  true,
		RequestTimeout: time.Second,
		LocalRuntimeHost: &localChatRuntimeHost{
			RuntimeStore:  runtimeStore,
			TeamStore:     teamStore,
			TeamLifecycle: lifecycle,
		},
	}

	awaitNoInteractiveLocalTeamDrain(session)

	if session.ActiveTeam == nil || session.ActiveTeam.TeamID != "team-drain" {
		t.Fatalf("expected active team to be resolved from store, got %+v", session.ActiveTeam)
	}
	if len(lifecycle.waitedTeamIDs) != 1 || lifecycle.waitedTeamIDs[0] != "team-drain" {
		t.Fatalf("expected drain to wait for team-drain, got %+v", lifecycle.waitedTeamIDs)
	}
}

func containsAllChatTimelineLines(lines []string, expected ...string) bool {
	flattened := flattenChatTimelineLines(lines)
	for _, want := range expected {
		found := false
		for _, line := range flattened {
			if chatTimelineLineEquals(line, want) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func containsChatTimelinePrefix(lines []string, prefix string) bool {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return false
	}
	for _, line := range flattenChatTimelineLines(lines) {
		if chatTimelineLineHasPrefix(strings.TrimSpace(line), prefix) {
			return true
		}
	}
	return false
}

func containsAnyChatTimelineLine(lines []string, expected ...string) bool {
	for _, want := range expected {
		if containsAllChatTimelineLines(lines, want) {
			return true
		}
	}
	return false
}

func historyContainsAssistantMessage(history []runtimetypes.Message, content string) bool {
	content = strings.TrimSpace(content)
	for _, message := range history {
		if strings.TrimSpace(message.Role) != "assistant" {
			continue
		}
		if strings.TrimSpace(message.Content) == content {
			return true
		}
	}
	return false
}

func chatTimelineLineHasPrefix(line, prefix string) bool {
	line = strings.TrimSpace(line)
	prefix = strings.TrimSpace(prefix)
	if line == "" || prefix == "" {
		return false
	}
	if strings.HasPrefix(line, prefix) {
		return true
	}
	if strings.HasPrefix(line, "• "+prefix) {
		return true
	}
	for _, alias := range chatTimelineToolAliases(prefix) {
		if strings.HasPrefix(line, alias) {
			return true
		}
	}
	return false
}

func chatTimelineLineEquals(line, expected string) bool {
	line = strings.TrimSpace(line)
	expected = strings.TrimSpace(expected)
	if line == "" || expected == "" {
		return false
	}
	if line == expected {
		return true
	}
	if line == "• "+expected {
		return true
	}
	for _, alias := range chatTimelineToolAliases(expected) {
		if line == alias {
			return true
		}
	}
	return false
}

func chatTimelineToolAliases(expected string) []string {
	expected = strings.TrimSpace(expected)
	switch {
	case strings.HasPrefix(expected, "[tool] "):
		tail := strings.TrimSpace(strings.TrimPrefix(expected, "[tool] "))
		if tail == "" {
			return []string{"• Running", "• Ran"}
		}
		return []string{"• Running " + tail, "• Completed " + tail}
	case strings.HasPrefix(expected, "[tool done] "):
		tail := strings.TrimSpace(strings.TrimPrefix(expected, "[tool done] "))
		if tail == "" {
			return []string{"• Ran"}
		}
		return []string{"• Completed " + tail}
	default:
		return nil
	}
}

func flattenChatTimelineLines(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	flattened := make([]string, 0, len(lines))
	for _, block := range lines {
		for _, line := range strings.Split(strings.ReplaceAll(block, "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			flattened = append(flattened, trimmed)
		}
	}
	return flattened
}

func runtimeSessionEvents(store runtimechat.RuntimeStateStore, sessionID string) ([]runtimeevents.Event, error) {
	eventStore, ok := store.(runtimechat.EventStore)
	if !ok || eventStore == nil {
		return nil, nil
	}
	return eventStore.ListEvents(context.Background(), sessionID, 0, 128)
}

func newLocalOrchestrationTestHost(t *testing.T, manager *runtimechat.SessionManager, userID string, llmRuntime *runtimellm.LLMRuntime, teamStore team.Store) *localChatRuntimeHost {
	t.Helper()

	runtimeStore := runtimechat.NewInMemoryRuntimeStore(64)
	host := &localChatRuntimeHost{
		EventBus:     runtimeevents.NewBusWithRetention(64),
		RuntimeStore: runtimeStore,
		EventStore:   runtimeStore,
		SessionStore: manager.GetStorage(),
		SessionUser:  userID,
		TeamStore:    teamStore,
		TeamClaims:   team.NewPathClaimManager(teamStore, t.TempDir()),
	}
	host.TeamLifecycle = newLocalTeamLifecycleService(host)
	host.ActorRegistry = newLocalActorRegistry(host)
	host.Orchestrator = team.NewOrchestrator(host.TeamStore, host.TeamClaims, nil)
	if host.Orchestrator != nil {
		mailbox := team.NewMailboxService(host.TeamStore)
		host.Orchestrator.Mailbox = mailbox
		host.Orchestrator.Dispatcher = host.ActorRegistry
		host.Orchestrator.Runner = &team.WorkerRunner{
			Sessions: host.ActorRegistry,
			Mailbox:  mailbox,
			Context:  team.NewContextBuilder(teamStore),
		}
		host.Orchestrator.LeadPlanner = &team.LeadPlanner{
			Sessions:    host.ActorRegistry,
			Store:       teamStore,
			Mailbox:     mailbox,
			AutoPersist: true,
		}
	}
	host.bindTeamLifecycleEvents()
	host.SessionHub = runtimechat.NewSessionHub(func(sessionID string) (*runtimechat.SessionActor, error) {
		a := agent.NewAgentWithLLM(&agent.Config{
			Name:     "local-orchestration-test",
			Provider: "test-provider",
			Model:    "test-model",
			MaxSteps: 4,
		}, nil, llmRuntime)
		a.SetToolExecutionPolicy(runtimepolicy.NewToolExecutionPolicy(nil, false))
		broker := &toolbroker.Broker{
			TeamStore:            host.TeamStore,
			TeamClaims:           host.TeamClaims,
			TeamDispatcher:       host.ActorRegistry,
			TeamLifecycleChanged: host.syncTeamLifecycleLoops,
		}
		if host.Orchestrator != nil {
			broker.TeamPlanner = host.Orchestrator.LeadPlanner
			broker.TeamEvents = host.Orchestrator.Events
		}
		a.SetToolBroker(broker)
		if ctxMgr := a.GetContextManager(); ctxMgr != nil {
			ctxMgr.TeamContext = team.NewContextBuilder(teamStore)
		}
		return runtimechat.NewSessionActor(sessionID, runtimechat.SessionActorConfig{
			Agent:        a,
			LLMRuntime:   llmRuntime,
			SessionStore: manager.GetStorage(),
			StateStore:   runtimeStore,
			EventStore:   runtimeStore,
			EventBus:     host.EventBus,
			// Match the host's v2 inbox wiring: the receiving actor, not the
			// sender's tool call, admits followup work and owns its lifetime.
			TriggerTurnDrain: true,
			TriggerTurnRunMeta: func(_ context.Context, session *runtimechat.Session) *team.RunMeta {
				return toolbroker.SpawnAgentRunMetaFromContext(session)
			},
		})
	})
	return host
}
