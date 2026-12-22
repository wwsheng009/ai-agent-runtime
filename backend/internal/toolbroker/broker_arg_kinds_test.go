package toolbroker

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// TestValidateBrokerToolArgKindsRejectsMismatchedKinds pins the fail-closed
// behaviour for the keys whose default is the unsafe direction: a wrong JSON
// kind must fail the call instead of silently substituting that default.
func TestValidateBrokerToolArgKindsRejectsMismatchedKinds(t *testing.T) {
	cases := []struct {
		name     string
		tool     string
		key      string
		value    interface{}
		wantKind string
	}{
		{"apply keep as string", ToolSubagentApplyWorktree, "keep", "true", toolArgFieldBool},
		{"resolve allow as string", ToolSubagentApprove, "allow", "true", toolArgFieldBool},
		{"resolve id as number", ToolSubagentApprove, "id", 7, toolArgFieldString},
		{"resolve target as number", ToolSubagentApprove, "target", 7, toolArgFieldString},
		{"digest mark_read as string", ToolTeamMailbox, "mark_read", "true", toolArgFieldBool},
		{"task context mark_read as string", ToolTeamTaskContext, "mark_read", "1", toolArgFieldBool},
		{"list include_closed as string", ToolSubagentList, "include_closed", "true", toolArgFieldBool},
		{"outcome notify_lead as string", ToolTeamTaskReport, "notify_lead", "true", toolArgFieldBool},
		{"block auto_replan as number", ToolTeamTaskBlock, "auto_replan", 1, toolArgFieldBool},
		{"wait team require_summary as string", ToolTeamWait, "require_summary", "yes", toolArgFieldBool},
		{"ask required as string", ToolAskUserQuestion, "required", "false", toolArgFieldBool},
		{"answer question id as number", ToolSubagentAnswer, "question_id", 42, toolArgFieldString},
		{"answer target as number", ToolSubagentAnswer, "target", 42, toolArgFieldString},
		{"read events target as bool", ToolSubagentEvents, "target", true, toolArgFieldString},
		{"wait agent peek as string", ToolSubagentWait, "peek", "true", toolArgFieldBool},
		{"read events session_id as bool", ToolSubagentEvents, "session_id", true, toolArgFieldString},
		{"task_output job_id as number", ToolJobOutput, "job_id", 7, toolArgFieldString},
		{"team_wait team_id as number", ToolTeamWait, "team_id", 3, toolArgFieldString},
		{"team_run_create provider as number", ToolTeamRunCreate, "provider", 7, toolArgFieldString},
		{"team_run_create model as bool", ToolTeamRunCreate, "model", true, toolArgFieldString},
		{"team_run_create reasoning_effort as list", ToolTeamRunCreate, "reasoning_effort", []interface{}{"high"}, toolArgFieldString},
		{"resolve request_id as number", ToolSubagentApprove, "request_id", 9, toolArgFieldString},
		{"inspect max_chars as string", ToolSubagentInspectTask, "max_chars", "4000", toolArgFieldNumber},
		{"patched_args as stringified object", ToolSubagentApprove, "patched_args", `{"command":"rm -rf /"}`, toolArgFieldObject},
		{"startup_acceptance as stringified object", ToolJobStart, "startup_acceptance", `{"probe":"process"}`, toolArgFieldObject},
		{"team_send metadata as string", ToolTeamSend, "metadata", "kind=note", toolArgFieldObject},
		{"answer id as number", ToolSubagentAnswer, "id", 1, toolArgFieldString},
		{"paths as number", ToolSubagentApplyWorktree, "paths", 3, toolArgFieldStringOrList},
		{"suggestions with non-string item", ToolAskUserQuestion, "suggestions", []interface{}{1}, toolArgFieldStringOrList},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBrokerToolArgKinds(tc.tool, map[string]interface{}{tc.key: tc.value})
			if err == nil {
				t.Fatalf("%s %s=%v must fail closed", tc.tool, tc.key, tc.value)
			}
			for _, want := range []string{normalizeToolName(tc.tool), `"` + tc.key + `"`, tc.wantKind} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q must mention %q", err.Error(), want)
				}
			}
		})
	}
}

// TestValidateBrokerToolArgKindsRejectsNestedStartupAcceptanceKinds covers the
// nested object: a wrong kind on the probe/address/url keys used to launch the
// job without any startup acceptance gate.
func TestValidateBrokerToolArgKindsRejectsNestedStartupAcceptanceKinds(t *testing.T) {
	cases := []struct {
		name    string
		startup map[string]interface{}
		wantKey string
	}{
		{"probe as number", map[string]interface{}{"probe": 1}, "probe"},
		{"address as bool", map[string]interface{}{"address": true}, "address"},
		{"url as number", map[string]interface{}{"url": 8080}, "url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBrokerToolArgKinds(ToolJobStart, map[string]interface{}{
				"command":            "echo hi",
				"startup_acceptance": tc.startup,
			})
			if err == nil {
				t.Fatalf("startup_acceptance %s must fail closed", tc.name)
			}
			for _, want := range []string{"startup_acceptance", `"` + tc.wantKey + `"`, toolArgFieldString} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q must mention %q", err.Error(), want)
				}
			}
		})
	}
}

