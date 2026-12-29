package commands

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func newLocalCompletionRoundsHost(t *testing.T) (*localChatRuntimeHost, *runtimechat.Session, *agentmailbox.MemoryStore) {
	t.Helper()
	host, _, eventStore := newLocalProgressMirrorTestHost(t)
	host.RuntimeStore = eventStore.(*runtimechat.InMemoryRuntimeStore)
	storage := runtimechat.NewInMemoryStorage()
	host.SessionStore = storage
	parent := &runtimechat.Session{ID: localMirrorTestParent, UserID: "completion-user", State: runtimechat.StateActive}
	host.BaseSession = &ChatSession{RuntimeSession: parent}
	host.SessionUser = parent.UserID
	child := newLocalMirrorTestChild(t, localMirrorTestChild)
	child.UserID, child.State = parent.UserID, runtimechat.StateActive
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, parent.ID)
	child.SetContext(toolbroker.AgentSessionContextParentTurnID, "parent-turn")
	child.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(1))
	require.NoError(t, storage.Save(context.Background(), parent))
	require.NoError(t, storage.Save(context.Background(), child))
	registry, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "completion-agents.sqlite"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })
	host.AgentRegistryStore = registry
	_, err = registry.UpsertAgentControlAgent(context.Background(), agentcontrol.AgentRecord{
		AgentID: child.ID, SessionID: child.ID, RootSessionID: parent.ID, ParentSessionID: parent.ID,
		AgentPath: "/root/" + child.ID, Depth: 1, Status: agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)
	mailbox := agentmailbox.NewMemoryStore()
	host.AgentMailbox = mailbox
	host.ActorRegistry = newLocalActorRegistry(host)
	return host, child, mailbox
}

func localCompletionRoundEvent(childID string, key agentmailbox.DirectExecutionKey, index int) runtimeevents.Event {
	return runtimeevents.Event{
		Type: runtimechat.EventSessionEnd, SessionID: childID, TraceID: fmt.Sprintf("child-round-%d", index),
		Timestamp: time.Now().UTC().Add(time.Duration(index) * time.Millisecond),
		Payload: map[string]interface{}{
			"final": true, "success": true, "output_present": true, "summary": fmt.Sprintf("answer-%d", index),
			"origin_turn_id": key.OriginTurnID, "execution_generation": key.ExecutionGeneration,
		},
	}
}

func TestLocalChildCompletionReportsMultipleRoundsWithoutClosingChild(t *testing.T) {
	ctx := context.Background()
	host, child, mailbox := newLocalCompletionRoundsHost(t)
	host.ActorRegistry.subscribeLocalAgentCompletion(localMirrorTestParent, child)
	// Rebinding replaces the old listener instead of duplicating hooks/mirrors.
	host.ActorRegistry.subscribeLocalAgentCompletion(localMirrorTestParent, child)
	keys := make([]agentmailbox.DirectExecutionKey, 0, 2)
	for index := 1; index <= 2; index++ {
		key, err := mailbox.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
			ParentSessionID: localMirrorTestParent, OriginTurnID: "parent-turn", TaskID: child.ID,
		})
		require.NoError(t, err)
		keys = append(keys, key)
		// The captured snapshot remains at generation one for both events.
		host.EventBus.Publish(localCompletionRoundEvent(child.ID, key, index))
		got, found, err := mailbox.ReadDirectTerminal(ctx, key)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, fmt.Sprintf("answer-%d", index), got.Summary)
	}
	messages, err := mailbox.ReadAfter(ctx, localMirrorTestParent, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	mirrors, err := host.EventStore.ListEvents(ctx, localMirrorTestParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, mirrors, 2, "replacement must leave exactly one callback")
	coordinator := agentcoord.NewParentCoordinator(mailbox)
	agentmailboxadapter.BindRequiredTasks(coordinator, nil, nil)
	decision, err := coordinator.TurnDecision(ctx, localMirrorTestParent, "parent-turn")
	require.NoError(t, err)
	require.False(t, decision.Finalize, "terminal status alone does not consume results")
	require.NoError(t, coordinator.Ack(ctx, localMirrorTestParent, messages[1].Seq))
	decision, err = coordinator.TurnDecision(ctx, localMirrorTestParent, "parent-turn")
	require.NoError(t, err)
	require.True(t, decision.Finalize, "consuming real results needs no child close")
	next, err := mailbox.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
		ParentSessionID: localMirrorTestParent, OriginTurnID: "next-parent-turn", TaskID: child.ID,
	})
	require.NoError(t, err)
	child.SetContext(toolbroker.AgentSessionContextParentTurnID, next.OriginTurnID)
	child.SetContext(toolbroker.AgentSessionContextExecutionGeneration, next.ExecutionGeneration)
	host.EventBus.Publish(localCompletionRoundEvent(child.ID, keys[0], 1))
	_, found, err := mailbox.ReadDirectTerminal(ctx, next)
	require.NoError(t, err)
	require.False(t, found, "a late old terminal cannot settle the new parent turn")
	host.EventBus.Publish(localCompletionRoundEvent(child.ID, next, 3))
	_, found, err = mailbox.ReadDirectTerminal(ctx, next)
	require.NoError(t, err)
	require.True(t, found)
	records, err := host.AgentRegistryStore.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{RootSessionID: localMirrorTestParent, IncludeClosed: true})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, agentcontrol.AgentStatusActive, records[0].Status)
}

