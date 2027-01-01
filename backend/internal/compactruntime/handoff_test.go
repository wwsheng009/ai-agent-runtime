package compactruntime

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore/mutatecore"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func customHandoffFixture(t *testing.T) (*Runtime, *handoffCallProvider, Request) {
	t.Helper()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	provider := &handoffCallProvider{compactRemoteProvider: &compactRemoteProvider{compactTestProvider: &compactTestProvider{
		name: "p", responseContent: "# Notes\n\nNext step", responseReasoning: "private",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {
			AutoCompactMode: ModeCustom, AutoCompactTokenLimit: 200, MaxContextTokens: 64000,
			SupportsRemoteCompact: new(true), AutoCompactPrompt: "Record progress", AutoCompactResumePrompt: "Read {{file}}",
		}},
	}}}
	require.NoError(t, runtime.RegisterProvider("p", provider))
	return New(runtime, nil), provider, Request{
		Provider: "p", Model: "m", SessionID: "old", Session: llm.SessionContext{ThreadID: "old", Epoch: 3},
		History: append(compactTestHistory(), *types.NewUserMessage("pending input")), PendingInput: true,
		HasObservedTokens: true, ObservedTokens: 201,
		HandoffWrite: func(ctx context.Context, session string, call types.ToolCall, history []types.Message) (map[string]any, error) {
			require.Equal(t, "write", call.Name)
			require.Equal(t, mutatecore.RevisionAbsent, call.Args["expected_sha256"])
			require.Equal(t, provider.responseContent, call.Args["content"])
			provider.writes++
			return map[string]any{"new_sha256": mutatecore.Revision(true, provider.responseContent)}, nil
		},
	}
}

func TestCustomHandoffSameThread(t *testing.T) {
	runtime, provider, req := customHandoffFixture(t)
	req.PromptCacheKey = "old-base"
	req.Session.RootID = req.Session.ThreadID
	spec := provider.capabilities["m"]
	spec.CompactSessionStrategy = agentconfig.CompactSessionCodex
	provider.capabilities["m"] = spec
	require.NoError(t, spec.ValidateAutoCompact())
	result, status, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, ModeCustom, status.Mode)
	require.Equal(t, agentconfig.CompactSessionCodex, status.CompactSessionStrategy)
	require.NotNil(t, result)
	require.Equal(t, 1, provider.writes)
	require.Equal(t, "pending input", result.ReplacementHistory[len(result.ReplacementHistory)-1].Content)
	restored := llm.HandoffSession(req.Session.AtEpoch(req.Session.Epoch+1), req.SessionID, result.ReplacementHistory)
	require.Equal(t, req.Session.ThreadID, restored.ThreadID)
	require.Equal(t, req.Session.RootID, restored.RootID)
	require.Equal(t, req.Session.Epoch+1, restored.Epoch)
	require.Equal(t, req.PromptCacheKey, llm.SessionPromptCacheKey(restored, req.SessionID))
	spec.CompactSessionStrategy = agentconfig.CompactSessionNew
	provider.capabilities["m"] = spec
	prior, _, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, prior)
	req.Session.Epoch++
	req.History = append(prior.ReplacementHistory, *types.NewAssistantMessage("progress"))
	active := llm.HandoffSession(req.Session, req.SessionID, req.History)
	require.NotEqual(t, req.Session.ThreadID, active.ThreadID)
	require.Zero(t, active.Epoch)
	require.Equal(t, active.ThreadID, active.CompactCacheKey)
	spec.CompactSessionStrategy = agentconfig.CompactSessionCodex
	provider.capabilities["m"] = spec
	req.Mode = ModeCustom
	next, _, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, next)
	req.Session.Epoch++
	continued := llm.HandoffSession(req.Session, req.SessionID, next.ReplacementHistory)
	require.Equal(t, active.ThreadID, provider.lastRequest.Session.ThreadID)
	require.Equal(t, active.ThreadID, provider.lastRequest.Metadata["session_id"])
	require.Equal(t, active.CompactCacheKey, provider.lastRequest.Metadata["prompt_cache_key"])
	require.Equal(t, active.CompactCacheKey, llm.SessionPromptCacheKey(continued, req.SessionID))
	require.Equal(t, active.ThreadID, continued.ThreadID)
	require.Equal(t, active.Epoch+1, continued.Epoch)
}

func TestCustomHandoffPlaceholderOnlyInFirstPrompt(t *testing.T) {
	runtime, provider, req := customHandoffFixture(t)
	spec := provider.capabilities["m"]
	spec.AutoCompactPrompt = "For {{file}} repeat {{file}}"
	spec.AutoCompactResumePrompt = "  Open the latest handoff.\n"
	provider.capabilities["m"] = spec
	result, _, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, result)
	resume := result.ReplacementHistory[1]
	name := resume.Metadata.GetString("handoff_file", "")
	require.Equal(t, spec.AutoCompactResumePrompt, resume.Content)
	messages := provider.lastRequest.Messages
	require.Equal(t, "For "+name+" repeat "+name, messages[len(messages)-1].Content)
	require.Regexp(t, handoffFilename, name)
	require.Equal(t, 1, provider.writes)
}

