package agent

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func subagentDecodeArgs(agents ...map[string]interface{}) map[string]interface{} {
	items := make([]interface{}, 0, len(agents))
	for _, agent := range agents {
		items = append(items, agent)
	}
	return map[string]interface{}{"agents": items}
}

func decodeSubagentTasksError(t *testing.T, args map[string]interface{}) string {
	t.Helper()
	tasks, err := decodeSubagentTasks(args)
	if err == nil {
		t.Fatalf("expected decode to fail, got %d tasks: %+v", len(tasks), tasks)
	}
	return err.Error()
}

func TestDecodeSubagentTasksRejectsInvalidTopLevelOptions(t *testing.T) {
	agent := map[string]interface{}{"id": "writer", "goal": "apply the patch"}

	cases := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{
			name: "misspelled execution mode",
			args: map[string]interface{}{"agents": []interface{}{agent}, "execution_mode": "backgroud"},
			want: `execution_mode "backgroud" is not supported`,
		},
		{
			name: "numeric execution mode",
			args: map[string]interface{}{"agents": []interface{}{agent}, "execution_mode": 1},
			want: `field "execution_mode" must be a JSON string`,
		},
		{
			name: "removed wait timeout",
			args: map[string]interface{}{"agents": []interface{}{agent}, "wait_timeout_sec": 30},
			want: `field "wait_timeout_sec" is no longer accepted`,
		},
		{
			name: "numeric idempotency key",
			args: map[string]interface{}{"agents": []interface{}{agent}, "batch_idempotency_key": 7},
			want: `field "batch_idempotency_key" must be a JSON string`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			message := decodeSubagentTasksError(t, testCase.args)
			if !strings.Contains(message, testCase.want) {
				t.Fatalf("expected %q in error, got %q", testCase.want, message)
			}
		})
	}

	// Accepted spellings must keep working, including the documented synonyms.
	tasks, err := decodeSubagentTasks(map[string]interface{}{
		"agents":                []interface{}{agent},
		"execution_mode":        "BACKGROUND",
		"batch_idempotency_key": "parent-turn-1",
	})
	if err != nil {
		t.Fatalf("expected valid top-level options to decode, got %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected one task, got %d", len(tasks))
	}
}

// TestDecodeSubagentTasksRejectsRemovedBatchDeadline pins the 2026-11-11
// removal of the model-facing wait_timeout_sec knob. The old name looked like
// a wait window, but the runtime applied it as a whole-batch wall-clock
// deadline; a 1s value killed every child before its first model call. The
// replacement path is explicit: omit the field, use subagent_wait(timeout_ms)
// to consume recipient reports, without requiring parent-side lifecycle cleanup.
func TestDecodeSubagentTasksRejectsRemovedBatchDeadline(t *testing.T) {
	message := decodeSubagentTasksError(t, map[string]interface{}{
		"agents":           []interface{}{map[string]interface{}{"id": "worker", "goal": "inspect"}},
		"wait_timeout_sec": 1,
	})
	for _, want := range []string{
		`field "wait_timeout_sec" is no longer accepted`,
		"subagent_wait(timeout_ms=...)",
		"terminal reports consumed is sufficient for parent completion",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("error %q does not mention %q", message, want)
		}
	}
}

