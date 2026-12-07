package team

import (
	"context"
	"strings"
	"sync/atomic"
)

// ProductIdentity is the trusted owner/workspace principal used by product
// Team Definition and Run operations. Hosts must derive it from authenticated
// credentials or a fixed local single-user identity; model arguments and
// session metadata are not identity sources.
type ProductIdentity struct {
	OwnerID     string
	WorkspaceID string
}

// TeamReference is the immutable published Blueprint identity selected by a
// user for one chat turn. It is request-scoped metadata, not a substitute for
// the trusted ProductIdentity above.
type TeamReference struct {
	DefinitionID string `json:"definition_id"`
	BlueprintKey string `json:"blueprint_key"`
	Version      int64  `json:"version"`
}

type teamReferenceContextKey struct{}

// WithTeamReference binds a validated, published Blueprint reference to the
// current chat turn. Hosts must validate the reference against their trusted
// owner/workspace before calling this helper.
func WithTeamReference(ctx context.Context, reference TeamReference) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	reference.DefinitionID = strings.TrimSpace(reference.DefinitionID)
	reference.BlueprintKey = strings.TrimSpace(reference.BlueprintKey)
	if reference.DefinitionID == "" || reference.BlueprintKey == "" || reference.Version <= 0 {
		return ctx
	}
	return context.WithValue(ctx, teamReferenceContextKey{}, reference)
}

// TeamReferenceFromContext returns the validated Team reference selected for
// this request, if any.
func TeamReferenceFromContext(ctx context.Context) (TeamReference, bool) {
	if ctx == nil {
		return TeamReference{}, false
	}
	reference, ok := ctx.Value(teamReferenceContextKey{}).(TeamReference)
	if !ok || strings.TrimSpace(reference.DefinitionID) == "" ||
		strings.TrimSpace(reference.BlueprintKey) == "" || reference.Version <= 0 {
		return TeamReference{}, false
	}
	return reference, true
}

type productIdentityContextKey struct{}
type teamRunStartApprovalContextKey struct{}

type teamRunStartApproval struct {
	approved atomic.Bool
}

// WithProductIdentity binds a trusted product identity to the current turn.
// The value is intentionally request-scoped and is not persisted in chat
// history or session metadata.
func WithProductIdentity(ctx context.Context, identity ProductIdentity) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	identity.OwnerID = strings.TrimSpace(identity.OwnerID)
	identity.WorkspaceID = strings.TrimSpace(identity.WorkspaceID)
	if identity.OwnerID == "" || identity.WorkspaceID == "" {
		return ctx
	}
	return context.WithValue(ctx, productIdentityContextKey{}, identity)
}

// ProductIdentityFromContext returns a valid trusted identity bound by the
// host for this request/turn.
func ProductIdentityFromContext(ctx context.Context) (ProductIdentity, bool) {
	if ctx == nil {
		return ProductIdentity{}, false
	}
	identity, ok := ctx.Value(productIdentityContextKey{}).(ProductIdentity)
	if !ok || strings.TrimSpace(identity.OwnerID) == "" || strings.TrimSpace(identity.WorkspaceID) == "" {
		return ProductIdentity{}, false
	}
	return identity, true
}

// WithTeamRunStartApproval marks a tool execution context that has passed the
// interactive permission engine's explicit one-shot user approval. Hosts and
// agents must not set this from model arguments or durable session state.
func WithTeamRunStartApproval(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	approval := &teamRunStartApproval{}
	approval.approved.Store(true)
	return context.WithValue(ctx, teamRunStartApprovalContextKey{}, approval)
}

// TeamRunStartApproved reports whether the concrete execution context still
// carries an unconsumed approval marker. It is an inspection helper only;
// callers that authorize execution must use ConsumeTeamRunStartApproval.
func TeamRunStartApproved(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	approval, _ := ctx.Value(teamRunStartApprovalContextKey{}).(*teamRunStartApproval)
	return approval != nil && approval.approved.Load()
}

// ConsumeTeamRunStartApproval atomically consumes the approval marker. Sharing
// the execution context cannot turn a user decision for one invocation into
// reusable authority for a second Team Run start.
func ConsumeTeamRunStartApproval(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	approval, _ := ctx.Value(teamRunStartApprovalContextKey{}).(*teamRunStartApproval)
	return approval != nil && approval.approved.CompareAndSwap(true, false)
}
