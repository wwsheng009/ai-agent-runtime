package subagentbatch

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestFormatBatchTimeZeroIsDeterministic pins that a missing timestamp is not
// silently rewritten as "now"; zero formats as the RFC3339 year-one sentinel.
func TestFormatBatchTimeZeroIsDeterministic(t *testing.T) {
	require.Equal(t, "0001-01-01T00:00:00Z", formatBatchTime(time.Time{}))
	require.Equal(t, formatBatchTime(time.Time{}), formatBatchTime(time.Time{}))
}
