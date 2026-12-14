package toolbroker

import (
	stderrors "errors"
	"testing"

	"github.com/stretchr/testify/require"

	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
)

func TestClassifyBrokerExecutionErrorWorkspaceBindingIsStructured(t *testing.T) {
	cases := []struct {
		name       string
		message    string
		wantCode   runtimeerrors.ErrorCode
		wantStage  string
		wantAction string
	}{
		{
			name:       "static sandbox denial",
			message:    `subagent_spawn workspace_path "E:/repos/b" is outside the parent sandbox boundary (stage=policy): path outside sandbox allowlist; retryable=false`,
			wantCode:   runtimeerrors.ErrAgentPermission,
			wantStage:  "policy",
			wantAction: "choose_workspace_inside_parent_sandbox",
		},
		{
			name:       "external directory denial",
			message:    `subagent_spawn workspace_path "E:/repos/b" is not authorized: directory is not admitted (stage=external_dir); admit the directory first; retryable=false`,
			wantCode:   runtimeerrors.ErrAgentPermission,
			wantStage:  "external_dir",
			wantAction: "admit_directory_or_spawn_in_parent_workspace",
		},
		{
			name:      "invalid path shape",
			message:   `subagent_spawn invalid argument: workspace_path must be an absolute path; retryable=false`,
			wantCode:  runtimeerrors.ErrToolInvalidArgs,
			wantStage: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyBrokerExecutionError(ToolSubagentSpawn, stderrors.New(tc.message))
			var runtimeErr *runtimeerrors.RuntimeError
			require.True(t, stderrors.As(err, &runtimeErr), "expected RuntimeError, got %T", err)
			require.Equal(t, tc.wantCode, runtimeErr.Code)
			require.Equal(t, false, runtimeErr.Context["retryable"])
			if tc.wantStage == "" {
				require.NotContains(t, runtimeErr.Context, "stage")
				return
			}
			require.Equal(t, tc.wantStage, runtimeErr.Context["stage"])
			require.Equal(t, tc.wantAction, runtimeErr.Context["next_action"])
		})
	}
}
