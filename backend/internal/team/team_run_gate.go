package team

import (
	"context"
	"encoding/json"
	"time"
)

const (
	TeamRunGateStatusPending       = "pending"
	TeamRunGateStatusWaitingReview = "waiting_review"
	TeamRunGateStatusApproved      = "approved"
	TeamRunGateStatusFixRequired   = "fix_required"
	TeamRunGateStatusFailed        = "failed"
)

type TeamRunGate struct {
	ID                string              `json:"id"`
	RunID             string              `json:"run_id"`
	LegacyTeamID      string              `json:"legacy_team_id"`
	GateKey           string              `json:"gate_key"`
	PhaseKey          string              `json:"phase_key"`
	Condition         string              `json:"condition"`
	OnFail            string              `json:"on_fail"`
	ReviewerMemberKey string              `json:"reviewer_member_key"`
	ReviewTaskID      string              `json:"review_task_id"`
	PhaseTaskIDs      []string            `json:"phase_task_ids,omitempty"`
	Status            string              `json:"status"`
	Verdict           string              `json:"verdict,omitempty"`
	FixCycle          int                 `json:"fix_cycle"`
	MaxFixCycles      int                 `json:"max_fix_cycles"`
	Findings          []TaskReviewFinding `json:"findings,omitempty"`
	Version           int64               `json:"version"`
	CreatedAt         time.Time           `json:"created_at"`
	UpdatedAt         time.Time           `json:"updated_at"`
}

type TeamReviewGateApplier interface {
	ApplyReviewGateOutcome(ctx context.Context, legacyTeamID, reviewTaskID string, outcome TaskOutcomeContract) error
}

// TeamReviewGateFailureApplier closes a gate when its review task reaches a
// failed terminal state without a structured verdict. Runtime/provider
// failures are not reviewer verdicts and must not leave the Run waiting
// forever for a review that can never arrive.
type TeamReviewGateFailureApplier interface {
	FailReviewGate(ctx context.Context, legacyTeamID, reviewTaskID, reason string) error
}

type TeamRunGateReader interface {
	ListTeamRunGates(ctx context.Context, ownerID, workspaceID, runID string) ([]TeamRunGate, error)
}

func encodeTaskReviewFindings(findings []TaskReviewFinding) json.RawMessage {
	if len(findings) == 0 {
		return json.RawMessage(`[]`)
	}
	encoded, err := json.Marshal(findings)
	if err != nil {
		return json.RawMessage(`[]`)
	}
	return encoded
}
