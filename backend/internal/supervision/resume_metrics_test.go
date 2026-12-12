package supervision

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type suspensionMetricsFixture struct {
	rows []*subagentbatch.TurnSuspension
	err  error
}

func (f suspensionMetricsFixture) ListAllTurnSuspensions(context.Context) ([]*subagentbatch.TurnSuspension, error) {
	return f.rows, f.err
}

func TestResumeAdmissionMetricsCountAttentionSeparately(t *testing.T) {
	now := time.Now().UTC()
	fixture := suspensionMetricsFixture{rows: []*subagentbatch.TurnSuspension{
		{Status: subagentbatch.TurnStatusParked},
		{Status: subagentbatch.TurnStatusNeedsAttention, Attempt: 3},
		{Status: subagentbatch.TurnStatusDelivering, Attempt: 1, LeaseUntil: now.Add(-time.Second)},
		{Status: subagentbatch.TurnStatusRunning},
	}}
	metrics, err := resumeAdmissionFromSuspensions(context.Background(), fixture, now)
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ParkedCount)
	require.Equal(t, 1, metrics.NeedsAttentionCount)
	require.Equal(t, 2, metrics.InFlightCount)
	require.Equal(t, 1, metrics.Claimed)
	require.Equal(t, 1, metrics.Submitted)
	require.Equal(t, 1, metrics.ExpiredLeaseCount)
	require.Equal(t, float64(1), metrics.AverageAttempt)
	raw, err := json.Marshal(metrics)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"needs_attention_count":1`)

	sourceErr := errors.New("suspensions unavailable")
	metrics, err = resumeAdmissionFromSuspensions(context.Background(), suspensionMetricsFixture{err: sourceErr}, now)
	require.ErrorIs(t, err, sourceErr)
	require.Zero(t, metrics.NeedsAttentionCount, "a failed read must not manufacture attention rows")
}
