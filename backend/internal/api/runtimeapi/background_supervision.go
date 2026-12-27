package runtimeapi

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
)

// backgroundJobTerminalProjectionTimeout bounds the best-effort mailbox write
// so a slow store can never delay job terminal bookkeeping.
const backgroundJobTerminalProjectionTimeout = 5 * time.Second
const backgroundJobReportReplayWindow = 48 * time.Hour
const backgroundOutputReadAttempts = 3
const backgroundOutputReadDelay = 50 * time.Millisecond

// isTerminalBackgroundJobEventType reports whether an event type is a terminal
// job transition. The disposition is still derived from the persisted job row.
func isTerminalBackgroundJobEventType(eventType string) bool {
	return background.IsTerminalJobEvent(eventType)
}

// projectBackgroundJobTerminal is the API host adapter: required background
// jobs deliver one immutable mailbox report. Detached jobs and monitor ticks
// are deliberately outside the parent turn, so they produce no durable
// notification or wake.
func (h *Handler) projectBackgroundJobTerminal(parent context.Context, event background.JobEvent, sessionID string) {
	jobID := strings.TrimSpace(event.JobID)
	sessionID = strings.TrimSpace(sessionID)
	if h == nil || jobID == "" || sessionID == "" || !isTerminalBackgroundJobEventType(event.Type) {
		return
	}
	mailbox := h.AgentMailboxStore()
	if mailbox == nil {
		return
	}
	h.backgroundMu.Lock()
	manager := h.backgroundManager
	h.backgroundMu.Unlock()
	if manager == nil {
		return
	}

	ctx := parent
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, backgroundJobTerminalProjectionTimeout)
	defer cancel()

	job, err := manager.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return
	}
	origin := background.JobOriginFromMetadata(job.Metadata)
	if !apiBackgroundJobRequiresParentTurn(origin) {
		return
	}
	output, available, outputErr := manager.ReadOutputTailWithRetry(
		ctx, jobID, 16*1024, backgroundOutputReadAttempts, backgroundOutputReadDelay,
	)
	if outputErr != nil || !available {
		// Do not publish a terminal report with an indistinguishable empty
		// result. The replay pass will retry this job on the next host startup.
		return
	}
	message, terminal, err := agentmailboxadapter.BackgroundJobReport(*job, output)
	if err != nil || !terminal {
		return
	}
	_ = agentmailbox.EnqueueOrAppend(ctx, mailbox, message)
}

func apiBackgroundJobRequiresParentTurn(origin background.JobOrigin) bool {
	return strings.EqualFold(strings.TrimSpace(origin.FinalizationPolicy), string(background.JobPolicyRequired))
}

// replayRequiredBackgroundReports closes the crash window between a required
// job becoming terminal and its mailbox report being enqueued.
func (h *Handler) replayRequiredBackgroundReports(ctx context.Context, manager *background.Manager) {
	if h == nil || h.AgentMailboxStore() == nil || manager == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := time.Now().Add(-backgroundJobReportReplayWindow)
	for offset := 0; offset < 10000; offset += 1000 {
		jobs, err := manager.ListJobs(ctx, background.JobFilter{Limit: 1000, Offset: offset})
		if err != nil || len(jobs) == 0 {
			return
		}
		for _, job := range jobs {
			origin := background.JobOriginFromMetadata(job.Metadata)
			if !apiBackgroundJobRequiresParentTurn(origin) {
				continue
			}
			if job.FinishedAt == nil || job.FinishedAt.Before(cutoff) {
				continue
			}
			output, available, outputErr := manager.ReadOutputTailWithRetry(
				ctx, job.ID, 16*1024, backgroundOutputReadAttempts, backgroundOutputReadDelay,
			)
			if outputErr != nil || !available {
				// Keep the durable report pending for a later replay rather than
				// converting a read failure into a successful-looking empty body.
				continue
			}
			message, terminal, err := agentmailboxadapter.BackgroundJobReport(job, output)
			if err != nil || !terminal {
				continue
			}
			_ = agentmailbox.EnqueueOrAppend(ctx, h.AgentMailboxStore(), message)
		}
		if len(jobs) < 1000 {
			return
		}
	}
}

// releaseSessionSupervisionObligations releases in-memory monitor timers for a
// closing/deleted session. It does not write supervision state; the mailbox is
// the only parent-facing result channel.
func (h *Handler) releaseSessionSupervisionObligations(parent context.Context, sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if h == nil || sessionID == "" {
		return
	}
	h.backgroundMu.Lock()
	manager := h.backgroundManager
	h.backgroundMu.Unlock()
	if manager != nil {
		manager.CancelSessionMonitors(sessionID)
	}
}
