package supervision

import (
	"context"
	"time"
)

// ReadResumeAdmissionMetrics keeps the metrics-readout contract while durable
// wake consumption no longer exists: the wake ledger was deleted together with
// the wake subsystem, so there is nothing left to aggregate. Resume admission
// outcomes are observable through turn_suspensions instead.
func (s *SQLiteSupervisionStore) ReadResumeAdmissionMetrics(ctx context.Context, since, until time.Time) (ResumeAdmissionMetrics, error) {
	return ResumeAdmissionMetrics{}, nil
}
