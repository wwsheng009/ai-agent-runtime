package toolbroker

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func newTeamRetryFixture(t *testing.T, turnID string) (context.Context, *team.SQLiteStore, types.ToolCall) {
	t.Helper()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	definition := seedBlueprintWithWorkflowForRunCreateTest(t, store)
	ctx := team.WithProductIdentity(context.Background(), team.ProductIdentity{
		OwnerID: definition.OwnerID, WorkspaceID: definition.WorkspaceID,
	})
	ctx = toolctx.WithSessionID(ctx, "session-1")
	if turnID != "" {
		ctx = toolctx.WithTurnID(ctx, turnID)
	}
	return ctx, store, types.ToolCall{
		ID: "call-1", Name: ToolTeamRunCreate,
		Args: map[string]interface{}{"template_id": definition.ID, "goal": "Ship the feature"},
	}
}

func createTeamRetryDraft(t *testing.T, ctx context.Context, store team.Store, call types.ToolCall) teamRunToolRun {
	t.Helper()
	broker := &Broker{TeamStore: store}
	result, _, err := broker.ExecuteToolCall(ctx, toolctx.SessionID(ctx), call)
	require.NoError(t, err)
	created := result.(teamRunCreateToolResult)
	require.True(t, created.DryRun)
	require.NotNil(t, created.Preflight)
	require.Equal(t, team.TeamRunStatusDraft, created.Run.Status)
	require.NotEmpty(t, created.Run.ID)
	require.NotEmpty(t, created.Run.TemplateRevisionID)
	require.Equal(t, int64(1), created.Run.TemplateVersion)
	return created.Run
}

func requireTeamRetryRuns(t *testing.T, ctx context.Context, store *team.SQLiteStore, runCount int) []team.TeamRun {
	t.Helper()
	identity, ok := team.ProductIdentityFromContext(ctx)
	require.True(t, ok)
	runs, err := store.ListTeamRuns(ctx, identity.OwnerID, identity.WorkspaceID, 0)
	require.NoError(t, err)
	require.Len(t, runs, runCount)
	return runs
}

func TestTeamRunCreateReplaysAcrossCallIDsWithinTurn(t *testing.T) {
	ctx, store, call := newTeamRetryFixture(t, "turn-1")
	call.Args["model"] = "model-a"
	first := createTeamRetryDraft(t, ctx, store, call)

	call.ID = "call-2"
	replay := createTeamRetryDraft(t, ctx, store, call)
	require.Equal(t, first, replay)
	runs := requireTeamRetryRuns(t, ctx, store, 1)
	require.Equal(t, "call-1", runs[0].RequestID)

	// The key follows the resolved Blueprint and normalized inputs, not the
	// spelling of the selector.
	call.ID = "call-3"
	call.Args = map[string]interface{}{
		"template_key": "software-engineering-team", "version": int64(1),
		"goal": " Ship the feature ", "model": " model-a ",
	}
	require.Equal(t, first, createTeamRetryDraft(t, ctx, store, call))
	call.Args["model"] = "model-b"
	rerouted := createTeamRetryDraft(t, ctx, store, call)
	require.Equal(t, first.TemplateRevisionID, rerouted.TemplateRevisionID)
	require.NotEqual(t, first.ID, rerouted.ID)
	requireTeamRetryRuns(t, ctx, store, 2)

	call.Args["goal"] = "Ship another feature"
	otherGoal := createTeamRetryDraft(t, ctx, store, call)
	require.NotEqual(t, first.ID, otherGoal.ID)
	requireTeamRetryRuns(t, ctx, store, 3)
}

type teamRetryFailFirstDraftStore struct {
	*team.SQLiteStore
	attempts []team.TeamRunCreateRequest
}

func (s *teamRetryFailFirstDraftStore) CreateTeamRunDraft(ctx context.Context, req team.TeamRunCreateRequest) (*team.TeamRun, error) {
	s.attempts = append(s.attempts, req)
	if len(s.attempts) == 1 {
		return nil, errors.New("injected draft failure")
	}
	return s.SQLiteStore.CreateTeamRunDraft(ctx, req)
}

func TestTeamRunCreateRetryAfterDraftFailureReusesIdempotencyKey(t *testing.T) {
	ctx, store, call := newTeamRetryFixture(t, "turn-1")
	failing := &teamRetryFailFirstDraftStore{SQLiteStore: store}
	broker := &Broker{TeamStore: failing}
	_, _, err := broker.ExecuteToolCall(ctx, toolctx.SessionID(ctx), call)
	require.ErrorContains(t, err, "injected draft failure")
	requireTeamRetryRuns(t, ctx, store, 0)

	call.ID = "call-2"
	created := createTeamRetryDraft(t, ctx, failing, call)
	require.NotEmpty(t, created.ID)
	require.Len(t, failing.attempts, 2)
	require.Equal(t, failing.attempts[0].IdempotencyKey, failing.attempts[1].IdempotencyKey)
	require.Equal(t, "call-1", failing.attempts[0].RequestID)
	require.Equal(t, "call-2", failing.attempts[1].RequestID)
	runs := requireTeamRetryRuns(t, ctx, store, 1)
	require.Equal(t, "call-2", runs[0].RequestID)
}

func TestTeamRunCreateAllowsRepeatInNewTurnOrSession(t *testing.T) {
	ctx, store, call := newTeamRetryFixture(t, "turn-1")
	first := createTeamRetryDraft(t, ctx, store, call)
	nextTurn := toolctx.WithTurnID(ctx, "turn-2")
	second := createTeamRetryDraft(t, nextTurn, store, call)
	require.NotEqual(t, first.ID, second.ID)

	otherSession := toolctx.WithSessionID(ctx, "session-2")
	third := createTeamRetryDraft(t, otherSession, store, call)
	require.NotEqual(t, first.ID, third.ID)
	requireTeamRetryRuns(t, ctx, store, 3)
}

func TestTeamRunCreateWithoutTurnUsesCallID(t *testing.T) {
	ctx, store, call := newTeamRetryFixture(t, "")
	first := createTeamRetryDraft(t, ctx, store, call)
	require.Equal(t, first, createTeamRetryDraft(t, ctx, store, call))
	call.ID = "call-2"
	second := createTeamRetryDraft(t, ctx, store, call)
	require.NotEqual(t, first.ID, second.ID)
	requireTeamRetryRuns(t, ctx, store, 2)
}

func TestTeamChatIdempotencyKeyScopes(t *testing.T) {
	key := func(ctx context.Context, operation, workspace string) string {
		identity := team.ProductIdentity{OwnerID: "owner", WorkspaceID: workspace}
		return teamChatToolIdempotencyKey(ctx, operation, identity, "session", "id", "bp", "1", "goal")
	}
	ctx := toolctx.WithTurnID(context.Background(), "id")
	create := key(ctx, "create", "ws")
	start := key(ctx, "start", "ws")
	require.NotEqual(t, create, start)
	require.NotEqual(t, create, key(ctx, "create", "other"))
	require.NotEqual(t, create, key(context.Background(), "create", "ws"))
	require.Equal(t, create, key(toolctx.WithTurnID(context.Background(), "id"), "create", "ws"))
}