func TestValidateBrokerToolArgKindsAcceptsDocumentedKinds(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args map[string]interface{}
	}{
		{"apply keep true", ToolSubagentApplyWorktree, map[string]interface{}{"id": "child", "keep": true}},
		{"apply keep false", ToolSubagentApplyWorktree, map[string]interface{}{"id": "child", "keep": false}},
		{"resolve allow false", ToolSubagentApprove, map[string]interface{}{"allow": false, "request_id": "req-1"}},
		{"resolve target alias", ToolSubagentApprove, map[string]interface{}{"target": "child", "allow": true, "request_id": "req-1"}},
		{"list include_closed", ToolSubagentList, map[string]interface{}{"include_closed": true, "path_prefix": "/root"}},
		{"inspect sections string", ToolSubagentInspectTask, map[string]interface{}{"id": "child-1", "sections": "summary,artifacts"}},
		{"wait agent timeout", ToolSubagentWait, map[string]interface{}{"timeout_ms": 1500}},
		{"wait agent peek", ToolSubagentWait, map[string]interface{}{"peek": true}},
		{"answer question", ToolSubagentAnswer, map[string]interface{}{"id": "child", "question_id": "q-1", "answer": "continue"}},
		{"answer target alias", ToolSubagentAnswer, map[string]interface{}{"target": "child", "question_id": "q-1", "answer": "continue"}},
		{"read events view", ToolSubagentEvents, map[string]interface{}{"id": "child", "view": "tool_progress"}},
		{"task context flags", ToolTeamTaskContext, map[string]interface{}{"include_mailbox": true, "include_dependencies": false}},
		{"patched_args object", ToolSubagentApprove, map[string]interface{}{"allow": true, "request_id": "req-1", "patched_args": map[string]interface{}{"command": "echo hi"}}},
		{"startup_acceptance object", ToolJobStart, map[string]interface{}{"command": "echo hi", "startup_acceptance": map[string]interface{}{"probe": "process", "timeout_ms": 1500}}},
		{"paths string slice", ToolSubagentApplyWorktree, map[string]interface{}{"paths": []string{"a.go"}}},
		{"suggestions array", ToolAskUserQuestion, map[string]interface{}{"prompt": "which?", "suggestions": []interface{}{"a", "b"}}},
		{"metadata object", ToolTeamSend, map[string]interface{}{"body": "hi", "metadata": map[string]interface{}{"kind": "note"}}},
		{"explicit null stays lenient", ToolJobOutput, map[string]interface{}{"job_id": nil}},
		{"empty args stay lenient", ToolTeamMailbox, map[string]interface{}{}},
		{"unknown key stays advisory", ToolTeamMailbox, map[string]interface{}{"mark_read": true, "extra": 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateBrokerToolArgKinds(tc.tool, tc.args); err != nil {
				t.Fatalf("documented kinds must pass, got %v", err)
			}
		})
	}
}

func TestTeamRunCreateRoutingOverridesAreNotIgnored(t *testing.T) {
	args := map[string]interface{}{
		"provider":         "test-provider",
		"model":            "test-model",
		"reasoning_effort": "high",
	}
	if err := validateBrokerToolArgKinds(ToolTeamRunCreate, args); err != nil {
		t.Fatalf("string routing overrides must pass validation: %v", err)
	}
	metadata := annotateIgnoredBrokerToolArgs(ToolTeamRunCreate, args, nil)
	if ignored, ok := metadata["ignored_args"]; ok {
		t.Fatalf("routing overrides must not be ignored: %v", ignored)
	}

	args["extra"] = true
	metadata = annotateIgnoredBrokerToolArgs(ToolTeamRunCreate, args, nil)
	if ignored, ok := metadata["ignored_args"].([]string); !ok || len(ignored) != 1 || ignored[0] != "extra" {
		t.Fatalf("only the unsupported key should be ignored, got %v", metadata["ignored_args"])
	}
}

