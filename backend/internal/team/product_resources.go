package team

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// TeamRunSnapshotSchemaVersion is the current version of the configuration
	// envelope persisted for a product Team Run. v6 uses the single Team
	// Template naming (template_id/template_version/template_config and
	// template_revision_id/template_content_hash) with embedded member
	// RoleSpecs; migration 48 rewrites all v5 snapshots in place.
	TeamRunSnapshotSchemaVersion     = 6
	TeamRunMinSupportedSchemaVersion = 6

	TeamRunStatusDraft = "draft"
	TeamRunPhaseDraft  = "draft"

	TeamRunStatusActive  = "active"
	TeamRunPhaseRunning  = "running"
	TeamRunPhaseTerminal = "terminal"

	TeamRunSummaryNotApplicable = "not_applicable"
	TeamRunSummaryPending       = "pending"
	TeamRunSummaryReady         = "ready"
	TeamRunSummaryFailed        = "failed"

	TeamTemplateStatusDraft     = "draft"
	TeamTemplateStatusPublished = "published"
	TeamTemplateStatusArchived  = "archived"

	// TeamRunStartOperationKind identifies the synchronous action that accepts
	// a draft and creates its runtime execution state. The operation is
	// completed before StartTeamRun returns; it is not a claim that the Run
	// itself has reached a terminal state.
	TeamRunStartOperationKind       = "team_run.start"
	TeamRunOperationStatusCompleted = "completed"

	TeamRunPlanSourceCompiled = "compiled"
	TeamRunPlanSourceManual   = "manual"

	maxTeamTemplateConfigBytes   = 1 << 20
	maxTeamRunSnapshotBytes      = 2 << 20
	maxTeamResourceOwnerIDLength = 256
	maxTeamResourceKeyLength     = 256
	maxTeamTemplateNameLength    = 256
	maxTeamTemplateDescLength    = 4096
	maxTeamRunGoalLength         = 16 << 10
)

var (
	ErrTeamTemplateNotFound                = errors.New("team template not found")
	ErrTeamTemplateVersionConflict         = errors.New("team template version conflict")
	ErrTeamTemplateArchived                = errors.New("team template is archived")
	ErrTeamResourceInvalid                 = errors.New("invalid team product resource")
	ErrTeamRunIdempotencyConflict          = errors.New("team run idempotency key conflicts with another request")
	ErrTeamRunSnapshotCorrupt              = errors.New("team run snapshot checksum mismatch")
	ErrTeamRunSnapshotImmutable            = errors.New("team run snapshot is immutable")
	ErrTeamRunNotEditable                  = errors.New("team run is not editable")
	ErrTeamRunOperationIdempotencyConflict = errors.New("team run operation idempotency key conflicts with another request")
	ErrTeamRunResourceBindingConflict      = errors.New("team run session binding conflicts with an existing binding")
)

