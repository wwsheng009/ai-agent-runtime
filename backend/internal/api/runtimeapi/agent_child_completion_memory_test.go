package runtimeapi

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"weak"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/isolation/worktree"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type apiCompletionReadStore struct {
	chat.SessionStorage
	metadata, full int
	fullErr        error
}

func (s *apiCompletionReadStore) LoadMetadata(ctx context.Context, id string) (*chat.Session, error) {
	s.metadata++
	session, err := s.SessionStorage.Load(ctx, id)
	return session.CloneWithoutHistory(), err
}

func (s *apiCompletionReadStore) Load(ctx context.Context, id string) (*chat.Session, error) {
	s.full++
	if s.fullErr != nil {
		return nil, s.fullErr
	}
	return s.SessionStorage.Load(ctx, id)
}

func TestAgentRegistryBindingLookupOnlyReadsMetadata(t *testing.T) {
	ctx := context.Background()
	store := &apiCompletionReadStore{SessionStorage: chat.NewInMemoryStorage()}
	h, child, _, _ := newAPICompletionFixtureWithStorage(t, store)
	child.State = chat.StateArchived
	require.NoError(t, store.Save(ctx, child))
	lookup := h.agentRegistrySessionBindingLookup()
	got, err := lookup(ctx, child.ID)
	require.NoError(t, err)
	require.True(t, got.Exists && got.Closed)
	missing, err := lookup(ctx, "absent")
	require.NoError(t, err)
	require.False(t, missing.Exists)
	require.Zero(t, store.full)
	require.Equal(t, 2, store.metadata)
}

func TestAPIChildCompletionMetadataOnly(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"summary", "failed", "no-output", "unknown-output", "older-turn"} {
		t.Run(kind, func(t *testing.T) {
			store := &apiCompletionReadStore{SessionStorage: chat.NewInMemoryStorage()}
			h, child, mailbox, events := newAPICompletionFixtureWithStorage(t, store)
			event := apiCompletionEvent(child.ID, "turn-two", 2)
			if kind == "older-turn" {
				event = apiCompletionEvent(child.ID, "turn-one", 1)
				bindAPICompletion(t, mailbox, child.ID, "turn-one", 1)
			}
			bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
			event.Payload["output_present"] = true
			if kind != "summary" {
				delete(event.Payload, "summary")
			}
			switch kind {
			case "failed":
				event.Payload["success"] = false
			case "no-output":
				event.Payload["output_present"] = false
			case "unknown-output":
				delete(event.Payload, "output_present")
			}
			_, err := events.AppendEvent(ctx, event)
			require.NoError(t, err)
			require.True(t, h.recoverAgentChildCompletion(ctx, h.getAgentSessionController(), events, apiCompletionRecord(child.ID)))
			require.Zero(t, store.full, "recovery must not decode the prompt")
			require.Positive(t, store.metadata)
			h.getRuntimeEventBus().Publish(event)
			require.Zero(t, store.full, "live summary and worktree projection need no history")
			messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
			require.NoError(t, err)
			require.Len(t, messages, 1)
			if kind == "summary" {
				require.Equal(t, "result turn-two", messages[0].Summary)
			}
		})
	}
}

func TestAPIChildCompletionLegacyHistoryRetry(t *testing.T) {
	ctx := context.Background()
	store := &apiCompletionReadStore{SessionStorage: chat.NewInMemoryStorage()}
	h, child, mailbox, events := newAPICompletionFixtureWithStorage(t, store)
	child.AddMessage(*types.NewAssistantMessage("legacy answer"))
	require.NoError(t, store.Save(ctx, child))
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	event := apiCompletionEvent(child.ID, "turn-two", 2)
	delete(event.Payload, "summary")
	event.Payload["output_present"] = true
	for range 2 {
		_, err := events.AppendEvent(ctx, event)
		require.NoError(t, err)
	}
	controller := h.getAgentSessionController()
	record := apiCompletionRecord(child.ID)
	store.fullErr = errors.New("temporary projection read error")
	require.False(t, h.recoverAgentChildCompletion(ctx, controller, events, record))
	require.True(t, h.hasAgentChildCompletionSubscription(child.ID), "subscribe before attempting a legacy read")
	require.Equal(t, 1, store.full)
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Empty(t, messages, "do not commit an empty result on read failure")
	store.fullErr = nil
	require.True(t, h.recoverAgentChildCompletion(ctx, controller, events, record))
	require.Equal(t, 2, store.full, "one historical read per pass, not per event")
	messages, err = mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "legacy answer", messages[0].Summary)
}

func TestAPIChildCompletionLegacyLiveUsesCurrentTurn(t *testing.T) {
	ctx := context.Background()
	store := &apiCompletionReadStore{SessionStorage: chat.NewInMemoryStorage()}
	h, child, mailbox, events := newAPICompletionFixtureWithStorage(t, store)
	require.True(t, h.recoverAgentChildCompletion(ctx, h.getAgentSessionController(), events, apiCompletionRecord(child.ID)))
	require.Zero(t, store.full)
	child.SetContext(toolbroker.AgentSessionContextParentTurnID, "turn-three")
	child.SetContext(toolbroker.AgentSessionContextExecutionGeneration, int64(3))
	child.AddMessage(*types.NewAssistantMessage("new answer"))
	require.NoError(t, store.Save(ctx, child))
	bindAPICompletion(t, mailbox, child.ID, "turn-three", 3)
	event := apiCompletionEvent(child.ID, "turn-three", 3)
	delete(event.Payload, "summary")
	event.Payload["output_present"] = true
	h.getRuntimeEventBus().Publish(event)
	require.Equal(t, 1, store.full)
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "new answer", messages[0].Summary)
}

