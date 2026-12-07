package toolbroker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

type teamStoreWithoutEventSequence struct {
	team.Store
}

type teamStoreWithFailingEventSequence struct {
	team.Store
}

func (teamStoreWithFailingEventSequence) LastTeamEventSeq(context.Context, string) (int64, error) {
	return 0, errors.New("event sequence read failed")
}

func TestBrokerReadMailboxDigestCacheSafeSummaryPreservesDigestWithoutMessageIDs(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	_, err = store.InsertMail(ctx, team.MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "*",
		Kind:      "info",
		Body:      "broadcast update",
	})
	require.NoError(t, err)
	directID, err := store.InsertMail(ctx, team.MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "mate-1",
		Kind:      "question",
		Body:      "direct ask",
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:  teamID,
			AgentID: "mate-1",
		},
	})

	raw, meta, err := broker.Execute(runCtx, "session-1", ToolTeamMailbox, map[string]interface{}{"limit": 5})
	require.NoError(t, err)

	result, ok := raw.(ReadMailboxDigestResult)
	require.True(t, ok)
	require.Contains(t, result.MessageIDs, directID)
	summary, ok := meta[cacheSafeSummaryMetadataKey].(string)
	require.True(t, ok)
	assert.Contains(t, summary, "broadcast update")
	assert.Contains(t, summary, "direct ask")
	assert.NotContains(t, summary, directID)

	envelope, err := output.NewGateway(nil).Process(ctx, output.RawToolResult{
		SessionID:  "session-1",
		ToolName:   ToolTeamMailbox,
		ToolCallID: "call-mail-1",
		Content:    raw,
		Metadata: map[string]interface{}{
			"tool_metadata": meta,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, envelope)
	rendered := envelope.Render()
	assert.True(t, strings.Contains(rendered, "broadcast update") || strings.Contains(rendered, "direct ask"))
	assert.NotContains(t, rendered, directID)
}