// TeamTemplate is reusable template configuration intent. It is deliberately
// separate from the legacy Team execution record.
type TeamTemplate struct {
	ID               string          `json:"id"`
	OwnerID          string          `json:"owner_id"`
	WorkspaceID      string          `json:"workspace_id"`
	Name             string          `json:"name"`
	Description      string          `json:"description,omitempty"`
	Status           string          `json:"status"`
	Version          int64           `json:"version"`
	PublishedVersion int64           `json:"published_version,omitempty"`
	Config           json.RawMessage `json:"config"`
	ArchivedAt       *time.Time      `json:"archived_at,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// TeamRun is one draft or execution derived from an immutable configuration
// snapshot. Snapshot is returned only to the owner-scoped store caller.
type TeamRun struct {
	ID                      string          `json:"id"`
	OwnerID                 string          `json:"owner_id"`
	WorkspaceID             string          `json:"workspace_id"`
	SourceSessionID         string          `json:"source_session_id,omitempty"`
	RequestedBy             string          `json:"requested_by,omitempty"`
	TemplateID              string          `json:"template_id,omitempty"`
	TemplateVersion         *int64          `json:"template_version,omitempty"`
	TemplateRevisionID      string          `json:"template_revision_id,omitempty"`
	TemplateContentHash     string          `json:"template_content_hash,omitempty"`
	PlanContentHash         string          `json:"plan_content_hash,omitempty"`
	RetryOfRunID            string          `json:"retry_of_run_id,omitempty"`
	AttemptNumber           int             `json:"attempt_number"`
	LastOperationID         string          `json:"last_operation_id,omitempty"`
	Goal                    string          `json:"goal"`
	Status                  string          `json:"status"`
	Phase                   string          `json:"phase"`
	SnapshotSchema          int             `json:"snapshot_schema_version"`
	Snapshot                json.RawMessage `json:"config_snapshot"`
	SnapshotChecksum        string          `json:"snapshot_checksum"`
	Version                 int64           `json:"version"`
	EventSeq                int64           `json:"event_seq"`
	SummaryState            string          `json:"summary_state"`
	IdempotencyKeyHash      string          `json:"-"`
	RequestDigest           string          `json:"-"`
	RequestID               string          `json:"request_id,omitempty"`
	CreatedAt               time.Time       `json:"created_at"`
	StartedAt               *time.Time      `json:"started_at,omitempty"`
	TerminalAt              *time.Time      `json:"terminal_at,omitempty"`
	StartIdempotencyKeyHash string          `json:"-"`
	StartRequestDigest      string          `json:"-"`
	// StartOperationID is persisted so a retry after a lost response can
	// recover the same completed Start operation. It is exposed by the Start
	// response envelope, not as mutable Run state.
	StartOperationID        string `json:"-"`
	StartOperationRequestID string `json:"-"`
}

type TeamRunPlanUpdateRequest struct {
	OwnerID         string
	WorkspaceID     string
	RunID           string
	ExpectedVersion int64
	PlanConfig      json.RawMessage
	CreatedBy       string
	// ProposalHash links an applied plan to the reviewed Lead proposal without
	// creating a second plan state; it is stored as Run snapshot audit metadata.
	ProposalHash string
}

// teamRunIsDraft reports whether a Run has not been started yet. Start freezes
// the snapshot by atomically moving status/phase out of draft and setting
// started_at, so all editable-Run checks use the same definition.
func teamRunIsDraft(run *TeamRun) bool {
	return run != nil &&
		run.Status == TeamRunStatusDraft &&
		run.Phase == TeamRunPhaseDraft &&
		run.StartedAt == nil
}

const (
	TeamRunOperationKindPause  = "pause"
	TeamRunOperationKindResume = "resume"
	TeamRunOperationKindCancel = "cancel"
	TeamRunOperationKindRetry  = "retry"
	TeamRunOperationKindReplan = "replan"
)

type TeamRunLifecycleRequest struct {
	OwnerID         string
	WorkspaceID     string
	RunID           string
	ExpectedVersion int64
	IdempotencyKey  string
	RequestID       string
	Reason          string
	Summary         string
}

type TeamRunAttemptRequest struct {
	OwnerID     string
	WorkspaceID string
	// RequestedBy identifies the trusted caller of the attempt operation. It
	// does not replace the source Run's attribution on the child attempt.
	RequestedBy     string
	RunID           string
	ExpectedVersion int64
	IdempotencyKey  string
	RequestID       string
	Reason          string
	Goal            string
}

type TeamRunOperation struct {
	ID                 string     `json:"id"`
	RunID              string     `json:"run_id"`
	OwnerID            string     `json:"-"`
	WorkspaceID        string     `json:"-"`
	Kind               string     `json:"kind"`
	Status             string     `json:"status"`
	EventSeq           int64      `json:"event_seq"`
	ResultRunID        string     `json:"result_run_id,omitempty"`
	RequestID          string     `json:"request_id,omitempty"`
	RequestDigest      string     `json:"-"`
	IdempotencyKeyHash string     `json:"-"`
	CreatedAt          time.Time  `json:"created_at"`
	CompletedAt        *time.Time `json:"completed_at,omitempty"`
}

type TeamRunAttempt struct {
	RunID            string     `json:"run_id"`
	RetryOfRunID     string     `json:"retry_of_run_id,omitempty"`
	AttemptNumber    int        `json:"attempt_number"`
	Status           string     `json:"status"`
	Phase            string     `json:"phase"`
	SnapshotChecksum string     `json:"snapshot_checksum,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	TerminalAt       *time.Time `json:"terminal_at,omitempty"`
}

// TeamTemplateCreateRequest creates a reusable, owner-scoped template.
type TeamTemplateCreateRequest struct {
	OwnerID     string
	WorkspaceID string
	Name        string
	Description string
	Config      json.RawMessage
}

