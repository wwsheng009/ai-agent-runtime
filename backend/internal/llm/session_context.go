package llm

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func IsStableSessionPolicy(row types.Message) bool {
	return (row.Role == "system" || row.Role == "developer") && types.InstructionScopeOf(row) != types.InstructionScopeTurn &&
		strings.TrimSpace(row.Metadata.GetString(types.MetadataKeyContextStage, "")) == "" && !types.IsRequestScopedContextMessage(row)
}

func codexWindowInput(history []types.Message) []types.Message {
	checkpoint := len(history) - 1
	for checkpoint >= 0 && history[checkpoint].Metadata.GetString(types.MetadataKeyContextStage, "") != "compaction" {
		checkpoint--
	}
	if checkpoint <= 0 {
		return history
	}
	strategy := history[checkpoint].Metadata.GetString(CompactStrategyKey, "")
	switch strategy {
	case agentconfig.CompactSessionNew:
		view := make([]types.Message, 0, len(history))
		for _, row := range history[:checkpoint] {
			if IsStableSessionPolicy(row) || prompt.IsSessionUserContext(row) {
				view = append(view, row)
			}
		}
		return append(view, history[checkpoint:]...)
	case agentconfig.CompactSessionCodex:
		anchor := checkpoint
		for index := checkpoint - 1; index >= 0; index-- {
			if types.ConversationRole(history[index]) == "user" {
				anchor = index
				break
			}
		}
		var initial []types.Message
		view := make([]types.Message, 0, len(history))
		for _, row := range history[:anchor] {
			if prompt.IsSessionUserContext(row) || types.InstructionScopeOf(row) == types.InstructionScopeSession {
				initial = append(initial, row)
			} else {
				view = append(view, row)
			}
		}
		view = append(view, initial...)
		return append(view, history[anchor:]...)
	default:
		return history
	}
}

type SessionContext = adapter.SessionContext
type CompactionContext = adapter.CompactionContext

const (
	HandoffThreadKey   = "handoff_thread_id"
	HandoffSourceKey   = "handoff_source_id"
	HandoffEpochKey    = "handoff_start_epoch"
	CompactStrategyKey = "compact_session_strategy"
	CompactCacheKey    = "compact_base_cache_key"
)

func HandoffSession(session SessionContext, sessionID string, history []types.Message) SessionContext {
	for index := len(history) - 1; index >= 0; index-- {
		message := history[index]
		mode := message.Metadata.GetString("compact_mode", "")
		strategy, valid := agentconfig.NormalizeCompactSessionStrategy(message.Metadata.GetString(CompactStrategyKey, ""))
		if !valid || (strategy == "" && mode != agentconfig.CompactModeCustom) ||
			message.Metadata.GetString(types.MetadataKeyContextStage, "") != "compaction" ||
			message.Metadata.GetString(HandoffSourceKey, "") != sessionID {
			continue
		}
		thread, err := uuid.Parse(message.Metadata.GetString(HandoffThreadKey, ""))
		if err == nil && thread != uuid.Nil {
			start, _ := strconv.Atoi(message.Metadata.GetString(HandoffEpochKey, ""))
			turn := session.TurnID
			if strategy != "" && turn != "" && thread.String() != session.ThreadID {
				turn = uuid.NewSHA1(thread, []byte(turn)).String()
			}
			session = SessionContext{ThreadID: thread.String(), RootID: thread.String(), TurnID: turn, Epoch: max(0, session.Epoch-start)}
		}
		if strategy != "" {
			session.CompactStrategy = strategy
			session.CompactCacheKey = message.Metadata.GetString(CompactCacheKey, "")
		}
		return session
	}
	return session
}

func SessionPromptCacheKey(session SessionContext, fallback string) string {
	if session.CompactCacheKey != "" {
		return session.CompactCacheKey
	}
	return PromptCacheKeyForEpoch(fallback, session.Epoch)
}

// PromptCacheKeyForEpoch derives the base key before gateway tool/route
// scoping. Both summary and native attempts use the frozen source epoch.
func PromptCacheKeyForEpoch(sessionID string, epoch int) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || epoch <= 0 {
		return sessionID
	}
	return sessionID + "#prompt-cache-epoch-" + strconv.Itoa(epoch)
}

// ReplayRouteName binds Codex turn state and signed native blocks to the
// registered provider, without changing name-based rules for other protocols.
func ReplayRouteName(protocol, name string) string {
	if UsesNativeReplay(protocol) {
		return strings.TrimSpace(name)
	}
	return ""
}

