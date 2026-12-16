package toolbroker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

func TestAgentEventsFlowTimesOutEmptyWindow(t *testing.T) {
	flow := AgentEventsFlow{
		Subscribe: func(context.Context, string, bool) (<-chan struct{}, func()) {
			return make(chan struct{}), func() {}
		},
		List: func(context.Context, string, int64, int) ([]runtimeevents.Event, error) {
			return nil, nil
		},
		Build: BuildAgentEventsResult,
	}
	result, err := flow.Run(context.Background(), "child-1", ReadAgentEventsArgs{WaitMs: 5})
	require.NoError(t, err)
	require.True(t, result.TimedOut)
	require.Contains(t, result.NextAction, "stop_empty_event_poll")
}

func TestAgentEventsFlowPaginatesAndProbesUnread(t *testing.T) {
	events := []runtimeevents.Event{
		{Type: "one", Payload: map[string]interface{}{"seq": 1}},
		{Type: "two", Payload: map[string]interface{}{"seq": 2}},
		{Type: "three", Payload: map[string]interface{}{"seq": 3}},
	}
	unreadAfter := int64(0)
	flow := AgentEventsFlow{
		Subscribe: func(context.Context, string, bool) (<-chan struct{}, func()) {
			return make(chan struct{}), func() {}
		},
		List: func(context.Context, string, int64, int) ([]runtimeevents.Event, error) {
			return events, nil
		},
		Build: BuildAgentEventsResult,
		Unread: func(_ context.Context, _ string, after int64) int {
			unreadAfter = after
			return 7
		},
	}
	result, err := flow.Run(context.Background(), "child-1", ReadAgentEventsArgs{Limit: 2})
	require.NoError(t, err)
	require.Equal(t, 2, result.Count)
	require.Equal(t, int64(2), result.LatestSeq)
	require.True(t, result.HasMore)
	require.Equal(t, 7, result.UnreadCount)
	require.Equal(t, int64(2), unreadAfter)
}

func TestAgentEventsFlowSoftTimeoutReturnsBoundaryEvents(t *testing.T) {
	listCalls := 0
	flow := AgentEventsFlow{
		Subscribe: func(context.Context, string, bool) (<-chan struct{}, func()) {
			return make(chan struct{}), func() {}
		},
		List: func(ctx context.Context, _ string, _ int64, _ int) ([]runtimeevents.Event, error) {
			listCalls++
			if listCalls == 1 {
				return nil, nil
			}
			return []runtimeevents.Event{{Type: "late", Payload: map[string]interface{}{"seq": 9}}}, nil
		},
		Build: BuildAgentEventsResult,
	}
	result, err := flow.Run(context.Background(), "child-1", ReadAgentEventsArgs{WaitMs: 5})
	require.NoError(t, err)
	require.False(t, result.TimedOut)
	require.Equal(t, 1, result.Count)
	require.Equal(t, int64(9), result.LatestSeq)
}

func TestAgentEventsFlowReturnsPendingTaskAsNonError(t *testing.T) {
	pendingErr := errors.New("task is pending without a child session")
	for _, test := range []struct {
		name     string
		waitMs   int
		timedOut bool
	}{
		{name: "non-blocking", waitMs: 0},
		{name: "bounded wait", waitMs: 10, timedOut: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			flow := AgentEventsFlow{
				Resolve: func(context.Context, string) (string, error) {
					return "", pendingErr
				},
				PendingTarget: func(err error) (AgentEventsPendingTarget, bool) {
					if !errors.Is(err, pendingErr) {
						return AgentEventsPendingTarget{}, false
					}
					return AgentEventsPendingTarget{TaskID: "levels", TaskStatus: "pending", BatchID: "batch-1"}, true
				},
				Subscribe: func(context.Context, string, bool) (<-chan struct{}, func()) {
					return make(chan struct{}), func() {}
				},
				List: func(context.Context, string, int64, int) ([]runtimeevents.Event, error) {
					return nil, nil
				},
				Build: BuildAgentEventsResult,
			}

			result, err := flow.Run(context.Background(), "levels", ReadAgentEventsArgs{WaitMs: test.waitMs})

			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.Pending)
			require.Equal(t, "levels", result.TaskID)
			require.Equal(t, "pending", result.TaskStatus)
			require.Equal(t, "batch-1", result.BatchID)
			require.Equal(t, test.timedOut, result.TimedOut)
			require.Contains(t, result.NextAction, "not a tool failure")
		})
	}
}

func TestAgentEventsFlowWaitsForPendingTaskBinding(t *testing.T) {
	resolveCalls := 0
	pendingErr := errors.New("task is pending without a child session")
	flow := AgentEventsFlow{
		Resolve: func(context.Context, string) (string, error) {
			resolveCalls++
			if resolveCalls == 1 {
				return "", pendingErr
			}
			return "child-1", nil
		},
		PendingTarget: func(err error) (AgentEventsPendingTarget, bool) {
			if !errors.Is(err, pendingErr) {
				return AgentEventsPendingTarget{}, false
			}
			return AgentEventsPendingTarget{TaskID: "levels", TaskStatus: "pending", BatchID: "batch-1"}, true
		},
		Subscribe: func(context.Context, string, bool) (<-chan struct{}, func()) {
			return make(chan struct{}), func() {}
		},
		List: func(_ context.Context, sessionID string, _ int64, _ int) ([]runtimeevents.Event, error) {
			require.Equal(t, "child-1", sessionID)
			return []runtimeevents.Event{{Type: "tool.progress", Payload: map[string]interface{}{"seq": 1}}}, nil
		},
		Build: BuildAgentEventsResult,
	}

	result, err := flow.Run(context.Background(), "levels", ReadAgentEventsArgs{WaitMs: 1000})

	require.NoError(t, err)
	require.GreaterOrEqual(t, resolveCalls, 2)
	require.False(t, result.Pending)
	require.Equal(t, "child-1", result.SessionID)
	require.Equal(t, 1, result.Count)
}

func TestWaitForAgentEventsTick(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.True(t, waitForAgentEventsTick(ctx, make(chan struct{})))

	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	start := time.Now()
	require.False(t, waitForAgentEventsTick(context.Background(), wake))
	require.Less(t, time.Since(start), 500*time.Millisecond)
}