// Only subagent_spawn supports workspace_path. The batch decoder must fail the
// whole call with the supported-tool guidance instead of silently dropping the
// binding from a task the model believes it scoped.
func TestDecodeSubagentTasksRejectsWorkspacePathBinding(t *testing.T) {
	for name, args := range map[string]map[string]interface{}{
		"top-level": {
			"agents":         []interface{}{map[string]interface{}{"id": "worker", "goal": "inspect"}},
			"workspace_path": "/repos/sibling",
		},
		"task-level": {
			"agents": []interface{}{map[string]interface{}{
				"id": "worker", "goal": "inspect", "workspace_path": "/repos/sibling",
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			message := decodeSubagentTasksError(t, args)
			for _, want := range []string{"workspace_path", "only supported by subagent_spawn"} {
				if !strings.Contains(message, want) {
					t.Fatalf("error %q does not mention %q", message, want)
				}
			}
		})
	}
}

func TestDecodeSubagentTasksRejectsUnknownDependency(t *testing.T) {
	message := decodeSubagentTasksError(t, subagentDecodeArgs(
		map[string]interface{}{"id": "writer", "goal": "apply the patch"},
		map[string]interface{}{
			"id":         "verifier",
			"goal":       "check the patch",
			"depends_on": []interface{}{"writter"},
		},
	))

	for _, want := range []string{"depends on unknown agent", `"writter"`, `"verifier"`, "writer"} {
		if !strings.Contains(message, want) {
			t.Fatalf("error %q does not mention %q", message, want)
		}
	}
}

func TestDecodeSubagentTasksRejectsSelfDependency(t *testing.T) {
	message := decodeSubagentTasksError(t, subagentDecodeArgs(
		map[string]interface{}{
			"id":         "writer",
			"goal":       "apply the patch",
			"depends_on": []interface{}{"writer"},
		},
	))
	if !strings.Contains(message, "cannot depend on itself") {
		t.Fatalf("error %q does not report self dependency", message)
	}
}

func TestDecodeSubagentTasksRejectsCyclicDependency(t *testing.T) {
	message := decodeSubagentTasksError(t, subagentDecodeArgs(
		map[string]interface{}{
			"id":         "writer",
			"goal":       "apply the patch",
			"depends_on": []interface{}{"verifier"},
		},
		map[string]interface{}{
			"id":         "verifier",
			"goal":       "check the patch",
			"depends_on": []interface{}{"writer"},
		},
	))
	if !strings.Contains(message, "cyclic dependencies") {
		t.Fatalf("error %q does not report a cycle", message)
	}
}

func TestDecodeSubagentTasksRejectsDuplicateAndBlankIDs(t *testing.T) {
	duplicate := decodeSubagentTasksError(t, subagentDecodeArgs(
		map[string]interface{}{"id": "worker", "goal": "first"},
		map[string]interface{}{"id": "worker", "goal": "second"},
	))
	if !strings.Contains(duplicate, "duplicated") {
		t.Fatalf("error %q does not report a duplicate id", duplicate)
	}

	blank := decodeSubagentTasksError(t, subagentDecodeArgs(
		map[string]interface{}{"id": "   ", "goal": "first"},
	))
	if !strings.Contains(blank, "missing id") {
		t.Fatalf("error %q does not report a blank id", blank)
	}
}

func TestSpawnSubagentsSchemaClarifiesTaskIDRole(t *testing.T) {
	definition := spawnSubagentsToolDefinition("", DefaultCapabilities())
	for _, want := range []string{
		"agents[].id is a task id",
		"not a child session id",
		"messageable is false at dispatch",
		"materialized",
		"Recipients own execution and lifecycle",
		"never by mutating child execution state",
		"without querying or closing each child",
		"subagent_resume",
	} {
		if !strings.Contains(definition.Description, want) {
			t.Fatalf("description %q does not mention %q", definition.Description, want)
		}
	}

	properties, ok := definition.Parameters["properties"].(map[string]interface{})
	if !ok {
		t.Fatal("subagent_spawn_batch properties missing")
	}
	agents, ok := properties["agents"].(map[string]interface{})
	if !ok {
		t.Fatal("subagent_spawn_batch agents property missing")
	}
	items, ok := agents["items"].(map[string]interface{})
	if !ok {
		t.Fatal("subagent_spawn_batch agents items missing")
	}
	itemProperties, ok := items["properties"].(map[string]interface{})
	if !ok {
		t.Fatal("subagent_spawn_batch agents item properties missing")
	}
	idProperty, ok := itemProperties["id"].(map[string]interface{})
	if !ok {
		t.Fatal("subagent_spawn_batch agents[].id missing")
	}
	description, _ := idProperty["description"].(string)
	if !strings.Contains(description, "task_id") || !strings.Contains(description, "not a child session id") {
		t.Fatalf("agents[].id description does not state its task-id role: %q", description)
	}
	required, ok := items["required"].([]string)
	if !ok {
		t.Fatalf("agents item required must be []string, got %T", items["required"])
	}
	foundID := false
	for _, field := range required {
		if field == "id" {
			foundID = true
			break
		}
	}
	if !foundID {
		t.Fatalf("agents[].id must be advertised as required, got %v", required)
	}

	whitelistProperty, ok := itemProperties["tools_whitelist"].(map[string]interface{})
	if !ok {
		t.Fatal("subagent_spawn_batch agents[].tools_whitelist missing")
	}
	whitelistDescription, _ := whitelistProperty["description"].(string)
	if !strings.Contains(whitelistDescription, "Omit it to inherit the parent tool surface") {
		t.Fatalf("tools_whitelist description must state the omission/inheritance contract: %q", whitelistDescription)
	}
	if strings.Contains(whitelistDescription, "omitting it hides the shell tool") {
		t.Fatalf("tools_whitelist description must not claim omission hides shell: %q", whitelistDescription)
	}
}

func TestDecodeSubagentTasksNormalizesDifficultyAndRejectsUnknown(t *testing.T) {
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(
		map[string]interface{}{"id": "writer", "goal": "apply the patch", "difficulty": " MEDIUM "},
	))
	if err != nil {
		t.Fatalf("difficulty synonym should be accepted: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Difficulty != "normal" {
		t.Fatalf("difficulty synonym was not canonicalized: %+v", tasks)
	}

	message := decodeSubagentTasksError(t, subagentDecodeArgs(
		map[string]interface{}{"id": "writer", "goal": "apply the patch", "difficulty": "spicy"},
	))
	for _, want := range []string{"invalid difficulty", `"spicy"`, "easy|normal|hard|expert"} {
		if !strings.Contains(message, want) {
			t.Fatalf("error %q does not mention %q", message, want)
		}
	}
}

func TestDecodeSubagentTasksAcceptsValidDependencyGraph(t *testing.T) {
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(
		map[string]interface{}{"id": "writer", "goal": "apply the patch", "difficulty": "hard"},
		map[string]interface{}{
			"id":         "verifier",
			"goal":       "check the patch",
			"depends_on": []interface{}{" writer "},
		},
	))
	if err != nil {
		t.Fatalf("valid dependency graph should decode: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(tasks))
	}
	if tasks[0].ID != "writer" || tasks[0].Difficulty != "hard" {
		t.Fatalf("first task not preserved: %+v", tasks[0])
	}
	if tasks[1].ID != "verifier" || len(tasks[1].DependsOn) != 1 {
		t.Fatalf("second task not preserved: %+v", tasks[1])
	}
}

func TestDecodeSubagentTasksNormalizesCompletionRequirementAndRejectsUnknown(t *testing.T) {
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(
		map[string]interface{}{"id": "worker", "goal": "finish the task", "completion_requirement": " COMPLETE-TASK "},
	))
	if err != nil {
		t.Fatalf("completion requirement alias should be accepted: %v", err)
	}
	if len(tasks) != 1 || tasks[0].CompletionRequirement != CompletionRequirementCompleteTask {
		t.Fatalf("completion requirement alias was not canonicalized: %+v", tasks)
	}

	tasks, err = decodeSubagentTasks(subagentDecodeArgs(
		map[string]interface{}{"id": "worker", "goal": "finish the task", "completionRequirement": "none"},
	))
	if err != nil {
		t.Fatalf("camelCase completion requirement should be accepted: %v", err)
	}
	if len(tasks) != 1 || tasks[0].CompletionRequirement != CompletionRequirementNone {
		t.Fatalf("camelCase completion requirement lost: %+v", tasks)
	}

	message := decodeSubagentTasksError(t, subagentDecodeArgs(
		map[string]interface{}{"id": "worker", "goal": "finish the task", "completion_requirement": "must_complete"},
	))
	for _, want := range []string{"invalid completion_requirement", `"must_complete"`, "none|complete_task"} {
		if !strings.Contains(message, want) {
			t.Fatalf("error %q does not mention %q", message, want)
		}
	}
}

