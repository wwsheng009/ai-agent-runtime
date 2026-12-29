package background

import (
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/outputdrain"
)

// RestartPolicy describes how a job should be handled after a process restart.
type RestartPolicy string

const (
	RestartPolicyFail  RestartPolicy = "fail"
	RestartPolicyRerun RestartPolicy = "rerun"
)

// JobStatus describes the lifecycle state of a background job.
type JobStatus string

const (
	StatusPending   JobStatus = "pending"
	StatusRunning   JobStatus = "running"
	StatusCompleted JobStatus = "completed"
	StatusFailed    JobStatus = "failed"
	StatusTimedOut  JobStatus = "timed_out"
	StatusCancelled JobStatus = "cancelled"
	StatusOrphaned  JobStatus = "orphaned"
	// StatusInterrupted marks a job whose owning process exited before the job
	// finished. Interrupted jobs are terminal and are never auto-resumed by a
	// later runtime instance (2026-09-28: pending jobs used to be re-queued on
	// every manager start and ran days later).
	StatusInterrupted JobStatus = "interrupted"
	// StatusExpired marks a queued job that exceeded its queue deadline
	// (P1 queue TTL: expired jobs are terminal and never dispatched).
	StatusExpired JobStatus = "expired"
	// StatusAbandoned marks a job the user explicitly gave up on.
	StatusAbandoned JobStatus = "abandoned"
	// StatusPaused marks a queued job the user put on hold. Paused is the one
	// non-terminal status that is not progressing: it is neither dispatched nor
	// expired until it is resumed (2026-09-28, P3).
	StatusPaused JobStatus = "paused"
)

// StartupProbeType identifies the generic probe used to accept a started process.
type StartupProbeType string

const (
	StartupProbeNone    StartupProbeType = "none"
	StartupProbeProcess StartupProbeType = "process"
	StartupProbeTCP     StartupProbeType = "tcp"
	StartupProbeHTTP    StartupProbeType = "http"
)

// StartupAcceptance configures the process-start acceptance gate. TCP and HTTP
// probes are caller-supplied infrastructure checks; the runtime does not infer
// application ports, endpoints, or provider-specific semantics.
type StartupAcceptance struct {
	Probe         StartupProbeType `json:"probe,omitempty"`
	GracePeriodMs int              `json:"grace_period_ms,omitempty"`
	TimeoutMs     int              `json:"timeout_ms,omitempty"`
	Address       string           `json:"address,omitempty"`
	URL           string           `json:"url,omitempty"`
}

// BackgroundTaskArgs describes background task submission.
type BackgroundTaskArgs struct {
	Command       string             `json:"command"`
	Cwd           string             `json:"cwd,omitempty"`
	TimeoutSec    int                `json:"timeout_sec,omitempty"`
	Priority      int                `json:"priority,omitempty"`
	RestartPolicy RestartPolicy      `json:"restart_policy,omitempty"`
	Startup       *StartupAcceptance `json:"startup_acceptance,omitempty"`
	// Interactive opens a long-lived session whose stdin stays open for
	// write_stdin instead of a fire-and-forget command job (2026-10-11).
	Interactive bool `json:"interactive,omitempty"`
	// TTY requests a PTY; platforms without ConPTY fall back to a pipe.
	TTY  bool `json:"tty,omitempty"`
	Cols int  `json:"cols,omitempty"`
	Rows int  `json:"rows,omitempty"`
}

// BackgroundTaskResult reports a submitted job.
type BackgroundTaskResult struct {
	JobID         string        `json:"job_id"`
	Status        string        `json:"status"`
	Message       string        `json:"message,omitempty"`
	RestartPolicy RestartPolicy `json:"restart_policy,omitempty"`
	// FinalizationPolicy / parent identity are echoed from the submission so the
	// model can see whether this job gates the current turn and which logical
	// episode will be resumed.
	FinalizationPolicy JobFinalizationPolicy `json:"finalization_policy,omitempty"`
	ParentTurnID       string                `json:"parent_turn_id,omitempty"`
	ParentEpisodeID    string                `json:"parent_episode_id,omitempty"`
	LaunchState        string                `json:"launch_state,omitempty"`
	HealthcheckState   string                `json:"healthcheck_state,omitempty"`
	StartupProbe       string                `json:"startup_probe,omitempty"`
	StartupGraceMs     int64                 `json:"startup_grace_ms,omitempty"`
	// AlreadyOpen reports that an interactive job_start with the same command
	// returned the live session instead of starting a new process (explicit
	// reuse marker, 2026-10-14). A different command while the slot is occupied
	// is rejected with an explicit busy result instead.
	AlreadyOpen bool `json:"already_open,omitempty"`
}

