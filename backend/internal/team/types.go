package team

import (
	"encoding/json"
	"strings"
	"time"
)

// RunStatus is the scheduler's state of a Run, derived from team_runs.
type RunStatus string

const (
	RunStatusActive             RunStatus = "active"
	RunStatusPaused             RunStatus = "paused"
	RunStatusDone               RunStatus = "done"
	RunStatusFailed             RunStatus = "failed"
	RunStatusPartiallyCompleted RunStatus = "partially_completed"
	RunStatusCanceled           RunStatus = "canceled"
)

// IsTerminalRunStatus reports whether a Run can no longer schedule work.
func IsTerminalRunStatus(status RunStatus) bool {
	switch status {
	case RunStatusDone, RunStatusFailed, RunStatusPartiallyCompleted, RunStatusCanceled:
		return true
	default:
		return false
	}
}

// RunWorkerState represents a Run worker's current availability.
type RunWorkerState string

const (
	RunWorkerStateIdle    RunWorkerState = "idle"
	RunWorkerStateBusy    RunWorkerState = "busy"
	RunWorkerStateBlocked RunWorkerState = "blocked"
	RunWorkerStateOffline RunWorkerState = "offline"
)

// TaskStatus represents the lifecycle state of a task.
type TaskStatus string

const (
	TaskStatusPending   TaskStatus = "pending"
	TaskStatusReady     TaskStatus = "ready"
	TaskStatusRunning   TaskStatus = "running"
	TaskStatusBlocked   TaskStatus = "blocked"
	TaskStatusDone      TaskStatus = "done"
	TaskStatusFailed    TaskStatus = "failed"
	TaskStatusCancelled TaskStatus = "cancelled"
	// TaskStatusReclaimPending marks a task whose lease expired and is waiting
	// for the reclaim grace window before being returned to the ready queue.
	TaskStatusReclaimPending TaskStatus = "reclaim_pending"
)

// IsTerminalTaskStatus reports whether a task can no longer transition. It is
// the task-level counterpart of IsTerminalRunStatus and is shared by the
// terminal-team reconciliation (terminal_state.go) and the team_wait
// obligation ledger view (plan §C3-4 / AC-P2-4g).
func IsTerminalTaskStatus(status TaskStatus) bool {
	switch status {
	case TaskStatusDone, TaskStatusFailed, TaskStatusCancelled:
		return true
	default:
		return false
	}
}

const (
	TaskDifficultyEasy   = "easy"
	TaskDifficultyNormal = "normal"
	TaskDifficultyHard   = "hard"
	TaskDifficultyExpert = "expert"
)

// NormalizeTaskDifficulty canonicalizes task difficulty metadata.
func NormalizeTaskDifficulty(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", true
	case TaskDifficultyEasy:
		return TaskDifficultyEasy, true
	case TaskDifficultyNormal:
		return TaskDifficultyNormal, true
	case TaskDifficultyHard:
		return TaskDifficultyHard, true
	case TaskDifficultyExpert:
		return TaskDifficultyExpert, true
	default:
		return "", false
	}
}

// PathClaimMode indicates whether a path is claimed for read or write.
type PathClaimMode string

const (
	PathClaimRead  PathClaimMode = "read"
	PathClaimWrite PathClaimMode = "write"
)

// RunRecord is the scheduler's runtime view of TeamRun. It is derived from the
// same team_runs row and frozen snapshot, not a second resource or identity.
type RunRecord struct {
	ID                      string          `json:"id"`
	WorkspaceID             string          `json:"workspace_id"`
	LeadSessionID           string          `json:"lead_session_id"`
	Status                  RunStatus       `json:"status"`
	Strategy                string          `json:"strategy"`
	MaxTeammates            int             `json:"max_teammates"`
	MaxConcurrency          int             `json:"max_concurrency"`
	MaxWriters              int             `json:"max_writers"`
	CreatedAt               time.Time       `json:"created_at"`
	UpdatedAt               time.Time       `json:"updated_at"`
	ExecutionPromptSnapshot json.RawMessage `json:"-"`
	ExecutionPromptChecksum string          `json:"-"`
}

