package agentcontrol

import (
	"strconv"
	"strings"
)

const (
	// SessionContextAgentID 是该子会话在控制面（AgentRecord.AgentID）上的唯一
	// 标识。创建时即铸造并落进子会话上下文，使 agent 身份成为显式、可读的一等
	// 字段，而不是由「agent_id == session_id」这一隐式约定反推。
	SessionContextAgentID         = "agent_id"
	SessionContextParentSessionID = "agent_parent_session_id"
	// SessionContextParentAgentID 记录父代理的控制面身份（父 AgentRecord 的
	// AgentID，根代理为 "root:<root_session_id>"）。父会话 id 已在
	// SessionContextParentSessionID 中，但那只标识执行容器；子代理需要能在会话
	// 信息里直接读回父 agent 身份，才能自报家门并按 agent 身份归位。
	SessionContextParentAgentID = "agent_parent_agent_id"
	// SessionContextParentWorkspacePath 快照父代理绑定的工作目录。子会话真正执行
	// 时用的是继承后的 sessionmeta.WorkspacePath（可能被 isolation=worktree 覆盖
	// 成 worktree 路径），此键保留「从哪继承而来」的原始出处，两者不可互替。
	SessionContextParentWorkspacePath = "agent_parent_workspace_path"
	// SessionContextParentToolCallID 记录发起该子会话的父侧 tool_call_id
	// （subagent_spawn 工具调用的 id）：subagent.progress 镜像据此回填
	// parent_tool_call_id，前端/ACP 能把子代理进度挂到对应的 subagent_spawn 行上。
	SessionContextParentToolCallID = "agent_parent_tool_call_id"
	// SessionContextParentTurnID / ParentEpisodeID bind the child session to the
	// logical parent turn/episode that most recently delegated work to it. The
	// completion projection uses the binding to route and de-duplicate the
	// terminal notification without scanning the execution ledger by child id.
	SessionContextParentTurnID    = "agent_parent_turn_id"
	SessionContextParentEpisodeID = "agent_parent_episode_id"
	// Request-only lineage for a nested spawn awaiting its initial dispatch.
	SessionContextPendingSpawnRootTurnID = "agent_pending_spawn_root_turn_id"
	// SessionContextExecutionGeneration fences one direct child execution from
	// a later retry/re-materialization of the same parent turn and task.
	SessionContextExecutionGeneration = "agent_execution_generation"
	SessionContextRootSessionID       = "agent_root_session_id"
	// SessionContextBatchID / SessionContextBatchTaskID mark a real child
	// session materialized for one durable subagent_spawn_batch task. The
	// batch ledger remains authoritative for scheduling/reporting; these keys
	// let session-scoped projections keep batch workers out of ordinary child
	// lists and resolve them back to their durable task row.
	SessionContextBatchID     = "agent_batch_id"
	SessionContextBatchTaskID = "agent_batch_task_id"
	// Unlike ParentTurnID (updated by mailbox deliveries), these belong to
	// the original batch task only. Never use them for completion routing.
	SessionContextBatchParentTurnID   = "agent_batch_parent_turn_id"
	SessionContextBatchRootTurnID     = "agent_batch_root_turn_id"
	SessionContextAgentType           = "agent_type"
	SessionContextRequestedModel      = "agent_requested_model"
	SessionContextDifficulty          = "agent_difficulty"
	SessionContextDifficultySource    = "agent_difficulty_source"
	SessionContextDifficultyRationale = "agent_difficulty_rationale"
	SessionContextTaskType            = "agent_task_type"
	SessionContextTaskSubject         = "agent_task_subject"
	SessionContextRouteSource         = "agent_route_source"
	SessionContextRouteWarnings       = "agent_route_warnings"
	SessionContextFallbackUsed        = "agent_fallback_used"
	SessionContextFallbackReason      = "agent_fallback_reason"
	SessionContextPath                = "agent_path"
	SessionContextDepth               = "agent_depth"
	SessionContextTeamID              = "agent_team_id"
	SessionContextTeammateID          = "agent_teammate_id"
)

// ContextGetter is the small context surface shared by chat sessions and
// registry projection helpers without tying this package to a storage type.
type ContextGetter interface {
	GetContext(key string) (interface{}, bool)
}

// ContextSetter is the write side of ContextGetter.
type ContextSetter interface {
	ContextGetter
	SetContext(key string, value interface{})
}

