package chat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionActorMutationApprovalRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		whitelist []string
		want      string
	}{
		{"both", []string{"write", "append_write"}, "AB"},
		{"narrow", []string{"write"}, "A"},
		{"empty", []string{}, "A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			root := t.TempDir()
			path := filepath.Join(root, "file.txt")
			require.NoError(t, os.WriteFile(path, []byte("A"), 0600))
			store, session := NewInMemoryStorage(), NewSession("user")
			args := map[string]any{"file_path": "file.txt", "content": "B", "mode": "append"}
			raw, err := json.Marshal(args)
			require.NoError(t, err)
			session.AddMessage(*types.NewUserMessage("append"))
			assistant := types.NewAssistantMessage("")
			assistant.ToolCalls = []types.ToolCall{{ID: "one", Name: "write", Args: args}}
			session.AddMessage(*assistant)
			require.NoError(t, store.Save(ctx, session))
			pauseCtx := toolmutation.BindLocal(agent.WithToolWhitelist(ctx, tc.whitelist), "write")
			pending, err := newPendingToolInvocation(pauseCtx, "one", "write", raw)
			require.NoError(t, err)
			wire, err := json.Marshal(pending)
			require.NoError(t, err)
			var recovered PendingToolInvocation
			require.NoError(t, json.Unmarshal(wire, &recovered))
			require.Equal(t, tc.whitelist, recovered.ToolWhitelist)
			require.True(t, recovered.LocalMutation)
			states := NewInMemoryRuntimeStore(16)
			require.NoError(t, states.SaveState(ctx, &RuntimeState{
				SessionID: session.ID, Status: SessionWaitingApproval, CurrentTurnID: "turn",
				PendingTool:     &recovered,
				PendingApproval: &ApprovalRequest{ID: "approve", SessionID: session.ID, ToolCallID: "one", ToolName: "write", ArgsJSON: raw},
			}))
			runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "resume", MaxRetries: 0})
			provider := &runMetaSequenceProvider{name: "resume", responses: []*llm.LLMResponse{{Model: "resume", Content: "done"}}}
			require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
			a := agent.NewAgentWithLLM(&agent.Config{Name: "resume", Model: provider.Name(), MaxSteps: 2,
				Options: map[string]any{"tool_base_path": root}}, tools.NewAgentAdapter(tools.NewDefaultManager(nil)), runtime)
			defer a.Close()
			actor, err := NewSessionActor(session.ID, SessionActorConfig{Agent: a, LLMRuntime: runtime, SessionStore: store, StateStore: states, EventStore: states})
			require.NoError(t, err)
			defer actor.Stop()
			require.NoError(t, actor.ApproveTool(ctx, "approve", true))
			require.Eventually(t, func() bool {
				state := actor.State()
				return state.Status == SessionIdle && state.PendingTool == nil && state.PendingApproval == nil
			}, 5*time.Second, 10*time.Millisecond)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, tc.want, string(data))
		})
	}
}
