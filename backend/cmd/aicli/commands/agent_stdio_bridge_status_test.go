package commands

import (
	"testing"

	"github.com/stretchr/testify/require"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

// TestACPSubagentEventSucceededUsesSharedChildClassifier pins that ACP's
// success bit cannot grow a second status word list beside the lifecycle
// projection. Unknown/normal statuses remain successful, while failed and
// canceled child outcomes are false.
func TestACPSubagentEventSucceededUsesSharedChildClassifier(t *testing.T) {
	cases := []struct {
		status string
		want   bool
	}{
		{"completed", true},
		{"idle", true},
		{"succeeded", true},
		{"failed", false},
		{"error", false},
		{"stopped", false},
		{"interrupted", false},
		{"canceled", false},
		{"mystery", true},
	}
	for _, tc := range cases {
		event := runtimeevents.Event{Payload: map[string]interface{}{"status": tc.status}}
		require.Equal(t, tc.want, acpSubagentEventSucceeded(event), "status=%q", tc.status)
	}
	// An explicit boolean remains authoritative for protocol events that provide
	// it, exactly as before the shared classifier was introduced.
	require.False(t, acpSubagentEventSucceeded(runtimeevents.Event{Payload: map[string]interface{}{
		"status": "completed", "success": false,
	}}))
	require.True(t, acpSubagentEventSucceeded(runtimeevents.Event{Payload: map[string]interface{}{
		"status": "failed", "success": true,
	}}))
}
