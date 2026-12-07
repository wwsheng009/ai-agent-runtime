package supervision

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestProgressCheckIntervalClamping pins the P0-2 改动 3 floor: an explicitly
// configured interval below 30s is clamped up (with a host-side warning), while
// 0/negative stay at 0 so "default off" and the disable switch are never
// silently turned on by WithDefaults.
func TestProgressCheckIntervalClamping(t *testing.T) {
	require.Equal(t, 30*time.Second, MinProgressCheckInterval)

	cases := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"zero stays disabled", 0, 0},
		{"negative stays disabled", -time.Second, 0},
		{"one second clamps to the floor", time.Second, MinProgressCheckInterval},
		{"one second below the floor clamps", MinProgressCheckInterval - time.Second, MinProgressCheckInterval},
		{"exactly the floor is unchanged", MinProgressCheckInterval, MinProgressCheckInterval},
		{"a normal interval is unchanged", 90 * time.Second, 90 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{ProgressCheckInterval: tc.in}
			require.Equal(t, tc.want, cfg.WithDefaults().ProgressCheckInterval)
			// WithDefaults 不改原值：宿主仍能读到用户原始配置用于告警。
			require.Equal(t, tc.in, cfg.ProgressCheckInterval)
		})
	}
}

// TestProgressCheckEnabledSemantics locks the enable switch: only a positive
// configured value enables the sweep. A sub-floor value still counts as
// enabled (the host clamps it and warns), and turning it back to 0 keeps the
// historical "no ticker, no goroutine" behavior.
func TestProgressCheckEnabledSemantics(t *testing.T) {
	require.False(t, Config{}.ProgressCheckEnabled(), "zero config must not enable the sweep")
	require.False(t, Config{ProgressCheckInterval: -time.Minute}.ProgressCheckEnabled())
	require.True(t, Config{ProgressCheckInterval: time.Second}.ProgressCheckEnabled(),
		"a sub-floor value is enabled but clamped, never silently disabled")
	require.True(t, Config{ProgressCheckInterval: time.Minute}.ProgressCheckEnabled())
	require.True(t, Config{ProgressCheckInterval: time.Minute}.WithDefaults().ProgressCheckEnabled())
}

// TestSupervisionConfig_ProgressPassthrough covers the P0-2 P0-1 knobs reaching
// their consumers: WakeMaxProgressWake is forwarded to the wake scheduler, and
// TaskProgressInterval survives WithDefaults (0 stays off during the gray
// release; an explicit window is preserved).
// TestProgressConfig_YAMLBinding pins the shipped key names from plan §3.2
// 改动 3, so a config sample cannot drift from the struct tags.
