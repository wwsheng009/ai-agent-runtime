package toolbroker

import (
	stderrors "errors"
	"testing"

	"github.com/stretchr/testify/require"

	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
)

func TestParseSubagentInspectTaskArgsAcceptsTaskOnly(t *testing.T) {
	args, err := parseSubagentInspectTaskArgs(map[string]interface{}{"task_id": "task-1"})
	require.NoError(t, err)
	require.Empty(t, args.SessionID)
	require.Equal(t, "task-1", args.TaskID)

	_, err = parseSubagentInspectTaskArgs(map[string]interface{}{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "id or task_id")
}

func TestParseSubagentInspectTaskArgsAcceptsCommaSeparatedSections(t *testing.T) {
	args, err := parseSubagentInspectTaskArgs(map[string]interface{}{
		"task_id":  "memory_arch",
		"sections": "summary, findings, errors",
	})
	require.NoError(t, err)
	require.Equal(t, []string{"summary", "findings", "errors"}, args.Sections)

	arrayArgs, err := parseSubagentInspectTaskArgs(map[string]interface{}{
		"task_id":  "memory_arch",
		"sections": []interface{}{"summary,findings", "errors"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"summary", "findings", "errors"}, arrayArgs.Sections)
}

func TestClassifyBrokerExecutionErrorInvalidSections(t *testing.T) {
	_, err := parseSubagentInspectTaskArgs(map[string]interface{}{
		"task_id":  "memory_arch",
		"sections": "summary,not_a_section",
	})
	require.Error(t, err)

	classified := classifyBrokerExecutionError(ToolSubagentInspectTask, err)
	var runtimeErr *runtimeerrors.RuntimeError
	require.True(t, stderrors.As(classified, &runtimeErr), "expected RuntimeError, got %T", classified)
	require.Equal(t, runtimeerrors.ErrToolInvalidArgs, runtimeErr.Code)
	require.Contains(t, runtimeErr.Context["next_action"], "retry subagent_inspect_task")
}
