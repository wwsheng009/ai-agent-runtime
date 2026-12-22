package team

import (
	"context"
	"errors"
	"time"
)

var (
	ErrTeamMemberBindingNotFound             = errors.New("Team member binding not found")
	ErrTeamMemberBindingConflict             = errors.New("Team member binding conflicts with an existing binding")
	ErrTeamMemberBindingVersionConflict      = errors.New("Team member binding version conflict")
	ErrTeamMemberBindingRoleMismatch         = errors.New("Team member binding member key mismatch")
	ErrTeamMemberBindingCapacityInsufficient = errors.New("Team member binding capacity is insufficient")
	ErrTeamMemberBindingDisabled             = errors.New("Team member binding is disabled")
)

// TeamMemberBinding assigns a workspace user to a Blueprint member slot. It
// is deliberately separate from a runtime teammate session: a binding supplies
// identity and capacity, while each Team Run still creates an isolated worker
// session.
type TeamMemberBinding struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	UserID      string    `json:"user_id"`
	MemberKey   string    `json:"member_key"`
	DisplayName string    `json:"display_name,omitempty"`
	Capacity    int       `json:"capacity"`
	Enabled     bool      `json:"enabled"`
	Version     int64     `json:"version"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TeamMemberBindingRequest is used for both creation and compare-and-swap
// updates. ID is empty for creation.
type TeamMemberBindingRequest struct {
	ID              string
	WorkspaceID     string
	UserID          string
	MemberKey       string
	DisplayName     string
	Capacity        int
	Enabled         bool
	ExpectedVersion int64
}

// TeamMemberBindingStore is the owner of the workspace-scoped binding
// resource. The API layer supplies the trusted workspace identity; callers
// must never be able to select a different workspace through request JSON.
type TeamMemberBindingStore interface {
	CreateTeamMemberBinding(context.Context, TeamMemberBindingRequest) (*TeamMemberBinding, error)
	GetTeamMemberBinding(context.Context, string, string) (*TeamMemberBinding, error)
	ListTeamMemberBindings(context.Context, string, string, int) ([]TeamMemberBinding, error)
	UpdateTeamMemberBinding(context.Context, TeamMemberBindingRequest) (*TeamMemberBinding, error)
	DeleteTeamMemberBinding(context.Context, string, string, int64) error
}
