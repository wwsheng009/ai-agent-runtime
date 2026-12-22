package agentcontrol

import (
	"context"
	"errors"
	"strings"
	"time"
)

// ErrTaskFencingMismatch reports that an operation carried a fencing token that
// no longer matches the task's current claim attempt. Callers must treat the
// operation as stale and refuse to mutate task state (for example a late
// terminal result from a previous attempt).
var ErrTaskFencingMismatch = errors.New("task fencing token mismatch")

// ErrTaskFencingUnsupported reports that a workflow store cannot perform the
// requested claim-fenced lifecycle mutation atomically. A registry must not
// silently fall back to an unfenced write when a task carries an active claim.
var ErrTaskFencingUnsupported = errors.New("task fencing operation unsupported")

// ErrTaskVersionConflict reports that a mutation was based on a stale task
// version. Callers should refresh the task before retrying the operation.
var ErrTaskVersionConflict = errors.New("task version conflict")

// ErrTaskVersionUnsupported reports that a workflow store cannot atomically
// enforce the expected task version for a lifecycle mutation.
var ErrTaskVersionUnsupported = errors.New("task version fencing unsupported")

// ErrTaskLifecycleActionRequired reports that a task mutation attempted to
// bypass the workflow's controlled lifecycle actions.
var ErrTaskLifecycleActionRequired = errors.New("task lifecycle action required")

// ErrOrchestratorOwnerMismatch reports that a claim carried an orchestrator
// owner token that no longer matches the team's current durable owner lease.
// The caller is a stale orchestrator instance and must stop claiming tasks and
// applying terminal state.
var ErrOrchestratorOwnerMismatch = errors.New("orchestrator owner token mismatch")

// TaskRecord is the storage-neutral AgentControl read model for work assigned
// to an agent. Workflow implementations can project their native task state
// into this shape without moving write ownership into AgentControl yet.
type TaskRecord struct {
	ID                   string    `json:"id"`
	Workflow             string    `json:"workflow,omitempty"`
	TeamID               string    `json:"team_id,omitempty"`
	ParentTaskID         string    `json:"parent_task_id,omitempty"`
	Assignee             string    `json:"assignee,omitempty"`
	SessionID            string    `json:"session_id,omitempty"`
	Path                 string    `json:"path,omitempty"`
	Title                string    `json:"title,omitempty"`
	Summary              string    `json:"summary,omitempty"`
	Difficulty           string    `json:"difficulty,omitempty"`
	DifficultyRationale  string    `json:"difficulty_rationale,omitempty"`
	TaskType             string    `json:"task_type,omitempty"`
	TaskSubject          string    `json:"task_subject,omitempty"`
	BestEffort           bool      `json:"best_effort,omitempty"`
	RouteProvider        string    `json:"route_provider,omitempty"`
	RouteModel           string    `json:"route_model,omitempty"`
	RouteReasoningEffort string    `json:"route_reasoning_effort,omitempty"`
	RouteSource          string    `json:"route_source,omitempty"`
	RouteWarnings        []string  `json:"route_warnings,omitempty"`
	FallbackUsed         bool      `json:"fallback_used,omitempty"`
	FallbackReason       string    `json:"fallback_reason,omitempty"`
	RouteResolvedAt      time.Time `json:"route_resolved_at,omitempty"`
	RouteAttempt         int       `json:"route_attempt,omitempty"`
	Attempt              int       `json:"attempt,omitempty"`
	FencingToken         string    `json:"fencing_token,omitempty"`
	Status               string    `json:"status,omitempty"`
	Priority             int       `json:"priority,omitempty"`
	CreatedAt            time.Time `json:"created_at,omitempty"`
	UpdatedAt            time.Time `json:"updated_at,omitempty"`
}

// TaskFilter describes AgentControl task registry read filters without tying
// callers to a workflow-specific storage table.
type TaskFilter struct {
	Workflow   string
	TeamID     string
	Assignee   string
	Status     []string
	PathPrefix string
	Limit      int
}

