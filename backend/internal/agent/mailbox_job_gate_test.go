package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestMailboxRequiredJobNeedsVisibleOutputBeforeFinalizing(t *testing.T) {
	ctx := WithTurnID(t.Context(), "turn-1")
	dir := t.TempDir()
	db := filepath.Join(dir, "jobs.db")
	store, err := background.NewSQLiteStore(&background.StoreConfig{Path: db})
	require.NoError(t, err)
	now, exit := time.Now().UTC(), 7
	job := background.Job{
		ID: "job_test", SessionID: "parent", Command: "private command", Kind: "shell",
		Status: background.StatusCompleted, CreatedAt: now, FinishedAt: &now, ExitCode: &exit,
		LogPath: filepath.Join(dir, "job_test.log"), Metadata: map[string]any{
			background.JobMetadataParentTurnID: "turn-1", background.JobMetadataFinalizationPolicy: "required",
		},
	}
	const logText = "private stdout"
	require.NoError(t, os.WriteFile(job.LogPath, []byte(logText), 0600))
	require.NoError(t, store.SaveJob(ctx, job))
	require.NoError(t, store.Close())
	manager := background.NewManager(background.Config{StorePath: db, LogDir: dir})
	defer manager.Close()
	box := agentmailbox.NewMemoryStore()
	parent := agentcoord.NewParentCoordinator(box)
	agentmailboxadapter.BindRequiredTasks(parent, nil, func() *background.Manager { return manager })
	require.NoError(t, agentmailboxadapter.DeliverBackgroundJobReport(ctx, box, manager, job))
	provider := &SequenceLLMProvider{name: "test-provider", responses: []*llm.LLMResponse{
		{ToolCalls: []types.ToolCall{{ID: "first", Name: "job_output", Args: map[string]any{"job_id": job.ID, "limit": 8}}}},
		{Content: "premature answer"},
		{ToolCalls: []types.ToolCall{{ID: "read", Name: "job_output", Args: map[string]any{"job_id": job.ID, "offset": 8}}}},
		{Content: "verified exit 7"},
	}}
	runtime := llm.NewLLMRuntime(nil)
	require.NoError(t, runtime.RegisterProvider(provider.name, provider))
	agent := &Agent{
		config: &Config{Name: "test", Model: provider.name}, parentCoordinator: parent,
		skillRouter: &skill.Router{}, skillExec: &skill.Executor{}, mcpManager: &MockMCPManager{},
		toolBroker: &toolbroker.Broker{Background: manager},
	}
	loop := NewReActLoop(agent, runtime, &LoopReActConfig{
		MaxSteps: 5, EnableToolCalls: true, PassiveMailbox: true,
		CommitDurableTranscript: func(context.Context, []types.Message) error { return nil },
	})
	result, err := loop.RunWithSession(ctx, "run", newTestHistorySession(job.SessionID))
	require.NoError(t, err)
	require.True(t, result.Success, "%+v", result)
	require.Equal(t, "verified exit 7", result.Output)
	require.Len(t, provider.requests, 4)
	for index, request := range provider.requests {
		for _, message := range request.Messages {
			if message.Role != "tool" {
				require.NotContains(t, message.Content, "private")
			}
		}
		if index > 0 {
			previous := provider.requests[index-1].Messages
			require.Equal(t, previous, request.Messages[:len(previous)])
		}
	}
	first := provider.requests[1].Messages
	require.Contains(t, first[len(first)-1].Content, logText[:8])
	require.NotContains(t, first[len(first)-1].Content, logText[8:])
	partial := provider.requests[2].Messages
	require.Contains(t, partial[len(partial)-1].Content, "job_output job_id=job_test offset=8")
	last := provider.requests[3].Messages
	require.Contains(t, last[len(last)-1].Content, logText[8:])
	require.Contains(t, last[len(last)-1].Content, `"exit_code": 7`)
	cursor, err := parent.Cursor(ctx, job.SessionID)
	require.NoError(t, err)
	require.Equal(t, int64(1), cursor)

	provider.requests = nil
	provider.responses = []*llm.LLMResponse{{Content: "unchecked"}, {Content: "still unchecked"}}
	provider.callCount = 0
	result, err = loop.RunWithSession(ctx, "resume after checkpoint", newTestHistorySession(job.SessionID))
	require.ErrorContains(t, err, "required background job output was not consumed")
	require.False(t, result.Success)
	require.Len(t, provider.requests, 2)
	recovery := provider.requests[1].Messages
	require.Equal(t, "developer", recovery[len(recovery)-1].Role)
	require.Contains(t, recovery[len(recovery)-1].Content, "job_output job_id=job_test offset=0")

	// A committed notification is not a receipt. If tools were disabled
	// on resume, neither accept an unchecked answer nor ask for a retry.
	agent.config.Options = map[string]any{llm.MetadataKeyDisableTools: true}
	provider.requests = nil
	provider.responses = []*llm.LLMResponse{{Content: "unchecked"}}
	provider.callCount = 0
	result, err = loop.RunWithSession(ctx, "resume without tools", newTestHistorySession(job.SessionID))
	require.ErrorContains(t, err, "job_output unavailable")
	require.False(t, result.Success)
	require.Len(t, provider.requests, 1)
}
