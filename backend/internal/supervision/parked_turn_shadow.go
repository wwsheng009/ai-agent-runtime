package supervision

import (
	"fmt"
	"sync"
	"sync/atomic"

	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// parkedTurnShadow compares the legacy settlement decision with the S8
// projection. It never changes behavior: a mismatch is counted and logged once
// per reason/state/verdict tuple so field validation does not flood the log.
type parkedTurnShadowLedger struct {
	comparisons atomic.Int64
	mismatches  atomic.Int64
	mu          sync.Mutex
	seen        map[string]struct{}
}

var parkedTurnShadow = &parkedTurnShadowLedger{seen: map[string]struct{}{}}

// ParkedTurnShadowStats returns how many comparisons ran and how many disagreed.
func ParkedTurnShadowStats() (comparisons, mismatches int64) {
	return parkedTurnShadow.comparisons.Load(), parkedTurnShadow.mismatches.Load()
}

func parkedTurnShadowMismatch(
	legacyScheduled bool,
	state subagentbatch.ParkedTurnState,
	found bool,
) string {
	if !found {
		return "missing_projection"
	}
	if legacyScheduled {
		if state == subagentbatch.ParkedTurnStateParked {
			return "scheduled_but_parked"
		}
		return ""
	}
	if state == subagentbatch.ParkedTurnStateWakeReady || state == subagentbatch.ParkedTurnStateClaimed {
		return "armed_but_not_scheduled"
	}
	return ""
}

func observeParkedTurnShadow(
	sessionID, turnID string,
	legacyScheduled bool,
	state *subagentbatch.ParkedTurnStateRecord,
	found bool,
) {
	parkedTurnShadow.comparisons.Add(1)
	var projected subagentbatch.ParkedTurnState
	if found && state != nil {
		projected = state.State
	}
	reason := parkedTurnShadowMismatch(legacyScheduled, projected, found)
	if reason == "" {
		return
	}
	parkedTurnShadow.mismatches.Add(1)
	key := fmt.Sprintf("%s|%s|%t", reason, projected, legacyScheduled)
	parkedTurnShadow.mu.Lock()
	_, seen := parkedTurnShadow.seen[key]
	parkedTurnShadow.seen[key] = struct{}{}
	parkedTurnShadow.mu.Unlock()
	if seen {
		return
	}
	label := string(projected)
	if !found {
		label = "<missing>"
	}
	logpkg.Warnf(
		"supervision: parked-turn shadow mismatch (%s) session=%s turn=%s legacy_scheduled=%t projected=%s",
		reason, sessionID, turnID, legacyScheduled, label,
	)
}