func TestDecodeSubagentTasksRejectsMistypedFields(t *testing.T) {
	cases := []struct {
		name  string
		agent map[string]interface{}
		want  string
	}{
		{
			name:  "dependency list sent as a string",
			agent: map[string]interface{}{"id": "verifier", "goal": "check", "depends_on": "writer"},
			want:  `field "depends_on" must be a JSON array`,
		},
		{
			name:  "non-string dependency item",
			agent: map[string]interface{}{"id": "verifier", "goal": "check", "depends_on": []interface{}{123}},
			want:  `field "depends_on" item 0 must be a non-empty string`,
		},
		{
			name:  "budget sent as text",
			agent: map[string]interface{}{"id": "writer", "goal": "patch", "budget_tokens": "many"},
			want:  `field "budget_tokens" must be a JSON number`,
		},
		{
			name:  "read_only sent as text",
			agent: map[string]interface{}{"id": "writer", "goal": "patch", "read_only": "true"},
			want:  `field "read_only" must be a JSON boolean`,
		},
		{
			name:  "patch item not an object",
			agent: map[string]interface{}{"id": "writer", "goal": "patch", "patches": []interface{}{"--- a/x"}},
			want:  `field "patches" item 0 must be an object`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			message := decodeSubagentTasksError(t, subagentDecodeArgs(testCase.agent))
			if !strings.Contains(message, testCase.want) {
				t.Fatalf("error %q does not mention %q", message, testCase.want)
			}
		})
	}
}