var handoffFilename = regexp.MustCompile(`HANDOFF-[0-9a-f-]{36}\.md`)

type handoffCallProvider struct {
	*compactRemoteProvider
	reply  *llm.LLMResponse
	writes int
}

func (provider *handoffCallProvider) Call(ctx context.Context, request *llm.LLMRequest) (*llm.LLMResponse, error) {
	provider.lastRequest = cloneLLMRequest(request)
	provider.callCount++
	if provider.reply != nil || provider.responseErr != nil {
		return provider.reply, provider.responseErr
	}
	if len(request.Tools) != 1 || request.Tools[0].Name != "write" {
		return nil, fmt.Errorf("expected only the write tool")
	}
	filename := handoffFilename.FindString(request.Tools[0].Description)
	call := types.ToolCall{ID: "doc", Name: "write", Args: map[string]any{"file_path": filename, "content": provider.responseContent}}
	return &llm.LLMResponse{FinishReason: "tool_calls", ToolCalls: []types.ToolCall{call}}, nil
}

func TestCustomHandoffWriteTool(t *testing.T) {
	for _, scenario := range []string{"ok", "missing", "denied", "no_call", "multiple", "wrong_tool", "empty", "truncated", "no_receipt", "budget"} {
		t.Run(scenario, func(t *testing.T) {
			runtime, base, req := customHandoffFixture(t)
			original := cloneMessages(req.History)
			spec := base.capabilities["m"]
			spec.AutoCompactPrompt, spec.AutoCompactResumePrompt = "  写入 notes/next.md\n", "  读取 notes/next.md\n"
			base.capabilities["m"] = spec
			call := types.ToolCall{ID: "doc", Name: "write", Args: map[string]any{"file_path": "notes/next.md", "content": "milestone"}}
			reply := &llm.LLMResponse{FinishReason: "tool_calls", ToolCalls: []types.ToolCall{call}}
			base.reply = reply
			refresh := &compactMemoryRefreshRecorder{}
			runtime.contextManager = &contextmgr.Manager{MemoryRefresh: refresh}
			writes := 0
			req.HandoffWrite = func(ctx context.Context, session string, received types.ToolCall, history []types.Message) (map[string]any, error) {
				writes++
				require.Equal(t, req.SessionID, session)
				require.Equal(t, call, received)
				require.NotContains(t, fmt.Sprint(history), "pending input")
				if scenario == "denied" {
					return nil, fmt.Errorf("permission denied")
				}
				if scenario == "no_receipt" {
					return nil, nil
				}
				return map[string]any{"new_sha256": mutatecore.Revision(true, "milestone")}, nil
			}
			switch scenario {
			case "missing":
				req.HandoffWrite = nil
			case "no_call":
				reply.ToolCalls, reply.Content = nil, "I saved it."
			case "multiple":
				reply.ToolCalls = append(reply.ToolCalls, call)
			case "wrong_tool":
				reply.ToolCalls[0].Name = "shell"
			case "empty":
				call.Args["content"] = "  "
			case "truncated":
				reply.FinishReason = "length"
			case "budget":
				req.ReplacementTokenLimit = 1
			}
			result, status, err := runtime.MaybeCompact(t.Context(), req)
			require.Zero(t, base.remoteCallCount)
			require.Zero(t, base.streamCount)
			require.Equal(t, original, req.History)
			if scenario != "ok" {
				require.Nil(t, result)
				require.NotEmpty(t, status.Reason)
				if scenario != "budget" {
					require.Error(t, err)
				}
				if scenario == "denied" || scenario == "no_receipt" {
					require.Equal(t, 1, writes)
				} else {
					require.Zero(t, writes)
				}
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, writes)
			messages := base.lastRequest.Messages
			require.Equal(t, spec.AutoCompactPrompt, messages[len(messages)-1].Content)
			require.Len(t, result.ReplacementHistory, 3)
			resume := result.ReplacementHistory[1]
			require.Equal(t, spec.AutoCompactResumePrompt, resume.Content)
			require.NotContains(t, resume.Metadata, "handoff_file")
			require.Equal(t, "pending input", result.ReplacementHistory[2].Content)
			require.NotEqual(t, req.SessionID, llm.HandoffSession(req.Session, req.SessionID, result.ReplacementHistory).ThreadID)
			result.PublishCommitted()
			require.Nil(t, result.RefreshIntent)
			require.Zero(t, refresh.calls)
		})
	}
}

