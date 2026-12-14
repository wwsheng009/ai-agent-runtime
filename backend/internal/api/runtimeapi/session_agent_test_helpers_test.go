package runtimeapi

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func newAPISupervisionToolTestHandler(t *testing.T, name string) (*Handler, *supervision.SQLiteSupervisionStore) {
	t.Helper()
	return newAPISupervisionBudgetTestHandler(t, name)
}

type recordingAPIDescendantProvider struct {
	states []supervision.DescendantState
}

type runtimeCommandSequenceProvider struct {
	*llm.MockProvider
	name      string
	mu        sync.Mutex
	responses []*llm.LLMResponse
}

func (p *runtimeCommandSequenceProvider) Name() string {
	if p != nil && strings.TrimSpace(p.name) != "" {
		return p.name
	}
	if p != nil && p.MockProvider != nil {
		return p.MockProvider.Name()
	}
	return ""
}

func (p *runtimeCommandSequenceProvider) Call(context.Context, *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.responses) == 0 {
		return &llm.LLMResponse{Content: "done", Model: p.Name()}, nil
	}
	response := p.responses[0]
	p.responses = p.responses[1:]
	return response, nil
}

func (p *runtimeCommandSequenceProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	response, err := p.Call(ctx, req)
	if err != nil {
		return nil, err
	}
	chunks := make(chan llm.StreamChunk, 2)
	chunks <- llm.StreamChunk{Type: llm.EventTypeText, Content: response.Content}
	chunks <- llm.StreamChunk{Type: llm.EventTypeDone, Done: true}
	close(chunks)
	return chunks, nil
}

func (p *recordingAPIDescendantProvider) ListDescendants(context.Context, supervision.Scope) ([]supervision.DescendantState, error) {
	if p == nil {
		return nil, nil
	}
	return p.states, nil
}

func (p *recordingAPIDescendantProvider) ListDescendantsWithResults(context.Context, supervision.Scope) ([]supervision.DescendantState, error) {
	return p.ListDescendants(context.Background(), supervision.Scope{})
}

func runningAPIBatch(t *testing.T, store subagentbatch.BatchStore, batchID, parentSessionID string) {
	t.Helper()
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         batchID,
		RootScopeID:     parentSessionID,
		ParentSessionID: parentSessionID,
		ParentTurnID:    "turn-api-close",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		CreatedAt:       now,
		UpdatedAt:       now,
		HeartbeatAt:     now,
		Version:         1,
	}
	task := subagentbatch.SubagentTaskRecord{
		TaskID:         "task-1",
		BatchID:        batchID,
		ChildSessionID: "child_session_1",
		Status:         subagentbatch.TaskRunning,
		OrderIndex:     0,
		UpdatedAt:      now,
		Version:        1,
	}
	created, err := store.CreateBatch(context.Background(), batch, []subagentbatch.SubagentTaskRecord{task})
	if err != nil || !created {
		t.Fatalf("create running API batch: created=%v err=%v", created, err)
	}
}

func sessionLeaseHeldByThisProcess(ctx context.Context, store chat.SessionLeaseStore, sessionID string) bool {
	if store == nil {
		return false
	}
	lease, err := store.GetLease(ctx, strings.TrimSpace(sessionID))
	if err != nil || lease == nil {
		return false
	}
	hostname, _ := os.Hostname()
	return lease.PID == os.Getpid() && strings.EqualFold(strings.TrimSpace(lease.Hostname), strings.TrimSpace(hostname))
}
