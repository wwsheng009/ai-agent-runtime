package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func mutationAgent(t *testing.T) (*Agent, *ReActLoop, string) {
	t.Helper()
	root := t.TempDir()
	a := NewAgent(&Config{Name: "mutation", Options: map[string]any{"tool_base_path": root}},
		tools.NewAgentAdapter(tools.NewDefaultManager(nil)))
	t.Cleanup(func() { a.Close() })
	return a, NewReActLoop(a, llm.NewLLMRuntime(nil), &LoopReActConfig{EnableToolCalls: true}), filepath.Join(root, "sample.txt")
}

func mutationCall(t *testing.T, l *ReActLoop, name string, args map[string]any, whitelist []string) toolExecutionResult {
	t.Helper()
	results, err := l.act(context.Background(), "trace", "session", 1, 0, nil, []types.ToolCall{{ID: "call", Name: name, Args: args}}, whitelist)
	require.NoError(t, err)
	require.Len(t, results, 1)
	return results[0]
}

func requireMutationText(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, want, string(data))
}

func TestModelMutationWriteAndEdit(t *testing.T) {
	a, l, path := mutationAgent(t)
	a.SetToolExecutionPolicy(NewToolExecutionPolicy([]string{"write", "append_write", "edit", "multiedit"}, false))
	write := func(mode, content string, extra map[string]any) toolExecutionResult {
		args := map[string]any{"file_path": "sample.txt", "content": content}
		if mode != "" {
			args["mode"] = mode
		}
		for key, val := range extra {
			args[key] = val
		}
		return mutationCall(t, l, "write", args, nil)
	}
	require.Empty(t, write("create", "文", nil).Error)
	require.NotEmpty(t, write("create", "never", nil).Error)
	requireMutationText(t, path, "文")
	appendArgs := map[string]any{"expected_offset": float64(3), "ensure_trailing_newline": true, "create_if_missing": false}
	require.Empty(t, write("append", "章", appendArgs).Error)
	retry := write("append", "章", appendArgs)
	require.Empty(t, retry.Error)
	require.Equal(t, true, retry.Envelope.Metadata["tool_metadata"].(map[string]any)["idempotent_replay"])
	require.NotEmpty(t, write("append", "错", appendArgs).Error)
	requireMutationText(t, path, "文章\n")
	require.Empty(t, write("overwrite", "A", nil).Error)
	require.Empty(t, write("", "A A", nil).Error)
	edit := map[string]any{"file_path": path, "old_string": "A", "new_string": "B"}
	require.Contains(t, mutationCall(t, l, "edit", edit, nil).Error, "ambiguous")
	requireMutationText(t, path, "A A")
	batch := map[string]any{"file_path": path, "edits": []any{
		map[string]any{"old_string": "A", "new_string": "B"},
		map[string]any{"old_string": "Z", "new_string": "C"},
		map[string]any{"old_string": "B", "new_string": "D"},
	}}
	result := mutationCall(t, l, "edit", batch, nil)
	require.Empty(t, result.Error)
	meta := result.Envelope.Metadata["tool_metadata"].(map[string]any)
	require.Equal(t, true, meta["partial_failure"])
	require.Contains(t, meta, "failed_items")
	requireMutationText(t, path, "D A")
	a.SetToolExecutionPolicy(NewToolExecutionPolicy([]string{"multiedit", "append_write"}, false))
	require.Empty(t, mutationCall(t, l, "multiedit", batch, nil).Error)
	require.Empty(t, mutationCall(t, l, "append_write", map[string]any{"file_path": path, "content": "!"}, nil).Error)
	requireMutationText(t, path, "D D!")
}