func TestAPIChildCompletionLegacyLiveReadFailureReleasesClaim(t *testing.T) {
	ctx := context.Background()
	store := &apiCompletionReadStore{SessionStorage: chat.NewInMemoryStorage()}
	h, child, mailbox, events := newAPICompletionFixtureWithStorage(t, store)
	child.AddMessage(*types.NewAssistantMessage("retried answer"))
	require.NoError(t, store.Save(ctx, child))
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	registry := apiCompletionRegistry(t)
	_, err := registry.UpsertAgentControlAgent(ctx, apiCompletionRecord(child.ID))
	require.NoError(t, err)
	h.recoverAgentChildCompletions(ctx, registry)
	require.True(t, h.hasAgentChildCompletionSubscription(child.ID))

	event := apiCompletionEvent(child.ID, "turn-two", 2)
	delete(event.Payload, "summary")
	event.Payload["output_present"] = true
	_, err = events.AppendEvent(ctx, event)
	require.NoError(t, err)
	store.fullErr = errors.New("transient history read failure")
	h.getRuntimeEventBus().Publish(event)
	require.Equal(t, 1, store.full)
	messages, err := mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Empty(t, messages)

	store.fullErr = nil
	h.recoverAgentChildCompletions(ctx, registry)
	messages, err = mailbox.ReadAfter(ctx, "completion-parent", agentmailbox.ConsumerParent, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "retried answer", messages[0].Summary)
}

func TestAPIChildCompletionWorktreeUsesCurrentMetadata(t *testing.T) {
	ctx := context.Background()
	store := &apiCompletionReadStore{SessionStorage: chat.NewInMemoryStorage()}
	h, child, mailbox, events := newAPICompletionFixtureWithStorage(t, store)
	child.SetContext(toolbroker.AgentSessionContextIsolation, worktree.ModeWorktree)
	h.getAgentSessionController().subscribeAgentCompletion("completion-parent", child)
	updated := child.CloneWithoutHistory()
	clearAPISpawnWorktreeContext(updated, toolbroker.WorktreeDispositionDiscarded)
	require.NoError(t, store.Save(ctx, updated))
	bindAPICompletion(t, mailbox, child.ID, "turn-two", 2)
	h.getRuntimeEventBus().Publish(apiCompletionEvent(child.ID, "turn-two", 2))
	require.Zero(t, store.full)
	require.Equal(t, 1, store.metadata)
	mirrors, err := events.ListEvents(ctx, "completion-parent", 0, 10)
	require.NoError(t, err)
	require.Len(t, mirrors, 1)
	require.Equal(t, toolbroker.WorktreeDispositionDiscarded, mirrors[0].Payload["worktree_disposition"])
	require.Equal(t, false, mirrors[0].Payload["worktree_pending"])
}

func TestAPIChildCompletionSubscriptionReleasesHistory(t *testing.T) {
	h, child, _, _ := newAPICompletionFixture(t)
	ref := func() weak.Pointer[types.Message] {
		session := child.CloneWithoutHistory()
		session.AddMessage(*types.NewAssistantMessage(strings.Repeat("x", 1<<20)))
		h.getAgentSessionController().subscribeAgentCompletion("completion-parent", session)
		return weak.Make(&session.History[0])
	}()
	runtime.GC()
	require.True(t, h.hasAgentChildCompletionSubscription(child.ID))
	require.True(t, ref.Value() == nil, "the active callback must not pin the original history")
	runtime.KeepAlive(h)
}

func BenchmarkAPIChildCompletionSQLite(b *testing.B) {
	ctx := context.Background()
	store, err := chat.NewSQLiteSessionStorage(chat.PersistentSessionStorageConfig{Path: filepath.Join(b.TempDir(), "sessions.db")})
	require.NoError(b, err)
	b.Cleanup(func() { _ = store.CloseStorage() })
	h, child, _, events := newAPICompletionFixtureWithStorage(b, store)
	child.AddMessage(*types.NewAssistantMessage(strings.Repeat("x", 1<<20)))
	require.NoError(b, store.Save(ctx, child))
	controller := h.getAgentSessionController()
	record := apiCompletionRecord(child.ID)
	lookup := h.agentRegistrySessionBindingLookup()
	b.Run("recovery", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !h.recoverAgentChildCompletion(ctx, controller, events, record) {
				b.Fatal("recovery failed")
			}
		}
	})
	b.Run("binding", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if got, err := lookup(ctx, child.ID); err != nil || !got.Exists {
				b.Fatalf("lookup failed: %+v %v", got, err)
			}
		}
	})
}