// TeamTemplateUpdateRequest updates mutable template fields using a
// compare-and-swap version. Archived templates cannot be modified.
type TeamTemplateUpdateRequest struct {
	ID              string
	OwnerID         string
	ExpectedVersion int64
	Name            string
	Description     string
	Config          json.RawMessage
}

// TeamRunCreateRequest creates a draft from a Template or an inline config.
// Workflow-backed Templates compile their plan directly into the Run
// snapshot; Config carries request-owned runtime bindings and overrides.
// OwnerID is supplied by the trusted caller, never inferred from request JSON.
type TeamRunCreateRequest struct {
	OwnerID                 string
	WorkspaceID             string
	SourceSessionID         string
	RequestedBy             string
	TemplateID              string
	ExpectedTemplateVersion int64
	Goal                    string
	Config                  json.RawMessage
	IdempotencyKey          string
	RequestID               string
}

// TeamTemplateRunStore is the additive persistence contract for new
// Template/Run resources. It is kept separate from Store so legacy Team
// stores and callers remain source-compatible while the migration is staged.
type TeamTemplateRunStore interface {
	CreateTeamTemplate(ctx context.Context, request TeamTemplateCreateRequest) (*TeamTemplate, error)
	GetTeamTemplate(ctx context.Context, ownerID, templateID string) (*TeamTemplate, error)
	ListTeamTemplates(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamTemplate, error)
	UpdateTeamTemplate(ctx context.Context, request TeamTemplateUpdateRequest) (*TeamTemplate, error)
	CreateTeamRunDraft(ctx context.Context, request TeamRunCreateRequest) (*TeamRun, error)
	GetTeamRun(ctx context.Context, ownerID, runID string) (*TeamRun, error)
	ListTeamRuns(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamRun, error)
}

// TeamRunExecutionReader exposes the execution state of a Run through
// Run-scoped reads. A product Run uses its own ID as the runtime execution
// identity, so callers never need a second execution identifier.
type TeamRunExecutionReader interface {
	ListTeamRunTasks(
		ctx context.Context,
		ownerID, workspaceID, runID string,
		filter TaskFilter,
	) ([]Task, error)
	ListTeamRunTeammates(
		ctx context.Context,
		ownerID, workspaceID, runID string,
	) ([]Teammate, error)
}

// TeamRunSourceListStore is an optional, owner/workspace-scoped read surface
// for the chat "runs started in this session" view. It is separate from the
// broad list contract so legacy/in-memory stores can remain source-compatible
// and callers can explicitly report the capability when filtering is absent.
type TeamRunSourceListStore interface {
	ListTeamRunsBySourceSession(
		ctx context.Context,
		ownerID, workspaceID, sourceSessionID string,
		limit int,
	) ([]TeamRun, error)
}

// TeamTemplateDirectoryStore is the bounded, published-only read surface for
// model-visible workspace team catalogs. It is separate from the management
// list so draft Templates are never advertised as runnable teams.
type TeamTemplateDirectoryStore interface {
	ListPublishedTeamTemplates(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamTemplate, error)
}

// TeamRunStarter is the execution contract for turning an immutable Team Run
// snapshot into an active Run. It is intentionally separate from
// TeamTemplateRunStore so callers that only provide the template/draft surface
// do not accidentally claim to support execution.
type TeamRunStarter interface {
	StartTeamRun(ctx context.Context, request TeamRunStartRequest) (*TeamRun, error)
}

// TeamRunSessionProvisionRequest describes one runtime member slot that needs
// a worker Session. The Team store owns the slot path and the snapshot CAS;
// the host supplies the Session creator so the Team package does not depend on
// the chat storage implementation.
type TeamRunSessionProvisionRequest struct {
	OwnerID     string
	WorkspaceID string
	RunID       string
	SlotPath    string
	MemberKey   string
	DisplayName string
	Role        string
	// RoleSnapshotJSON is the admission-time role configuration frozen in the
	// Run snapshot (when available). Hosts may persist it on the new worker
	// Session so actor assembly uses the same prompt/tool/model projection.
	RoleSnapshotJSON string
	// UserID is resolved from the trusted workspace RoleBinding snapshot. It
	// must never be supplied by the model or copied from runtime config.
	UserID    string
	RequestID string
}

