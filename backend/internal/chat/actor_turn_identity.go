package chat

import (
	"context"

	"github.com/google/uuid"
)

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
