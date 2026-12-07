package policy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEngineTeamRunStartAlwaysUsesExplicitApproval(t *testing.T) {
	require.True(t, grantRememberForbidden(Decision{Stage: StageTeamRunStart}))
	handler := &recordingApprovalHandler{response: ApprovalResponse{
		Allowed:       true,
		RememberScope: RememberScopeProject,
	}}
	sessionGrants := &MemoryGrantStore{}
	projectGrants := &MemoryGrantStore{}
	engine := &Engine{
		Mode:          ModeBypassPermissions,
		AskHandler:    handler,
		Policy:        NewToolExecutionPolicy(nil, false),
		Grants:        sessionGrants,
		ProjectGrants: projectGrants,
	}

	decision, err := engine.Evaluate(context.Background(), EvalRequest{
		ToolName: TeamRunStartToolName,
		Mode:     ModeBypassPermissions,
		Args:     map[string]interface{}{"run_id": "trun-1", "expected_version": float64(1)},
	})
	require.NoError(t, err)
	require.Equal(t, 1, handler.calls, "bypass_permissions must not waive Team Run start approval")
	require.Equal(t, DecisionAllow, decision.Type)
	require.Equal(t, StageAsk, decision.Stage)
	require.Contains(t, handler.requests[0].Reason, TeamRunStartApprovalReason)
	require.True(t, handler.requests[0].HardAsk)
	require.Empty(t, handler.requests[0].RememberPattern)
	require.Empty(t, sessionGrants.List(), "Team Run approval is never remembered")
	require.Empty(t, projectGrants.List(), "Team Run approval is never remembered")
}

func TestEngineTeamRunStartFailsClosedWithoutApprovalHandler(t *testing.T) {
	for _, mode := range []Mode{ModeDefault, ModeBypassPermissions} {
		t.Run(string(mode), func(t *testing.T) {
			engine := &Engine{
				Mode:   mode,
				Policy: NewToolExecutionPolicy(nil, false),
			}
			decision, err := engine.Evaluate(context.Background(), EvalRequest{
				ToolName: TeamRunStartToolName,
				Mode:     mode,
			})
			require.NoError(t, err)
			require.Equal(t, DecisionDeny, decision.Type)
			require.Equal(t, StageHeadlessDeny, decision.Stage)
			require.Contains(t, decision.Reason, "approval_required")
		})
	}
}

func TestEngineTeamRunStartDeniedInUnattendedModes(t *testing.T) {
	for _, mode := range []Mode{ModePlan, ModeDontAsk} {
		t.Run(string(mode), func(t *testing.T) {
			handler := &recordingApprovalHandler{response: ApprovalResponse{Allowed: true}}
			engine := &Engine{
				Mode:       mode,
				AskHandler: handler,
				Policy:     NewToolExecutionPolicy(nil, false),
			}
			decision, err := engine.Evaluate(context.Background(), EvalRequest{
				ToolName: TeamRunStartToolName,
				Mode:     mode,
			})
			require.NoError(t, err)
			require.Equal(t, DecisionDeny, decision.Type)
			require.Equal(t, StageTeamRunStart, decision.Stage)
			require.Zero(t, handler.calls, "unattended modes must fail closed without prompting")
		})
	}
}