// TeamRunSessionProvisioner creates a fresh runtime Session for a Team Run
// member slot. Implementations must use the trusted OwnerID supplied here for
// attribution; request JSON never supplies a user identity.
type TeamRunSessionProvisioner interface {
	ProvisionTeamRunSession(context.Context, TeamRunSessionProvisionRequest) (string, error)
}

// TeamRunSessionProvisionResult distinguishes a newly-created Session from an
// idempotently reused one. Only newly-created Sessions may be released when a
// concurrent binding CAS loses the race.
type TeamRunSessionProvisionResult struct {
	SessionID string
	Created   bool
}

// TeamRunSessionLifecycle is the optional provision/cleanup contract used by
// hosts that can both create and delete worker Sessions. Stores use it to
// compensate for a failed snapshot binding without deleting a Session that
// another host already bound.
type TeamRunSessionLifecycle interface {
	ProvisionTeamRunSessionWithResult(context.Context, TeamRunSessionProvisionRequest) (TeamRunSessionProvisionResult, error)
	ReleaseTeamRunSession(context.Context, string) error
}

// TeamRunSessionProvisionerFunc adapts a function to
// TeamRunSessionProvisioner. It is useful for the API and local CLI hosts,
// which share the Team store but own different SessionManager instances.
type TeamRunSessionProvisionerFunc func(context.Context, TeamRunSessionProvisionRequest) (string, error)

func (f TeamRunSessionProvisionerFunc) ProvisionTeamRunSession(
	ctx context.Context,
	request TeamRunSessionProvisionRequest,
) (string, error) {
	if f == nil {
		return "", errors.New("Team Run session provisioner is not configured")
	}
	return f(ctx, request)
}

// TeamRunSessionProvisionerConfigurer is implemented by stores that can bind
// host-created Sessions into a draft Run snapshot before Start.
type TeamRunSessionProvisionerConfigurer interface {
	SetTeamRunSessionProvisioner(TeamRunSessionProvisioner)
}

type TeamRunSessionSlot struct {
	Path        string `json:"path"`
	MemberKey   string `json:"member_key"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
}

// TeamRunResolvedMemberBinding is an immutable Run-snapshot projection of a
// workspace RoleBinding. The binding may be edited later, but this Run keeps
// the user attribution selected when the draft was created.
type TeamRunResolvedMemberBinding struct {
	BindingID   string `json:"binding_id"`
	MemberKey   string `json:"member_key"`
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name,omitempty"`
	Capacity    int    `json:"capacity"`
}

type TeamRunSessionBindingPlan struct {
	Run   *TeamRun             `json:"run"`
	Slots []TeamRunSessionSlot `json:"slots"`
}

type TeamRunSessionBinding struct {
	SlotPath    string
	SessionID   string
	MemberKey   string
	DisplayName string
	Role        string
	UserID      string
}

type TeamRunSessionBindingRequest struct {
	OwnerID          string
	WorkspaceID      string
	RunID            string
	ExpectedVersion  int64
	SnapshotChecksum string
	Bindings         []TeamRunSessionBinding
}

// TeamRunSessionBindingStore exposes the narrow CAS surface used by a runtime
// host to materialize missing member Sessions. It deliberately does not expose
// the private snapshot envelope or permit arbitrary config replacement.
type TeamRunSessionBindingStore interface {
	GetTeamRunSessionBindingPlan(context.Context, string, string, string) (*TeamRunSessionBindingPlan, error)
	BindTeamRunSessions(context.Context, TeamRunSessionBindingRequest) (*TeamRun, error)
}

type TeamRunPlanEditor interface {
	GetTeamRunPlan(ctx context.Context, ownerID, workspaceID, runID string) (*TeamRun, error)
	UpdateTeamRunPlan(ctx context.Context, request TeamRunPlanUpdateRequest) (*TeamRun, error)
}

type TeamRunController interface {
	PauseTeamRun(ctx context.Context, request TeamRunLifecycleRequest) (*TeamRun, *TeamRunOperation, error)
	ResumeTeamRun(ctx context.Context, request TeamRunLifecycleRequest) (*TeamRun, *TeamRunOperation, error)
	CancelTeamRun(ctx context.Context, request TeamRunLifecycleRequest) (*TeamRun, *TeamRunOperation, error)
	RetryTeamRun(ctx context.Context, request TeamRunAttemptRequest) (*TeamRun, *TeamRunOperation, error)
	ReplanTeamRun(ctx context.Context, request TeamRunAttemptRequest) (*TeamRun, *TeamRunOperation, error)
	ListTeamRunAttempts(ctx context.Context, ownerID, workspaceID, runID string) ([]TeamRunAttempt, error)
}