func TestLocalChildCompletionReplayRepairsEveryExecutionDespiteNewerState(t *testing.T) {
	ctx := context.Background()
	host, child, mailbox := newLocalCompletionRoundsHost(t)
	var first runtimeevents.Event
	for index := 1; index <= 2; index++ {
		key, err := mailbox.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
			ParentSessionID: localMirrorTestParent, OriginTurnID: "parent-turn", TaskID: child.ID,
		})
		require.NoError(t, err)
		event := localCompletionRoundEvent(child.ID, key, index)
		_, err = host.EventStore.AppendEvent(ctx, event)
		require.NoError(t, err)
		if index == 1 {
			first = event
		}
	}
	// A parked later turn is not a terminal and must not hide older reports.
	_, err := host.EventStore.AppendEvent(ctx, runtimeevents.Event{
		Type: runtimechat.EventSessionEnd, SessionID: child.ID,
		Payload: map[string]interface{}{"final": false},
	})
	require.NoError(t, err)
	require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: child.ID, Status: runtimechat.SessionRunning, UpdatedAt: time.Now().UTC().Add(time.Hour),
	}))
	// A display mirror is not the result authority: recovery must still repair
	// the missing mailbox row, without adding another copy of this mirror.
	_, err = host.EventStore.AppendEvent(ctx, runtimeevents.Event{
		Type: "subagent.completed", SessionID: localMirrorTestParent, TraceID: first.TraceID,
		Payload: map[string]interface{}{
			"agent_id": child.ID, "source_event_trace_id": first.TraceID,
			"source_event_timestamp": first.Timestamp.UTC().Format(time.RFC3339Nano),
			"origin_turn_id":         "parent-turn", "execution_generation": int64(1),
		},
	})
	require.NoError(t, err)
	require.Equal(t, 2, host.replayLocalChildCompletions(ctx))
	require.Zero(t, host.replayLocalChildCompletions(ctx), "exact terminals deduplicate a second recovery pass")
	messages, err := mailbox.ReadAfter(ctx, localMirrorTestParent, agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Equal(t, "answer-1", messages[0].Summary)
	require.Equal(t, "answer-2", messages[1].Summary)
	mirrors, err := host.EventStore.ListEvents(ctx, localMirrorTestParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, mirrors, 2)
	require.Equal(t, 1, host.rebindLocalChildCompletionSubscriptions(ctx))
	next, err := mailbox.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
		ParentSessionID: localMirrorTestParent, OriginTurnID: "parent-turn", TaskID: child.ID,
	})
	require.NoError(t, err)
	host.EventBus.Publish(localCompletionRoundEvent(child.ID, next, 3))
	got, found, err := mailbox.ReadDirectTerminal(ctx, next)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "answer-3", got.Summary)
}
