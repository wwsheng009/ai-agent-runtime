package team

import (
	"errors"
	"fmt"
)

// ErrTeammateExists reports that a teammate id is already owned by another
// team. Teammate ids are globally unique rows, so reusing an id across teams
// previously caused the row to be silently re-parented (team_id overwritten),
// which made the original team lose its member without any error.
//
// Callers must surface this as a conflict instead of retrying: retrying the
// same payload cannot succeed, and the fix is to pick a different teammate id
// (or remove the id and let the store generate one).
var ErrTeammateExists = errors.New("teammate already exists in another team")

// TeammateConflictError carries the ownership detail needed to produce an
// actionable conflict response.
type TeammateConflictError struct {
	TeammateID      string
	ExistingTeamID  string
	RequestedTeamID string
}

func (e *TeammateConflictError) Error() string {
	if e == nil {
		return ErrTeammateExists.Error()
	}
	return fmt.Sprintf("teammate %q already belongs to team %q", e.TeammateID, e.ExistingTeamID)
}

// Unwrap lets errors.Is(err, ErrTeammateExists) match while preserving detail.
func (e *TeammateConflictError) Unwrap() error { return ErrTeammateExists }
