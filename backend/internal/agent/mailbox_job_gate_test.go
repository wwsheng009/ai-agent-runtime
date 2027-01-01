package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func requiredJobFixture(t *testing.T) (context.Context, background.Job, *background.Manager, *agentcoord.ParentCoordinator) {
	t.Helper()
	return requiredJobWithOutput(t, "private stdout")
}

func requiredJobWithOutput(t *testing.T, output string) (context.Context, background.Job, *background.Manager, *agentcoord.ParentCoordinator) {
	t.Helper()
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
	require.NoError(t, os.WriteFile(job.LogPath, []byte(output), 0600))
	require.NoError(t, store.SaveJob(ctx, job))
	require.NoError(t, store.Close())
	manager := background.NewManager(background.Config{StorePath: db, LogDir: dir})
	t.Cleanup(func() { manager.Close() })
	box := agentmailbox.NewMemoryStore()
	parent := agentcoord.NewParentCoordinator(box)
	agentmailboxadapter.BindRequiredTasks(parent, nil, func() *background.Manager { return manager })
	require.NoError(t, agentmailboxadapter.DeliverBackgroundJobReport(ctx, box, manager, job))
	return ctx, job, manager, parent
}

func TestMailboxRequiredJobNeedsVisibleOutputBeforeFinalizing(t *testing.T) {
	ctx, job, manager, parent := requiredJobFixture(t)
	const logText = "private stdout"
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
	require.ErrorContains(t, err, "job_id=job_test offset=0")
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

func TestMailboxJobOutputAcrossCompactions(t *testing.T) {
	for _, delivered := range []bool{true, false} {
		name := "compacted_before_send"
		if delivered {
			name = "delivered_then_compacted"
		}
		t.Run(name, func(t *testing.T) {
			ctx, job, manager, parent := requiredJobFixture(t)
			read := &llm.LLMResponse{ToolCalls: []types.ToolCall{{ID: "read", Name: "job_output", Args: map[string]any{"job_id": job.ID}}}}
			list := func(id string) *llm.LLMResponse {
				return &llm.LLMResponse{ToolCalls: []types.ToolCall{{ID: id, Name: "job_list", Args: map[string]any{}}}}
			}
			first, second := read, list("list1")
			if !delivered {
				first, second = second, first
			}
			const p, m = "test-provider", "test-model"
			provider := &SequenceLLMProvider{
				name: p, defaultModel: m,
				modelCapabilities: map[string]agentconfig.ModelCapabilitySpec{m: {
					AutoCompactMode: agentconfig.CompactModeDeterministic, CompactSessionStrategy: agentconfig.CompactSessionNew,
					AutoCompactRoundMode: "request", AutoCompactRoundLimit: 2,
				}},
				responses: []*llm.LLMResponse{first, second, list("list2"), list("list3"), {Content: "done"}, {Content: "unchecked"}},
			}
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m})
			require.NoError(t, rt.RegisterProvider(p, provider))
			a := NewAgentWithLLM(&Config{Name: "test", Provider: p, Model: m}, &MockMCPManager{}, rt)
			a.parentCoordinator = parent
			a.toolBroker = &toolbroker.Broker{Background: manager}
			defer a.Close()
			var checkpoints []CompactionCheckpoint
			cfg := &LoopReActConfig{
				MaxSteps: 6, EnableToolCalls: true, PassiveMailbox: true,
				CommitDurableTranscript: func(context.Context, []types.Message) error { return nil },
				CommitCompaction: func(_ context.Context, cp CompactionCheckpoint) error {
					checkpoints = append(checkpoints, cp)
					return nil
				},
			}
			session := &testContextHistorySession{testHistorySession: newTestHistorySession(job.SessionID)}
			result, err := NewReActLoop(a, rt, cfg).RunWithSession(ctx, "run", session)
			require.Len(t, checkpoints, 2)
			var sawRead bool
			for i, req := range provider.requests {
				for _, msg := range req.Messages {
					if msg.Role == "tool" && msg.ToolCallID == "read" {
						require.Equal(t, 1, i)
						require.Contains(t, msg.Content, "private stdout")
						sawRead = true
					}
				}
			}
			require.Equal(t, delivered, sawRead)
			if !delivered {
				require.ErrorContains(t, err, "required background job output was not consumed")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "done", result.Output)
			require.Len(t, provider.requests, 5)

			// Restore only the committed checkpoint, not a live loop or the original transcript.
			cp := checkpoints[1]
			raw, err := json.Marshal(cp.Progress)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "private")
			var saved map[string]any
			require.NoError(t, json.Unmarshal(raw, &saved))
			resumed := &testContextHistorySession{testHistorySession: newTestHistorySession(job.SessionID)}
			resumed.ReplaceHistory(cp.History)
			resumed.SetContext(historyguard.RequestProgressKey, saved)
			result, err = NewReActLoop(a, rt, cfg).ContinueWithSession(ctx, resumed)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Len(t, provider.requests, 6)
		})
	}
}

