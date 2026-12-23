package team

import (
	"errors"
	"fmt"
)

// ErrRunWorkerExists reports that a worker ID is already owned by another Run.
// Worker IDs are globally unique rows, so reusing an ID across Runs previously
// caused the row to be silently re-parented, which detached it from its owner.
//
// Callers must surface this as a conflict instead of retrying: retrying the
// same payload cannot succeed, and the fix is to pick a different worker ID
// (or remove the id and let the store generate one).
var ErrRunWorkerExists = errors.New("run worker already exists in another run")

// RunWorkerConflictError carries the ownership detail needed to produce an
// actionable conflict response.
type RunWorkerConflictError struct {
	RunWorkerID    string
	ExistingRunID  string
	RequestedRunID string
}

func (e *RunWorkerConflictError) Error() string {
	if e == nil {
		return ErrRunWorkerExists.Error()
	}
	return fmt.Sprintf("run worker %q already belongs to run %q", e.RunWorkerID, e.ExistingRunID)
}

// Unwrap lets errors.Is(err, ErrRunWorkerExists) match while preserving detail.
func (e *RunWorkerConflictError) Unwrap() error { return ErrRunWorkerExists }