func TestDecodeSubagentTasksAcceptsNumericAndBooleanFields(t *testing.T) {
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(map[string]interface{}{
		"id":              "writer",
		"goal":            "apply the patch",
		"budget_tokens":   float64(1200),
		"read_only":       true,
		"shell":           false,
		"tools_whitelist": []interface{}{"view"},
		"patches":         []interface{}{map[string]interface{}{"path": "a.go"}},
	}))
	if err != nil {
		t.Fatalf("well-typed fields should decode: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected 1 task, got %d", len(tasks))
	}
	task := tasks[0]
	if task.BudgetTokens != 1200 || task.TimeoutSec != 0 || !task.ReadOnly || !task.ShellDisabled {
		t.Fatalf("numeric/boolean fields were not preserved: %+v", task)
	}
	if len(task.ToolsWhitelist) != 1 || len(task.PatchContext) != 1 {
		t.Fatalf("array fields were not preserved: %+v", task)
	}
}

// TestSanitizeDecodedSubagentOptionRange pins the non-fatal policy from
// docs/plan/task-difficulty-model-routing-plan.md §32.2 ("use the configured
// default or clip to the allowed range") together with the warning that keeps the
// fallback visible. Before this, intValue truncated or overflowed and the
// downstream "not set" checks (resolver.go, child_factory.go) turned the value
// into the routed/host default without saying so.
func TestSanitizeDecodedSubagentOptionRange(t *testing.T) {
	cases := []struct {
		name        string
		value       interface{}
		wantValue   int
		wantWarning string
	}{
		{name: "absent", value: nil, wantValue: 0, wantWarning: ""},
		{name: "decoded JSON number", value: float64(1200), wantValue: 1200, wantWarning: ""},
		{name: "native int", value: 90, wantValue: 90, wantWarning: ""},
		{name: "json.Number", value: json.Number("45"), wantValue: 45, wantWarning: ""},
		{
			name:        "fractional value is truncated and reported",
			value:       float64(1200.5),
			wantValue:   1200,
			wantWarning: "budget_tokens_truncated_to_integer",
		},
		{
			name:        "zero is ignored and reported",
			value:       float64(0),
			wantValue:   0,
			wantWarning: "budget_tokens_ignored_non_positive",
		},
		{
			name:        "negative is ignored and reported",
			value:       -1,
			wantValue:   0,
			wantWarning: "budget_tokens_ignored_non_positive",
		},
		{
			name:        "huge value is clipped instead of overflowing the int conversion",
			value:       float64(1e30),
			wantValue:   subagentNumericOptionMax,
			wantWarning: "budget_tokens_clamped_to_range",
		},
		{
			name:        "value just above the cap is clipped",
			value:       float64(subagentNumericOptionMax) + 1,
			wantValue:   subagentNumericOptionMax,
			wantWarning: "budget_tokens_clamped_to_range",
		},
		{
			name:        "positive infinity is clipped",
			value:       math.Inf(1),
			wantValue:   subagentNumericOptionMax,
			wantWarning: "budget_tokens_clamped_to_range",
		},
		{
			name:        "not a number is ignored",
			value:       math.NaN(),
			wantValue:   0,
			wantWarning: "budget_tokens_ignored_non_numeric",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			value, warning := sanitizeDecodedSubagentOptionRange("budget_tokens", testCase.value)
			if value != testCase.wantValue {
				t.Fatalf("value = %d, want %d", value, testCase.wantValue)
			}
			if warning != testCase.wantWarning {
				t.Fatalf("warning = %q, want %q", warning, testCase.wantWarning)
			}
		})
	}
}

