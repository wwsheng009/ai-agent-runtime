package llm

import (
	"context"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

type SessionContext = adapter.SessionContext
type CompactionContext = adapter.CompactionContext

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