// TaskWakeFilter identifies the workflow-scoped task wake stream a scheduler
// or orchestrator wants to consume.
type TaskWakeFilter struct {
	Workflow string
	TeamID   string
}

// TaskWakeEvent is the AgentControl-shaped task lifecycle wake event. The
// sequence is scoped by the backing workflow and filter, so callers should pair
// it with the same TaskWakeFilter when doing durable catch-up.
type TaskWakeEvent struct {
	Seq       int64     `json:"seq,omitempty"`
	Workflow  string    `json:"workflow,omitempty"`
	TeamID    string    `json:"team_id,omitempty"`
	TaskID    string    `json:"task_id,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Status    string    `json:"status,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// TaskDependencyRecord is the storage-neutral AgentControl read model for a
// task graph dependency edge.
type TaskDependencyRecord struct {
	ID          string    `json:"id,omitempty"`
	Workflow    string    `json:"workflow,omitempty"`
	TeamID      string    `json:"team_id,omitempty"`
	TaskID      string    `json:"task_id,omitempty"`
	DependsOnID string    `json:"depends_on_id,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
}

// TaskDependencyFilter describes which task graph edges to read through the
// AgentControl dependency seam.
type TaskDependencyFilter struct {
	Workflow          string
	TeamID            string
	TaskID            string
	DependsOnID       string
	IncludeDependents bool
}

// TaskGraphEvent is the storage-neutral AgentControl read model for task graph
// timeline changes. Workflow adapters can project native event streams into
// this shape before a single AgentControl task graph table exists.
type TaskGraphEvent struct {
	Seq          int64                  `json:"seq,omitempty"`
	TeamSeq      int64                  `json:"team_seq,omitempty"`
	Workflow     string                 `json:"workflow,omitempty"`
	TeamID       string                 `json:"team_id,omitempty"`
	EventType    string                 `json:"event_type,omitempty"`
	TaskID       string                 `json:"task_id,omitempty"`
	DependsOnID  string                 `json:"depends_on_id,omitempty"`
	DependencyID string                 `json:"dependency_id,omitempty"`
	Payload      map[string]interface{} `json:"payload,omitempty"`
	CreatedAt    time.Time              `json:"created_at,omitempty"`
}

// TaskGraphEventFilter describes a cursor read over AgentControl task graph
// events.
type TaskGraphEventFilter struct {
	Workflow  string
	TeamID    string
	EventType string
	AfterSeq  int64
	Limit     int
}

// TaskRegistryReader is the read side of the AgentControl task registry seam.
// Workflow-specific implementations can project their native task model into
// TaskRecord while AgentControl consumers depend only on this interface.
type TaskRegistryReader interface {
	ListAgentControlTasks(ctx context.Context, filter TaskFilter) ([]TaskRecord, error)
}

// TaskDependencyReader is the read side of the AgentControl task graph seam.
type TaskDependencyReader interface {
	ListAgentControlTaskDependencies(ctx context.Context, filter TaskDependencyFilter) ([]TaskDependencyRecord, error)
}

// TaskGraphEventReader reads task graph timeline events through the
// AgentControl task graph seam.
type TaskGraphEventReader interface {
	ListAgentControlTaskGraphEvents(ctx context.Context, filter TaskGraphEventFilter) ([]TaskGraphEvent, error)
}

// TaskWakeWatcher exposes task lifecycle wake notifications through the
// AgentControl task seam instead of a workflow-specific watcher type.
type TaskWakeWatcher interface {
	WatchAgentControlTaskWake(ctx context.Context, filter TaskWakeFilter) (<-chan TaskWakeEvent, func())
}

// TaskWakeSequencer exposes the durable high-water mark for an AgentControl
// task wake stream.
type TaskWakeSequencer interface {
	LastAgentControlTaskWakeSeq(ctx context.Context, filter TaskWakeFilter) (int64, error)
}

// TaskWakeSource is the combined watcher/sequence substrate consumed by
// orchestrators that need durable task wake semantics.
type TaskWakeSource interface {
	TaskWakeWatcher
	TaskWakeSequencer
}

// TaskStatusUpdateRequest describes a storage-neutral task status transition
// request. Workflow adapters remain responsible for mapping status strings to
// their native task lifecycle types.
type TaskStatusUpdateRequest struct {
	ID           string
	Workflow     string
	Status       string
	Summary      string
	FencingToken string
}

// TaskCreateRequest describes task creation through the AgentControl task
// registry write seam without depending on a workflow-specific task table.
type TaskCreateRequest struct {
	ID                   string
	Workflow             string
	TeamID               string
	ParentTaskID         string
	Title                string
	Goal                 string
	Difficulty           string
	DifficultyRationale  string
	TaskType             string
	TaskSubject          string
	RouteProvider        string
	RouteModel           string
	RouteReasoningEffort string
	RouteSource          string
	RouteWarnings        []string
	FallbackUsed         bool
	FallbackReason       string
	RouteResolvedAt      time.Time
	RouteAttempt         int
	Status               string
	Priority             int
	Assignee             string
	Inputs               []string
	ReadPaths            []string
	WritePaths           []string
	Deliverables         []string
	Summary              string
	ResultRef            string
}

// TaskUpdateRequest describes a full task patch through the AgentControl task
// registry write seam. Nil fields are left unchanged; non-nil string pointers
// can be empty when the backing workflow supports clearing that field.
type TaskUpdateRequest struct {
	ID                  string
	Workflow            string
	TeamID              string
	ParentTaskID        *string
	Title               *string
	Goal                *string
	Difficulty          *string
	DifficultyRationale *string
	TaskType            *string
	TaskSubject         *string
	Status              *string
	Priority            *int
	Assignee            *string
	Inputs              *[]string
	ReadPaths           *[]string
	WritePaths          *[]string
	Deliverables        *[]string
	Summary             *string
	ResultRef           *string
}

// TaskRouteAuditUpdateRequest updates the latest route audit metadata for a
// task without changing lifecycle, lease, assignee, or path-claim state.
type TaskRouteAuditUpdateRequest struct {
	ID                   string
	Workflow             string
	TeamID               string
	RouteProvider        string
	RouteModel           string
	RouteReasoningEffort string
	RouteSource          string
	RouteWarnings        []string
	FallbackUsed         bool
	FallbackReason       string
	RouteResolvedAt      time.Time
	RouteAttempt         int
}

// TaskDependencyCreateRequest describes creating a dependency edge through the
// AgentControl task graph seam without depending on a workflow-specific graph
// table.
type TaskDependencyCreateRequest struct {
	Workflow    string
	TeamID      string
	TaskID      string
	DependsOnID string
}

// TaskReadyRequest describes workflow task readiness promotion through the
// AgentControl task registry seam.
type TaskReadyRequest struct {
	Workflow string
	TeamID   string
}

// TaskReleaseRequest describes a lease release/status reset through the
// AgentControl task registry write seam.
type TaskReleaseRequest struct {
	ID       string
	Workflow string
	Status   string
	Summary  string
	// FencingToken optionally pins the release to the current claim attempt.
	// When non-empty and mismatched, the release is rejected.
	FencingToken string
}

// TaskLeaseRenewRequest describes a task lease renewal through the
// AgentControl task registry write seam.
type TaskLeaseRenewRequest struct {
	ID         string
	Workflow   string
	LeaseUntil time.Time
	// FencingToken pins the renewal to the current claim attempt. When
	// non-empty and mismatched, the renewal is rejected.
	FencingToken string
}

// TaskRetryRequest describes a retry/reclaim transition through the
// AgentControl task registry seam. The backing workflow decides how retry
// counters, leases, and assignee cleanup map to native storage.
type TaskRetryRequest struct {
	ID       string
	Workflow string
	Status   string
	Summary  string
	// ExpectedVersion fences retries to the task snapshot the caller reviewed.
	// A zero value preserves compatibility for internal reclaim flows that use
	// the claim fencing token instead.
	ExpectedVersion int64
	// FencingToken is optional. Reclaims are intentionally allowed to proceed
	// without a token (they are the forced recovery path).
	FencingToken string
}

// TaskClaimRequest describes a task claim attempt through the AgentControl
// task registry write seam.
type TaskClaimRequest struct {
	ID              string
	Workflow        string
	TeamID          string
	Assignee        string
	LeaseUntil      time.Time
	ExpectedVersion int64
	ReadPaths       []string
	WritePaths      []string
	UsePathClaims   bool
	WorkspaceRoot   string
	// OwnerID and OwnerToken fence the claim to the team's current durable
	// orchestrator owner. When OwnerToken is non-empty and does not match the
	// team's live owner lease, the claim is rejected with
	// ErrOrchestratorOwnerMismatch. When empty, the legacy unowned claim path
	// is preserved for callers that do not participate in owner leases.
	OwnerID    string
	OwnerToken string
}

// TaskTerminalUpdateRequest describes a terminal done/failed task transition
// through the AgentControl task registry write seam.
type TaskTerminalUpdateRequest struct {
	ID              string
	Workflow        string
	TeamID          string
	Status          string
	Summary         string
	ResultRef       *string
	TeammateID      string
	SkipStateUpdate bool
	// FencingToken pins the terminal transition to the current claim attempt.
	// When non-empty and mismatched, the transition is rejected.
	FencingToken string
}

// TaskBlockRequest describes a blocked task transition through the
// AgentControl task registry write seam.
type TaskBlockRequest struct {
	ID              string
	Workflow        string
	Summary         string
	TeammateID      string
	SkipStateUpdate bool
	// FencingToken pins the block transition to the current claim attempt.
	// An empty token only matches a task which has no active claim token.
	FencingToken string
}

// TaskRegistryStatusWriter is the first write-side AgentControl task seam.
// It intentionally starts with status updates so existing workflow stores can
// adopt it without moving create/claim/lease ownership in one step.
type TaskRegistryStatusWriter interface {
	UpdateAgentControlTaskStatus(ctx context.Context, request TaskStatusUpdateRequest) (*TaskRecord, error)
}

// TaskRegistryCreateWriter exposes task creation through the AgentControl task
// registry seam.
type TaskRegistryCreateWriter interface {
	CreateAgentControlTask(ctx context.Context, request TaskCreateRequest) (*TaskRecord, error)
}

// TaskRegistryUpdateWriter exposes full task patching through the
// AgentControl task registry seam.
type TaskRegistryUpdateWriter interface {
	UpdateAgentControlTask(ctx context.Context, request TaskUpdateRequest) (*TaskRecord, error)
}

// TaskDependencyCreateWriter exposes dependency edge creation through the
// AgentControl task graph seam.
type TaskDependencyCreateWriter interface {
	CreateAgentControlTaskDependency(ctx context.Context, request TaskDependencyCreateRequest) error
}

// TaskRegistryReadyWriter exposes readiness promotion through the AgentControl
// task registry seam instead of a workflow-specific task store call.
type TaskRegistryReadyWriter interface {
	MarkAgentControlTasksReady(ctx context.Context, request TaskReadyRequest) (int64, error)
}

// TaskRegistryReleaseWriter exposes task release through the AgentControl task
// registry seam while workflow stores remain responsible for native lease
// bookkeeping.
type TaskRegistryReleaseWriter interface {
	ReleaseAgentControlTask(ctx context.Context, request TaskReleaseRequest) (*TaskRecord, error)
}

// TaskRegistryLeaseRenewWriter exposes task lease renewal through the
// AgentControl task registry seam.
type TaskRegistryLeaseRenewWriter interface {
	RenewAgentControlTaskLease(ctx context.Context, request TaskLeaseRenewRequest) (*TaskRecord, error)
}

// TaskRegistryRetryWriter exposes retry/reclaim transitions through the
// AgentControl task registry seam.
type TaskRegistryRetryWriter interface {
	RetryAgentControlTask(ctx context.Context, request TaskRetryRequest) (*TaskRecord, error)
}

// TaskRegistryClaimWriter exposes task claim attempts through the AgentControl
// task registry seam. The bool reports whether the optimistic claim succeeded.
type TaskRegistryClaimWriter interface {
	ClaimAgentControlTask(ctx context.Context, request TaskClaimRequest) (*TaskRecord, bool, error)
}

// TaskRegistryTerminalWriter exposes terminal task transitions through the
// AgentControl task registry seam.
type TaskRegistryTerminalWriter interface {
	UpdateAgentControlTaskTerminal(ctx context.Context, request TaskTerminalUpdateRequest) (*TaskRecord, error)
}

// TaskRegistryBlockWriter exposes blocked task transitions through the
// AgentControl task registry seam.
type TaskRegistryBlockWriter interface {
	BlockAgentControlTask(ctx context.Context, request TaskBlockRequest) (*TaskRecord, error)
}

// TaskRegistryRouteAuditWriter exposes latest route audit updates through the
// AgentControl task seam.
type TaskRegistryRouteAuditWriter interface {
	UpdateAgentControlTaskRouteAudit(ctx context.Context, request TaskRouteAuditUpdateRequest) (*TaskRecord, error)
}

// Normalize trims string fields without changing workflow ownership.
func (r TaskRecord) Normalize() TaskRecord {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	r.ParentTaskID = strings.TrimSpace(r.ParentTaskID)
	r.Assignee = strings.TrimSpace(r.Assignee)
	r.SessionID = strings.TrimSpace(r.SessionID)
	r.Path = strings.TrimSpace(r.Path)
	r.Title = strings.TrimSpace(r.Title)
	r.Summary = strings.TrimSpace(r.Summary)
	r.Difficulty = strings.TrimSpace(r.Difficulty)
	r.DifficultyRationale = strings.TrimSpace(r.DifficultyRationale)
	r.TaskType = strings.TrimSpace(r.TaskType)
	r.TaskSubject = strings.TrimSpace(r.TaskSubject)
	r.RouteProvider = strings.TrimSpace(r.RouteProvider)
	r.RouteModel = strings.TrimSpace(r.RouteModel)
	r.RouteReasoningEffort = strings.TrimSpace(r.RouteReasoningEffort)
	r.RouteSource = strings.TrimSpace(r.RouteSource)
	r.RouteWarnings = trimStringSlice(r.RouteWarnings)
	r.FallbackReason = strings.TrimSpace(r.FallbackReason)
	r.FencingToken = strings.TrimSpace(r.FencingToken)
	r.Status = strings.TrimSpace(r.Status)
	return r
}

// Normalize trims task wake filter fields.
func (f TaskWakeFilter) Normalize() TaskWakeFilter {
	f.Workflow = strings.TrimSpace(f.Workflow)
	f.TeamID = strings.TrimSpace(f.TeamID)
	return f
}

// Normalize trims task wake event fields.
func (e TaskWakeEvent) Normalize() TaskWakeEvent {
	e.Workflow = strings.TrimSpace(e.Workflow)
	e.TeamID = strings.TrimSpace(e.TeamID)
	e.TaskID = strings.TrimSpace(e.TaskID)
	e.Kind = strings.TrimSpace(e.Kind)
	e.Status = strings.TrimSpace(e.Status)
	return e
}

// Normalize trims task dependency record fields.
func (r TaskDependencyRecord) Normalize() TaskDependencyRecord {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	r.TaskID = strings.TrimSpace(r.TaskID)
	r.DependsOnID = strings.TrimSpace(r.DependsOnID)
	return r
}

// Normalize trims task dependency filter fields.
func (f TaskDependencyFilter) Normalize() TaskDependencyFilter {
	f.Workflow = strings.TrimSpace(f.Workflow)
	f.TeamID = strings.TrimSpace(f.TeamID)
	f.TaskID = strings.TrimSpace(f.TaskID)
	f.DependsOnID = strings.TrimSpace(f.DependsOnID)
	return f
}

// Normalize trims task graph event fields.
func (e TaskGraphEvent) Normalize() TaskGraphEvent {
	e.Workflow = strings.TrimSpace(e.Workflow)
	e.TeamID = strings.TrimSpace(e.TeamID)
	e.EventType = strings.TrimSpace(e.EventType)
	e.TaskID = strings.TrimSpace(e.TaskID)
	e.DependsOnID = strings.TrimSpace(e.DependsOnID)
	e.DependencyID = strings.TrimSpace(e.DependencyID)
	return e
}

// Normalize trims task graph event filter fields.
func (f TaskGraphEventFilter) Normalize() TaskGraphEventFilter {
	f.Workflow = strings.TrimSpace(f.Workflow)
	f.TeamID = strings.TrimSpace(f.TeamID)
	f.EventType = strings.TrimSpace(f.EventType)
	return f
}

// Normalize trims string fields in a task status update request.
func (r TaskStatusUpdateRequest) Normalize() TaskStatusUpdateRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.Status = strings.TrimSpace(r.Status)
	r.Summary = strings.TrimSpace(r.Summary)
	r.FencingToken = strings.TrimSpace(r.FencingToken)
	return r
}

// Normalize trims string fields in a task creation request.
func (r TaskCreateRequest) Normalize() TaskCreateRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	r.ParentTaskID = strings.TrimSpace(r.ParentTaskID)
	r.Title = strings.TrimSpace(r.Title)
	r.Goal = strings.TrimSpace(r.Goal)
	r.Difficulty = strings.TrimSpace(r.Difficulty)
	r.DifficultyRationale = strings.TrimSpace(r.DifficultyRationale)
	r.TaskType = strings.TrimSpace(r.TaskType)
	r.TaskSubject = strings.TrimSpace(r.TaskSubject)
	r.RouteProvider = strings.TrimSpace(r.RouteProvider)
	r.RouteModel = strings.TrimSpace(r.RouteModel)
	r.RouteReasoningEffort = strings.TrimSpace(r.RouteReasoningEffort)
	r.RouteSource = strings.TrimSpace(r.RouteSource)
	r.RouteWarnings = trimStringSlice(r.RouteWarnings)
	r.FallbackReason = strings.TrimSpace(r.FallbackReason)
	r.Status = strings.TrimSpace(r.Status)
	r.Assignee = strings.TrimSpace(r.Assignee)
	r.Summary = strings.TrimSpace(r.Summary)
	r.ResultRef = strings.TrimSpace(r.ResultRef)
	return r
}

// Normalize trims string fields in a task update request.
func (r TaskUpdateRequest) Normalize() TaskUpdateRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	trimStringPtr := func(value **string) {
		if value == nil || *value == nil {
			return
		}
		trimmed := strings.TrimSpace(**value)
		*value = &trimmed
	}
	trimStringPtr(&r.ParentTaskID)
	trimStringPtr(&r.Title)
	trimStringPtr(&r.Goal)
	trimStringPtr(&r.Difficulty)
	trimStringPtr(&r.DifficultyRationale)
	trimStringPtr(&r.TaskType)
	trimStringPtr(&r.TaskSubject)
	trimStringPtr(&r.Status)
	trimStringPtr(&r.Assignee)
	trimStringPtr(&r.Summary)
	trimStringPtr(&r.ResultRef)
	r.Inputs = trimStringSlicePtr(r.Inputs)
	r.ReadPaths = trimStringSlicePtr(r.ReadPaths)
	r.WritePaths = trimStringSlicePtr(r.WritePaths)
	r.Deliverables = trimStringSlicePtr(r.Deliverables)
	return r
}

// Normalize trims string fields in a dependency creation request.
func (r TaskDependencyCreateRequest) Normalize() TaskDependencyCreateRequest {
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	r.TaskID = strings.TrimSpace(r.TaskID)
	r.DependsOnID = strings.TrimSpace(r.DependsOnID)
	return r
}

// Normalize trims string fields in a readiness promotion request.
func (r TaskReadyRequest) Normalize() TaskReadyRequest {
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	return r
}

// Normalize trims string fields in a task release request.
func (r TaskReleaseRequest) Normalize() TaskReleaseRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.Status = strings.TrimSpace(r.Status)
	r.Summary = strings.TrimSpace(r.Summary)
	r.FencingToken = strings.TrimSpace(r.FencingToken)
	return r
}

// Normalize trims string fields in a task lease renewal request.
func (r TaskLeaseRenewRequest) Normalize() TaskLeaseRenewRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.FencingToken = strings.TrimSpace(r.FencingToken)
	return r
}

// Normalize trims string fields in a task retry request.
func (r TaskRetryRequest) Normalize() TaskRetryRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.Status = strings.TrimSpace(r.Status)
	r.Summary = strings.TrimSpace(r.Summary)
	r.FencingToken = strings.TrimSpace(r.FencingToken)
	return r
}

// Normalize trims string fields in a task claim request.
func (r TaskClaimRequest) Normalize() TaskClaimRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	r.Assignee = strings.TrimSpace(r.Assignee)
	r.WorkspaceRoot = strings.TrimSpace(r.WorkspaceRoot)
	r.OwnerID = strings.TrimSpace(r.OwnerID)
	r.OwnerToken = strings.TrimSpace(r.OwnerToken)
	return r
}

// Normalize trims string fields in a terminal task update request.
func (r TaskTerminalUpdateRequest) Normalize() TaskTerminalUpdateRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	r.Status = strings.TrimSpace(r.Status)
	r.Summary = strings.TrimSpace(r.Summary)
	r.TeammateID = strings.TrimSpace(r.TeammateID)
	r.FencingToken = strings.TrimSpace(r.FencingToken)
	return r
}

// Normalize trims string fields in a task block request.
func (r TaskBlockRequest) Normalize() TaskBlockRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.Summary = strings.TrimSpace(r.Summary)
	r.TeammateID = strings.TrimSpace(r.TeammateID)
	r.FencingToken = strings.TrimSpace(r.FencingToken)
	return r
}

// Normalize trims string fields in a route audit update request.
func (r TaskRouteAuditUpdateRequest) Normalize() TaskRouteAuditUpdateRequest {
	r.ID = strings.TrimSpace(r.ID)
	r.Workflow = strings.TrimSpace(r.Workflow)
	r.TeamID = strings.TrimSpace(r.TeamID)
	r.RouteProvider = strings.TrimSpace(r.RouteProvider)
	r.RouteModel = strings.TrimSpace(r.RouteModel)
	r.RouteReasoningEffort = strings.TrimSpace(r.RouteReasoningEffort)
	r.RouteSource = strings.TrimSpace(r.RouteSource)
	r.RouteWarnings = trimStringSlice(r.RouteWarnings)
	r.FallbackReason = strings.TrimSpace(r.FallbackReason)
	return r
}

func trimStringSlicePtr(values *[]string) *[]string {
	if values == nil {
		return nil
	}
	trimmed := trimStringSlice(*values)
	return &trimmed
}

func trimStringSlice(values []string) []string {
	if values == nil {
		return nil
	}
	trimmed := make([]string, 0, len(values))
	for _, value := range values {
		trimmed = append(trimmed, strings.TrimSpace(value))
	}
	return trimmed
}