// TestDecodeSubagentTasksReportsSanitizedNumericOptions checks the wiring: the
// sanitized value lands on the task and the reason it changed is attached to
// task.RouteWarnings, which child_factory forwards to the child's route warnings
// instead of dropping the caller's request in silence.
func TestDecodeSubagentTasksReportsSanitizedNumericOptions(t *testing.T) {
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(
		map[string]interface{}{
			"id":            "writer",
			"goal":          "apply the patch",
			"budget_tokens": float64(-500),
		},
		map[string]interface{}{
			"id":            "verifier",
			"goal":          "check the patch",
			"budget_tokens": float64(1e18),
		},
	))
	if err != nil {
		t.Fatalf("out-of-range numeric options must stay non-fatal: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(tasks))
	}

	writer := tasks[0]
	if writer.BudgetTokens != 0 {
		t.Fatalf("a non-positive budget must fall back to the default, got %d", writer.BudgetTokens)
	}
	for _, want := range []string{"budget_tokens_ignored_non_positive"} {
		if !containsWarning(writer.RouteWarnings, want) {
			t.Fatalf("writer route warnings %v do not mention %q", writer.RouteWarnings, want)
		}
	}

	verifier := tasks[1]
	if verifier.BudgetTokens != subagentNumericOptionMax {
		t.Fatalf("expected the oversized budget to clip to %d, got %d", subagentNumericOptionMax, verifier.BudgetTokens)
	}
	for _, want := range []string{"budget_tokens_clamped_to_range"} {
		if !containsWarning(verifier.RouteWarnings, want) {
			t.Fatalf("verifier route warnings %v do not mention %q", verifier.RouteWarnings, want)
		}
	}
}

func TestDecodeSubagentTasksRejectsRemovedTimeoutField(t *testing.T) {
	for _, key := range []string{"timeout", "timeout_sec"} {
		_, err := decodeSubagentTasks(subagentDecodeArgs(map[string]interface{}{
			"id":   "writer",
			"goal": "apply the patch",
			key:    90,
		}))
		if err == nil || !strings.Contains(err.Error(), "no longer accepted") {
			t.Fatalf("expected %s to be rejected with an actionable error, got %v", key, err)
		}
	}
}

func containsWarning(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// subagent_spawn_batch 的 write_paths 是 writer 栅栏的声明入口：解码保留条目本身，
// 栅栏侧（subagentWritePaths → NormalizeSubagentWritePaths）负责清理与去重，
// 错类型必须点名报错而不是静默丢弃。
func TestDecodeSubagentTasksAcceptsWritePaths(t *testing.T) {
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(map[string]interface{}{
		"id":          "writer",
		"goal":        "apply the patch",
		"write_paths": []interface{}{"backend/internal/agent", "docs/"},
	}))
	if err != nil {
		t.Fatalf("write_paths must decode, got %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected one task, got %d", len(tasks))
	}
	if got, want := strings.Join(tasks[0].WritePaths, "|"), "backend/internal/agent|docs/"; got != want {
		t.Fatalf("write_paths = %q, want %q", got, want)
	}
	if got, want := strings.Join(subagentWritePaths(tasks[0]), "|"), "backend/internal/agent|docs"; got != want {
		t.Fatalf("normalized write scope = %q, want %q", got, want)
	}
}