// TeamRunEventHistoryReporter is a positive capability marker for stores that
// can serve durable Run event cursors. Interface embedding alone is not enough:
// compatibility stubs may embed Store without providing a usable event table.
type TeamRunEventHistoryReporter interface {
	TeamRunEventsEnabled() bool
}

// TeamRunPreflightRequest identifies a Run using the same trusted ownership
// boundary as Start. WorkspaceID is checked by the implementation even though
// OwnerID already scopes the primary lookup; keeping both values here prevents
// an adapter from accidentally treating an owner-only lookup as sufficient.
type TeamRunPreflightRequest struct {
	OwnerID     string
	WorkspaceID string
	RunID       string
}

// TeamRunPreflightReport is the read-only, server-authoritative readiness
// result for a product Run. It reports the snapshot validation findings and,
// when the runtime adapter has installed a route resolver, the route preview
// for the same Run-scoped teammate/task records.
type TeamRunPreflightReport struct {
	RunID                  string                  `json:"run_id"`
	Version                int64                   `json:"version"`
	Status                 string                  `json:"status"`
	Phase                  string                  `json:"phase"`
	SnapshotSchema         int                     `json:"snapshot_schema_version"`
	Ready                  bool                    `json:"ready"`
	BlockerCount           int                     `json:"blocker_count"`
	WarningCount           int                     `json:"warning_count"`
	InfoCount              int                     `json:"info_count"`
	Findings               []PreflightFinding      `json:"findings,omitempty"`
	Blockers               []PreflightFinding      `json:"blockers,omitempty"`
	Warnings               []PreflightFinding      `json:"warnings,omitempty"`
	Infos                  []PreflightFinding      `json:"infos,omitempty"`
	RoutePreviewCapability string                  `json:"route_preview_capability"`
	RoutePreviews          []PreflightRoutePreview `json:"route_previews,omitempty"`
}

// TeamRunPreflighter is optional so a draft-only or compatibility store cannot
// accidentally advertise a Start preflight surface it does not implement.
type TeamRunPreflighter interface {
	PreflightTeamRun(ctx context.Context, request TeamRunPreflightRequest) (*TeamRunPreflightReport, error)
}

// TeamRunRoutePreviewConfigurer lets an API adapter install the same route
// resolver used by the legacy Team execution path without making the product
// store depend on the API package. The resolver is read-only during preflight.
type TeamRunRoutePreviewConfigurer interface {
	SetTeamRunRouteResolver(TaskRouteResolver)
}

// TeamRunRoutePreviewReporter reports whether a product Run store currently
// has a route resolver installed for its preflight surface.
type TeamRunRoutePreviewReporter interface {
	TeamRunRoutePreviewEnabled() bool
}

// TeamRunLifecycleSynchronizer reconciles the Run row's terminal lifecycle
// fields from its durable terminal event and summary state.
type TeamRunLifecycleSynchronizer interface {
	SyncTeamRunTerminalState(ctx context.Context, runID string) error
}

// TeamRunStartRequest contains the trusted identity and optimistic/idempotent
// guards for a Start operation. OwnerID and WorkspaceID must come from the
// authenticated caller, never from the request body.
type TeamRunStartRequest struct {
	OwnerID         string
	WorkspaceID     string
	RunID           string
	ExpectedVersion int64
	IdempotencyKey  string
	RequestID       string
}

var (
	ErrTeamRunNotFound                 = errors.New("team run not found")
	ErrTeamRunVersionConflict          = errors.New("team run version conflict")
	ErrTeamRunInvalidTransition        = errors.New("team run cannot be started in its current state")
	ErrTeamRunStartIdempotencyConflict = errors.New("team run start idempotency key conflicts with another request")
	ErrTeamRunPreflightBlocked         = errors.New("team run preflight has blockers")
)

