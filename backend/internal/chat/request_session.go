package chat

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// CompactionSnapshot stages a model window and the metadata that describes
// it without changing the live session until the store accepts the write.
func (s *Session) CompactionSnapshot(checkpoint agent.CompactionCheckpoint) *Session {
	snapshot := s.CloneWithoutHistory()
	snapshot.HeadOffset = 0
	snapshot.ReplaceHistory(checkpoint.History)
	snapshot.MarkHistoryReplaced()
	snapshot.compactionTranscript = checkpoint.Before
	snapshot.SetContext(agent.PromptCacheEpochSessionContextKey, checkpoint.Epoch)
	snapshot.SetContext(historyguard.RequestProgressKey, checkpoint.Progress)
	return snapshot
}

func (s *Session) ApplyCompactHistory(messages []types.Message) func() {
	history, offset, count := s.History, s.HeadOffset, s.CanonicalMessageCount
	replaced, loaded := s.HistoryReplaced, s.HistoryLoaded
	transcript := s.compactionTranscript
	epoch, present := s.GetContext(agent.PromptCacheEpochSessionContextKey)
	// Pre-turn and explicit compaction also write two different views. A
	// detached metadata-only candidate has no pending transcript to append.
	s.compactionTranscript = append([]types.Message{}, s.visibleHistory()...)
	s.HeadOffset = 0
	replaceSessionHistoryAndAdvancePromptCacheEpoch(s, messages)
	s.MarkHistoryReplaced()
	return func() {
		s.History, s.HeadOffset, s.CanonicalMessageCount = history, offset, count
		s.HistoryReplaced, s.HistoryLoaded = replaced, loaded
		s.compactionTranscript = transcript
		s.refreshDerivedMetadata()
		if present {
			s.SetContext(agent.PromptCacheEpochSessionContextKey, epoch)
		} else {
			delete(s.Metadata.Context, agent.PromptCacheEpochSessionContextKey)
		}
	}
}

// CloneForAgentFork keeps the history and workspace bindings, not the
// parent's cache generation or the dispatch that created the parent. Both
// hosts bind the new direct child before its first save.
func (s *Session) CloneForAgentFork() *Session {
	child := s.Clone()
	if child == nil {
		return nil
	}
	for _, key := range []string{
		agent.PromptCacheEpochSessionContextKey,
		agentcontrol.SessionContextParentToolCallID,
		agentcontrol.SessionContextParentTurnID,
		agentcontrol.SessionContextParentEpisodeID,
		agentcontrol.SessionContextPendingSpawnRootTurnID,
		agentcontrol.SessionContextExecutionGeneration,
		agentcontrol.SessionContextBatchID,
		agentcontrol.SessionContextBatchTaskID,
		agentcontrol.SessionContextBatchParentTurnID,
		agentcontrol.SessionContextBatchRootTurnID,
	} {
		delete(child.Metadata.Context, key)
	}
	return child
}

// BindSpawnRootTurn bridges the sender's current delegation to a nested
// child's first mailbox admission. A stored parent turn alone is not proof.
func (child *Session) BindSpawnRootTurn(ctx context.Context, parent *Session) {
	source := RequestSession(ctx, parent)
	if source.RootTurnID == "" || source.RootID == "" || source.TurnID == "" ||
		source.ThreadID != agentcontrol.ContextString(child, agentcontrol.SessionContextParentSessionID) ||
		source.TurnID != agentcontrol.ContextString(child, agentcontrol.SessionContextParentTurnID) ||
		source.RootID != agentcontrol.ContextString(child, agentcontrol.SessionContextRootSessionID) {
		return
	}
	child.SetContext(agentcontrol.SessionContextPendingSpawnRootTurnID, source.RootTurnID)
}

// Read the original binding before acceptMailboxDispatch replaces it. The
// initial dispatch is the only message allowed to consume this root turn.
func takeMailboxDelegation(session *Session, turnID string, mail *team.MailMessage) llm.SessionContext {
	if mail == nil {
		return llm.SessionContext{}
	}
	rootTurn := agentcontrol.ContextString(session, agentcontrol.SessionContextPendingSpawnRootTurnID)
	delete(session.Metadata.Context, agentcontrol.SessionContextPendingSpawnRootTurnID)
	parent := agentcontrol.ContextString(session, agentcontrol.SessionContextParentSessionID)
	origin := agentcontrol.MetadataString(mail.Metadata, "origin_turn_id")
	if parent == "" || mail.FromAgent != parent || mail.ToAgent != session.ID || origin == "" {
		return llm.SessionContext{}
	}
	d := llm.DelegatedSession(session.ID, turnID, parent, origin, llm.SessionContext{})
	if rootTurn != "" && mailboxMessageIsInitialDispatch(*mail) &&
		origin == agentcontrol.ContextString(session, agentcontrol.SessionContextParentTurnID) &&
		payloadInt64Value(mail.Metadata["execution_generation"]) == agentcontrol.ContextInt64(session, agentcontrol.SessionContextExecutionGeneration) {
		d.RootTurnID = rootTurn
	}
	return d
}

// RequestSession must be called on the actor's session or a protected snapshot.
// An earlier agent_parent_turn_id alone does not prove a current delegation.
func RequestSession(ctx context.Context, session *Session) llm.SessionContext {
	if session == nil {
		return llm.SessionContext{}
	}
	var delegation llm.SessionContext
	if opts := agent.SessionRunOptionsFromContext(ctx); opts != nil {
		delegation = opts.Delegation
	}
	s := llm.SessionForTurn(session.ID, agent.TurnIDFromContext(ctx), session, delegation)
	return s.AtEpoch(contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey))
}
