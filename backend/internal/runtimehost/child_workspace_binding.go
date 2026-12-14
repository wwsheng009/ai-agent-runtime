package runtimehost

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// ValidateBoundWorkspaceForResume rejects a derived child whose explicit or
// worktree binding disappeared. Inherited bindings (parent == workspace) keep
// the historical tolerance so a user who removes a main workspace can still
// open the session. A derived binding must never silently fall back to the
// parent workspace or the process cwd.
func ValidateBoundWorkspaceForResume(sessionCtx SessionContext) error {
	path := strings.TrimSpace(sessionCtx.WorkspacePath)
	parent := strings.TrimSpace(sessionCtx.ParentWorkspacePath)
	if path == "" || parent == "" || sameBindingPath(path, parent) {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("bound workspace %q is no longer available; spawn a new child or rebind the workspace before resuming; retryable=false", path)
		}
		return fmt.Errorf("bound workspace %q cannot be verified: %w; retryable=false", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("bound workspace %q is no longer a directory; spawn a new child or rebind the workspace before resuming; retryable=false", path)
	}
	return nil
}

func sameBindingPath(a, b string) bool {
	ca, cb := canonicalBindingPath(a), canonicalBindingPath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// ChildWorkspaceBindingRequest describes an explicit subagent workspace request
// as received by a host. Hosts must verify the real directory and authorize it
// before creating or persisting the child session.
type ChildWorkspaceBindingRequest struct {
	// Requested is the caller-supplied directory. Syntax (absolute, no worktree
	// combination) is validated by the broker before this runs; the host still
	// re-checks it because direct controller calls bypass that layer.
	Requested string
	// ParentWorkspace is the parent session's bound directory, if any.
	ParentWorkspace string
	// ParentAllowedRoots is a snapshot of the parent's session-owned admissions.
	// It is consulted here and never copied to the child.
	ParentAllowedRoots []string
	// PermissionMode is the child's effective permission mode.
	PermissionMode runtimepolicy.Mode
	// Policy is the parent's effective tool policy. Its independent sandbox
	// layers are checked before the directory gate so a static denial never
	// records an admission. Nil skips only this pre-admission check; the child
	// actor still enforces the same policy at execution time.
	Policy *runtimepolicy.ToolExecutionPolicy
	// ExternalDirTempRoots overrides the OS temp exemption when non-empty.
	ExternalDirTempRoots []string
	// AskHandler optionally resolves a default/accept-edits directory prompt.
	// Nil keeps the ordinary headless deny.
	AskHandler runtimepolicy.ApprovalHandler
}

// ChildWorkspaceBinding is the verified result of an explicit workspace request.
type ChildWorkspaceBinding struct {
	// Root is the canonical real directory the child is bound to.
	Root string
	// Admitted lists directories admitted for this binding (bypass or an
	// approved ask). They belong to the child session's own root set.
	Admitted []string
}

// ResolveChildWorkspaceBinding verifies and authorizes one explicit child
// workspace. It performs no session writes: the caller applies Root and
// Admitted only after this returns successfully, so a rejected request never
// leaves a runnable child behind.
//
// Order matters. The real directory identity is resolved first, then every
// independent parent sandbox layer is checked, and only then is the
// external-directory gate evaluated. A static denial therefore cannot record an
// admission, and bypass_permissions cannot widen an explicit sandbox.
func ResolveChildWorkspaceBinding(ctx context.Context, req ChildWorkspaceBindingRequest) (ChildWorkspaceBinding, error) {
	requested := strings.TrimSpace(req.Requested)
	if requested == "" {
		return ChildWorkspaceBinding{}, fmt.Errorf("subagent_spawn invalid argument: workspace_path must not be blank; retryable=false")
	}
	if !filepath.IsAbs(requested) {
		return ChildWorkspaceBinding{}, fmt.Errorf("subagent_spawn invalid argument: workspace_path must be an absolute path; retryable=false")
	}
	root, err := resolveBindingDirectory(requested)
	if err != nil {
		return ChildWorkspaceBinding{}, err
	}

	if req.Policy != nil {
		for _, sandbox := range req.Policy.SandboxPolicies() {
			if err := sandbox.CheckPermission(executor.OpRead, root); err != nil {
				return ChildWorkspaceBinding{}, fmt.Errorf(
					"subagent_spawn workspace_path %q is outside the parent sandbox boundary (stage=policy): %w; choose a directory inside the parent sandbox or revise the explicit sandbox configuration. The binding was rejected before any child session was created; retryable=false",
					root, err)
			}
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	parentWorkspace := ""
	if trimmed := strings.TrimSpace(req.ParentWorkspace); trimmed != "" {
		parentWorkspace = canonicalBindingPath(trimmed)
	}
	engine := &runtimepolicy.Engine{
		Mode:                 req.PermissionMode,
		Policy:               req.Policy,
		ExternalAllowedRoots: append([]string(nil), req.ParentAllowedRoots...),
		ExternalDirTempRoots: append([]string(nil), req.ExternalDirTempRoots...),
		AskHandler:           req.AskHandler,
	}
	evalCtx := toolctx.WithWorkspaceRoot(ctx, parentWorkspace)
	decision, err := engine.EvaluateDirectoryAdmission(evalCtx, root)
	if err != nil {
		return ChildWorkspaceBinding{}, fmt.Errorf("subagent_spawn workspace_path %q admission failed: %w", root, err)
	}
	if decision == nil || decision.Type == runtimepolicy.DecisionAllow {
		binding := ChildWorkspaceBinding{Root: root}
		if decision != nil {
			binding.Admitted = append([]string(nil), decision.ExternalDirs...)
		}
		return binding, nil
	}
	reason := strings.TrimSpace(decision.Reason)
	if reason == "" {
		reason = "directory is not admitted"
	}
	stage := strings.TrimSpace(string(decision.Stage))
	if stage == "" {
		stage = "external_dir"
	}
	return ChildWorkspaceBinding{}, fmt.Errorf(
		"subagent_spawn workspace_path %q is not authorized: %s (stage=%s); admit the directory first (for example /add-dir %s) or spawn in the parent workspace; retryable=false",
		root, reason, stage, root)
}

// resolveBindingDirectory requires an existing directory and canonicalizes it
// to its real identity, so symlinks, junctions, and case-only differences cannot
// hide a second target behind an admitted path.
func resolveBindingDirectory(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("subagent_spawn invalid argument: workspace_path %q does not exist; retryable=false", path)
		}
		return "", fmt.Errorf("subagent_spawn invalid argument: workspace_path %q cannot be verified: %w; retryable=false", path, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("subagent_spawn invalid argument: workspace_path %q is not a directory; retryable=false", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("subagent_spawn invalid argument: workspace_path %q cannot be resolved: %w; retryable=false", path, err)
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("subagent_spawn invalid argument: workspace_path %q cannot be made absolute: %w; retryable=false", path, err)
	}
	resolvedInfo, err := os.Stat(abs)
	if err != nil || !resolvedInfo.IsDir() {
		return "", fmt.Errorf("subagent_spawn invalid argument: workspace_path %q does not resolve to a readable directory; retryable=false", path)
	}
	return filepath.Clean(abs), nil
}

// canonicalBindingPath mirrors the directory-gate canonicalization for the
// parent workspace anchor. Missing paths keep their cleaned absolute form.
func canonicalBindingPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}
