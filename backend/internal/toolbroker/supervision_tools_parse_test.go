package toolbroker

import (
	"testing"

	"github.com/stretchr/testify/require"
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
