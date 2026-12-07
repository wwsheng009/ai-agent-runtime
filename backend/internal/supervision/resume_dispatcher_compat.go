package supervision

import (
	"context"
	"strings"
)

// buildResume assembles the same-turn resume context for claimed wakes. It is
// kept for tests and custom resume builders; the wake-free production path
// builds the resume from the parked suspension directly.
func (c *ResumeDispatcher) buildResume(ctx context.Context, parentSessionID, rootScopeID string, claimed []WakePending, digest *Digest) *ResumeContext {
	req := ResumeContextRequest{
		ParentSessionID:    parentSessionID,
		RootScopeID:        rootScopeID,
		TurnID:             claimedTurnID(claimed),
		ParentEpisodeID:    claimedEpisodeID(claimed),
		SettlementIdentity: claimedSettlementIdentity(claimed),
		Digest:             digest,
		WakeReasons:        claimedWakeReasons(claimed),
	}
	builder := c.ResumeBuilder
	if builder == nil {
		return nil
	}
	var resume *ResumeContext
	func() {
		defer func() {
			if recover() != nil {
				resume = nil
			}
		}()
		resume = builder(ctx, req)
	}()
	if resume == nil || strings.TrimSpace(resume.Text) == "" {
		return nil
	}
	if value := strings.TrimSpace(req.ParentEpisodeID); value != "" {
		resume.EpisodeID = value
	}
	if value := strings.TrimSpace(req.SettlementIdentity); value != "" {
		resume.SettlementIdentity = value
	}
	return resume
}

func claimedWakeReasons(claimed []WakePending) []string {
	reasons := make([]string, 0, len(claimed))
	for _, w := range claimed {
		if reason := strings.TrimSpace(w.WakeReason); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

func claimedTurnID(claimed []WakePending) string {
	for _, w := range claimed {
		if turnID := strings.TrimSpace(w.TurnID); turnID != "" {
			return turnID
		}
	}
	return ""
}

func claimedSettlementIdentity(claimed []WakePending) string {
	identity := ""
	for _, w := range claimed {
		value := firstNonEmptyString(strings.TrimSpace(w.SettlementCohortID), strings.TrimSpace(w.SettlementID))
		if value == "" {
			continue
		}
		if identity == "" {
			identity = value
			continue
		}
		if identity != value {
			return ""
		}
	}
	return identity
}

func claimedEpisodeID(claimed []WakePending) string {
	for _, w := range claimed {
		if episodeID := strings.TrimSpace(w.ParentEpisodeID); episodeID != "" {
			return episodeID
		}
	}
	return ""
}