func TestMailboxJobFailedSendAndTurnIsolation(t *testing.T) {
	ctx, job, manager, parent := requiredJobFixture(t)
	const p, m = "test-provider", "test-model"
	provider := &RetrySequenceLLMProvider{name: p,
		errs: []error{nil, errors.New("HTTP 400: invalid request")},
		response: &llm.LLMResponse{ToolCalls: []types.ToolCall{{
			ID: "read", Name: "job_output", Args: map[string]any{"job_id": job.ID},
		}}},
	}
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m, MaxRetries: 0})
	require.NoError(t, rt.RegisterProvider(p, provider))
	a := NewAgentWithLLM(&Config{Name: "test", Provider: p, Model: m}, &MockMCPManager{}, rt)
	a.parentCoordinator = parent
	a.toolBroker = &toolbroker.Broker{Background: manager}
	defer a.Close()
	loop := NewReActLoop(a, rt, &LoopReActConfig{
		MaxSteps: 4, EnableToolCalls: true, PassiveMailbox: true,
		CommitDurableTranscript: func(context.Context, []types.Message) error { return nil },
	})
	session := &testContextHistorySession{testHistorySession: newTestHistorySession(job.SessionID)}
	progress := func() historyguard.JobOutputProgress {
		raw, _ := session.GetContext(historyguard.RequestProgressKey)
		return historyguard.DecodeRequestProgress(job.SessionID, raw).JobOutputs
	}
	_, err := loop.RunWithSession(ctx, "run", session)
	require.ErrorContains(t, err, "invalid request")
	require.ErrorIs(t, err, agentcoord.ErrRequiredJobOutputUnread)
	require.ErrorContains(t, err, "job_id=job_test offset=0")
	require.Len(t, provider.requests, 2)
	require.Contains(t, joinedMessageContents(provider.requests[1].Messages), "private stdout")
	require.Empty(t, progress().Jobs)

	// The same page can be confirmed on retry, but resending the old
	// transcript as a prefix of another turn must not rebind its receipt.
	provider.response = &llm.LLMResponse{Content: "checked"}
	_, err = loop.ContinueWithSession(ctx, session)
	require.NoError(t, err)
	require.Equal(t, "turn-1", progress().TurnID)
	require.Equal(t, job.ExitCode, progress().Jobs[job.ID].ExitCode)
	_, err = loop.RunWithSession(WithTurnID(t.Context(), "turn-2"), "next", session)
	require.NoError(t, err)
	require.Contains(t, joinedMessageContents(provider.requests[3].Messages), "private stdout")
	require.Empty(t, progress().Jobs)
}

