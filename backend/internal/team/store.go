package team

import (
	"context"
	"time"
)

// StoreConfig controls the persistence settings for the team store.
type StoreConfig struct {
	Path string
	DSN  string

	// ArtifactRoot stores Team Run artifact content outside SQLite. When it is
	// empty and Path is file-backed, the store derives a sibling directory so
	// the default runtime layout remains self-contained.
	ArtifactRoot string

	// Artifact limits are byte/count/duration bounds, not targets. Zero values
	// use the package defaults.
	ArtifactMaxBytes           int64
	ArtifactMaxRunBytes        int64
	ArtifactStandardRetention  time.Duration
	ArtifactEphemeralRetention time.Duration
}

// TaskDependencyReaderStore exposes full dependency edge records for stores
// that can return graph metadata beyond the legacy id-only dependency APIs.
type TaskDependencyReaderStore interface {
	ListTaskDependencyRecords(ctx context.Context, filter TaskDependencyFilter) ([]TaskDependency, error)
}

// TaskGraphEventReaderStore exposes a global task graph event cursor for
// stores that can read task-related team events across teams.
type TaskGraphEventReaderStore interface {
	ListTaskGraphEvents(ctx context.Context, filter TaskGraphEventFilter) ([]TaskGraphEvent, error)
}

// TeamEventSequenceStore exposes the durable high-water mark for team events.
type TeamEventSequenceStore interface {
	LastTeamEventSeq(ctx context.Context, teamID string) (int64, error)
}

// Store owns Template management and Run-owned runtime data. Product and
// scheduling reads share this boundary; neither is an optional legacy surface.
// Execution admission and host-dependent features have separate contracts.
type Store interface {
	Close() error

	CreateTeamTemplate(ctx context.Context, request TeamTemplateCreateRequest) (*TeamTemplate, error)
	GetTeamTemplate(ctx context.Context, ownerID, templateID string) (*TeamTemplate, error)
	ListTeamTemplates(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamTemplate, error)
	UpdateTeamTemplate(ctx context.Context, request TeamTemplateUpdateRequest) (*TeamTemplate, error)
	CreateTeamRunDraft(ctx context.Context, request TeamRunCreateRequest) (*TeamRun, error)
	GetTeamRun(ctx context.Context, ownerID, runID string) (*TeamRun, error)
	ListTeamRuns(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamRun, error)

	// Owner/workspace-scoped execution reads use the same Run ID and rows as
	// the scheduler. A draft has no execution tasks or workers yet.
	ListTeamRunTasks(ctx context.Context, ownerID, workspaceID, runID string, filter TaskFilter) ([]Task, error)
	ListTeamRunWorkers(ctx context.Context, ownerID, workspaceID, runID string) ([]RunWorker, error)

	CreateRun(ctx context.Context, team RunRecord) (string, error)
	GetRun(ctx context.Context, id string) (*RunRecord, error)
	ListRuns(ctx context.Context, filter RunFilter) ([]RunRecord, error)
	UpdateRunStatus(ctx context.Context, id string, status RunStatus) error
	ListRunIDs(ctx context.Context) ([]string, error)

	UpsertRunWorker(ctx context.Context, teammate RunWorker) (string, error)
	GetRunWorker(ctx context.Context, id string) (*RunWorker, error)
	ListRunWorkers(ctx context.Context, teamID string) ([]RunWorker, error)
	UpdateRunWorkerState(ctx context.Context, id string, state RunWorkerState) error
	UpdateRunWorkerHeartbeat(ctx context.Context, id string, heartbeat time.Time) error

	AcquireOrchestratorLease(ctx context.Context, lease OrchestratorLease, leaseTTL time.Duration) (*OrchestratorLease, bool, error)
	RecoverRunWorkers(ctx context.Context, lease OrchestratorLease) error
	RenewOrchestratorLease(ctx context.Context, teamID, ownerID, token string, leaseTTL time.Duration) (bool, error)
	MarkOrchestratorTickSuccess(ctx context.Context, teamID, token string) error
	ReleaseOrchestratorLease(ctx context.Context, teamID, ownerID, token string) error
	GetOrchestratorLease(ctx context.Context, teamID string) (*OrchestratorLease, error)
	ValidateOrchestratorOwner(ctx context.Context, teamID, ownerID, token string) (bool, error)

	CreateTask(ctx context.Context, task Task) (string, error)
	GetTask(ctx context.Context, id string) (*Task, error)
	ListTasks(ctx context.Context, filter TaskFilter) ([]Task, error)
	UpdateTask(ctx context.Context, task Task) error
	UpdateTaskStatus(ctx context.Context, id string, status TaskStatus, summary string) error
	IncrementTaskRetry(ctx context.Context, id string) error
	MarkReadyTasks(ctx context.Context, teamID string) (int64, error)
	ClaimTask(ctx context.Context, id string, assignee string, leaseUntil time.Time, expectedVersion int64) (bool, error)
	ClaimTaskWithPathClaims(ctx context.Context, task Task, assignee string, leaseUntil time.Time, workspaceRoot string) (bool, error)
	RenewTaskLease(ctx context.Context, id string, leaseUntil time.Time) error
	// Reclaim transitions are required atomic Store operations; lease recovery
	// must not degrade to separate status, lease, or path-claim writes.
	MarkTaskReclaimPendingWithFencing(ctx context.Context, id string, reclaimAt time.Time, summary, fencingToken string) error
	ReclaimExpiredPendingTaskWithFencing(ctx context.Context, id string, graceCutoff time.Time, expectedVersion int64, fencingToken string) error
	ReleaseTask(ctx context.Context, id string, status TaskStatus) error
	BlockTask(ctx context.Context, id string, summary string) error

	AddTaskDependency(ctx context.Context, taskID, dependsOnID string) error
	ListTaskDependencies(ctx context.Context, taskID string) ([]string, error)
	ListTaskDependents(ctx context.Context, taskID string) ([]string, error)

	InsertMail(ctx context.Context, message MailMessage) (string, error)
	ListMail(ctx context.Context, filter MailFilter) ([]MailMessage, error)
	AckMail(ctx context.Context, teamID, messageID string, ackedAt time.Time) error
	RecordMailReceipt(ctx context.Context, receipt MailReceipt) error
	ListMailReceipts(ctx context.Context, teamID, messageID string) ([]MailReceipt, error)

	ListPathClaims(ctx context.Context, teamID string) ([]PathClaim, error)
	CreatePathClaims(ctx context.Context, claims []PathClaim) error
	ReleasePathClaimsByTask(ctx context.Context, taskID string) error
	RenewPathClaimsByTask(ctx context.Context, taskID string, leaseUntil time.Time) error
	DeleteExpiredPathClaims(ctx context.Context, teamID string, asOf time.Time) (int64, error)

	AppendTeamEvent(ctx context.Context, event TeamEvent) (int64, error)
	ListTeamEvents(ctx context.Context, filter TeamEventFilter) ([]TeamEventRecord, error)
}
