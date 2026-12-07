package subagentbatch

import (
	"context"
	"strings"
)

// TurnSuspensionReferences reports whether any durable parked-turn record still
// references the exact obligation id. Hosts use it as a retention pin: deleting
// the backing batch/job/team/notification while a suspension still owes it turns
// the obligation into "missing row" and can leave the parent parked forever.
//
// A read failure is returned to the caller. Retention callers should treat an
// error as "protect" (fail closed) rather than deleting evidence on unknown data.
func TurnSuspensionReferences(ctx context.Context, store BatchStore, obligationID string) (bool, error) {
	if store == nil {
		return false, nil
	}
	obligationID = strings.TrimSpace(obligationID)
	if obligationID == "" {
		return false, nil
	}
	records, err := store.ListAllTurnSuspensions(ctx)
	if err != nil {
		return false, err
	}
	for _, record := range records {
		if record == nil {
			continue
		}
		for _, existing := range record.ObligationIDs {
			if strings.TrimSpace(existing) == obligationID {
				return true, nil
			}
		}
		for _, queued := range record.ObligationIDs {
			if strings.TrimSpace(queued) == obligationID {
				return true, nil
			}
		}
	}
	return false, nil
}
