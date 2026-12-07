package toolbroker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type recordingTeamRunStarterStore struct {
	*team.SQLiteStore
	startCalls int
	startReq   team.TeamRunStartRequest
}

type teamRunStatusStore struct {
	*team.SQLiteStore
	legacyTeamID string
}

func (s *recordingTeamRunStarterStore) StartTeamRun(ctx context.Context, request team.TeamRunStartRequest) (*team.TeamRun, error) {
	s.startCalls++
	s.startReq = request
	return s.GetTeamRun(ctx, request.OwnerID, request.RunID)
}

func (s *teamRunStatusStore) GetTeamRun(ctx context.Context, ownerID, runID string) (*team.TeamRun, error) {
	run, err := s.SQLiteStore.GetTeamRun(ctx, ownerID, runID)
	if run != nil {
		run.LegacyTeamID = s.legacyTeamID
	}
	return run, err
}

func createPublishedTeamRunToolBlueprint(t *testing.T, store *team.SQLiteStore) *team.TeamDefinition {
	t.Helper()
	ctx := context.Background()
	const ownerID, workspaceID = "owner-a", "workspace-a"
	profiles := []struct {
		key  string
		name string
	}{
		{key: "run-tool-lead", name: "Run Tool Lead"},
		{key: "run-tool-reviewer", name: "Run Tool Reviewer"},
	}
	for _, profileSpec := range profiles {
		config, err := json.Marshal(team.TeammateProfile{
			SchemaVersion: 1,
			ProfileKey:    profileSpec.key,
			Name:          profileSpec.name,
			RolePrompt:    "Work as a focused member of the Team.",
		})
		require.NoError(t, err)
		profile, err := store.CreateTeamProfile(ctx, team.TeamProfileCreateRequest{
			OwnerID: ownerID, WorkspaceID: workspaceID, CreatedBy: ownerID,
			Config: config,
		})
		require.NoError(t, err)
		_, err = store.PublishTeamProfile(ctx, team.TeamProfilePublishRequest{
			ID: profile.ID, OwnerID: ownerID, WorkspaceID: workspaceID,
			ExpectedVersion: profile.LatestVersion, Version: profile.LatestVersion,
		})
		require.NoError(t, err)
	}

	config, err := json.Marshal(team.TeamBlueprint{
		SchemaVersion: 1,
		BlueprintKey:  "review-team",
		Name:          "Review Team",
		GoalTemplate:  "{{user_goal}}",
		LeadProfileRef: team.TeamBlueprintProfileReference{
			ProfileKey: "run-tool-lead", Version: 1,
		},
		Members: []team.TeamBlueprintMember{{
			MemberKey: "reviewer", DisplayName: "Reviewer",
			ProfileRef: team.TeamBlueprintProfileReference{ProfileKey: "run-tool-reviewer", Version: 1},
			Capacity:   1, TaskAssignmentMode: "role-match", Enabled: true,
		}},
		Policy:      json.RawMessage(`{}`),
		Preferences: json.RawMessage(`{}`),
		Limits:      team.TeamBlueprintLimits{MaxTeammates: 2, MaxTasks: 10, MaxReplanCycles: 0},
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, team.TeamDefinitionCreateRequest{
		OwnerID: ownerID, WorkspaceID: workspaceID, Name: "Review Team",
		Config: config,
	})
	require.NoError(t, err)
	published, _, err := store.PublishTeamDefinition(ctx, team.TeamDefinitionBlueprintRequest{
		OwnerID: ownerID, WorkspaceID: workspaceID, DefinitionID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: ownerID,
	})
	require.NoError(t, err)
	return published
}

func teamRunToolIdentityContext(ownerID, workspaceID string) context.Context {
	return team.WithProductIdentity(context.Background(), team.ProductIdentity{
		OwnerID: ownerID, WorkspaceID: workspaceID,
	})
}

func TestTeamRunCreateUsesTrustedIdentityAndDefaultsToInertDraft(t *testing.T) {
	store := newTeamStore(t)
	definition := createPublishedTeamRunToolBlueprint(t, store)
	broker := &Broker{TeamStore: store}

	resultValue, metadata, err := broker.Execute(
		teamRunToolIdentityContext("owner-a", "workspace-a"),
		"session-team-run-create",
		ToolTeamRunCreate,
		map[string]interface{}{
			"blueprint_key": "review-team",
			"goal":          "Review the proposed change",
			"owner_id":      "owner-attacker",
			"workspace_id":  "workspace-attacker",
		},
	)
	require.NoError(t, err)
	result, ok := resultValue.(teamRunCreateToolResult)
	require.True(t, ok)
	require.True(t, result.DryRun)
	require.NotNil(t, result.Preflight)
	assert.Equal(t, team.TeamRunStatusDraft, result.Run.Status)
	assert.Equal(t, definition.ID, result.Run.DefinitionID)
	assert.Equal(t, int64(1), result.Run.DefinitionVersion)
	assert.Equal(t, []string{"owner_id", "workspace_id"}, metadata["ignored_args"])

	persisted, err := store.GetTeamRun(context.Background(), "owner-a", result.Run.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	assert.Equal(t, "workspace-a", persisted.WorkspaceID)
	assert.Empty(t, persisted.LegacyTeamID, "creating a draft must not create/start a legacy Team")
	foreignOwnerRun, err := store.GetTeamRun(context.Background(), "owner-attacker", result.Run.ID)
	require.NoError(t, err)
	assert.Nil(t, foreignOwnerRun, "model-supplied owner_id must not select the resource principal")

	_, _, err = broker.Execute(
		teamRunToolIdentityContext("owner-a", "workspace-a"),
		"session-team-run-create",
		ToolTeamRunCreate,
		map[string]interface{}{"blueprint_key": "review-team", "goal": "second run", "dry_run": false},
	)
	require.ErrorContains(t, err, "dry_run=false is not supported")

	_, _, err = broker.Execute(
		context.Background(),
		"session-no-identity",
		ToolTeamRunCreate,
		map[string]interface{}{"blueprint_key": "review-team", "goal": "must fail closed"},
	)
	require.ErrorContains(t, err, "trusted Team product identity is unavailable")
}

func TestTeamRunCreateUsesHostSelectedTeamReferenceOverModelBlueprint(t *testing.T) {
	store := newTeamStore(t)
	selected := createPublishedTeamRunToolBlueprint(t, store)

	broker := &Broker{TeamStore: store}
	ctx := team.WithTeamReference(
		teamRunToolIdentityContext("owner-a", "workspace-a"),
		team.TeamReference{
			DefinitionID: selected.ID,
			BlueprintKey: "review-team",
			Version:      selected.PublishedVersion,
		},
	)
	resultValue, _, err := broker.Execute(ctx, "session-selected-team", ToolTeamRunCreate, map[string]interface{}{
		"definition_id": "attacker-definition",
		"blueprint_key": "other-team",
		"version":       float64(selected.PublishedVersion + 99),
		"goal":          "Use the selected host team",
	})
	require.NoError(t, err)
	result := resultValue.(teamRunCreateToolResult)
	require.Equal(t, selected.ID, result.Run.DefinitionID)
	require.Equal(t, selected.PublishedVersion, result.Run.DefinitionVersion)
	persisted, err := store.GetTeamRun(context.Background(), "owner-a", result.Run.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	require.Equal(t, "session-selected-team", persisted.SourceSessionID)
	require.Equal(t, "owner-a", persisted.RequestedBy)
}

func TestTeamRunStartRequiresConsumableApprovalAndScopesStarter(t *testing.T) {
	store := &recordingTeamRunStarterStore{SQLiteStore: newTeamStore(t)}
	createPublishedTeamRunToolBlueprint(t, store.SQLiteStore)
	broker := &Broker{TeamStore: store}
	ctx := teamRunToolIdentityContext("owner-a", "workspace-a")

	createdValue, _, err := broker.Execute(ctx, "session-start", ToolTeamRunCreate, map[string]interface{}{
		"blueprint_key": "review-team",
		"goal":          "Start after explicit approval",
	})
	require.NoError(t, err)
	created := createdValue.(teamRunCreateToolResult)
	startArgs := map[string]interface{}{
		"run_id":           created.Run.ID,
		"expected_version": float64(created.Run.Version),
		"approved":         true,
		"confirm":          true,
	}

	_, _, err = broker.Execute(ctx, "session-start", ToolTeamRunStart, startArgs)
	require.ErrorContains(t, err, "explicit user approval is required")
	require.Zero(t, store.startCalls, "model arguments cannot authorize a start")

	approvedCtx := team.WithTeamRunStartApproval(ctx)
	startedValue, _, err := broker.Execute(approvedCtx, "session-start", ToolTeamRunStart, startArgs)
	require.NoError(t, err)
	started := startedValue.(teamRunStartToolResult)
	assert.Equal(t, ToolTeamRunStart, started.Operation)
	require.Equal(t, 1, store.startCalls)
	assert.Equal(t, "owner-a", store.startReq.OwnerID)
	assert.Equal(t, "workspace-a", store.startReq.WorkspaceID)
	assert.Equal(t, created.Run.ID, store.startReq.RunID)
	assert.Equal(t, created.Run.Version, store.startReq.ExpectedVersion)

	_, _, err = broker.Execute(approvedCtx, "session-start", ToolTeamRunStart, startArgs)
	require.ErrorContains(t, err, "explicit user approval is required")
	require.Equal(t, 1, store.startCalls, "a context marker may authorize only one start")
}

func TestTeamRunToolsAreHiddenInsideActiveRunAndStatusIsWorkspaceScoped(t *testing.T) {
	store := newTeamStore(t)
	createPublishedTeamRunToolBlueprint(t, store)
	broker := &Broker{TeamStore: store}
	ctx := teamRunToolIdentityContext("owner-a", "workspace-a")
	createdValue, _, err := broker.Execute(ctx, "session-status", ToolTeamRunCreate, map[string]interface{}{
		"blueprint_key": "review-team", "goal": "status test",
	})
	require.NoError(t, err)
	created := createdValue.(teamRunCreateToolResult)

	legacyTeamID, err := store.CreateTeam(context.Background(), team.Team{
		ID: "legacy-team-for-status",
	})
	require.NoError(t, err)
	summarySeq, err := store.AppendTeamEvent(context.Background(), team.TeamEvent{
		Type:   "team.summary",
		TeamID: legacyTeamID,
		Payload: map[string]interface{}{
			"summary": "The review found no release blocker.",
		},
	})
	require.NoError(t, err)
	statusStore := &teamRunStatusStore{SQLiteStore: store, legacyTeamID: legacyTeamID}
	statusBroker := &Broker{TeamStore: statusStore}
	statusValue, _, err := statusBroker.Execute(ctx, "session-status", ToolTeamRunStatus, map[string]interface{}{
		"run_id": created.Run.ID, "after_seq": float64(0),
	})
	require.NoError(t, err)
	status := statusValue.(teamRunStatusToolResult)
	require.Equal(t, "The review found no release blocker.", status.LatestSummary)
	require.Equal(t, summarySeq, status.LatestSummarySeq)
	require.Equal(t, summarySeq, status.NextCursor)

	_, _, err = broker.Execute(
		teamRunToolIdentityContext("owner-a", "workspace-b"),
		"session-status",
		ToolTeamRunStatus,
		map[string]interface{}{"run_id": created.Run.ID},
	)
	require.ErrorContains(t, err, "Team Run not found")

	activeCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{TeamID: "active-team", AgentID: "lead"},
	})
	names := toolDefinitionNames(broker.DefinitionsForContext(activeCtx))
	for _, tool := range []string{ToolTeamRunCreate, ToolTeamRunStart, ToolTeamRunStatus} {
		assert.NotContains(t, names, tool)
		_, _, err := broker.Execute(activeCtx, "session-status", tool, map[string]interface{}{
			"run_id": created.Run.ID, "expected_version": float64(created.Run.Version),
		})
		require.Error(t, err)
		assert.True(t, strings.Contains(err.Error(), "unavailable inside an active Team Run"))
	}
}

func TestTeamRunToolDefinitionsExposeOnlyTrustedSelectors(t *testing.T) {
	store := newTeamStore(t)
	createPublishedTeamRunToolBlueprint(t, store)
	broker := &Broker{TeamStore: store}
	definitions := broker.Definitions()
	found := make(map[string]types.ToolDefinition)
	for _, definition := range definitions {
		switch definition.Name {
		case ToolTeamRunCreate, ToolTeamRunStart, ToolTeamRunStatus:
			found[definition.Name] = definition
		}
	}
	require.Len(t, found, 3)

	properties := found[ToolTeamRunCreate].Parameters["properties"].(map[string]interface{})
	assert.NotContains(t, properties, "owner_id")
	assert.NotContains(t, properties, "workspace_id")
	assert.Contains(t, properties, "blueprint_key")
	assert.Contains(t, properties, "goal")
	assert.Equal(t, true, properties["dry_run"].(map[string]interface{})["default"])

	startProperties := found[ToolTeamRunStart].Parameters["properties"].(map[string]interface{})
	assert.NotContains(t, startProperties, "approved")
	assert.NotContains(t, startProperties, "confirm")
	assert.Contains(t, startProperties, "run_id")
}