func TestMailboxJobRecoveryPreflightDoesNotClipPage(t *testing.T) {
	rt := llm.NewLLMRuntime(nil)
	provider := &SequenceLLMProvider{name: "test"}
	require.NoError(t, rt.RegisterProvider("test", provider))
	a := NewAgentWithLLM(&Config{
		Name: "test", Provider: "test", Model: "m", DefaultMaxTokens: 256,
		Options: map[string]any{"context_max_prompt_tokens": 3000},
	}, nil, rt)
	defer a.Close()
	loop := NewReActLoop(a, rt, &LoopReActConfig{})
	call := types.NewAssistantMessage("")
	call.ToolCalls = []types.ToolCall{{ID: "read", Name: "job_output"}}
	page := types.NewToolMessage("read", strings.Repeat("job output line\n", 4096))
	messages := []types.Message{*types.NewUserMessage("read"), *call, *page}
	types.EnsureHistoryMessageIdentities(messages)
	reduced, _, err := loop.enforcePromptPreflight("trace", "parent", 2, messages, 0)
	require.NoError(t, err)
	require.NotEqual(t, page.Content, reduced[len(reduced)-1].Content)

	// Leave semantic recovery a chance to fit the full batch; never send a
	// clipped receipt in place of the only requested recovery attempt.
	loop.pendingJobTailID = types.MessageID(messages[1])
	reduced, _, err = loop.enforcePromptPreflight("trace", "parent", 2, messages, 0)
	var preflight *PromptPreflightError
	require.ErrorAs(t, err, &preflight)
	require.Equal(t, "pending_job_recovery_over_budget", preflight.Code)
	require.False(t, preflight.ActiveTurnCompacted)
	require.Empty(t, reduced)

	// Build normally pins only the latest user turn under pressure. A new
	// input must not let it silently drop the whole recovery exchange.
	messages = append(messages, *types.NewUserMessage("and check the exit code"))
	_, _, _, err = loop.think(t.Context(), "trace", "parent", 2, "read", messages, messages, nil, nil, 0, 0)
	require.ErrorAs(t, err, &preflight)
	require.Empty(t, provider.requests)
	require.Equal(t, types.MessageID(messages[1]), loop.pendingJobTailID)

	// A partial source must not be accepted even when it fits the budget.
	_, _, _, err = loop.think(t.Context(), "trace", "parent", 2, "read", messages[3:], messages, nil, nil, 0, 0)
	require.ErrorContains(t, err, "pending job recovery")
	require.Empty(t, provider.requests)
	require.Equal(t, types.MessageID(messages[1]), loop.pendingJobTailID)
}

func TestMailboxJobRecoveryProjection(t *testing.T) {
	call := types.NewAssistantMessage("")
	call.ToolCalls = []types.ToolCall{{ID: "list", Name: "job_list"}, {ID: "read", Name: "job_output"}}
	prompt := []types.Message{*newJobInstruction("read the rest"), *call,
		*types.NewToolMessage("list", "listed"), *types.NewToolMessage("read", "full page")}
	types.EnsureHistoryMessageIdentities(prompt)
	require.Error(t, validateJobRecoveryTail(types.MessageID(prompt[0]), prompt[:1], prompt[1:]))

	id := types.MessageID(prompt[1])
	sent := append(cloneMessageHistory(prompt[1:]), *types.NewUserMessage("more context"))
	require.NoError(t, validateJobRecoveryTail(id, prompt, sent))
	sent[2].Content = "clipped"
	require.Error(t, validateJobRecoveryTail(id, prompt, sent))

	// Dropping both a sibling call and its result leaves a pairable but
	// incomplete exchange. The assistant ID alone cannot prove delivery.
	sent = cloneMessageHistory(prompt[1:])
	sent[0].ToolCalls = sent[0].ToolCalls[1:]
	sent = append(sent[:1], sent[2:]...)
	_, err := historyguard.IndexToolExchanges(sent)
	require.NoError(t, err)
	require.Error(t, validateJobRecoveryTail(id, prompt, sent))
}

type rejectRecoveryPageOnce struct{ *SequenceLLMProvider }

func (p *rejectRecoveryPageOnce) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	if len(p.requests) == 3 {
		p.requests = append(p.requests, cloneLLMRequest(req))
		return nil, errors.New("HTTP 400: context_length_exceeded")
	}
	return p.SequenceLLMProvider.Call(ctx, req)
}

func TestMailboxJobRecoveryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name             string
		rounds, maxSteps int
	}{
		{"compact_before_reminder", 2, 4},
		{"compact_before_read_result", 3, 4},
		{"context_rejected", 10, 4},
		{"preflight_before_reminder", 10, 4},
		{"page_over_budget", 10, 4},
		{"no_compact", 10, 4},
		{"last_step_read", 10, 3},
		{"last_step_first_page", 10, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const p, m = "test-provider", "test-model"
			config := &Config{Name: "test", Provider: p, Model: m}
			premature, output := "premature", "private stdout"
			preflight := tc.name == "preflight_before_reminder"
			oversize := tc.name == "page_over_budget"
			if preflight || oversize {
				config.DefaultMaxTokens = 256
				config.Options = map[string]any{"context_max_prompt_tokens": 4000}
				if preflight {
					premature = strings.Repeat("premature answer\n", 4096)
				} else {
					output = strings.Repeat("job output line\n", 1536)
				}
			}
			ctx, job, manager, parent := requiredJobWithOutput(t, output)
			read := func(id string, offset, limit int) types.ToolCall {
				return types.ToolCall{ID: id, Name: "job_output", Args: map[string]any{
					"job_id": job.ID, "offset": offset, "limit": limit,
				}}
			}
			provider := &SequenceLLMProvider{
				name: p, defaultModel: m,
				modelCapabilities: map[string]agentconfig.ModelCapabilitySpec{m: {
					AutoCompactMode: agentconfig.CompactModeDeterministic, CompactSessionStrategy: agentconfig.CompactSessionNew,
					AutoCompactRoundMode: "request", AutoCompactRoundLimit: tc.rounds,
				}},
				responses: []*llm.LLMResponse{
					{ToolCalls: []types.ToolCall{read("first", 0, 4)}}, {Content: premature},
					{ToolCalls: []types.ToolCall{{ID: "list", Name: "job_list"}, read("recovery", 4, len(output))}},
					{Content: "verified"},
				},
			}
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m})
			var model llm.Provider = provider
			attempts := tc.maxSteps
			rejected := tc.name == "context_rejected"
			if rejected {
				model = &rejectRecoveryPageOnce{provider}
				attempts++
			}
			require.NoError(t, rt.RegisterProvider(p, model))
			a := NewAgentWithLLM(config, &MockMCPManager{}, rt)
			a.parentCoordinator = parent
			a.toolBroker = &toolbroker.Broker{Background: manager}
			defer a.Close()
			loop := NewReActLoop(a, rt, &LoopReActConfig{
				MaxSteps: tc.maxSteps, EnableToolCalls: true, PassiveMailbox: true,
				CommitDurableTranscript: func(context.Context, []types.Message) error { return nil },
				CommitCompaction: func(_ context.Context, cp CompactionCheckpoint) error {
					beforeRetry := cp.Progress.JobOutputs.Jobs[job.ID]
					require.EqualValues(t, 4, beforeRetry.Offset)
					require.Nil(t, beforeRetry.ExitCode)
					return nil
				},
			})
			result, err := loop.RunWithSession(ctx, "run", newTestHistorySession(job.SessionID))
			receipt := loop.requestProgress.JobOutputs.Jobs[job.ID]
			if oversize {
				var budgetErr *PromptPreflightError
				require.ErrorAs(t, err, &budgetErr)
				require.Equal(t, "pending_job_recovery_over_budget", budgetErr.Code)
				require.ErrorIs(t, err, agentcoord.ErrRequiredJobOutputUnread)
				require.ErrorContains(t, err, "job_id=job_test offset=4")
				require.False(t, result.Success)
				require.Len(t, provider.requests, 3)
				require.NotEmpty(t, loop.pendingJobTailID)
				require.EqualValues(t, 4, receipt.Offset)
				require.Nil(t, receipt.ExitCode)
				return
			}
			require.Len(t, provider.requests, attempts, "run error: %v", err)
			if tc.maxSteps < 4 {
				require.False(t, result.Success)
				require.True(t, result.LimitReached)
				require.Equal(t, "step_limit", result.LimitReason)
				want := "job_id=job_test offset=0"
				if tc.maxSteps == 3 {
					want = "job_id=job_test offset=4"
					require.EqualValues(t, 4, receipt.Offset)
				} else {
					require.Zero(t, receipt.Offset)
				}
				require.Nil(t, receipt.ExitCode)
				require.Contains(t, result.Error, want)
				require.ErrorContains(t, err, want)
				return
			}
			require.Equal(t, tc.rounds < 4 || rejected || preflight, loop.requestProgress.WindowID > 0)
			require.Empty(t, loop.pendingJobTailID)
			var reminders int
			for _, msg := range provider.requests[2].Messages {
				if types.InstructionSourceOf(msg) == types.InstructionSourceBackgroundJob && msg.Metadata["mailbox_seq"] == nil {
					require.Contains(t, msg.Content, "job_output job_id=job_test offset=4")
					reminders++
				}
			}
			require.Equal(t, 1, reminders)
			sent := provider.requests[attempts-1].Messages
			if rejected {
				failed := provider.requests[3].Messages
				require.GreaterOrEqual(t, len(sent), 3)
				for i, row := range failed[len(failed)-3:] {
					require.NotEmpty(t, types.MessageID(row))
					require.Equal(t, types.MessageID(row), types.MessageID(sent[len(sent)-3+i]))
				}
			}
			refs, pairErr := historyguard.IndexToolExchanges(sent)
			require.NoError(t, pairErr)
			var calls []string
			for i, ref := range refs {
				if sent[i].ToolCallID == "recovery" {
					require.Contains(t, sent[i].Content, "ate stdout")
					for _, call := range sent[ref.Message].ToolCalls {
						calls = append(calls, call.ID)
					}
				}
			}
			require.Equal(t, []string{"list", "recovery"}, calls)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.EqualValues(t, 14, receipt.Offset)
			require.Equal(t, job.ExitCode, receipt.ExitCode)
		})
	}
}