// TeamRunPreflightBlockedError retains the structured server-side findings
// that prevented Start. Callers can use errors.Is(err, ErrTeamRunPreflightBlocked)
// while API adapters can expose Findings without parsing the error string.
type TeamRunPreflightBlockedError struct {
	Findings []PreflightFinding
}

func (e *TeamRunPreflightBlockedError) Error() string {
	return ErrTeamRunPreflightBlocked.Error()
}

func (e *TeamRunPreflightBlockedError) Unwrap() error {
	return ErrTeamRunPreflightBlocked
}

type teamRunSnapshotEnvelope struct {
	SchemaVersion          int                            `json:"schema_version"`
	OwnerID                string                         `json:"owner_id"`
	WorkspaceID            string                         `json:"workspace_id"`
	SourceSessionID        string                         `json:"source_session_id,omitempty"`
	RequestedBy            string                         `json:"requested_by,omitempty"`
	Goal                   string                         `json:"goal"`
	TemplateID             string                         `json:"template_id,omitempty"`
	TemplateVersion        *int64                         `json:"template_version,omitempty"`
	TemplateRevisionID     string                         `json:"template_revision_id,omitempty"`
	TemplateContentHash    string                         `json:"template_content_hash,omitempty"`
	PlanContentHash        string                         `json:"plan_content_hash,omitempty"`
	PlanSource             string                         `json:"plan_source,omitempty"`
	PlanUpdatedBy          string                         `json:"plan_updated_by,omitempty"`
	PlanUpdatedAt          string                         `json:"plan_updated_at,omitempty"`
	PlanProposalHash       string                         `json:"plan_proposal_hash,omitempty"`
	PlanConfig             json.RawMessage                `json:"plan_config,omitempty"`
	ResolvedMemberBindings []TeamRunResolvedMemberBinding `json:"resolved_member_bindings,omitempty"`
	TemplateConfig         json.RawMessage                `json:"template_config,omitempty"`
	EffectiveSettings      *TeamRunEffectiveSettings      `json:"effective_settings,omitempty"`
	EffectiveSettingsHash  string                         `json:"effective_settings_hash,omitempty"`
	Config                 json.RawMessage                `json:"config"`
	RequestID              string                         `json:"request_id,omitempty"`
	IdempotencyHash        string                         `json:"idempotency_key_hash"`
}

func isSupportedTeamRunSnapshotSchema(version int) bool {
	return version >= TeamRunMinSupportedSchemaVersion && version <= TeamRunSnapshotSchemaVersion
}

func normalizeTeamResourceJSON(raw json.RawMessage, maxBytes int) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxBytes {
		return nil, fmt.Errorf("%w: config must be non-empty and no larger than %d bytes", ErrTeamResourceInvalid, maxBytes)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("%w: config must be a JSON object: %v", ErrTeamResourceInvalid, err)
	}
	if object == nil {
		return nil, fmt.Errorf("%w: config must be a JSON object", ErrTeamResourceInvalid)
	}
	canonical, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("%w: encode config: %v", ErrTeamResourceInvalid, err)
	}
	if len(canonical) > maxBytes {
		return nil, fmt.Errorf("%w: normalized config exceeds %d bytes", ErrTeamResourceInvalid, maxBytes)
	}
	return canonical, nil
}

func validateTeamResourceOwner(ownerID string) (string, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || len(ownerID) > maxTeamResourceOwnerIDLength {
		return "", fmt.Errorf("%w: owner_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceOwnerIDLength)
	}
	return ownerID, nil
}

func validateTeamResourceWorkspace(workspaceID string) (string, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" || len(workspaceID) > maxTeamResourceKeyLength {
		return "", fmt.Errorf("%w: workspace_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	return workspaceID, nil
}

func validateTeamTemplateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxTeamTemplateNameLength {
		return "", fmt.Errorf("%w: name is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamTemplateNameLength)
	}
	return name, nil
}

func validateTeamTemplateDescription(description string) (string, error) {
	description = strings.TrimSpace(description)
	if len(description) > maxTeamTemplateDescLength {
		return "", fmt.Errorf("%w: description must be at most %d bytes", ErrTeamResourceInvalid, maxTeamTemplateDescLength)
	}
	return description, nil
}

func validateTeamRunGoal(goal string) (string, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" || len(goal) > maxTeamRunGoalLength {
		return "", fmt.Errorf("%w: goal is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamRunGoalLength)
	}
	return goal, nil
}
