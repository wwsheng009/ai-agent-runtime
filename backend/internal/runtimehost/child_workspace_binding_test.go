package runtimehost

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
)

type directoryApprovalRecorder struct {
	allow bool
	calls []runtimepolicy.ApprovalRequest
}

func (r *directoryApprovalRecorder) RequestApproval(_ context.Context, req runtimepolicy.ApprovalRequest) (runtimepolicy.ApprovalResponse, error) {
	r.calls = append(r.calls, req)
	return runtimepolicy.ApprovalResponse{Allowed: r.allow}, nil
}

func TestResolveChildWorkspaceBindingInsiderParentWorkspace(t *testing.T) {
	parent := t.TempDir()
	inside := filepath.Join(parent, "pkg")
	require.NoError(t, os.MkdirAll(inside, 0o755))

	binding, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            inside,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeDontAsk,
		ExternalDirTempRoots: []string{t.TempDir()},
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(inside), binding.Root)
	require.Empty(t, binding.Admitted)
}

func TestResolveChildWorkspaceBindingUsesParentAdmissions(t *testing.T) {
	parent, admitted := t.TempDir(), t.TempDir()
	approvals := &directoryApprovalRecorder{allow: true}

	binding, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            admitted,
		ParentWorkspace:      parent,
		ParentAllowedRoots:   []string{admitted},
		PermissionMode:       runtimepolicy.ModeDontAsk,
		ExternalDirTempRoots: []string{t.TempDir()},
		AskHandler:           approvals,
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(admitted), binding.Root)
	require.Empty(t, binding.Admitted)
	require.Empty(t, approvals.calls, "an already admitted root must not prompt")
}

func TestResolveChildWorkspaceBindingBypassAdmitsOutsideDirectory(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()

	binding, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            outside,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeBypassPermissions,
		ExternalDirTempRoots: []string{t.TempDir()},
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(outside), binding.Root)
	require.Len(t, binding.Admitted, 1)
	require.Equal(t, canonicalBindingPath(outside), binding.Admitted[0])
}

func TestResolveChildWorkspaceBindingDontAskRejectsOutsideDirectory(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()
	approvals := &directoryApprovalRecorder{allow: true}

	_, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            outside,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeDontAsk,
		ExternalDirTempRoots: []string{t.TempDir()},
		AskHandler:           approvals,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not authorized")
	require.Contains(t, err.Error(), "stage=external_dir")
	require.Contains(t, err.Error(), "retryable=false")
	require.Empty(t, approvals.calls, "dont_ask must not prompt")
}

func TestResolveChildWorkspaceBindingDefaultDeniesWithoutApprovalHandler(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()

	_, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            outside,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeDefault,
		ExternalDirTempRoots: []string{t.TempDir()},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not authorized")
}

func TestResolveChildWorkspaceBindingDefaultUsesApproval(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()

	denied := &directoryApprovalRecorder{allow: false}
	_, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            outside,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeDefault,
		ExternalDirTempRoots: []string{t.TempDir()},
		AskHandler:           denied,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not authorized")
	require.Len(t, denied.calls, 1)
	require.Equal(t, []string{canonicalBindingPath(outside)}, denied.calls[0].ExternalDirs)

	allowed := &directoryApprovalRecorder{allow: true}
	binding, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            outside,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeDefault,
		ExternalDirTempRoots: []string{t.TempDir()},
		AskHandler:           allowed,
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(outside), binding.Root)
	require.Equal(t, []string{canonicalBindingPath(outside)}, binding.Admitted)
}

func TestResolveChildWorkspaceBindingStaticSandboxDeniesEvenBypass(t *testing.T) {
	parent, roleRoot := t.TempDir(), t.TempDir()
	policy := runtimepolicy.NewToolExecutionPolicy(nil, true)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled: true, AllowedPaths: []string{parent},
	})
	// Another independent layer allows only roleRoot, so neither directory alone
	// can satisfy the combined boundary.
	policy.SandboxConstraints = []*executor.Sandbox{executor.NewSandbox(&executor.SandboxConfig{
		Enabled: true, AllowedPaths: []string{roleRoot},
	})}

	_, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            roleRoot,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeBypassPermissions,
		Policy:               policy,
		ExternalDirTempRoots: []string{t.TempDir()},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "outside the parent sandbox boundary")
	require.Contains(t, err.Error(), "stage=policy")
	require.Contains(t, err.Error(), "retryable=false")
}

func TestResolveChildWorkspaceBindingRejectsNonDirectory(t *testing.T) {
	parent := t.TempDir()
	file := filepath.Join(parent, "example.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))

	_, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:       file,
		ParentWorkspace: parent,
		PermissionMode:  runtimepolicy.ModeBypassPermissions,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "is not a directory")

	_, err = ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:       filepath.Join(parent, "missing"),
		ParentWorkspace: parent,
		PermissionMode:  runtimepolicy.ModeBypassPermissions,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not exist")
}

func TestResolveChildWorkspaceBindingRejectsSymlinkEscape(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()
	link := filepath.Join(parent, "shortcut")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err := ResolveChildWorkspaceBinding(context.Background(), ChildWorkspaceBindingRequest{
		Requested:            link,
		ParentWorkspace:      parent,
		PermissionMode:       runtimepolicy.ModeDontAsk,
		ExternalDirTempRoots: []string{t.TempDir()},
	})
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "not authorized"), err.Error())
}

func TestValidateBoundWorkspaceForResume(t *testing.T) {
	parent := t.TempDir()
	existing := t.TempDir()
	missing := filepath.Join(t.TempDir(), "removed")
	file := filepath.Join(parent, "not-a-directory.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))

	cases := []struct {
		name    string
		ctx     SessionContext
		wantErr string
	}{
		{name: "unbound session"},
		{name: "main session without parent", ctx: SessionContext{WorkspacePath: missing}},
		{name: "inherited binding stays tolerant", ctx: SessionContext{WorkspacePath: missing, ParentWorkspacePath: missing}},
		{name: "explicit binding still present", ctx: SessionContext{WorkspacePath: existing, ParentWorkspacePath: parent}},
		{name: "explicit binding missing", ctx: SessionContext{WorkspacePath: missing, ParentWorkspacePath: parent}, wantErr: "no longer available"},
		{name: "explicit binding replaced by file", ctx: SessionContext{WorkspacePath: file, ParentWorkspacePath: parent}, wantErr: "no longer a directory"},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases, struct {
			name    string
			ctx     SessionContext
			wantErr string
		}{
			name: "inherited binding ignores case on windows",
			ctx:  SessionContext{WorkspacePath: strings.ToUpper(parent), ParentWorkspacePath: parent},
		})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBoundWorkspaceForResume(tc.ctx)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.wantErr)
			require.Contains(t, err.Error(), "retryable=false")
		})
	}
}
