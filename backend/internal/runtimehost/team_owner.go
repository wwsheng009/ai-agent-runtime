package runtimehost

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// TeamOwnerAllowed reports whether a supervisor may start a team loop without
// first racing another durable owner. It is advisory for scheduling only: the
// orchestrator still acquires and renews the authoritative lease in RunWithWake,
// so a stale lease always fails closed there.
//
// A missing store means the host is running single-process/in-memory; allow the
// loop. Non-transient store errors are treated as "not allowed" to avoid
// starting a second owner on an unverified lease. A transient SQLite lock is
// different: this advisory read cannot establish ownership, but rejecting the
// loop here would silently hide an active Team until the next scan interval.
// Let the loop attempt the authoritative acquire instead; RunWithWake still
// fences every owner with the durable lease before it can schedule work.
func TeamOwnerAllowed(ctx context.Context, store team.Store, teamID, ownerID string, now time.Time) bool {
	if store == nil {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	lease, err := store.GetOrchestratorLease(ctx, strings.TrimSpace(teamID))
	if err != nil {
		return team.IsSQLiteLockError(err)
	}
	if lease == nil || lease.LeaseUntil.IsZero() || !now.Before(lease.LeaseUntil) {
		return true
	}
	current := strings.TrimSpace(ownerID)
	if current == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(lease.OwnerID), current)
}
