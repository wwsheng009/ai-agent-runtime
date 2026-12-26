package toolbroker

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestTeamRunStartToolReplaysAfterVersionAdvance(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-start-replay.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	draft, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Goal: "replay a start safely",
		Config:         json.RawMessage(`{"members":[{"id":"worker","session_id":"session-1"}],"tasks":[{"id":"task-1","title":"Work","assignee":"worker"}]}`),
		IdempotencyKey: "draft-replay",
	})
	require.NoError(t, err)

	identity := team.ProductIdentity{OwnerID: draft.OwnerID, WorkspaceID: draft.WorkspaceID}
	broker := &Broker{TeamStore: store}
	start := func() (interface{}, map[string]interface{}, error) {
		return broker.executeTeamRunStart(
			team.WithTeamRunStartApproval(ctx), "parent-session", "tool-call-1",
			map[string]interface{}{"run_id": draft.ID, "expected_version": draft.Version},
			identity, store,
		)
	}

	first, _, err := start()
	require.NoError(t, err)
	firstResult, ok := first.(teamRunStartToolResult)
	require.True(t, ok)
	require.Equal(t, team.TeamRunStatusActive, firstResult.Run.Status)

	second, _, err := start()
	require.NoError(t, err, "a retry with the original draft version must replay the committed start")
	secondResult, ok := second.(teamRunStartToolResult)
	require.True(t, ok)
	require.Equal(t, firstResult.Run.ID, secondResult.Run.ID)
	require.Equal(t, firstResult.Run.Version, secondResult.Run.Version)
}
