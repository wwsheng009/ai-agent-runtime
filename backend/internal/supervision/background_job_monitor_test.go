package supervision

import (
	"github.com/stretchr/testify/require"
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/background"
)

// TestClassifyBackgroundJobEventPinsTheManagerVocabulary 钉住两侧的事件词表：
// supervision 用纯字符串常量保持包依赖干净，必须与 manager 真正发的事件名一致。
func TestClassifyBackgroundJobEventPinsTheManagerVocabulary(t *testing.T) {
	require.Equal(t, background.MonitorCheckEventType, BackgroundJobMonitorCheckEventType)

	for name, tc := range map[string]struct {
		eventType string
		family    string
	}{
		"completed":      {"completed", BackgroundJobFamilyTerminal},
		"failed":         {"failed", BackgroundJobFamilyTerminal},
		"timed out":      {"timed_out", BackgroundJobFamilyTerminal},
		"monitor check":  {background.MonitorCheckEventType, BackgroundJobFamilyMonitor},
		"monitor spaced": {"  MONITOR_CHECK ", BackgroundJobFamilyMonitor},
		"output":         {"output", BackgroundJobFamilyNone},
		"running":        {"running", BackgroundJobFamilyNone},
		"empty":          {"", BackgroundJobFamilyNone},
	} {
		require.Equal(t, tc.family, ClassifyBackgroundJobEvent(tc.eventType), name)
	}
}
