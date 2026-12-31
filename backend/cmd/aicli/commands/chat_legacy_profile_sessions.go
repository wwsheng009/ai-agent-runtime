package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/aiclipaths"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	profilesys "github.com/wwsheng009/ai-agent-runtime/internal/profile"
)

// Only an explicit ID missing from the default local history can refer to an
// old per-agent database. Never escape a caller-selected store or turn a list,
// latest-session request or new chat into a search across profiles.
func canProbeLegacyProfileSessions(opts *chatCommandOptions, store *runtimecfg.RuntimeConfig, dir string) bool {
	if strings.TrimSpace(opts.SessionIDFlag) == "" || opts.ListSessionsFlag || strings.TrimSpace(opts.SessionDirFlag) != "" {
		return false
	}
	if normalizeChatPathForCompare(dir) != normalizeChatPathForCompare(resolveDefaultChatSessionDir()) {
		return false
	}
	if store == nil {
		return true
	}
	// The distributed runtime.yaml explicitly names the default file. Only
	// that relative name follows a legacy directory; never rebase an absolute
	// path or probe outside a custom database.
	if path := store.Sessions.StorePath; path != "" && filepath.Clean(path) != aiclipaths.DefaultSessionHistoryFileName {
		return false
	}
	backend := strings.TrimSpace(store.Sessions.Backend)
	return backend == "" || strings.EqualFold(backend, runtimechat.SessionStorageBackendSQLite)
}

// Unlike `profile list`, do not parse profile.yaml or shadow entries by
// name. A renamed, removed or overridden profile can still have history.
func legacyProfileRoots(cfg *config.Config) ([]string, error) {
	var roots, bases []string
	if profiles := profilesConfigOrNil(cfg); profiles != nil {
		for _, name := range sortedProfileItemNames(profiles) {
			if root := strings.TrimSpace(profiles.Items[name].Root); root != "" {
				roots = append(roots, root)
			}
		}
		if base := strings.TrimSpace(profiles.Root); base != "" {
			bases = append(bases, base)
		}
	}
	for _, layer := range profilesys.LayerNames() {
		if base, err := profilesys.LayerRoot(layer); err == nil {
			bases = append(bases, base)
		}
	}
	for _, base := range bases {
		if profilesys.LayerForRoot(base) == "project" && !projectScopeAllowed() {
			continue
		}
		entries, err := os.ReadDir(base)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				roots = append(roots, filepath.Join(base, entry.Name()))
			}
		}
	}
	return roots, nil
}

// The old directory identifies the original store, NOT the current binding:
// /profile use and /profile off could change the latter without moving history.
// Probe existing files read-only and let the caller open just the unique match
// in place, keeping its transcript, artifacts and runtime stores together.
func findLegacyProfileSessionDir(ctx context.Context, cfg *config.Config, sessionID string) (string, error) {
	roots, err := legacyProfileRoots(cfg)
	if err != nil {
		return "", err
	}
	seen := make(map[string]bool)
	match := ""
	for _, candidate := range roots {
		root, err := filepath.Abs(candidate)
		if err != nil {
			return "", err
		}
		key := normalizeChatPathForCompare(root)
		if seen[key] || (profilesys.LayerForRoot(root) == "project" && !projectScopeAllowed()) {
			continue
		}
		seen[key] = true
		agents, err := os.ReadDir(profilesys.ResolveProfilePaths(root).AgentsDir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		for _, agent := range agents {
			if !agent.IsDir() {
				continue
			}
			dir := profilesys.ResolveAgentPaths(root, agent.Name()).SessionsDir
			path := filepath.Join(dir, aiclipaths.DefaultSessionHistoryFileName)
			info, err := os.Stat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return "", err
			}
			if !info.Mode().IsRegular() || info.Size() == 0 {
				continue
			}
			found, err := runtimechat.SQLiteSessionExistsReadOnly(ctx, path, sessionID)
			if err != nil {
				return "", fmt.Errorf("检查旧会话库 %s: %w", path, err)
			}
			if !found {
				continue
			}
			if match != "" {
				return "", fmt.Errorf("多个旧会话库包含 %s，请用 --session-dir 指定目录：%s 或 %s", sessionID, match, dir)
			}
			match = dir
		}
	}
	return match, nil
}

// A local actor host captures its history, lease, runtime and artifact stores
// at construction. Swapping just ChatSession.SessionManager on /new would
// leave the actor writing to the old database. Prepare the new host's inputs
// before releasing the existing host, without replaying the startup request.
func prepareSharedChatAfterLegacy(s *ChatSession, opts *chatCommandOptions) (*chatHostStart, error) {
	cfg := profileResolutionConfig(s)
	profile, err := resolveSavedChatProfile(cfg, s.ProfileReference, s.ProfileAgent)
	if err != nil {
		return nil, fmt.Errorf("无法沿用当前 Profile，可先用 /profile off 解除绑定: %w", err)
	}
	next := *opts
	next.SessionIDFlag, next.SessionTitleFlag = "", ""
	next.ResumeFlag, next.FullHistoryFlag = false, false
	next.Message, next.ImagePaths, next.AllowedDirs = "", nil, nil
	next.PermissionMode, next.ApprovalReuseMode = s.PermissionMode, s.ApprovalReuseMode
	next.DisableTools, next.HTTPDebug = s.DisableTools, s.HTTPDebug
	next.RuntimeMode, next.RuntimeServerURL = aicliRuntimeModeLocal, ""
	next.SessionFeaturesRequested = true
	store, err := prepareChatPersistence(cfg, &next, profile)
	if err != nil {
		return nil, err
	}
	// /new keeps the current route, even after a /model or /profile change.
	route := &chatRuntimeState{
		providerName: s.ProviderName, requestedProvider: s.RequestedProvider,
		provider: s.Provider, adapter: s.Adapter, baseURL: s.BaseURL,
		modelName: s.Model, requestedModel: s.RequestedModel,
		reasoningEffort: s.ReasoningEffort, requestedReasoningEffort: s.RequestedReasoningEffort,
		shouldStream: s.Stream, fastMode: s.FastMode,
		retryCfg: s.RetryConfig, requestTimeout: s.RequestTimeout,
	}
	return &chatHostStart{cfg: cfg, opts: &next, profile: profile, store: store, route: route}, nil
}
