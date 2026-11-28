package subagentbatch

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// AppendTurnSuspensionObligation is the shared host-side park mutation:
// read one record, append/reengage one obligation, and write it back under the
// process mutation lock plus the durable version CAS. It retries a losing CAS a
// bounded number of times by re-reading and re-merging the latest row.
//
// Return values:
//   - record: the latest (or successfully written) record;
//   - firstPark: no prior obligation/queue existed, so host-side turn.suspended
//     announcement is still this host's responsibility;
//   - changed: a new obligation/run segment was written; false means the id was
//     already present and restart=false.
func AppendTurnSuspensionObligation(
	ctx context.Context,
	store BatchStore,
	sessionID, turnID, episodeID, rootScopeID, obligationID string,
	restart bool,
) (*TurnSuspension, bool, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	episodeID = strings.TrimSpace(episodeID)
	rootScopeID = strings.TrimSpace(rootScopeID)
	obligationID = strings.TrimSpace(obligationID)
	if store == nil {
		return nil, false, false, fmt.Errorf("subagentbatch: batch store is required")
	}
	if sessionID == "" || turnID == "" || obligationID == "" {
		return nil, false, false, fmt.Errorf("subagentbatch: session, turn and obligation ids are required")
	}
	if rootScopeID == "" {
		rootScopeID = sessionID
	}
	unlock := LockTurnSuspensionMutation(sessionID, turnID)
	defer unlock()

	const attempts = 3
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx == nil {
			ctx = context.Background()
		}
		record, found, err := store.GetTurnSuspension(ctx, sessionID, turnID)
		if err != nil {
			return nil, false, false, err
		}
		firstPark := !found || record == nil ||
			(len(record.ObligationIDs) == 0 && len(record.ResumeQueue) == 0)
		changed := false
		if !found || record == nil {
			record = &TurnSuspension{
				TurnID:      turnID,
				SessionID:   sessionID,
				RootScopeID: rootScopeID,
				EpisodeID:   episodeID,
				ParkedAt:    time.Now().UTC(),
			}
			record.AppendObligation(obligationID)
			changed = true
		} else {
			if strings.TrimSpace(record.RootScopeID) == "" {
				record.RootScopeID = rootScopeID
			}
			if strings.TrimSpace(record.EpisodeID) == "" {
				record.EpisodeID = episodeID
			}
			if restart {
				record.MarkObligationReengaged(obligationID)
				changed = true
			} else {
				exists := false
				for _, existing := range record.ObligationIDs {
					if strings.TrimSpace(existing) == obligationID {
						exists = true
						break
					}
				}
				if !exists {
					record.AppendObligation(obligationID)
					changed = true
				}
			}
			if !changed {
				return record, firstPark, false, nil
			}
		}
		applied, err := ParkTurnSuspensionVersioned(ctx, store, record)
		if err != nil {
			return nil, firstPark, false, err
		}
		if applied {
			return record, firstPark, true, nil
		}
		// Version conflict: another writer updated the row. Re-read and merge
		// the latest state instead of overwriting it.
	}
	return nil, false, false, fmt.Errorf("subagentbatch: turn suspension append conflict after %d attempts", attempts)
}
