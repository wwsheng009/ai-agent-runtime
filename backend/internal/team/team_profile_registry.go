package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	TeamProfileStatusDraft     = "draft"
	TeamProfileStatusPublished = "published"
	TeamProfileStatusArchived  = "archived"

	maxTeamProfileListLimit = 500
)

var (
	ErrTeamProfileNotFound        = errors.New("team profile not found")
	ErrTeamProfileVersionConflict = errors.New("team profile version conflict")
	ErrTeamProfileVersionNotFound = errors.New("team profile version not found")
	ErrTeamProfileKeyConflict     = errors.New("team profile key already exists")
	ErrTeamProfileArchived        = errors.New("team profile is archived")
	ErrTeamProfileInvalid         = errors.New("invalid team profile")
)

// TeamProfile is the mutable registry entry for a reusable Teammate Profile.
// The actual role configuration is stored in TeamProfileVersion. Keeping the
// registry metadata separate lets callers list/filter profiles without loading
// the potentially larger canonical JSON payload.
type TeamProfile struct {
	ID               string     `json:"id"`
	OwnerID          string     `json:"owner_id"`
	WorkspaceID      string     `json:"workspace_id"`
	ProfileKey       string     `json:"profile_key"`
	Name             string     `json:"name"`
	Description      string     `json:"description,omitempty"`
	Status           string     `json:"status"`
	LatestVersion    int64      `json:"latest_version"`
	PublishedVersion int64      `json:"published_version,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	ArchivedAt       *time.Time `json:"archived_at,omitempty"`
}

// TeamProfileVersion is an immutable canonical Profile revision. Published is
// derived from the registry's published_version and is included for API
// consumers so version history does not require client-side inference.
type TeamProfileVersion struct {
	ID            string          `json:"id"`
	ProfileID     string          `json:"profile_id"`
	Version       int64           `json:"version"`
	SchemaVersion int             `json:"schema_version"`
	Config        json.RawMessage `json:"config"`
	ContentHash   string          `json:"content_hash"`
	CreatedBy     string          `json:"created_by"`
	CreatedAt     time.Time       `json:"created_at"`
	Published     bool            `json:"published"`
}

type TeamProfileCreateRequest struct {
	OwnerID     string
	WorkspaceID string
	CreatedBy   string
	Config      json.RawMessage
}

type TeamProfileUpdateRequest struct {
	ID              string
	OwnerID         string
	WorkspaceID     string
	ExpectedVersion int64
	CreatedBy       string
	Config          json.RawMessage
}

type TeamProfilePublishRequest struct {
	ID              string
	OwnerID         string
	WorkspaceID     string
	ExpectedVersion int64
	Version         int64
}

type TeamProfileArchiveRequest struct {
	ID          string
	OwnerID     string
	WorkspaceID string
}

type TeamProfileCloneRequest struct {
	ID            string
	OwnerID       string
	WorkspaceID   string
	CreatedBy     string
	ProfileKey    string
	Name          string
	Description   string
	SourceVersion int64
}

// TeamProfileRegistry is intentionally additive to Store and
// TeamDefinitionRunStore. A compatibility store can implement the existing
// Team APIs without advertising Profile Registry support.
type TeamProfileRegistry interface {
	CreateTeamProfile(ctx context.Context, request TeamProfileCreateRequest) (*TeamProfile, error)
	GetTeamProfile(ctx context.Context, ownerID, workspaceID, profileID string) (*TeamProfile, error)
	ListTeamProfiles(ctx context.Context, ownerID, workspaceID, status string, limit int) ([]TeamProfile, error)
	ListTeamProfileVersions(ctx context.Context, ownerID, workspaceID, profileID string) ([]TeamProfileVersion, error)
	GetTeamProfileVersion(ctx context.Context, ownerID, workspaceID, profileID string, version int64) (*TeamProfileVersion, error)
	UpdateTeamProfile(ctx context.Context, request TeamProfileUpdateRequest) (*TeamProfile, error)
	PublishTeamProfile(ctx context.Context, request TeamProfilePublishRequest) (*TeamProfile, error)
	ArchiveTeamProfile(ctx context.Context, request TeamProfileArchiveRequest) error
	CloneTeamProfile(ctx context.Context, request TeamProfileCloneRequest) (*TeamProfile, error)
}

// TeamProfileKeyResolver is an optional, owner/workspace-scoped lookup used by
// Blueprint publication. It is additive to TeamProfileRegistry so compatibility
// adapters do not need to implement key resolution until they opt into
// Blueprint publishing.
type TeamProfileKeyResolver interface {
	GetTeamProfileByKey(ctx context.Context, ownerID, workspaceID, profileKey string) (*TeamProfile, error)
}

func validateTeamProfileStatus(status string) (string, error) {
	switch status {
	case "":
		return "", nil
	case TeamProfileStatusDraft, TeamProfileStatusPublished, TeamProfileStatusArchived:
		return status, nil
	default:
		return "", fmt.Errorf("%w: status must be draft, published, or archived", ErrTeamProfileInvalid)
	}
}

func validateTeamProfileLimit(limit int) (int, error) {
	if limit < 0 {
		return 0, fmt.Errorf("%w: limit cannot be negative", ErrTeamProfileInvalid)
	}
	if limit > maxTeamProfileListLimit {
		return maxTeamProfileListLimit, nil
	}
	return limit, nil
}

func normalizeTeamProfileConfig(raw json.RawMessage) (json.RawMessage, TeammateProfile, error) {
	canonical, err := NormalizeTeammateProfileJSON(raw)
	if err != nil {
		return nil, TeammateProfile{}, fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	var profile TeammateProfile
	if err := json.Unmarshal(canonical, &profile); err != nil {
		return nil, TeammateProfile{}, fmt.Errorf("%w: decode normalized profile: %v", ErrTeamProfileInvalid, err)
	}
	return canonical, profile, nil
}

func validateTeamProfileCreatedBy(createdBy string) (string, error) {
	createdBy, err := validateTeamResourceOwner(createdBy)
	if err != nil {
		return "", fmt.Errorf("%w: created_by must be a valid owner identity", ErrTeamProfileInvalid)
	}
	return createdBy, nil
}
