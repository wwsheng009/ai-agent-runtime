package toolctx

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
)

type contextKey string

const (
	sessionIDKey               contextKey = "tool_session_id"
	toolCallIDKey              contextKey = "tool_call_id"
	turnIDKey                  contextKey = "tool_turn_id"
	episodeIDKey               contextKey = "tool_episode_id"
	jobMailboxKey              contextKey = "tool_job_mailbox"
	goalIDKey                  contextKey = "tool_goal_id"
	agentDepthKey              contextKey = "tool_agent_depth"
	generatedImageOutputDirKey contextKey = "generated_image_output_dir"
	shellOutputArtifactDirKey  contextKey = "shell_output_artifact_dir"
	shellRuntimeKey            contextKey = "tool_shell_runtime"
	shellJobRuntimeKey         contextKey = "tool_shell_job_runtime"
	workspaceRootKey           contextKey = "tool_workspace_root"
	allowedRootsKey            contextKey = "tool_allowed_roots"
	artifactStoreKey           contextKey = "tool_artifact_store"
	artifactReadScopeKey       contextKey = "tool_artifact_read_scope"
	fileChangeNotifierKey      contextKey = "tool_file_change_notifier"
)

// WithSessionID stores the active session ID in ctx.
func WithSessionID(ctx context.Context, sessionID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, sessionIDKey, strings.TrimSpace(sessionID))
}

// SessionID retrieves the active session ID from ctx.
func SessionID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(sessionIDKey).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// WithToolCallID stores the tool-call id that owns the current execution.
func WithToolCallID(ctx context.Context, toolCallID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, toolCallIDKey, strings.TrimSpace(toolCallID))
}

// ToolCallID retrieves the tool-call id from ctx ("" when unbound). It is the
// join key between a tool receipt and side-channel facts (e.g. LSP requests).
func ToolCallID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(toolCallIDKey).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// WithTurnID stores the logical turn id that owns the current execution.
func WithTurnID(ctx context.Context, turnID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, turnIDKey, strings.TrimSpace(turnID))
}

// TurnID retrieves the logical turn id from ctx ("" when unbound).
func TurnID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(turnIDKey).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// WithEpisodeID stores the logical episode that owns tools executed in this
// context. It lets background-job creation capture the parent turn episode
// without trusting model-supplied arguments.
func WithEpisodeID(ctx context.Context, episodeID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, episodeIDKey, strings.TrimSpace(episodeID))
}

// EpisodeID retrieves the logical episode id from ctx ("" when unbound).
func EpisodeID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(episodeIDKey).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func WithJobMailbox(ctx context.Context, sessionID, turnID, episodeID string) context.Context {
	ctx = WithTurnID(ctx, turnID)
	ctx = WithEpisodeID(ctx, episodeID)
	return context.WithValue(ctx, jobMailboxKey, [3]string{strings.TrimSpace(sessionID), TurnID(ctx), EpisodeID(ctx)})
}

func HasJobMailbox(ctx context.Context, sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || SessionID(ctx) != sessionID || TurnID(ctx) == "" || EpisodeID(ctx) == "" {
		return false
	}
	owner, ok := ctx.Value(jobMailboxKey).([3]string)
	return ok && owner == [3]string{sessionID, TurnID(ctx), EpisodeID(ctx)}
}

// WithGoalID stores the goal that owns state created by a tool invocation.
func WithGoalID(ctx context.Context, goalID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, goalIDKey, strings.TrimSpace(goalID))
}

// GoalID retrieves the active goal ID from ctx.
func GoalID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(goalIDKey).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// WithAgentDepth stores the depth of the agent invoking the tool. Root agents
// use depth zero; spawned child agents use positive depths.
func WithAgentDepth(ctx context.Context, depth int) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if depth < 0 {
		depth = 0
	}
	return context.WithValue(ctx, agentDepthKey, depth)
}

// AgentDepth retrieves the invoking agent depth from ctx.
func AgentDepth(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if value, ok := ctx.Value(agentDepthKey).(int); ok && value > 0 {
		return value
	}
	return 0
}

