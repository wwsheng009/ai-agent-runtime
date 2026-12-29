package usageanalytics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/cacheanalytics"
)

func TestCacheSourceRequestPrefixIsNotProviderUsage(t *testing.T) {
	now := time.Now()
	service, bus := newTestService(t, nil, now)
	source := NewCacheSource(service.Store(), nil, true)
	for _, tc := range []struct {
		id, reason, status string
		matched            int
	}{
		{"old", "", cacheanalytics.CacheStatusNotReported, 0},
		{"same", "prefix_preserved", cacheanalytics.CacheStatusNotReported, 3},
		{"changed", "input_changed", cacheanalytics.CacheStatusNotReported, 0},
		{"failed", "input_changed", cacheanalytics.CacheStatusError, 0},
	} {
		publishRequestStarted(bus, "s", tc.id, "trace", tc.id, 1, now, "local", "gemini")
		payload := usagePayload(80, 1, 81, 0)
		if tc.reason != "" {
			payload["prefix_previous_request_id"] = "prior"
			payload["prefix_reason"] = tc.reason
			payload["prefix_items"] = tc.matched
			payload["previous_items"] = 3
		}
		if tc.reason == "input_changed" {
			payload["prefix_first_changed_index"] = 0
			payload["prefix_first_changed_part"] = 2
		}
		payload["success"] = tc.id != "failed"
		publishRequestFinished(bus, "s", tc.id, payload)
		record, err := source.Request("s", tc.id)
		require.NoError(t, err)
		require.Equal(t, tc.status, record.CacheStatus)
		require.Nil(t, record.CacheHitRatio)
		got := cacheanalytics.RecordPayload(record)
		require.Equal(t, tc.reason, record.PrefixReason)
		if tc.reason == "" {
			require.NotContains(t, got, "prefix_items")
			continue
		}
		require.Equal(t, "prior", got["prefix_previous_request_id"])
		require.EqualValues(t, 3, got["previous_items"])
		require.EqualValues(t, tc.matched, got["prefix_items"])
		if tc.reason == "input_changed" {
			require.EqualValues(t, 0, got["prefix_first_changed_index"])
			require.EqualValues(t, 2, got["prefix_first_changed_part"])
		} else {
			require.NotContains(t, got, "prefix_first_changed_index")
		}
	}
}
