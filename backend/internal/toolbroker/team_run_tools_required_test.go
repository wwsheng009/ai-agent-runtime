package toolbroker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func TestRegisterRequiredTeamRunUsesTurnIdentity(t *testing.T) {
	ctx := toolctx.WithSessionID(context.Background(), "parent-1")
	ctx = toolctx.WithTurnID(ctx, "turn-1")
	var calls []string
	broker := &Broker{RequiredTaskRegistrar: func(ctx context.Context, parentSessionID, turnID, taskID string) error {
		calls = append(calls, parentSessionID+"|"+turnID+"|"+taskID)
		return nil
	}}

	require.NoError(t, broker.registerRequiredTeamRun(ctx, "", &team.TeamRun{ID: "run-1"}))
	assert.Equal(t, []string{"parent-1|turn-1|team:run-1"}, calls)
}

func TestRegisterRequiredTeamRunSkipsWithoutTurnIdentity(t *testing.T) {
	var calls int
	broker := &Broker{RequiredTaskRegistrar: func(ctx context.Context, parentSessionID, turnID, taskID string) error {
		calls++
		return nil
	}}

	// No turn identity means there is no parent turn to hold open.
	require.NoError(t, broker.registerRequiredTeamRun(context.Background(), "parent-1", &team.TeamRun{ID: "run-1"}))
	ctx := toolctx.WithSessionID(context.Background(), "parent-1")
	require.NoError(t, broker.registerRequiredTeamRun(ctx, "", &team.TeamRun{ID: "run-1"}))
	// A Run with no id has no stable mailbox task id to require.
	turnCtx := toolctx.WithTurnID(ctx, "turn-1")
	require.NoError(t, broker.registerRequiredTeamRun(turnCtx, "", &team.TeamRun{}))
	assert.Equal(t, 0, calls)
}

func TestRegisterRequiredTeamRunFallsBackToBrokerSession(t *testing.T) {
	var calls []string
	broker := &Broker{RequiredTaskRegistrar: func(ctx context.Context, parentSessionID, turnID, taskID string) error {
		calls = append(calls, parentSessionID+"|"+turnID+"|"+taskID)
		return nil
	}}
	ctx := toolctx.WithTurnID(context.Background(), "turn-1")
	require.NoError(t, broker.registerRequiredTeamRun(ctx, "parent-from-tool", &team.TeamRun{ID: "run-2"}))
	assert.Equal(t, []string{"parent-from-tool|turn-1|team:run-2"}, calls)
}