// WithGeneratedImageOutputDir stores the generated image output directory in ctx.
func WithGeneratedImageOutputDir(ctx context.Context, outputDir string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, generatedImageOutputDirKey, strings.TrimSpace(outputDir))
}

// GeneratedImageOutputDir retrieves the generated image output directory from ctx.
// If no explicit directory was stored but a session ID exists, a deterministic
// temp-directory fallback is returned.
func GeneratedImageOutputDir(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(generatedImageOutputDirKey).(string); ok {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	if sessionID := SessionID(ctx); sessionID != "" {
		return filepath.Join(defaultGeneratedImageRoot(), sanitizePathSegment(sessionID))
	}
	return ""
}

// WithShellOutputArtifactDir stores the session-local root for raw shell output.
func WithShellOutputArtifactDir(ctx context.Context, outputDir string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, shellOutputArtifactDirKey, strings.TrimSpace(outputDir))
}

// ShellOutputArtifactDir retrieves the session-local root for raw shell output.
func ShellOutputArtifactDir(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(shellOutputArtifactDirKey).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// WithShellRuntime binds the shell selected for this session/workspace to the
// tool execution context. It is process-safe: concurrent sessions may carry
// different runtimes without mutating the global resolver.
func WithShellRuntime(ctx context.Context, runtime *runtimeexecutor.ShellRuntime) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if runtime == nil {
		return ctx
	}
	return context.WithValue(ctx, shellRuntimeKey, runtime)
}

// ShellRuntimeFromContext retrieves the per-session shell runtime, or nil when
// the caller did not bind one (CLI/legacy paths then use the global resolver).
func ShellRuntimeFromContext(ctx context.Context) *runtimeexecutor.ShellRuntime {
	if ctx == nil {
		return nil
	}
	runtime, _ := ctx.Value(shellRuntimeKey).(*runtimeexecutor.ShellRuntime)
	return runtime
}

// WithShellJobRuntime binds the manager-backed job runtime to the tool
// execution context. Session-scoped tool surfaces may be distinct instances
// from the process-wide MCP manager, so shell execution must not depend only on
// mutating the tool object's process-shared fields.
func WithShellJobRuntime(ctx context.Context, runtime interface{}) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if runtime == nil {
		return ctx
	}
	return context.WithValue(ctx, shellJobRuntimeKey, runtime)
}

// ShellJobRuntimeFromContext retrieves the manager-backed shell job runtime,
// or nil when the host did not bind one.
func ShellJobRuntimeFromContext(ctx context.Context) interface{} {
	if ctx == nil {
		return nil
	}
	return ctx.Value(shellJobRuntimeKey)
}

// WithWorkspaceRoot stores the session-bound filesystem root in ctx. Tools use
// it to anchor process execution (shell CWD) and relative path resolution so a
// directory-bound session operates inside its bound project directory instead
// of the server process working directory.
func WithWorkspaceRoot(ctx context.Context, root string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, workspaceRootKey, strings.TrimSpace(root))
}

// WorkspaceRoot retrieves the session-bound filesystem root from ctx. Empty
// means the caller did not bind a workspace and tools fall back to the
// process working directory.
func WorkspaceRoot(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(workspaceRootKey).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// WithFileChangeNotifier injects the sink that edit-class tools report to after a
// successful write (Phase 5 change source 1: the agent edit hook).
//
// The sink comes from the session's knowledge layer (`*knowledge.Layer` /
// `*knowledge.Activation` `MarkChanged`) and must return fast and non-blocking:
// a tool result must never be slowed down by indexing. A nil sink leaves ctx
// unchanged (context.WithValue rejects nil values).
func WithFileChangeNotifier(ctx context.Context, notify func(paths ...string)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if notify == nil {
		return ctx
	}
	return context.WithValue(ctx, fileChangeNotifierKey, notify)
}

// FileChangeNotifierFromContext retrieves the edit-hook sink from a tool
// execution ctx. Nil means "no knowledge layer is listening" (mode=off, reader
// role, or a non-session path) and callers must skip reporting entirely.
func FileChangeNotifierFromContext(ctx context.Context) func(paths ...string) {
	if ctx == nil {
		return nil
	}
	notify, _ := ctx.Value(fileChangeNotifierKey).(func(paths ...string))
	return notify
}

// WithAllowedRoots stores the session's externally admitted filesystem roots
// (the `/add-dir` set, §4.5) in ctx. The workspace root itself is carried by
// WithWorkspaceRoot and does not need to be repeated here. Empty entries are
// dropped; an empty set leaves ctx unchanged.
func WithAllowedRoots(ctx context.Context, roots []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cleaned := make([]string, 0, len(roots))
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		cleaned = append(cleaned, trimmed)
	}
	if len(cleaned) == 0 {
		return ctx
	}
	return context.WithValue(ctx, allowedRootsKey, cleaned)
}