// ContextString returns a trimmed string value from a session context.
func ContextString(session ContextGetter, key string) string {
	if session == nil || strings.TrimSpace(key) == "" {
		return ""
	}
	value, ok := session.GetContext(key)
	if !ok {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

// ContextInt64 reads a numeric session-context value across the JSON/storage
// representations used by live and restored sessions.
func ContextInt64(session ContextGetter, key string) int64 {
	if session == nil || strings.TrimSpace(key) == "" {
		return 0
	}
	value, ok := session.GetContext(key)
	if !ok || value == nil {
		return 0
	}
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int8:
		return int64(typed)
	case int16:
		return int64(typed)
	case int32:
		return int64(typed)
	case int64:
		return typed
	case uint:
		return int64(typed)
	case uint8:
		return int64(typed)
	case uint16:
		return int64(typed)
	case uint32:
		return int64(typed)
	case uint64:
		if typed <= uint64(^uint64(0)>>1) {
			return int64(typed)
		}
		return 0
	case float64:
		return int64(typed)
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return parsed
	default:
		return 0
	}
}

// IsBatchWorkerSession reports whether a session row was materialized as the
// real execution container of a durable subagent_spawn_batch task. Such rows
// remain first-class Session/Actor sessions for execution and interaction, but
// are excluded from ordinary child-session projections/counts because the
// durable batch ledger is their authoritative inventory row.
func IsBatchWorkerSession(session ContextGetter) bool {
	return strings.TrimSpace(ContextString(session, SessionContextBatchID)) != ""
}

// SessionDepth returns the numeric depth stored on an agent session context.
func SessionDepth(session ContextGetter) int {
	if session == nil {
		return 0
	}
	value, ok := session.GetContext(SessionContextDepth)
	if !ok {
		return 0
	}
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		depth, _ := strconv.Atoi(strings.TrimSpace(typed))
		return depth
	default:
		return 0
	}
}

// ChildDepth returns the depth for a direct child of parent.
func ChildDepth(parent ContextGetter) int {
	if parent == nil {
		return 1
	}
	return SessionDepth(parent) + 1
}

// RootSessionID resolves a session tree root from context, fallback, or the
// session's own ID supplied by the caller.
func RootSessionID(session ContextGetter, sessionID, fallback string) string {
	if root := ContextString(session, SessionContextRootSessionID); root != "" {
		return root
	}
	if fallback = strings.TrimSpace(fallback); fallback != "" {
		return fallback
	}
	return strings.TrimSpace(sessionID)
}

// SessionPath resolves the stable agent path for a session.
func SessionPath(session ContextGetter, sessionID string, isAgent bool) string {
	if path := ContextString(session, SessionContextPath); path != "" {
		return path
	}
	if isAgent {
		return "/root/" + SanitizePathSegment(sessionID)
	}
	return "/root"
}

// ChildPath returns a stable child path under the resolved parent path.
func ChildPath(parent ContextGetter, parentSessionID, childSessionID string, parentIsAgent bool) string {
	parentPath := SessionPath(parent, parentSessionID, parentIsAgent)
	if parentPath == "" {
		parentPath = "/root"
	}
	return strings.TrimRight(parentPath, "/") + "/" + SanitizePathSegment(childSessionID)
}

// TeamTeammatePath returns the AgentRegistry projection path for a Team Run
// teammate session.
func TeamTeammatePath(teamID, teammateID, teammateName, sessionID string) string {
	return "/root/teams/" + SanitizePathSegment(teamID) + "/" + SanitizePathSegment(firstNonEmpty(teammateID, teammateName, sessionID))
}

// SetContextIfChanged writes a context value only when it materially changes.
func SetContextIfChanged(session ContextSetter, key string, value interface{}) bool {
	if session == nil || strings.TrimSpace(key) == "" {
		return false
	}
	switch typed := value.(type) {
	case string:
		value = strings.TrimSpace(typed)
		if value == "" {
			return false
		}
	}
	if existing, ok := session.GetContext(key); ok && ContextValueEqual(existing, value) {
		return false
	}
	session.SetContext(key, value)
	return true
}

// ContextValueEqual compares context values using the loose numeric/string
// shape emitted by JSON-backed stores.
func ContextValueEqual(existing interface{}, expected interface{}) bool {
	switch expectedValue := expected.(type) {
	case string:
		if text, ok := existing.(string); ok {
			return strings.TrimSpace(text) == expectedValue
		}
	case int:
		switch typed := existing.(type) {
		case int:
			return typed == expectedValue
		case int64:
			return int(typed) == expectedValue
		case float64:
			return int(typed) == expectedValue
		case string:
			parsed, err := strconv.Atoi(strings.TrimSpace(typed))
			return err == nil && parsed == expectedValue
		}
	}
	return false
}

// SanitizePathSegment normalizes agent path segments shared by CLI and API
// control-plane projections.
func SanitizePathSegment(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "agent"
	}
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	text := strings.Trim(b.String(), "-")
	if text == "" {
		return "agent"
	}
	return text
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if text := strings.TrimSpace(value); text != "" {
			return text
		}
	}
	return ""
}
