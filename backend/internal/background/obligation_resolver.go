package background

import (
	"context"
	"strings"
	"time"

	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// BackgroundJobTerminal is the terminal-only projection of
// BackgroundJobExecution, kept for callers that only need "can this job still
// transition". Required background jobs gate parked parent turns, so the read is
// deliberately implemented on Manager (not in a host adapter): every host must
// resolve the same job row the execution path wrote.
func (m *Manager) BackgroundJobTerminal(ctx context.Context, jobID string) (bool, bool, error) {
	record, found, err := m.BackgroundJobExecution(ctx, jobID)
	if err != nil || !found {
		return false, found, err
	}
	return subagentbatch.ExecutionTerminal(record.Status), true, nil
}

// JobStoreDurable reports whether required-job obligations can survive a
// process restart. The parent suspension record is durable, so parking a
// required job on an in-memory job store would leave an unresolvable obligation
// after a crash. Hosts gate required-job admission on this probe.
func (m *Manager) JobStoreDurable() bool {
	if m == nil || m.store == nil {
		return false
	}
	if probe, ok := m.store.(interface{ IsDurable() bool }); ok {
		return probe.IsDurable()
	}
	// Custom stores are assumed durable: only the built-in in-memory fallback
	// can be identified reliably, and rejecting every custom store would make
	// required jobs unusable in embedded hosts.
	return true
}

// BackgroundJobExecution is the required-job reader for the parked-turn join: it
// reports the unified ExecutionRecord so the join derives obligation state and
// terminality from one vocabulary instead of trusting a host-side guess.
func (m *Manager) BackgroundJobExecution(ctx context.Context, jobID string) (subagentbatch.ExecutionRecord, bool, error) {
	if m == nil {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	job, err := m.GetJob(ctx, jobID)
	if err != nil {
		if runtimeerrors.Is(err, runtimeerrors.ErrJobNotFound) {
			return subagentbatch.ExecutionRecord{}, false, nil
		}
		return subagentbatch.ExecutionRecord{}, false, err
	}
	if job == nil {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	execution := subagentbatch.ExecutionStatusForBackgroundJobStatus(string(job.Status))
	record := subagentbatch.ExecutionRecord{
		ExecutionID:    jobID,
		Kind:           subagentbatch.ExecutionKindBackgroundJob,
		Status:         execution,
		Summary:        strings.TrimSpace(job.Message),
		ResultRef:      job.LogPath,
		LastProgressAt: backgroundJobUpdatedAt(job),
	}
	if job.StartedAt != nil {
		record.StartedAt = job.StartedAt
		record.LastProgressAt = *job.StartedAt
	}
	if job.FinishedAt != nil {
		record.FinishedAt = job.FinishedAt
	}
	record.Disposition = subagentbatch.DispositionForStatus(execution,
		record.Summary != "" || record.ResultRef != "")
	switch execution {
	case subagentbatch.ExecutionFailed, subagentbatch.ExecutionTimedOut,
		subagentbatch.ExecutionCanceled, subagentbatch.ExecutionOrphaned:
		record.ErrorClass = "job_" + string(job.Status)
	}
	return record, true, nil
}

// backgroundJobObligationState delegates to the shared execution vocabulary so a
// job status maps identically to batch/agent_session/team statuses.
func backgroundJobObligationState(status JobStatus) subagentbatch.ObligationState {
	execution := subagentbatch.ExecutionStatusForBackgroundJobStatus(string(status))
	if execution == "" {
		return subagentbatch.ObligationUnknown
	}
	return subagentbatch.ObligationStateFromExecution(execution)
}

func backgroundJobUpdatedAt(job *Job) time.Time {
	if job == nil {
		return time.Time{}
	}
	if job.FinishedAt != nil {
		return *job.FinishedAt
	}
	if job.StartedAt != nil {
		return *job.StartedAt
	}
	return job.CreatedAt
}