// AllowedRoots returns the session's admitted external roots in insertion
// order. A missing set returns nil.
func AllowedRoots(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	value, ok := ctx.Value(allowedRootsKey).([]string)
	if !ok || len(value) == 0 {
		return nil
	}
	return append([]string(nil), value...)
}

// WithArtifactStore stores the active artifact store in ctx so tools can
// dereference `Full raw output artifact_id: art_…` pointers (artifact_read).
// A nil store leaves ctx unchanged: context.WithValue rejects nil values.
func WithArtifactStore(ctx context.Context, store *artifact.Store) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if store == nil {
		return ctx
	}
	return context.WithValue(ctx, artifactStoreKey, store)
}

// ArtifactStore retrieves the active artifact store from ctx, or nil when the
// execution path never bound one.
func ArtifactStore(ctx context.Context) *artifact.Store {
	if ctx == nil {
		return nil
	}
	store, _ := ctx.Value(artifactStoreKey).(*artifact.Store)
	return store
}

// WithArtifactReadScopeForSessions binds the set of session ids whose artifacts
// the current run may dereference. Empty ids are ignored; when none remain the
// context is left unchanged so the tool can fall back to its own session.
func WithArtifactReadScopeForSessions(ctx context.Context, sessionIDs ...string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	scope := artifact.ReadScope{SessionIDs: make(map[string]bool, len(sessionIDs))}
	for _, sessionID := range sessionIDs {
		if trimmed := strings.TrimSpace(sessionID); trimmed != "" {
			scope.SessionIDs[trimmed] = true
		}
	}
	if len(scope.SessionIDs) == 0 {
		return ctx
	}
	return context.WithValue(ctx, artifactReadScopeKey, scope)
}

// WithArtifactReadScope binds an already-resolved read scope. The session map
// is copied so callers cannot mutate a scope after it crosses a context
// boundary. Unrestricted scopes are preserved verbatim for host/diagnostic
// callers; tool execution must pass a restricted scope explicitly.
func WithArtifactReadScope(ctx context.Context, scope artifact.ReadScope) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	bound := artifact.ReadScope{Unrestricted: scope.Unrestricted}
	if len(scope.SessionIDs) > 0 {
		bound.SessionIDs = make(map[string]bool, len(scope.SessionIDs))
		for sessionID, allowed := range scope.SessionIDs {
			if trimmed := strings.TrimSpace(sessionID); trimmed != "" {
				bound.SessionIDs[trimmed] = allowed
			}
		}
	}
	return context.WithValue(ctx, artifactReadScopeKey, bound)
}

// ArtifactReadScope retrieves the bound dereference scope.
func ArtifactReadScope(ctx context.Context) (artifact.ReadScope, bool) {
	if ctx == nil {
		return artifact.ReadScope{}, false
	}
	scope, ok := ctx.Value(artifactReadScopeKey).(artifact.ReadScope)
	return scope, ok
}

func defaultGeneratedImageRoot() string {
	return filepath.Join(os.TempDir(), "ai-agent-runtime", "generated-images")
}

func sanitizePathSegment(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	var builder strings.Builder
	for _, ch := range value {
		switch {
		case ch >= 'a' && ch <= 'z':
			builder.WriteRune(ch)
		case ch >= 'A' && ch <= 'Z':
			builder.WriteRune(ch)
		case ch >= '0' && ch <= '9':
			builder.WriteRune(ch)
		case ch == '-' || ch == '_':
			builder.WriteRune(ch)
		default:
			builder.WriteByte('_')
		}
	}
	result := builder.String()
	if result == "" {
		return "session"
	}
	return result
}