func TestCustomHandoffFailurePreservesSource(t *testing.T) {
	for _, reason := range []string{"empty", "call_error", "text_only", "wrong_name", "budget", "missing", "denied", "invalid"} {
		t.Run(reason, func(t *testing.T) {
			runtime, provider, req := customHandoffFixture(t)
			original := cloneMessages(req.History)
			switch reason {
			case "empty":
				provider.responseContent = ""
			case "call_error":
				provider.responseErr = fmt.Errorf("offline")
			case "text_only":
				provider.reply = &llm.LLMResponse{Content: "# Notes"}
			case "wrong_name":
				provider.reply = &llm.LLMResponse{ToolCalls: []types.ToolCall{{ID: "doc", Name: "write", Args: map[string]any{"file_path": "tmp/wrong.md", "content": provider.responseContent}}}}
			case "budget":
				req.ReplacementTokenLimit = 1
			case "missing":
				req.HandoffWrite = nil
			case "denied":
				req.HandoffWrite = func(context.Context, string, types.ToolCall, []types.Message) (map[string]any, error) {
					return nil, fmt.Errorf("read only")
				}
			case "invalid":
				req.Model, req.Mode, req.Force = "unknown", ModeCustom, true
			}
			result, status, err := runtime.MaybeCompact(t.Context(), req)
			require.Nil(t, result)
			require.NotEmpty(t, status.Reason)
			if reason != "budget" {
				require.Error(t, err)
			}
			require.Zero(t, provider.remoteCallCount)
			require.Equal(t, original, req.History)
			require.Zero(t, provider.writes)
			if reason == "missing" || reason == "budget" {
				require.Zero(t, provider.callCount)
			}
		})
	}
}

func TestCustomHandoffThresholdAndPendingInput(t *testing.T) {
	runtime, provider, req := customHandoffFixture(t)
	req.ObservedTokens = 100
	result, status, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "below_limit", status.Reason)
	require.Zero(t, provider.callCount)
	req.ObservedTokens = 201
	result, status, err = runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, ModeCustom, status.Mode)
	require.Zero(t, provider.remoteCallCount)
	require.Equal(t, 1, provider.callCount)
	require.Equal(t, 1, provider.writes)
	require.Equal(t, "Record progress", provider.lastRequest.Messages[len(provider.lastRequest.Messages)-1].Content)
	require.NotContains(t, fmt.Sprint(provider.lastRequest.Messages), "pending input")
	require.NotContains(t, provider.lastRequest.Metadata, "compact_mode")
	require.Len(t, provider.lastRequest.Tools, 1)
	replacement := result.ReplacementHistory
	require.Len(t, replacement, 3)
	require.Equal(t, "system", replacement[0].Role)
	require.Equal(t, "pending input", replacement[2].Content)
	name := replacement[1].Metadata.GetString("handoff_file", "")
	require.Equal(t, "Read "+name, replacement[1].Content)
	require.Equal(t, []string{"Read " + name, "pending input"}, result.PublishCommitted())
	require.Regexp(t, handoffFilename, name)
	require.Contains(t, provider.lastRequest.Tools[0].Description, name)
	require.True(t, types.IsCompactionMessage(replacement[1]))
	require.Equal(t, req.Session, llm.HandoffSession(req.Session, "fork", replacement))
	req.History = append(replacement, *types.NewAssistantMessage("new progress"))
	req.Session.Epoch++
	second, _, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.NotEqual(t, second.ReplacementHistory[1].Content, replacement[1].Content)
	require.Equal(t, []string{second.ReplacementHistory[1].Content}, second.PublishCommitted())
	require.Equal(t, replacement[1].Metadata[llm.HandoffThreadKey], provider.lastRequest.Session.ThreadID)
}

func TestCompactEchoUsesPendingIdentities(t *testing.T) {
	for _, strategy := range []string{agentconfig.CompactSessionCodex, agentconfig.CompactSessionNew} {
		t.Run(strategy, func(t *testing.T) {
			runtime, provider, req := customHandoffFixture(t)
			spec := provider.capabilities["m"]
			spec.CompactSessionStrategy = strategy
			spec.AutoCompactPrompt = "record {{file}}"
			spec.AutoCompactResumePrompt = "任意指令\n保留换行"
			provider.capabilities["m"] = spec
			user := func(id, text string) types.Message {
				m := types.NewUserMessage(text)
				m.Metadata[types.MetadataKeyMessageID] = id
				return *m
			}
			reminder := user("reminder", "not a submission")
			reminder.Metadata["system_reminder"] = true
			req.History = append(req.History, user("past", "继续"), user("a", "继续"),
				reminder, user("known", "already handled"), user("b", "继续"))
			req.Inputs = historyguard.InputConsumption{"past": true, "a": false, "known": true, "b": false}
			result, _, err := runtime.MaybeCompact(t.Context(), req)
			require.NoError(t, err)
			require.NotNil(t, result)
			want := []string{spec.AutoCompactResumePrompt, "继续", "继续"}
			echo := result.PublishCommitted()
			require.Equal(t, want, echo)
			echo[0] = "changed by receiver"
			require.Equal(t, want, result.PublishCommitted())
		})
	}
}
