package ui

import (
	"os"
	"sync"
	"sync/atomic"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
)

type oscDefaults struct {
	fg, bg *style.RGB
}

var liveOSCOnce sync.Once
var liveOSCColors atomic.Pointer[oscDefaults]

// Theme lookup may run before (or during) terminal initialization. Never
// start a probe, consume input or wait for a terminal reply from that path.
func cachedOSCDefaults() (fg, bg *style.RGB) {
	if colors := liveOSCColors.Load(); colors != nil {
		return colors.fg, colors.bg
	}
	return nil, nil
}

// LiveOSCProbe returns a process-once OSC 10/11 probe against stdin/stdout.
//
// Safe to attach to style.DetectOptions: DetectColorProfile still honors
// AICLI_DISABLE_OSC_PROBE, skips when colors are already known from injectable
// or env defaults, and only invokes the probe to fill remaining gaps.
//
// The underlying ProbeOSCDefaultColors refuses unbounded readers and applies a
// short read deadline when the handle supports it, so missing replies cannot
// hang startup.
func LiveOSCProbe() style.OSCProbeFunc {
	return func() (fg, bg *style.RGB) {
		liveOSCOnce.Do(func() {
			fg, bg := style.ProbeOSCDefaultColors(style.OSCProbeOptions{
				Writer:  os.Stdout,
				Reader:  os.Stdin,
				Timeout: style.DefaultOSCProbeTimeout,
			})
			liveOSCColors.Store(&oscDefaults{fg: fg, bg: bg})
			if bg != nil {
				// Some formatters use the syntax default set before the TTY probe.
				refreshAutoSyntaxTheme()
			}
		})
		return cachedOSCDefaults()
	}
}

// ResetLiveOSCProbeForTest clears the process-once OSC probe cache.
// Production code must not call this.
func ResetLiveOSCProbeForTest() {
	liveOSCOnce = sync.Once{}
	liveOSCColors.Store(nil)
}