func TestDecodeSubagentTasksRejectsMistypedWritePaths(t *testing.T) {
	message := decodeSubagentTasksError(t, subagentDecodeArgs(map[string]interface{}{
		"id":          "writer",
		"goal":        "apply the patch",
		"write_paths": "backend/internal/agent",
	}))
	for _, want := range []string{`"write_paths"`, "JSON array"} {
		if !strings.Contains(message, want) {
			t.Fatalf("error %q does not mention %q", message, want)
		}
	}
}

func TestDecodeSubagentTasksRejectsBlankWritePathsItem(t *testing.T) {
	message := decodeSubagentTasksError(t, subagentDecodeArgs(map[string]interface{}{
		"id":          "writer",
		"goal":        "apply the patch",
		"write_paths": []interface{}{"backend", " "},
	}))
	if !strings.Contains(message, `"write_paths"`) {
		t.Fatalf("error %q does not name write_paths", message)
	}
}

// §8.3：batch 侧 fork 窗口参数（fork_messages）——direct spawn fork_turns=N 的
// 等价形态，仅与 context="fork" 组合有效。
func TestDecodeSubagentTasksAcceptsForkMessagesWindow(t *testing.T) {
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(map[string]interface{}{
		"id":            "windowed",
		"goal":          "summarize the recent decisions",
		"context":       "fork",
		"fork_messages": float64(20), // JSON 数字到达解码层时是 float64
	}))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Context != SubagentContextFork || tasks[0].ForkMessages != 20 {
		t.Fatalf("windowed fork task = %+v", tasks)
	}
	// int 直接构造（内部调用路径）同义。
	tasks, err = decodeSubagentTasks(subagentDecodeArgs(map[string]interface{}{
		"id": "windowed-int", "goal": "g", "context": "fork", "fork_messages": 7,
	}))
	if err != nil || len(tasks) != 1 || tasks[0].ForkMessages != 7 {
		t.Fatalf("int window = %+v (%v)", tasks, err)
	}
}

func TestDecodeSubagentTasksRejectsForkMessagesWithoutForkContext(t *testing.T) {
	// 「有窗口却没有 fork」是语义矛盾：拒绝而不是静默丢弃（否则调用方以为
	// 窗口生效，实际拿到的是 fresh）。
	message := decodeSubagentTasksError(t, subagentDecodeArgs(map[string]interface{}{
		"id":            "fresh-with-window",
		"goal":          "g",
		"context":       "fresh",
		"fork_messages": 20,
	}))
	for _, want := range []string{"fork_messages=20", "next_action=set_context_to_fork_or_drop_fork_messages"} {
		if !strings.Contains(message, want) {
			t.Fatalf("error %q does not mention %q", message, want)
		}
	}
}

func TestDecodeSubagentTasksSanitizesForkMessagesRange(t *testing.T) {
	// 非正值沿用既有数值旋钮口径：降级为全量并留 route warning。
	tasks, err := decodeSubagentTasks(subagentDecodeArgs(map[string]interface{}{
		"id": "zero-window", "goal": "g", "context": "fork", "fork_messages": -3,
	}))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ForkMessages != 0 {
		t.Fatalf("non-positive window must degrade to the full snapshot, got %+v", tasks)
	}
	if joined := strings.Join(tasks[0].RouteWarnings, "|"); !strings.Contains(joined, "fork_messages_ignored_non_positive") {
		t.Fatalf("non-positive window must leave a route warning, got %q", joined)
	}
	// 字符串（非 JSON 数字）直接拒绝：与 budget_tokens/timeout 同口径。
	message := decodeSubagentTasksError(t, subagentDecodeArgs(map[string]interface{}{
		"id": "string-window", "goal": "g", "context": "fork", "fork_messages": "20",
	}))
	if !strings.Contains(message, `"fork_messages"`) || !strings.Contains(message, "JSON number") {
		t.Fatalf("string window must be rejected with the standard type error, got %q", message)
	}
}