func TestMailboxJobPagedRecoveryAcrossCompactions(t *testing.T) {
	for _, tc := range []struct {
		name             string
		second, maxSteps int
		wantErr          string
	}{
		{"progress", 4, 8, ""},
		{"gap", 8, 8, "no read progress; job_id=job_test offset=4"},
		{"repeat", 0, 8, "no read progress; job_id=job_test offset=4"},
		{"no steps left", 4, 5, "step limit reached; job_id=job_test offset=8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, job, manager, parent := requiredJobFixture(t)
			read := func(id string, offset, limit int) *llm.LLMResponse {
				return &llm.LLMResponse{ToolCalls: []types.ToolCall{{ID: id, Name: "job_output", Args: map[string]any{
					"job_id": job.ID, "offset": offset, "limit": limit,
				}}}}
			}
			const p, m = "test-provider", "test-model"
			provider := &SequenceLLMProvider{
				name: p, defaultModel: m,
				modelCapabilities: map[string]agentconfig.ModelCapabilitySpec{m: {
					AutoCompactMode: agentconfig.CompactModeDeterministic, CompactSessionStrategy: agentconfig.CompactSessionNew,
					AutoCompactRoundMode: "request", AutoCompactRoundLimit: 3,
				}},
				responses: []*llm.LLMResponse{
					read("first", 0, 4), {Content: "early"}, {ToolCalls: []types.ToolCall{{ID: "list1", Name: "job_list"}}},
					read("second", tc.second, 4), {Content: "still early"}, {ToolCalls: []types.ToolCall{{ID: "list2", Name: "job_list"}}},
					read("third", 8, 100), {Content: "verified"},
				},
			}
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m})
			require.NoError(t, rt.RegisterProvider(p, provider))
			a := NewAgentWithLLM(&Config{Name: "test", Provider: p, Model: m}, &MockMCPManager{}, rt)
			a.parentCoordinator = parent
			a.toolBroker = &toolbroker.Broker{Background: manager}
			defer a.Close()
			cfg := &LoopReActConfig{MaxSteps: tc.maxSteps, EnableToolCalls: true, PassiveMailbox: true,
				CommitDurableTranscript: func(context.Context, []types.Message) error { return nil }}
			loop := NewReActLoop(a, rt, cfg)
			result, err := loop.RunWithSession(ctx, "run", newTestHistorySession(job.SessionID))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.False(t, result.Success)
				require.Len(t, provider.requests, 5)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "verified", result.Output)
			require.Equal(t, 2, loop.requestProgress.WindowID)
			require.Len(t, provider.requests, 8)
			require.Contains(t, joinedMessageContents(provider.requests[2].Messages), "job_id=job_test offset=4")
			require.Contains(t, joinedMessageContents(provider.requests[5].Messages), "job_id=job_test offset=8")
			require.Equal(t, job.ExitCode, loop.requestProgress.JobOutputs.Jobs[job.ID].ExitCode)
		})
	}
}
