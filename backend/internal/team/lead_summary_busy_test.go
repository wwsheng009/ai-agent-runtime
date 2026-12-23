package team

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type busyLeadSessionClient struct {
	busyErr                  error
	independent              *SessionResult
	independentErr           error
	independentCalled        bool
	independentLeadSessionID string
	primaryMeta              *RunMeta
	independentMeta          *RunMeta
}

func (c *busyLeadSessionClient) SubmitPrompt(_ context.Context, _, _ string, meta *RunMeta) (*SessionResult, error) {
	c.primaryMeta = meta
	return nil, c.busyErr
}

func (c *busyLeadSessionClient) SubmitIndependentSummaryPrompt(_ context.Context, leadSessionID, _ string, meta *RunMeta) (*SessionResult, error) {
	c.independentCalled = true
	c.independentLeadSessionID = leadSessionID
	c.independentMeta = meta
	return c.independent, c.independentErr
}

func newLeadSummaryBusyFixture(t *testing.T) (*SQLiteStore, string) {
	t.Helper()
	store, err := NewSQLiteStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "lead-summary-busy.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	teamID, err := store.CreateRun(ctx, RunRecord{LeadSessionID: "lead-session"})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{TeamID: teamID, Title: "Completed task", Goal: "ship the feature", Status: TaskStatusDone})
	require.NoError(t, err)
	return store, teamID
}

func TestLeadPlannerFinalSummaryUsesIndependentSessionWhenLeadBusy(t *testing.T) {
	store, teamID := newLeadSummaryBusyFixture(t)
	client := &busyLeadSessionClient{
		busyErr:     errors.New("session is busy (running)"),
		independent: &SessionResult{Success: true, Output: "summary from independent session"},
	}
	planner := &LeadPlanner{Sessions: client, Store: store}

	result, err := planner.FinalSummaryDetailed(context.Background(), teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, FinalSummarySourceLead, result.SummarySource)
	assert.False(t, result.UsedFallback)
	assert.Equal(t, "summary from independent session", result.Summary)
	assert.True(t, client.independentCalled)
	assert.Equal(t, "lead-session", client.independentLeadSessionID)
	for _, meta := range []*RunMeta{client.primaryMeta, client.independentMeta} {
		require.NotNil(t, meta)
		assert.Nil(t, meta.Team, "summary must not reactivate a terminal Team")
		assert.Equal(t, "default", meta.PermissionMode)
		assert.Equal(t, "none", meta.CompletionRequirement)
	}
}

func TestLeadPlannerFinalSummaryFallsBackWhenIndependentSessionFails(t *testing.T) {
	store, teamID := newLeadSummaryBusyFixture(t)
	client := &busyLeadSessionClient{
		busyErr:        errors.New("session is busy (running)"),
		independentErr: errors.New("independent summary unavailable"),
		independent: &SessionResult{
			TraceID: "summary-attempt", ErrorType: "prompt_preflight",
			ErrorMetadata: map[string]interface{}{"reason": "budget"},
		},
	}
	planner := &LeadPlanner{Sessions: client, Store: store}

	result, err := planner.FinalSummaryDetailed(context.Background(), teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.UsedFallback)
	assert.Equal(t, FinalSummaryFallbackLeadSessionError, result.FallbackReason)
	assert.True(t, client.independentCalled)
	assert.ErrorIs(t, result.SessionError, client.independentErr)
	assert.Equal(t, "summary-attempt", result.TraceID)
	assert.Equal(t, "prompt_preflight", result.ErrorType)
	assert.Equal(t, "budget", result.ErrorMetadata["reason"])
}

func TestLeadPlannerFinalSummaryNilResultIsNotACompletedSummary(t *testing.T) {
	store, teamID := newLeadSummaryBusyFixture(t)
	client := &busyLeadSessionClient{}
	planner := &LeadPlanner{Sessions: client, Store: store}
	result, err := planner.FinalSummaryDetailed(context.Background(), teamID)
	require.NoError(t, err)
	require.True(t, result.UsedFallback)
	require.Equal(t, FinalSummaryFallbackLeadOutputEmpty, result.FallbackReason)
	require.False(t, client.independentCalled)
}
