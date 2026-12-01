package team

import (
	"context"
	"errors"
	"io"
	"time"
)

const (
	TeamRunArtifactRetentionEphemeral = "ephemeral"
	TeamRunArtifactRetentionStandard  = "standard"
	TeamRunArtifactRetentionPermanent = "permanent"

	TeamRunArtifactVisibilityRunOwner = "run_owner"

	TeamRunArtifactDefaultMaxBytes           int64 = 20 << 20
	TeamRunArtifactDefaultMaxRunBytes        int64 = 200 << 20
	TeamRunArtifactDefaultStandardRetention        = 30 * 24 * time.Hour
	TeamRunArtifactDefaultEphemeralRetention       = 24 * time.Hour
	TeamRunArtifactDefaultListLimit                = 100
	TeamRunArtifactMaxListLimit                    = 500
	TeamRunArtifactDefaultPruneLimit               = 50
	TeamRunArtifactMaxPruneLimit                   = 100
)

var (
	ErrTeamRunArtifactNotFound            = errors.New("team run artifact not found")
	ErrTeamRunArtifactDeleted             = errors.New("team run artifact is deleted")
	ErrTeamRunArtifactExpired             = errors.New("team run artifact retention has expired")
	ErrTeamRunArtifactContentUnavailable  = errors.New("team run artifact content is unavailable")
	ErrTeamRunArtifactInvalid             = errors.New("invalid team run artifact")
	ErrTeamRunArtifactTooLarge            = errors.New("team run artifact exceeds the per-file limit")
	ErrTeamRunArtifactQuotaExceeded       = errors.New("team run artifact quota exceeded")
	ErrTeamRunArtifactIdempotencyConflict = errors.New("team run artifact idempotency key conflicts with another request")
	ErrTeamRunArtifactStorageUnavailable  = errors.New("team run artifact storage is unavailable")
	ErrTeamRunArtifactStorageKeyInvalid   = errors.New("team run artifact storage key is invalid")
	ErrTeamRunArtifactIntegrityFailed     = errors.New("team run artifact integrity check failed")
	ErrTeamRunArtifactsPresent            = errors.New("team run still has active artifacts")
)

// TeamRunArtifact is the public metadata projection for one owner/workspace
// scoped file. StorageKey and idempotency internals are intentionally hidden.
type TeamRunArtifact struct {
	ID             string     `json:"id"`
	RunID          string     `json:"run_id"`
	TaskID         string     `json:"task_id,omitempty"`
	Name           string     `json:"name"`
	MediaType      string     `json:"media_type"`
	Bytes          int64      `json:"bytes"`
	SHA256         string     `json:"sha256"`
	RetentionClass string     `json:"retention_class"`
	RetentionUntil *time.Time `json:"retention_until,omitempty"`
	Visibility     string     `json:"visibility"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	DeletedAt      *time.Time `json:"deleted_at,omitempty"`

	// Derived for this read. An artifact on a non-terminal Run is not treated
	// as expired, so active evidence is not hidden by a retention deadline.
	Expired      bool `json:"expired"`
	Downloadable bool `json:"downloadable"`

	StorageKey         string `json:"-"`
	IdempotencyKeyHash string `json:"-"`
	RequestDigest      string `json:"-"`
}

// TeamRunArtifactCreateRequest describes one streamed upload. Owner and
// Workspace come from a trusted caller; TaskID is optional but must belong to
// the same Run when supplied.
type TeamRunArtifactCreateRequest struct {
	OwnerID        string
	WorkspaceID    string
	RunID          string
	TaskID         string
	Name           string
	MediaType      string
	RetentionClass string
	IdempotencyKey string
	CreatedBy      string
}

// TeamRunArtifactPolicy exposes effective storage bounds without revealing the
// filesystem root. It is surfaced to clients next to their artifacts.
type TeamRunArtifactPolicy struct {
	Enabled                   bool  `json:"enabled"`
	MaxFileBytes              int64 `json:"max_file_bytes"`
	MaxRunBytes               int64 `json:"max_run_bytes"`
	StandardRetentionSeconds  int64 `json:"standard_retention_seconds"`
	EphemeralRetentionSeconds int64 `json:"ephemeral_retention_seconds"`
}

// TeamRunArtifactPruneResult reports tombstoned rows and content actually
// removed. Pruned counts rows marked deleted; BytesReclaimed only counts files
// successfully removed.
type TeamRunArtifactPruneResult struct {
	RunID          string `json:"run_id,omitempty"`
	Pruned         int    `json:"pruned"`
	BytesReclaimed int64  `json:"bytes_reclaimed"`
	Limit          int    `json:"limit"`
}

// TeamRunArtifactStore is the complete Team Run artifact lifecycle contract.
// Storage-enabled capability is determined by TeamRunArtifactStorageEnabled,
// never by the mere presence of this interface.
type TeamRunArtifactStore interface {
	CreateTeamRunArtifact(ctx context.Context, request TeamRunArtifactCreateRequest, content io.Reader) (*TeamRunArtifact, bool, error)
	ListTeamRunArtifacts(ctx context.Context, ownerID, workspaceID, runID string, limit int) ([]TeamRunArtifact, error)
	GetTeamRunArtifact(ctx context.Context, ownerID, workspaceID, runID, artifactID string) (*TeamRunArtifact, error)
	OpenTeamRunArtifact(ctx context.Context, ownerID, workspaceID, runID, artifactID string) (*TeamRunArtifact, io.ReadCloser, error)
	DeleteTeamRunArtifact(ctx context.Context, ownerID, workspaceID, runID, artifactID string) (*TeamRunArtifact, error)
	PruneTeamRunArtifacts(ctx context.Context, ownerID, workspaceID, runID string, limit int) (*TeamRunArtifactPruneResult, error)
	SweepExpiredTeamRunArtifacts(ctx context.Context, ownerID, workspaceID string, limit int) (*TeamRunArtifactPruneResult, error)
	TeamRunArtifactPolicy() TeamRunArtifactPolicy
	TeamRunArtifactStorageEnabled() bool
}

// TeamRunArtifactResultBinder binds an explicit TaskOutcome result_ref to an
// already-registered artifact in the same Run. Opaque result_ref values remain
// untouched, and binding failure must never change task terminal semantics.
type TeamRunArtifactResultBinder interface {
	BindTeamRunArtifactResult(ctx context.Context, legacyTeamID, taskID, resultRef string) (bool, error)
}