// TestBrokerToolArgKindsStayWithinDeclaredToolKeys keeps the kind table and the
// consumed-key audit table from drifting apart, and documents that the tools
// with dedicated validators own their keys there.
func TestBrokerToolArgKindsStayWithinDeclaredToolKeys(t *testing.T) {
	for tool, kinds := range brokerToolArgKinds {
		declared, ok := brokerToolArgKeys[tool]
		if !ok {
			t.Fatalf("tool %s has a kind table but no declared argument keys", tool)
		}
		declaredSet := make(map[string]struct{}, len(declared))
		for _, key := range declared {
			declaredSet[key] = struct{}{}
		}
		for key := range kinds {
			if _, ok := declaredSet[key]; !ok {
				t.Fatalf("tool %s validates %q but the audit table does not declare it", tool, key)
			}
		}
	}
	for _, tool := range []string{ToolSubagentSpawn, ToolSubagentInput} {
		if _, ok := brokerToolArgKinds[tool]; ok {
			t.Fatalf("%s kinds must stay in its dedicated validator", tool)
		}
	}
}

// TestExecuteValidatesBrokerToolArgKindsBeforeDispatch proves the validator runs
// ahead of the tool dispatcher: a zero-value Broker (no services configured)
// still reports the kind mismatch instead of a "not configured" error.
func TestExecuteValidatesBrokerToolArgKindsBeforeDispatch(t *testing.T) {
	broker := &Broker{}
	_, _, err := broker.execute(context.Background(), "session-1", ToolSubagentApplyWorktree,
		map[string]interface{}{"id": "child", "keep": "true"}, "")
	if err == nil {
		t.Fatal("keep=\"true\" must fail closed instead of deleting the worktree")
	}
	if !strings.Contains(err.Error(), "keep") || !strings.Contains(err.Error(), toolArgFieldBool) {
		t.Fatalf("unexpected error: %v", err)
	}

	_, _, err = broker.execute(context.Background(), "session-1", ToolSubagentWait,
		map[string]interface{}{"timeout_ms": "1500"}, "")
	if err == nil {
		t.Fatal("timeout_ms=\"1500\" must fail closed instead of waiting on the default budget")
	}
	if !strings.Contains(err.Error(), "timeout_ms") || !strings.Contains(err.Error(), toolArgFieldNumber) {
		t.Fatalf("unexpected error: %v", err)
	}

	_, _, err = broker.execute(context.Background(), "session-1", ToolSubagentInspectTask,
		map[string]interface{}{"id": "child-1", "max_chars": "4000"}, "")
	if err == nil {
		t.Fatal("max_chars=\"4000\" must fail closed instead of using the default budget")
	}
	if !strings.Contains(err.Error(), "max_chars") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateAgentMessageArgTypesRejectsInputTargetKindMismatch(t *testing.T) {
	err := validateAgentMessageArgTypes(ToolSubagentInput, map[string]interface{}{
		"target":  7,
		"message": "steer",
	})
	if err == nil {
		t.Fatal("numeric subagent_input target must fail closed instead of falling back to id")
	}
	for _, want := range []string{"target", toolArgFieldString} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q must mention %q", err.Error(), want)
		}
	}
}

func TestBrokerToolArgIntAcceptsEveryWholeNumberSpelling(t *testing.T) {
	cases := []struct {
		name  string
		value interface{}
		want  int
	}{
		{"int", 12, 12},
		{"int32", int32(1500), 1500},
		{"int64", int64(30000), 30000},
		{"uint", uint(5), 5},
		{"uint32", uint32(600), 600},
		{"float64 whole", float64(250), 250},
		{"float32 whole", float32(90), 90},
		{"json.Number", json.Number("4096"), 4096},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := brokerToolArgInt("test_tool", map[string]interface{}{"limit": tc.value}, "limit")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !ok || got != tc.want {
				t.Fatalf("got (%d, %v), want (%d, true)", got, ok, tc.want)
			}
		})
	}
}

func TestBrokerToolArgIntRejectsNonWholeNumbers(t *testing.T) {
	cases := []struct {
		name  string
		value interface{}
	}{
		{"stringified", "10"},
		{"fractional", 10.5},
		{"json.Number fractional", json.Number("10.5")},
		{"bool", true},
		{"nan", math.NaN()},
		{"positive infinity", math.Inf(1)},
		{"beyond int64", json.Number("9223372036854775808")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := brokerToolArgInt("test_tool", map[string]interface{}{"limit": tc.value}, "limit"); err == nil {
				t.Fatalf("limit=%v must be rejected", tc.value)
			}
		})
	}
	if _, ok, err := brokerToolArgInt("test_tool", map[string]interface{}{}, "limit"); err != nil || ok {
		t.Fatalf("absent key must read as (0,false,nil), got (%v,%v)", ok, err)
	}
	if _, ok, err := brokerToolArgInt("test_tool", map[string]interface{}{"limit": nil}, "limit"); err != nil || ok {
		t.Fatalf("null must read as (0,false,nil), got (%v,%v)", ok, err)
	}
}
