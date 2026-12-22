package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

type recordingChildSessionExecutor struct {
	requests []SubagentChildSessionRequest
	result   *Result
}

func (e *recordingChildSessionExecutor) RunChildSession(_ context.Context, req SubagentChildSessionRequest) (*Result, error) {
	e.requests = append(e.requests, req)
	if e.result != nil {
		return e.result, nil
	}
	return &Result{Success: true, Output: "executor completed"}, nil
}

func TestSubagentSchedulerDispatchesPreparedChildToSessionExecutor(t *testing.T) {
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "parent-provider",
		DefaultModel:    "parent-model",
	})
	parent := NewAgentWithLLM(&Config{
		Name:     "parent",
		Provider: "parent-provider",
		Model:    "parent-model",
		MaxSteps: 3,
	}, nil, llmRuntime)
	executor := &recordingChildSessionExecutor{}
	scheduler := NewSubagentScheduler(parent, SubagentSchedulerConfig{
		MaxConcurrent:        1,
		MaxDepth:             2,
		ChildSessionExecutor: executor,
	})

	results, err := scheduler.RunChildren(context.Background(), SubagentRunOptions{
		TraceID:              "trace_executor_test",
		ParentSessionID:      "parent-session",
		ParentTurnID:         "turn-parent",
		ParentEpisodeID:      "episode-parent",
		ParentToolCallID:     "call-parent",
		Depth:                1,
		BatchID:              "batch_executor_test",
		ParentPromptCacheKey: "parent-cache-key",
	}, []SubagentTask{{
		ID:           "worker-1",
		Role:         "worker",
		Goal:         "run through host actor",
		BudgetTokens: 2048,
	}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success, "result = %+v", results[0])
	require.Equal(t, "executor completed", results[0].Summary)
	require.Len(t, executor.requests, 1)

	req := executor.requests[0]
	require.NotNil(t, req.Agent)
	require.NotNil(t, req.LoopConfig)
	require.Equal(t, "worker-1", req.Task.ID)
	require.Equal(t, "run through host actor", req.Prompt)
	require.Equal(t, "parent-session", req.ParentSessionID)
	require.Equal(t, "turn-parent", req.RunOptions.ParentTurnID)
	require.Equal(t, "episode-parent", req.RunOptions.ParentEpisodeID)
	require.Equal(t, "call-parent", req.RunOptions.ParentToolCallID)
	require.Equal(t, "batch_executor_test", req.RunOptions.BatchID)
	require.Equal(t, req.ChildSessionID, results[0].SessionID)
	require.Equal(t, "trace_executor_test", req.SessionRunOptions.TraceID)
	require.Equal(t, "parent-session", req.SessionRunOptions.ParentSessionID)
	require.Equal(t, "worker-1", req.SessionRunOptions.SubagentID)
	require.Equal(t, 1, req.SessionRunOptions.Depth)
	require.Equal(t, 2048, req.SessionRunOptions.BudgetTokens)
	require.Equal(t, 1, req.SessionRunOptions.TaskAttempt)
	require.Equal(t, "parent-cache-key", req.SessionRunOptions.ParentPromptCacheKey)
}

type funcChildSessionExecutor struct {
	requests []SubagentChildSessionRequest
	run      func(attempt int, req SubagentChildSessionRequest) (*Result, error)
}

func (e *funcChildSessionExecutor) RunChildSession(_ context.Context, req SubagentChildSessionRequest) (*Result, error) {
	e.requests = append(e.requests, req)
	return e.run(len(e.requests), req)
}

func newExecutorOwnershipTestScheduler(executor SubagentChildSessionExecutor, maxAttempts int) *SubagentScheduler {
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "parent-provider",
		DefaultModel:    "parent-model",
	})
	parent := NewAgentWithLLM(&Config{
		Name:     "parent",
		Provider: "parent-provider",
		Model:    "parent-model",
		MaxSteps: 3,
	}, nil, llmRuntime)
	return NewSubagentScheduler(parent, SubagentSchedulerConfig{
		MaxConcurrent:        1,
		MaxDepth:             2,
		MaxAttemptsPerTask:   maxAttempts,
		ChildSessionExecutor: executor,
	})
}

func TestSubagentSchedulerClosesUnclaimedChildAgentAfterExecutorFailure(t *testing.T) {
	executor := &funcChildSessionExecutor{
		run: func(_ int, req SubagentChildSessionRequest) (*Result, error) {
			req.Agent.artifacts = &artifact.Store{}
			return nil, errors.New("materialize subagent child session: disk full")
		},
	}
	scheduler := newExecutorOwnershipTestScheduler(executor, 1)

	results, err := scheduler.RunChildren(context.Background(), SubagentRunOptions{
		TraceID:         "trace_executor_ownership",
		ParentSessionID: "parent-session",
		Depth:           1,
		BatchID:         "batch_executor_ownership",
	}, []SubagentTask{{
		ID:   "worker-1",
		Role: "worker",
		Goal: "fail before actor takeover",
	}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.False(t, results[0].Success)
	require.Len(t, executor.requests, 1)
	require.Nil(t, executor.requests[0].Agent.artifacts,
		"scheduler must close the prepared agent when the executor fails before claiming ownership")
}

func TestSubagentSchedulerKeepsAgentOpenAcrossRetryUntilHostClaims(t *testing.T) {
	executor := &funcChildSessionExecutor{}
	executor.run = func(attempt int, req SubagentChildSessionRequest) (*Result, error) {
		if attempt == 1 {
			req.Agent.artifacts = &artifact.Store{}
			return nil, errors.New("upstream 429 rate limit exceeded")
		}
		require.NotNil(t, req.Agent.artifacts,
			"scheduler must keep an unclaimed agent open for the next attempt")
		req.ClaimAgent()
		return &Result{Success: true, Output: "retry completed"}, nil
	}
	scheduler := newExecutorOwnershipTestScheduler(executor, 2)

	results, err := scheduler.RunChildren(context.Background(), SubagentRunOptions{
		TraceID:         "trace_executor_retry_ownership",
		ParentSessionID: "parent-session",
		Depth:           1,
		BatchID:         "batch_executor_retry_ownership",
	}, []SubagentTask{{
		ID:       "worker-1",
		Role:     "worker",
		Goal:     "retry transient upstream failure",
		ReadOnly: true,
	}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success)
	require.Len(t, executor.requests, 2)
	require.NotNil(t, executor.requests[1].Agent.artifacts)
	t.Cleanup(func() {
		_ = executor.requests[1].Agent.Close()
	})
}

func TestSubagentSchedulerDoesNotCloseAgentClaimedByHost(t *testing.T) {
	executor := &funcChildSessionExecutor{
		run: func(_ int, req SubagentChildSessionRequest) (*Result, error) {
			req.ClaimAgent()
			req.Agent.artifacts = &artifact.Store{}
			return &Result{Success: true, Output: "executor completed"}, nil
		},
	}
	scheduler := newExecutorOwnershipTestScheduler(executor, 1)

	results, err := scheduler.RunChildren(context.Background(), SubagentRunOptions{
		TraceID:         "trace_executor_claim",
		ParentSessionID: "parent-session",
		Depth:           1,
		BatchID:         "batch_executor_claim",
	}, []SubagentTask{{
		ID:   "worker-1",
		Role: "worker",
		Goal: "run through host actor",
	}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success)
	require.Len(t, executor.requests, 1)
	require.NotNil(t, executor.requests[0].Agent.artifacts,
		"scheduler must leave an agent claimed by the host SessionActor open")
	t.Cleanup(func() {
		_ = executor.requests[0].Agent.Close()
	})
}
