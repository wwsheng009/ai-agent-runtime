package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// P0-4 改动 1/2 的 runtime-server（HTTP）宿主验收。两个宿主都把结果读取
// 委托给 supervision.ResultSource + supervision.BuildReadResultPayload；这里
// 钉住 HTTP 侧 wiring：
//   - reader 只把 scope 交给 provider（模型不能指定 root scope）；
//   - 没有结果通道/没有记录时返回 no_result_recorded 而不是工具失败。
//
// 真实 batch store → provider 的读取链路由 internal/runtimeserver 的
// supervision_results_test.go 覆盖（api/skills 不能 import runtimeserver：
// runtimeserver 反向依赖本包，测试会形成 import cycle）。

// fakeResultDescendantProvider implements both supervision.DescendantProvider
// and supervision.ResultSource, mirroring the decorated provider the runtime
// wires in main.go.
type fakeResultDescendantProvider struct {
	states           []supervision.DescendantState
	record           supervision.AgentResultRecord
	found            bool
	loadErr          error
	plainCalls       int
	withResultsCalls int
	loadScopes       []supervision.Scope
	loadTargets      []string
}

func (p *fakeResultDescendantProvider) ListDescendants(_ context.Context, _ supervision.Scope) ([]supervision.DescendantState, error) {
	p.plainCalls++
	return p.states, nil
}

func (p *fakeResultDescendantProvider) ListDescendantsWithResults(_ context.Context, _ supervision.Scope) ([]supervision.DescendantState, error) {
	p.withResultsCalls++
	return p.states, nil
}

func (p *fakeResultDescendantProvider) ListDescendantResults(_ context.Context, _ supervision.Scope) (map[string]supervision.DescendantResult, error) {
	return nil, nil
}

func (p *fakeResultDescendantProvider) LoadAgentResult(_ context.Context, scope supervision.Scope, sessionID, taskID string) (supervision.AgentResultRecord, bool, error) {
	p.loadScopes = append(p.loadScopes, scope)
	p.loadTargets = append(p.loadTargets, sessionID+"|"+taskID)
	return p.record, p.found, p.loadErr
}

func TestHandlerSupervisionToolController_ReadAgentResult(t *testing.T) {
	handler, _ := newAPISupervisionToolTestHandler(t, "api-supervision-read-result")
	provider := &fakeResultDescendantProvider{
		found: true,
		record: supervision.AgentResultRecord{
			Source:    supervision.ResultSourceTaskResult,
			TaskID:    "task-1",
			SessionID: "worker-1",
			Status:    "succeeded",
			Success:   true,
			Summary:   "patched and verified",
			Findings:  []string{"finding one", "finding two"},
			Changes: []supervision.AgentResultChange{
				{Path: "backend/x.go", Summary: "fix", Status: "applied", ArtifactRefs: []string{"artifact://patch"}},
			},
			Artifacts: []string{"artifact://api"},
			Usage:     supervision.AgentResultUsage{TotalTokens: 99},
		},
	}
	handler.SetSupervisionDescendantProvider(provider)

	controller := newHandlerAgentResultReader(handler)
	require.NotNil(t, controller)

	payload, err := controller.ReadAgentResult(context.Background(), "api-parent", toolbroker.ReadAgentResultArgs{SessionID: "worker-1", TaskID: "task-1"})
	require.NoError(t, err)
	require.Equal(t, supervision.ResultSourceTaskResult, payload.Source)
	require.Equal(t, "succeeded", payload.Status)
	require.Equal(t, "patched and verified", payload.Summary)
	require.Equal(t, []string{"finding one", "finding two"}, payload.Findings)
	require.Len(t, payload.Changes, 1)
	require.Equal(t, "applied", payload.Changes[0].Status)
	require.Contains(t, payload.Artifacts, "artifact://api")
	require.NotNil(t, payload.Usage)
	require.Equal(t, 99, payload.Usage.TotalTokens)

	require.Len(t, provider.loadScopes, 1)
	require.Equal(t, supervision.Scope{RootSessionID: "api-parent"}, provider.loadScopes[0],
		"scope comes from the host; the model cannot name it")
	require.Equal(t, []string{"worker-1|task-1"}, provider.loadTargets)

	// Missing record: the actionable contract, not a tool failure.
	provider.found = false
	missing, err := controller.ReadAgentResult(context.Background(), "api-parent", toolbroker.ReadAgentResultArgs{SessionID: "worker-missing"})
	require.NoError(t, err)
	require.Equal(t, supervision.ResultSourceNone, missing.Source)
	require.Equal(t, "no_result_recorded", missing.ErrorCode)
	require.Contains(t, missing.NextAction, "subagent_events",
		"引导必须点名注册表规范名（read_agent_events 只是别名）")
}

// TestHandlerSupervisionToolController_ReadAgentResultWithoutResultProvider:
// a host whose provider is not result-aware still returns the actionable
// no_result_recorded contract and never calls into a nil source.
func TestHandlerSupervisionToolController_ReadAgentResultWithoutResultProvider(t *testing.T) {
	handler, _ := newAPISupervisionToolTestHandler(t, "api-supervision-read-result-plain")
	handler.SetSupervisionDescendantProvider(&recordingAPIDescendantProvider{})
	controller := newHandlerAgentResultReader(handler)
	require.NotNil(t, controller)

	payload, err := controller.ReadAgentResult(context.Background(), "api-parent", toolbroker.ReadAgentResultArgs{SessionID: "worker-1"})
	require.NoError(t, err)
	require.Equal(t, supervision.ResultSourceNone, payload.Source)
	require.Equal(t, "no_result_recorded", payload.ErrorCode)
	require.Contains(t, payload.NextAction, "subagent_wait",
		"引导必须点名注册表规范名（wait_agent 只是别名）")
}

func TestHandlerSupervisionToolController_ReadAgentResultRejectsBatchID(t *testing.T) {
	handler, _ := newAPISupervisionToolTestHandler(t, "api-supervision-read-result-batch-id")
	handler.SetSubagentBatchStore(newAPISupervisionBatchStore(t))
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch-inspect-api",
		RootScopeID:     "api-parent",
		ParentSessionID: "api-parent",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		HeartbeatAt:     now,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	created, err := handler.peekSubagentBatchStore().CreateBatch(context.Background(), batch, []subagentbatch.SubagentTaskRecord{{
		TaskID:         "task-1",
		BatchID:        batch.BatchID,
		ChildSessionID: "child-1",
		Status:         subagentbatch.TaskRunning,
		OrderIndex:     1,
		UpdatedAt:      now,
		Version:        1,
	}})
	require.NoError(t, err)
	require.True(t, created)

	controller := newHandlerAgentResultReader(handler)
	for _, args := range []toolbroker.ReadAgentResultArgs{
		{SessionID: batch.BatchID},
		{TaskID: batch.BatchID},
	} {
		_, err := controller.ReadAgentResult(context.Background(), "api-parent", args)
		require.ErrorIs(t, err, toolbroker.ErrAgentBatchIDNotSession)
	}
}
