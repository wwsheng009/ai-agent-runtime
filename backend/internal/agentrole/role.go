// Package agentrole resolves explicit reusable Agent roles from the portable
// Agent Definition catalog. Resolution produces a frozen Definition/Binding
// snapshot; it never creates a session, executes a task, or grants permissions.
package agentrole

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

const (
	SourceAuto     = "auto"
	SourceAgentDef = "agent_definition"
)

var (
	ErrInvalidRef       = errors.New("invalid agent role reference")
	ErrRoleNotFound     = errors.New("agent role not found")
	ErrRoleUnavailable  = errors.New("agent role is unavailable")
	ErrRoleVersionUnset = errors.New("agent role version is unsupported")
)

// Resolved is the runtime projection of an Agent Definition.
type Resolved struct {
	Ref         agentdef.RoleRef
	Definition  *agentdef.Definition
	Binding     *agentdef.Binding
	Snapshot    *agentdef.RoleSnapshot
	ContentHash string
}

// Resolver is scoped to one discovery configuration. Callers must build it
// from trusted session/host state, never from model-supplied identity fields.
type Resolver struct {
	DiscoverOptions agentdef.DiscoverOptions
}

// NormalizeRef validates and normalizes an explicit role reference.
func NormalizeRef(ref agentdef.RoleRef) (agentdef.RoleRef, error) {
	ref.Source = strings.ToLower(strings.TrimSpace(ref.Source))
	ref.Key = strings.TrimSpace(ref.Key)
	if ref.Key == "" {
		return agentdef.RoleRef{}, fmt.Errorf("%w: key is required", ErrInvalidRef)
	}
	if len(ref.Key) > 256 {
		return agentdef.RoleRef{}, fmt.Errorf("%w: key must be at most 256 bytes", ErrInvalidRef)
	}
	if ref.Version < 0 {
		return agentdef.RoleRef{}, fmt.Errorf("%w: version cannot be negative", ErrInvalidRef)
	}
	switch ref.Source {
	case "", SourceAuto, SourceAgentDef,
		string(agentdef.SourceBuiltin), string(agentdef.SourceUser),
		string(agentdef.SourceProject), string(agentdef.SourceProfile):
	default:
		return agentdef.RoleRef{}, fmt.Errorf("%w: unsupported source %q", ErrInvalidRef, ref.Source)
	}
	return ref, nil
}

// Resolve resolves an explicit Agent Definition reference. File and builtin
// definitions are unversioned and reject a positive version.
func (r Resolver) Resolve(ctx context.Context, ref agentdef.RoleRef) (*Resolved, error) {
	ref, err := NormalizeRef(ref)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return r.resolveAgentDefinition(ref)
}

// ResolveLegacy resolves the historical name-only agent_type input against
// Agent Definitions. A completely unknown name returns (nil, false, nil) so
// the existing generic-role fallback remains intact.
func (r Resolver) ResolveLegacy(ctx context.Context, name string) (*Resolved, bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, false, nil
	}
	resolved, err := r.resolveAgentDefinition(agentdef.RoleRef{Source: SourceAuto, Key: name})
	if err == nil {
		return resolved, true, nil
	}
	if errors.Is(err, ErrRoleNotFound) {
		return nil, false, nil
	}
	return nil, false, err
}

func (r Resolver) resolveAgentDefinition(ref agentdef.RoleRef) (*Resolved, error) {
	if ref.Version > 0 {
		return nil, fmt.Errorf("%w: file Agent Definitions are unversioned", ErrRoleVersionUnset)
	}
	catalog, err := agentdef.Discover(r.DiscoverOptions)
	if err != nil {
		return nil, fmt.Errorf("discover Agent Definitions: %w", err)
	}
	def, ok := catalog.Get(ref.Key)
	if !ok || def == nil {
		return nil, fmt.Errorf("%w: %s", ErrRoleNotFound, ref.Key)
	}
	if ref.Source != "" && ref.Source != SourceAuto && ref.Source != SourceAgentDef {
		if string(def.Source) != ref.Source {
			return nil, fmt.Errorf("%w: %q has source %q, not %q", ErrRoleNotFound, ref.Key, def.Source, ref.Source)
		}
	}
	clone := *def
	clone.Normalize()
	if err := agentdef.Validate(&clone); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRoleUnavailable, err)
	}
	binding, err := agentdef.BuildBinding(&clone)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRoleUnavailable, err)
	}
	roleSpec, err := agentdef.RoleSpecFromDefinition(clone)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRoleUnavailable, err)
	}
	hash, err := roleSpecContentHash(roleSpec)
	if err != nil {
		return nil, fmt.Errorf("hash RoleSpec for Agent Definition %q: %w", clone.Name, err)
	}
	actual := agentdef.RoleRef{
		Source: string(clone.Source),
		Key:    clone.Name,
	}
	return &Resolved{
		Ref:         actual,
		Definition:  &clone,
		Binding:     binding,
		Snapshot:    &agentdef.RoleSnapshot{Ref: actual, Spec: roleSpec, ContentHash: hash},
		ContentHash: hash,
	}, nil
}

func roleSpecContentHash(spec agentdef.RoleSpec) (string, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	return contentHash(raw), nil
}

func contentHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
