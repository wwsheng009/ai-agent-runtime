package chat

import (
	"context"
	"strings"

	"github.com/google/uuid"
)

// IsCurrentOrFinalizedTurn identifies actor-owned turns. A trailing user row
// for either turn is not an unclaimed CLI pre-write, even without a reply.
func (s RuntimeStateSummary) IsCurrentOrFinalizedTurn(id string) bool {
	id = strings.TrimSpace(id)
	return id != "" && (id == s.CurrentTurnID || id == s.FinalizedTurnID)
}

// nextTurnIDChecked allocates a new logical turn identity.
func (a *SessionActor) nextTurnIDChecked(ctx context.Context) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "turn_" + uuid.NewString(), nil
}

// episodeIDForTurnChecked allocates the episode identity for one run.
func (a *SessionActor) episodeIDForTurnChecked(ctx context.Context, turnID string) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "episode_" + uuid.NewString(), nil
}