// TaskOutputArgs reads task output from an offset.
type TaskOutputArgs struct {
	JobID  string `json:"job_id"`
	Offset int64  `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// TaskOutputResult returns output chunk information.
type TaskOutputResult struct {
	JobID               string `json:"job_id"`
	Status              string `json:"status"`
	Output              string `json:"output,omitempty"`
	NextOffset          int64  `json:"next_offset"`
	TotalOutputBytes    int64  `json:"total_output_bytes"`
	OutputBaseOffset    int64  `json:"output_base_offset"` // earliest byte still readable in memory-only mode
	ExitCode            *int   `json:"exit_code,omitempty"`
	Message             string `json:"message,omitempty"`
	ErrorCode           string `json:"error_code,omitempty"`
	TimeoutRequestedMs  int64  `json:"timeout_requested_ms,omitempty"`
	TimeoutEffectiveMs  int64  `json:"timeout_effective_ms,omitempty"`
	TimeoutSource       string `json:"timeout_source,omitempty"`
	CancelSource        string `json:"cancel_source,omitempty"`
	WatchdogState       string `json:"watchdog_state,omitempty"`
	WatchdogErrorCode   string `json:"watchdog_error_code,omitempty"`
	LaunchAttempt       int    `json:"launch_attempt,omitempty"`
	LaunchMaxAttempts   int    `json:"launch_max_attempts,omitempty"`
	ProcessState        string `json:"process_state,omitempty"`
	HeartbeatAgeMs      int64  `json:"heartbeat_age_ms,omitempty"`
	LastOutputAt        string `json:"last_output_at,omitempty"`
	QuietForMs          int64  `json:"quiet_for_ms,omitempty"`
	RecoveryAttempt     int    `json:"recovery_attempt,omitempty"`
	RecoveryMaxAttempts int    `json:"recovery_max_attempts,omitempty"`
	NextRecoveryAt      string `json:"next_recovery_at,omitempty"`
	LaunchState         string `json:"launch_state,omitempty"`
	ProcessStarted      bool   `json:"process_started,omitempty"`
	ProcessAlive        *bool  `json:"process_alive,omitempty"`
	StartupProbe        string `json:"startup_probe,omitempty"`
	StartupGraceMs      int64  `json:"startup_grace_ms,omitempty"`
	StartupAcceptedAt   string `json:"startup_accepted_at,omitempty"`
	HealthcheckState    string `json:"healthcheck_state,omitempty"`
	HealthcheckError    string `json:"healthcheck_error,omitempty"`
	// QueuePosition is the 1-based position of a pending job in the dispatch
	// queue (0 when the job is not queued). ActiveJobs is the number of jobs
	// currently occupying a scheduling slot, MaxConcurrent the configured
	// capacity. SchedulerState is one of dispatched/queued/saturated/
	// recovering for pending jobs; NextAction gives the caller actionable
	// guidance (poll again, wait for a slot, or recover).
	QueuePosition  int    `json:"queue_position,omitempty"`
	ActiveJobs     int    `json:"active_jobs,omitempty"`
	MaxConcurrent  int    `json:"max_concurrent,omitempty"`
	SchedulerState string `json:"scheduler_state,omitempty"`
	NextAction     string `json:"next_action,omitempty"`
	// QueuedAt / DeadlineAt expose the queue window for pending jobs
	// (2026-09-28): a pending job past DeadlineAt becomes terminal "expired".
	QueuedAt   string `json:"queued_at,omitempty"`
	DeadlineAt string `json:"deadline_at,omitempty"`
	// Interactive session fields (2026-10-11): write_stdin exchanges report the
	// wait condition and the caller's next output offset.
	Interactive   bool   `json:"interactive,omitempty"`
	TTY           bool   `json:"tty,omitempty"`
	WaitCondition string `json:"wait_condition,omitempty"`
	WaitedMs      int64  `json:"waited_ms,omitempty"`
	// Terminal output drain observability. LateOutputCount is the number of
	// bytes a producer wrote after the terminal drain boundary; they were
	// discarded rather than attached to the settled result.
	OutputDrainedAt     string `json:"output_drained_at,omitempty"`
	LateOutputCount     int64  `json:"late_output_count,omitempty"`
	LateOutputDiscarded bool   `json:"late_output_discarded,omitempty"`
	// OutputDrain is the versioned ledger behind the legacy fields above.
	// Version increments on every late-write decision; Phase distinguishes
	// absorbing/draining/drained/late_discarded.
	OutputDrain *outputdrain.Ledger `json:"output_drain,omitempty"`
	OSPID       *int                `json:"os_pid,omitempty"`
	CPUPercent  *float64            `json:"cpu_percent,omitempty"`
	RSSKB       *int64              `json:"rss_kb,omitempty"`
}

// JobFilter filters background job queries.
type JobFilter struct {
	SessionID      string
	RequiredTurnID string
	Status         []JobStatus
	Limit          int
	Offset         int
}

// Job captures a background command execution.
type Job struct {
	ID            string
	SessionID     string
	Kind          string
	Command       string
	Cwd           string
	Priority      int
	RestartPolicy RestartPolicy
	Status        JobStatus
	Message       string
	CreatedAt     time.Time
	StartedAt     *time.Time
	FinishedAt    *time.Time
	ExitCode      *int
	LogPath       string
	Metadata      map[string]interface{}
	// StateVersion is the optimistic-concurrency version of the persisted row.
	// Writers present the version they last read; stale writers are rejected so
	// terminal states cannot be overwritten (2026-09-28).
	StateVersion int64
	// OwnerInstanceID identifies the runtime instance that submitted the job.
	// Empty means "unowned" (legacy rows): any instance may recover it.
	OwnerInstanceID string
	// LeaseExpiresAt is the ownership deadline, refreshed by the owner's
	// heartbeat loop. A job whose lease expired may be recovered (interrupted /
	// orphaned) by another instance; a live lease must be left untouched.
	LeaseExpiresAt *time.Time
	// QueuedAt / DeadlineAt bound how long a pending job may wait to be
	// dispatched before it becomes terminal "expired".
	QueuedAt   *time.Time
	DeadlineAt *time.Time
	// Interactive marks a long-lived session whose stdin stays open for
	// write_stdin; TTY reports whether it runs behind a PTY (2026-10-11).
	Interactive bool `json:"interactive,omitempty"`
	TTY         bool `json:"tty,omitempty"`
	Cols        int  `json:"cols,omitempty"`
	Rows        int  `json:"rows,omitempty"`
}

// TerminalOpenArgs opens a long-lived interactive session (2026-10-11).
type TerminalOpenArgs struct {
	Command    string
	Cwd        string
	TTY        bool
	Cols       int
	Rows       int
	TimeoutSec int
	YieldMs    int
}

// TerminalReadResult reports one write_stdin exchange. Offset is the buffer
// position the returned Output starts at; NextOffset is what the caller passes
// to task_output next (the single authoritative cursor, 2026-10-11).
type TerminalReadResult struct {
	JobID         string `json:"job_id"`
	Status        string `json:"status"`
	Output        string `json:"output,omitempty"`
	Offset        int64  `json:"offset"`
	NextOffset    int64  `json:"next_offset"`
	WaitCondition string `json:"wait_condition,omitempty"`
	WaitedMs      int64  `json:"waited_ms,omitempty"`
	Exited        bool   `json:"exited,omitempty"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	Message       string `json:"message,omitempty"`
	// Resource metrics of the session process (2026-10-11).
	OSPID      *int     `json:"os_pid,omitempty"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	RSSKB      *int64   `json:"rss_kb,omitempty"`
}

// RuntimeInstance captures a live runtime process that owns background work.
// Ownership is lease-based: only the owner instance may schedule or rewrite a
// job while it keeps heartbeating (2026-09-28).
type RuntimeInstance struct {
	ID          string
	PID         int
	Host        string
	StartedAt   time.Time
	HeartbeatAt time.Time
	State       string
}
