package supervision

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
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
		if c.Wakes == nil {
			return nil
		}
		builder = c.Wakes.BuildResumeContext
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

// attachResumeSuspensionIdentity copies the admission CAS snapshot into the
// resume context so the result receipt cannot acknowledge a different segment.
func (c *ResumeDispatcher) attachResumeSuspensionIdentity(
	resume *ResumeContext,
	claimed []WakePending,
	admissionResults map[string]ResumeAdmissionResult,
) {
	if resume == nil || c == nil || c.Admission == nil {
		return
	}
	var snapshot *subagentbatch.TurnSuspension
	identity := ""
	episodeID := ""
	for _, wake := range claimed {
		result, ok := admissionResults[wake.WakeID]
		if !ok || result.Suspension == nil {
			continue
		}
		record := result.Suspension
		recordTurnID := strings.TrimSpace(record.TurnID)
		resumeTurnID := strings.TrimSpace(resume.TurnID)
		if recordTurnID == "" || resumeTurnID == "" || recordTurnID != resumeTurnID {
			continue
		}
		recordEpisodeID := strings.TrimSpace(record.EpisodeID)
		resumeEpisodeID := strings.TrimSpace(resume.EpisodeID)
		if recordEpisodeID == "" {
			continue
		}
		if resumeEpisodeID != "" && recordEpisodeID != resumeEpisodeID {
			continue
		}
		if episodeID != "" && episodeID != recordEpisodeID {
			resume.SettlementIdentity = ""
			resume.ParkedAt = time.Time{}
			resume.SettlementEpoch = 0
			return
		}
		episodeID = recordEpisodeID
		currentIdentity := record.SettlementIdentity()
		if currentIdentity == "" {
			continue
		}
		if identity != "" && identity != currentIdentity {
			resume.SettlementIdentity = ""
			resume.ParkedAt = time.Time{}
			resume.SettlementEpoch = 0
			return
		}
		identity = currentIdentity
		snapshot = record
	}
	if snapshot == nil || identity == "" {
		return
	}
	if strings.TrimSpace(resume.EpisodeID) == "" {
		resume.EpisodeID = episodeID
	}
	wakeIdentity := strings.TrimSpace(resume.SettlementIdentity)
	if wakeIdentity != "" && wakeIdentity != identity {
		resume.SettlementIdentity = ""
		resume.ParkedAt = time.Time{}
		resume.SettlementEpoch = 0
		return
	}
	resume.SettlementIdentity = identity
	resume.ParkedAt = snapshot.ParkedAt
	resume.SettlementEpoch = snapshot.SettlementEpoch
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
