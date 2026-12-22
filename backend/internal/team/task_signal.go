package team

import "time"

const (
	TaskSignalTaskCreated      = "task.created"
	TaskSignalTaskUpdated      = "task.updated"
	TaskSignalTaskStatus       = "task.status"
	TaskSignalTaskRetry        = "task.retry"
	TaskSignalTasksMarkedReady = "tasks.ready"
	TaskSignalTaskClaimed      = "task.claimed"
	TaskSignalTaskLeaseRenewed = "task.lease_renewed"
	TaskSignalTaskReleased     = "task.released"
	TaskSignalTaskBlocked      = "task.blocked"
)

// TaskSignal describes one task lifecycle change written to the unified
// AgentControl wake registry. It is intentionally separate from MailMessage so
// scheduler wakeups do not pollute user-visible mailbox counts or unread state.
type TaskSignal struct {
	Seq       int64      `json:"seq,omitempty"`
	TeamSeq   int64      `json:"team_seq,omitempty"`
	Workflow  string     `json:"workflow,omitempty"`
	TeamID    string     `json:"team_id"`
	TaskID    string     `json:"task_id,omitempty"`
	Kind      string     `json:"kind"`
	Status    TaskStatus `json:"status,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}