// SessionForTurn reads only logical lineage. Never use it for artifact access,
// admission, or accounting. A known child with no trustworthy root stays unbound.
func SessionForTurn(thread, turn string, stored agentcontrol.ContextGetter, delegated SessionContext) SessionContext {
	thread = strings.TrimSpace(thread)
	if thread == "" {
		return SessionContext{}
	}
	s := SessionContext{ThreadID: thread, TurnID: strings.TrimSpace(turn)}
	parent := agentcontrol.ContextString(stored, agentcontrol.SessionContextParentSessionID)
	root := agentcontrol.ContextString(stored, agentcontrol.SessionContextRootSessionID)
	depth := agentcontrol.SessionDepth(stored)
	spawn := agentcontrol.IsBatchWorkerSession(stored) || agentcontrol.ContextString(stored, agentcontrol.SessionContextAgentID) != "" && (depth > 0 || parent != "")
	if delegated.ThreadID == thread {
		if parent != "" && delegated.ParentThreadID != "" && parent != delegated.ParentThreadID || root != "" && delegated.RootID != "" && root != delegated.RootID {
			return s
		}
		if delegated.ParentThreadID != "" {
			parent = delegated.ParentThreadID
		}
		if delegated.RootID != "" {
			root = delegated.RootID
		}
		spawn = spawn || delegated.SubagentKind == "thread_spawn"
		if delegated.TurnID != "" && delegated.TurnID == s.TurnID {
			s.ParentTurnID, s.RootTurnID = delegated.ParentTurnID, delegated.RootTurnID
		}
	}
	if parent == thread || (parent != "" && root == thread) || (depth > 1 && root != "" && root == parent) {
		return SessionContext{ThreadID: thread, TurnID: s.TurnID}
	}
	if parent == "" && !spawn && depth == 0 && (root == "" || root == thread) {
		root = thread
	}
	if spawn {
		s.SubagentKind = "thread_spawn"
	}
	if parent != "" {
		s.ParentThreadID = parent
		if parent == root && s.ParentTurnID != "" {
			s.RootTurnID = s.ParentTurnID
		}
	} else if root != thread || spawn || depth > 0 {
		root = ""
	}
	s.RootID = root
	return s
}

// DelegatedSession binds the delegation to this task's child turn only.
func DelegatedSession(child, turn, parent, parentTurn string, source SessionContext) SessionContext {
	s := SessionContext{ThreadID: child, TurnID: turn, ParentThreadID: parent, ParentTurnID: parentTurn, SubagentKind: "thread_spawn"}
	if parent != "" && source.ThreadID == parent && (parentTurn == "" || source.TurnID == parentTurn) {
		s.RootID, s.RootTurnID = source.RootID, source.RootTurnID
		s.ParentTurnID = source.TurnID
		if parent == source.RootID {
			s.RootTurnID = source.TurnID
		}
	}
	return s
}

type businessSessionKey struct{}

// WithBusinessSession explicitly opts a Skill/Orchestrator into its owning turn.
// Generic senders must not inherit a session from context.
func WithBusinessSession(ctx context.Context, s SessionContext) context.Context {
	return context.WithValue(ctx, businessSessionKey{}, s)
}

func BusinessSession(ctx context.Context) SessionContext {
	if ctx == nil {
		return SessionContext{}
	}
	s, _ := ctx.Value(businessSessionKey{}).(SessionContext)
	if !s.HasBusinessTurn() {
		return SessionContext{}
	}
	return s
}

func InternalCallContext(ctx context.Context) context.Context {
	var noTurn *CodexTurnState
	return context.WithValue(WithBusinessSession(noTurn.WithContext(ctx), SessionContext{}), codexSampleKey{}, (*codexSample)(nil))
}

func BusinessCallContext(ctx context.Context) (context.Context, SessionContext) {
	session := BusinessSession(ctx)
	if session.ThreadID == "" {
		return InternalCallContext(ctx), session
	}
	var turn CodexTurnState
	return turn.WithContext(ctx), session
}

func (c *ProviderConfig) identityTemplates() map[string]string {
	if c.CodexHeaderTemplates != nil {
		return c.CodexHeaderTemplates
	}
	return c.Headers
}

func codexFromSelected(selected *SelectedResource) agentconfig.CodexConfig {
	if selected == nil || selected.Provider == nil {
		return agentconfig.CodexConfig{}
	}
	p := selected.Provider
	if p.Codex != (agentconfig.CodexConfig{}) {
		return p.Codex
	}
	switch cfg := p.Config.(type) {
	case *agentconfig.Provider:
		if cfg != nil {
			return cfg.Codex
		}
	case agentconfig.Provider:
		return cfg.Codex
	}
	return agentconfig.CodexConfig{}
}
