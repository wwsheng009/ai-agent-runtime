package commands

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

// localBackgroundJobProjectionTimeout bounds the best-effort mailbox write so a
// slow store can never delay job terminal bookkeeping.
const localBackgroundJobProjectionTimeout = 5 * time.Second
const localBackgroundReportReplayWindow = 48 * time.Hour
const localBackgroundOutputReadAttempts = 3
const localBackgroundOutputReadDelay = 50 * time.Millisecond

// localBackgroundJobEventRelay late-binds the background manager's event
// handler to the assembled host. The manager is built before the host, while
// the mailbox delivery needs the host store; the relay closes that ordering gap
// without touching the background package.
type localBackgroundJobEventRelay struct {
	mu   sync.RWMutex
	host *localChatRuntimeHost
}

func (r *localBackgroundJobEventRelay) bind(host *localChatRuntimeHost) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.host = host
	r.mu.Unlock()
}

func (r *localBackgroundJobEventRelay) handle(event background.JobEvent) {
	if r == nil {
		return
	}
	r.mu.RLock()
	host := r.host
	r.mu.RUnlock()
	if host == nil {
		return
	}
	host.handleLocalBackgroundEvent(event)
}

// handleLocalBackgroundEvent projects only required background jobs, and only
// through the parent mailbox. Detached work is deliberately invisible to the
// parent turn; monitor ticks and detached terminals must not create durable
// notifications or historical attention rows.
func (h *localChatRuntimeHost) handleLocalBackgroundEvent(event background.JobEvent) {
	if h == nil || h.AgentMailbox == nil || h.Background == nil {
		return
	}
	jobID := strings.TrimSpace(event.JobID)
	if jobID == "" {
		return
	}
	// Output/monitor events are high-frequency and never mailbox reports.
	if !background.IsTerminalJobEvent(event.Type) {
		return
	}
	go h.projectLocalBackgroundJobTerminal(event, jobID)
}

func (h *localChatRuntimeHost) projectLocalBackgroundJobTerminal(event background.JobEvent, jobID string) {
	if h == nil || h.AgentMailbox == nil || h.Background == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), localBackgroundJobProjectionTimeout)
	defer cancel()

	job, err := h.Background.GetJob(ctx, jobID)
	if err != nil || job == nil {
		return
	}
	origin := background.JobOriginFromMetadata(job.Metadata)
	if !localBackgroundJobRequiresParentTurn(origin) {
		return
	}
	output, available, outputErr := h.Background.ReadOutputTailWithRetry(
		ctx, jobID, 16*1024, localBackgroundOutputReadAttempts, localBackgroundOutputReadDelay,
	)
	if outputErr != nil || !available {
		logpkg.Warnf("background job output unavailable; report deferred to replay: job=%s: %v", jobID, outputErr)
		return
	}
	message, terminal, err := agentmailboxadapter.BackgroundJobReport(*job, output)
	if err != nil || !terminal {
		return
	}
	if err := agentmailbox.EnqueueOrAppend(ctx, h.AgentMailbox, message); err != nil {
		logpkg.Warnf("background job mailbox delivery failed: job=%s session=%s: %v", jobID, message.ParentSessionID, err)
	}
}

// replayLocalRequiredBackgroundReports closes the crash window between a
// required job becoming terminal and its mailbox report being enqueued. The
// stable report id and generic outbox make this safe to repeat.
func (h *localChatRuntimeHost) replayLocalRequiredBackgroundReports(ctx context.Context, manager *background.Manager) {
	if h == nil || h.AgentMailbox == nil || manager == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := time.Now().Add(-localBackgroundReportReplayWindow)
	for offset := 0; offset < 10000; offset += 1000 {
		jobs, err := manager.ListJobs(ctx, background.JobFilter{Limit: 1000, Offset: offset})
		if err != nil || len(jobs) == 0 {
			return
		}
		for _, job := range jobs {
			origin := background.JobOriginFromMetadata(job.Metadata)
			if !localBackgroundJobRequiresParentTurn(origin) {
				continue
			}
			if job.FinishedAt == nil || job.FinishedAt.Before(cutoff) {
				continue
			}
			output, available, outputErr := manager.ReadOutputTailWithRetry(
				ctx, job.ID, 16*1024, localBackgroundOutputReadAttempts, localBackgroundOutputReadDelay,
			)
			if outputErr != nil || !available {
				logpkg.Warnf("background job replay deferred; output unavailable: job=%s: %v", job.ID, outputErr)
				continue
			}
			message, terminal, err := agentmailboxadapter.BackgroundJobReport(job, output)
			if err != nil || !terminal {
				continue
			}
			if err := agentmailbox.EnqueueOrAppend(ctx, h.AgentMailbox, message); err != nil {
				logpkg.Warnf("background job replay failed: job=%s session=%s: %v", job.ID, message.ParentSessionID, err)
			}
		}
		if len(jobs) < 1000 {
			return
		}
	}
}

func localBackgroundJobRequiresParentTurn(origin background.JobOrigin) bool {
	return strings.EqualFold(strings.TrimSpace(origin.FinalizationPolicy), string(background.JobPolicyRequired))
}

// disarmLocalChatSessionMonitors stops in-memory monitor timers for a closing
// session. It does not touch mailbox or job records.
func disarmLocalChatSessionMonitors(session *ChatSession) int {
	if session == nil || session.RuntimeSession == nil {
		return 0
	}
	return disarmLocalChatSessionMonitorsForHost(session.LocalRuntimeHost, session.RuntimeSession.ID)
}

func disarmLocalChatSessionMonitorsForHost(host *localChatRuntimeHost, sessionID string) int {
	if host == nil || host.Background == nil {
		return 0
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0
	}
	return host.Background.CancelSessionMonitors(sessionID)
}