// RunWorker is a logical worker owned by a Run. SessionID binds its execution
// container; the worker and its Session do not have the same lifecycle.
type RunWorker struct {
	ID            string         `json:"id"`
	TeamID        string         `json:"run_id"`
	Name          string         `json:"name"`
	MemberKey     string         `json:"member_key"`
	SessionID     string         `json:"session_id"`
	State         RunWorkerState `json:"state"`
	LastHeartbeat time.Time      `json:"last_heartbeat"`
	Capabilities  []string       `json:"capabilities"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

// Task represents a unit of work assigned to a Run worker.
type Task struct {
	ID                  string     `json:"id"`
	TeamID              string     `json:"run_id"`
	ParentTaskID        *string    `json:"parent_task_id,omitempty"`
	Title               string     `json:"title"`
	Goal                string     `json:"goal"`
	Difficulty          string     `json:"difficulty,omitempty"`
	DifficultyRationale string     `json:"difficulty_rationale,omitempty"`
	TaskType            string     `json:"task_type,omitempty"`
	TaskSubject         string     `json:"task_subject,omitempty"`
	BestEffort          bool       `json:"best_effort,omitempty"`
	Inputs              []string   `json:"inputs,omitempty"`
	Status              TaskStatus `json:"status"`
	Priority            int        `json:"priority"`
	Assignee            *string    `json:"assignee,omitempty"`
	LeaseUntil          *time.Time `json:"lease_until,omitempty"`
	RetryCount          int        `json:"retry_count"`
	ReadPaths           []string   `json:"read_paths,omitempty"`
	WritePaths          []string   `json:"write_paths,omitempty"`
	Deliverables        []string   `json:"deliverables,omitempty"`
	Summary             string     `json:"summary,omitempty"`
	ResultRef           *string    `json:"result_ref,omitempty"`
	Version             int64      `json:"version"`
	Attempt             int        `json:"attempt"`
	FencingToken        string     `json:"fencing_token,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

// TaskExecutionRoute describes the model route selected for a single task run.
type TaskExecutionRoute struct {
	Difficulty          string    `json:"difficulty,omitempty"`
	DifficultySource    string    `json:"difficulty_source,omitempty"`
	DifficultyRationale string    `json:"difficulty_rationale,omitempty"`
	TaskType            string    `json:"task_type,omitempty"`
	TaskSubject         string    `json:"task_subject,omitempty"`
	Provider            string    `json:"provider,omitempty"`
	Model               string    `json:"model,omitempty"`
	ReasoningEffort     string    `json:"reasoning_effort,omitempty"`
	Source              string    `json:"source,omitempty"`
	Warnings            []string  `json:"warnings,omitempty"`
	FallbackUsed        bool      `json:"fallback_used,omitempty"`
	FallbackReason      string    `json:"fallback_reason,omitempty"`
	ResolvedAt          time.Time `json:"resolved_at,omitempty"`
	Attempt             int       `json:"attempt,omitempty"`
	Error               string    `json:"error,omitempty"`
}

// Clone returns a defensive copy of TaskExecutionRoute.
func (r *TaskExecutionRoute) Clone() *TaskExecutionRoute {
	if r == nil {
		return nil
	}
	clone := *r
	clone.Warnings = append([]string(nil), r.Warnings...)
	return &clone
}

// TaskRouteAudit records the route decision associated with a task execution.
type TaskRouteAudit struct {
	TeamID     string              `json:"team_id,omitempty"`
	AgentID    string              `json:"agent_id,omitempty"`
	TaskID     string              `json:"task_id,omitempty"`
	SessionID  string              `json:"session_id,omitempty"`
	Route      *TaskExecutionRoute `json:"route,omitempty"`
	Strict     bool                `json:"strict,omitempty"`
	Disabled   bool                `json:"disabled,omitempty"`
	RecordedAt time.Time           `json:"recorded_at,omitempty"`
	Error      string              `json:"error,omitempty"`
}

// Clone returns a defensive copy of TaskRouteAudit.
func (a TaskRouteAudit) Clone() TaskRouteAudit {
	a.Route = a.Route.Clone()
	return a
}

// MailMessage represents a message exchanged inside the team mailbox.
type MailMessage struct {
	ID                string                 `json:"id"`
	Seq               int64                  `json:"seq,omitempty"`
	ControlSeq        int64                  `json:"control_seq,omitempty"`
	GlobalSeq         int64                  `json:"global_seq,omitempty"`
	SessionMailboxSeq int64                  `json:"session_mailbox_seq,omitempty"`
	TeamID            string                 `json:"team_id"`
	FromAgent         string                 `json:"from_agent"`
	ToAgent           string                 `json:"to_agent"`
	TaskID            *string                `json:"task_id,omitempty"`
	Kind              string                 `json:"kind"`
	Body              string                 `json:"body"`
	Metadata          map[string]interface{} `json:"metadata,omitempty"`
	CreatedAt         time.Time              `json:"created_at"`
	AckedAt           *time.Time             `json:"acked_at,omitempty"`
}

// MailReceipt records that an agent has acknowledged a mailbox message.
type MailReceipt struct {
	MessageID string    `json:"message_id"`
	TeamID    string    `json:"team_id"`
	AgentID   string    `json:"agent_id"`
	AckedAt   time.Time `json:"acked_at"`
}

// PathClaim describes a claimed filesystem path for a task.
type PathClaim struct {
	ID           string        `json:"id"`
	TeamID       string        `json:"team_id"`
	TaskID       string        `json:"task_id"`
	OwnerAgentID string        `json:"owner_agent_id"`
	Path         string        `json:"path"`
	Mode         PathClaimMode `json:"mode"`
	LeaseUntil   time.Time     `json:"lease_until"`
}

// TaskDependency describes an edge in the task DAG.
type TaskDependency struct {
	ID          string    `json:"id,omitempty"`
	TaskID      string    `json:"task_id"`
	DependsOnID string    `json:"depends_on_id"`
	CreatedAt   time.Time `json:"created_at"`
}

// TaskDependencyFilter allows filtering task dependency graph edges.
type TaskDependencyFilter struct {
	TaskID            string
	DependsOnID       string
	IncludeDependents bool
}

// TaskGraphEvent describes a task-related team event with a global graph
// sequence when the backing store can provide one.
type TaskGraphEvent struct {
	Seq       int64                  `json:"seq,omitempty"`
	TeamSeq   int64                  `json:"team_seq,omitempty"`
	Workflow  string                 `json:"workflow,omitempty"`
	TeamID    string                 `json:"team_id"`
	Type      string                 `json:"type"`
	Payload   map[string]interface{} `json:"payload,omitempty"`
	CreatedAt time.Time              `json:"created_at"`
}

// TaskGraphEventFilter describes a cursor read over task-related graph events.
type TaskGraphEventFilter struct {
	Workflow  string
	TeamID    string
	EventType string
	AfterSeq  int64
	Limit     int
}

// RunFilter selects scheduler runtime views from the Run store.
type RunFilter struct {
	WorkspaceID string
	Status      RunStatus
	Limit       int
}

// TaskFilter allows filtering tasks in the store.
type TaskFilter struct {
	TeamID       string
	Status       []TaskStatus
	Assignee     *string
	ParentTaskID *string
	Limit        int
}

// MailFilter allows filtering mailbox messages.
type MailFilter struct {
	TeamID           string
	AfterSeq         int64
	FromAgent        string
	ToAgent          string
	TaskID           string
	Kind             string
	UnreadOnly       bool
	IncludeBroadcast bool
	Since            *time.Time
	Limit            int
}

// Conflict describes a path claim conflict.
type Conflict struct {
	Path           string        `json:"path"`
	ExistingPath   string        `json:"existing_path"`
	ExistingOwner  string        `json:"existing_owner"`
	ExistingTaskID string        `json:"existing_task_id"`
	ExistingMode   PathClaimMode `json:"existing_mode"`
}

// Assignment links a task with the Run worker chosen to work on it.
type Assignment struct {
	Task   Task      `json:"task"`
	Worker RunWorker `json:"worker"`
}

// LeaseReclaim describes a reclaimed task lease.
type LeaseReclaim struct {
	Task               Task       `json:"task"`
	PreviousAssignee   string     `json:"previous_assignee,omitempty"`
	PreviousLeaseUntil *time.Time `json:"previous_lease_until,omitempty"`
}
