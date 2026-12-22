package toolbroker

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type teamPlanProposerStub struct {
	request TeamRunPlanProposeRequest
	result  *TeamRunPlanProposeResult
}

func (s *teamPlanProposerStub) ProposeTeamRunPlan(
	_ context.Context,
	request TeamRunPlanProposeRequest,
) (*TeamRunPlanProposeResult, error) {
	s.request = request
	return s.result, nil
}

func TestTeamRunPlanProposeToolIsReadOnlyAndReturnsProposal(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	stub := &teamPlanProposerStub{result: &TeamRunPlanProposeResult{
		RunID:                "trun_draft",
		BaseRunVersion:       1,
		BaseSnapshotChecksum: "checksum-1",
		Valid:                true,
		Proposal: team.LeadPlanProposal{
			SchemaVersion: team.LeadPlanProposalSchemaVersion,
			Provenance: team.LeadPlanProvenance{
				Adapter: team.LeadPlanAdapterLLM,
			},
		},
		Findings: []team.TeamPlanFinding{},
	}}
	broker := &Broker{TeamStore: store, TeamPlanProposer: stub}
	defs := broker.Definitions()
	var found bool
	for _, def := range defs {
		if def.Name == ToolTeamRunPlanPropose {
			found = true
			require.Contains(t, def.Description, "read-only")
		}
	}
	require.True(t, found)

	ctx := team.WithProductIdentity(context.Background(), team.ProductIdentity{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
	})
	result, metadata, err := broker.ExecuteToolCall(ctx, "session-1", types.ToolCall{
		ID:   "plan-call-1",
		Name: ToolTeamRunPlanPropose,
		Args: map[string]interface{}{
			"run_id":           "trun_draft",
			"expected_version": 1,
			"instruction":      "Focus on interface compatibility.",
			"provider":         "p",
			"model":            "m",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "trun_draft", stub.request.RunID)
	require.Equal(t, int64(1), stub.request.ExpectedVersion)
	require.Equal(t, "Focus on interface compatibility.", stub.request.Instruction)
	require.Contains(t, stub.request.RequestID, "plan-call-1")
	require.Equal(t, "trun_draft", metadata["run_id"])
	require.Equal(t, true, metadata["valid"])
	require.Equal(t, false, metadata["persisted"])
	require.Equal(t, false, metadata["tools_enabled"])
}

func TestTeamRunPlanProposeToolRequiresProposerAndIdentity(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	broker := &Broker{TeamStore: store}
	ctx := team.WithProductIdentity(context.Background(), team.ProductIdentity{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
	})
	_, _, err = broker.ExecuteToolCall(ctx, "session-1", types.ToolCall{
		ID:   "plan-call-2",
		Name: ToolTeamRunPlanPropose,
		Args: map[string]interface{}{"run_id": "trun_draft", "expected_version": 1},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "Lead Plan proposer is not configured")
}