func TestModelMutationRestrictions(t *testing.T) {
	a, l, path := mutationAgent(t)
	require.NoError(t, os.WriteFile(path, []byte("A"), 0600))
	for _, tc := range []struct {
		name, other string
		args        map[string]any
	}{
		{"write", "append_write", map[string]any{"file_path": path, "content": "B", "mode": "append"}},
		{"edit", "multiedit", map[string]any{"file_path": path, "edits": []any{map[string]any{"old_string": "A", "new_string": "B"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			both := []string{tc.name, tc.other}
			a.SetToolExecutionPolicy(NewToolExecutionPolicy(both, false))
			require.NotEmpty(t, mutationCall(t, l, tc.name, tc.args, both[:1]).Error)
			require.NotEmpty(t, mutationCall(t, l, tc.name, tc.args, both[1:]).Error)
			for _, engine := range []*PermissionEngine{nil, {Mode: policy.ModeBypassPermissions}} {
				a.SetPermissionEngine(engine)
				for _, p := range []*ToolExecutionPolicy{NewToolExecutionPolicy(both[:1], false), NewToolExecutionPolicy(both[1:], false), NewToolExecutionPolicy(nil, true), {DeniedTools: map[string]bool{tc.other: true}}} {
					a.SetToolExecutionPolicy(p)
					require.NotEmpty(t, mutationCall(t, l, tc.name, tc.args, nil).Error)
					msg, err := a.ExecuteApprovedToolCall(context.Background(), "session", types.ToolCall{ID: "approved", Name: tc.name, Args: tc.args}, nil)
					require.NoError(t, err)
					require.Contains(t, msg.Metadata, "tool_error")
					requireMutationText(t, path, "A")
				}
			}
		})
	}
}

func TestModelMutationInvalidCombinations(t *testing.T) {
	_, l, path := mutationAgent(t)
	require.NoError(t, os.WriteFile(path, []byte("A"), 0600))
	for _, args := range []map[string]any{
		{"mode": "unknown"}, {"mode": false}, {"mode": nil}, {"expected_offset": 1},
		{"mode": "append", "expected_sha256": "absent"}, {"mode": "append", "truncate_first": true},
		{"mode": "create", "expected_sha256": "bad"}, {"mode": "append", "expected_offset": 1.5},
		{"mode": "append", "_parse_error": "truncated"}, {"mode": "append", "create_if_missing": "false"},
		{"ensure_trailing_newline": true}, {"mode": "overwrite", "truncate_first": true},
	} {
		args["file_path"], args["content"] = path, "B"
		require.NotEmpty(t, mutationCall(t, l, "write", args, nil).Error, "%v", args)
		requireMutationText(t, path, "A")
	}
	op := map[string]any{"old_string": "A", "new_string": "B"}
	for _, args := range []map[string]any{
		{"old_string": "A", "new_string": "B", "edits": []any{op}},
		{"old": "A", "new": "B", "edits": []any{op}},
		{"replace_all": false, "edits": []any{op}},
		{"edits": []any{op, map[string]any{"old_string": "B"}}},
		{"edits": []any{map[string]any{"old_string": "A", "new_string": "B", "replacement_count": 1}}},
		{"edits": []any{}}, {"edits": nil}, {"edits": []any{op}, "_parse_error": "truncated"},
	} {
		args["file_path"] = path
		require.NotEmpty(t, mutationCall(t, l, "edit", args, nil).Error, "%v", args)
		requireMutationText(t, path, "A")
	}
}

type mutationApproval func(policy.ApprovalRequest) policy.ApprovalResponse

func (f mutationApproval) RequestApproval(_ context.Context, req policy.ApprovalRequest) (policy.ApprovalResponse, error) {
	return f(req), nil
}

func TestModelMutationPermissionAndPatchedArgs(t *testing.T) {
	a, l, path := mutationAgent(t)
	require.NoError(t, os.WriteFile(path, []byte("A"), 0600))
	allowed := []string{"write", "append_write"}
	p := policy.NewToolExecutionPolicy(allowed, false)
	p.Sandbox = executor.NewSandbox(&executor.SandboxConfig{Enabled: true, AllowedPaths: []string{filepath.Dir(path)}})
	outside := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.WriteFile(outside, []byte("outside"), 0600))
	args := map[string]any{"file_path": "sample.txt", "content": "B", "mode": "append"}
	call := types.ToolCall{ID: "approved", Name: "write", Args: args}
	ask := 0
	var patch json.RawMessage
	engine := &PermissionEngine{Policy: p, Rules: []policy.Rule{
		{Tools: []string{"write"}, Decision: policy.DecisionAllow},
		{Tools: []string{"append_write"}, Decision: policy.DecisionAsk},
	}, AskHandler: mutationApproval(func(req policy.ApprovalRequest) policy.ApprovalResponse {
		ask++
		require.Equal(t, "write", req.ToolName)
		return policy.ApprovalResponse{Allowed: true, PatchedArgs: patch}
	})}
	a.SetPermissionEngine(engine)
	require.Empty(t, mutationCall(t, l, "write", args, nil).Error)
	require.Equal(t, 1, ask)
	requireMutationText(t, path, "AB")
	engine.Rules[0].Decision = policy.DecisionAsk
	patch, _ = json.Marshal(map[string]any{"file_path": outside, "mode": "append", "content": "!"})
	require.NotEmpty(t, mutationCall(t, l, "write", args, nil).Error)
	require.Equal(t, 2, ask)
	requireMutationText(t, outside, "outside")
	patch, _ = json.Marshal(args)
	engine.Rules[1].Decision = policy.DecisionDeny
	overwrite := map[string]any{"file_path": path, "content": "bad"}
	require.NotEmpty(t, mutationCall(t, l, "write", overwrite, nil).Error)
	require.Equal(t, 3, ask)
	replay := func(ctx context.Context, denied bool) {
		t.Helper()
		msg, err := a.ExecuteApprovedToolCall(ctx, "session", call, nil)
		require.NoError(t, err)
		require.Equal(t, denied, msg.Metadata["tool_error"] != nil, "%v", msg.Metadata)
	}
	replay(context.Background(), true)
	engine.Rules[1].Decision = policy.DecisionAllow
	replay(WithToolWhitelist(context.Background(), allowed[:1]), true)
	replay(WithToolWhitelist(context.Background(), allowed[1:]), true)
	requireMutationText(t, path, "AB")
	replay(context.Background(), false)
	requireMutationText(t, path, "ABB")
	require.Equal(t, 3, ask)
	engine.Callback = func(_ context.Context, req policy.EvalRequest) (policy.Decision, string, error) {
		if req.ToolName == "write" {
			return policy.Decision{Type: policy.DecisionAllow, PatchedArgs: patch}, "", nil
		}
		return policy.Decision{}, "", nil
	}
	require.NotEmpty(t, mutationCall(t, l, "write", overwrite, allowed[:1]).Error)
	requireMutationText(t, path, "ABB")
}
