package toolbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentrole"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func parseSpawnAgentAgentRef(args map[string]interface{}) (*agentdef.RoleRef, error) {
	raw, exists := args["agent_ref"]
	if !exists || raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("subagent_spawn argument %q must be a JSON object: %w", "agent_ref", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var ref agentdef.RoleRef
	if err := decoder.Decode(&ref); err != nil {
		return nil, fmt.Errorf("subagent_spawn argument %q must contain only source, key, and optional version: %w", "agent_ref", err)
	}
	ref, err = agentrole.NormalizeRef(ref)
	if err != nil {
		return nil, err
	}
	return &ref, nil
}

func (b *Broker) spawnAgentRoleResolver(ctx context.Context) agentrole.Resolver {
	return agentrole.Resolver{
		DiscoverOptions: agentdef.DiscoverOptions{ProjectRoot: toolctx.WorkspaceRoot(ctx)},
	}
}

// resolveSpawnAgentRole resolves explicit agent_ref or the historical
// agent_type input and captures the result as a RoleSnapshot. Explicit
// references fail closed; legacy unknown agent_type names keep the historical
// generic-role behavior.
func (b *Broker) resolveSpawnAgentRole(
	ctx context.Context,
	request *SpawnAgentArgs,
	permissionModeExplicit, readOnlyExplicit bool,
) error {
	if request == nil {
		return nil
	}
	resolver := b.spawnAgentRoleResolver(ctx)
	var resolved *agentrole.Resolved
	var err error
	if request.AgentRef != nil {
		resolved, err = resolver.Resolve(ctx, *request.AgentRef)
		if err != nil {
			return err
		}
		request.AgentType = resolved.Ref.Key
	} else if strings.TrimSpace(request.AgentType) != "" {
		var found bool
		resolved, found, err = resolver.ResolveLegacy(ctx, request.AgentType)
		if err != nil || !found {
			// Preserve the legacy behavior for unknown agent_type names:
			// they remain an unconfigured role hint instead of rejecting the
			// spawn. Explicit agent_ref above remains fail-closed.
			return nil
		}
	}
	if resolved == nil {
		return nil
	}
	if resolved.Snapshot != nil {
		encoded, marshalErr := json.Marshal(resolved.Snapshot)
		if marshalErr != nil {
			return fmt.Errorf("encode resolved role snapshot: %w", marshalErr)
		}
		request.RoleSnapshotJSON = string(encoded)
	}
	applyResolvedRoleDefaults(request, resolved.Binding, permissionModeExplicit, readOnlyExplicit)
	return nil
}

func applyResolvedRoleDefaults(
	request *SpawnAgentArgs,
	binding *agentdef.Binding,
	permissionModeExplicit, readOnlyExplicit bool,
) {
	if request == nil || binding == nil {
		return
	}
	if !readOnlyExplicit && binding.ReadOnly != nil && *binding.ReadOnly {
		request.ReadOnly = true
	}
	if !permissionModeExplicit && strings.TrimSpace(request.PermissionMode) == "" {
		if mode := strings.TrimSpace(string(binding.PermissionMode)); mode != "" {
			if normalized, err := normalizeSpawnAgentPermissionMode(mode); err == nil && normalized != "" {
				request.PermissionMode = normalized
			}
		}
	}
	if strings.TrimSpace(request.Provider) == "" {
		request.Provider = strings.TrimSpace(binding.Provider)
	}
	if strings.TrimSpace(request.Model) == "" {
		request.Model = strings.TrimSpace(binding.Model)
	}
	if strings.TrimSpace(request.ReasoningEffort) == "" && strings.TrimSpace(request.ThinkingEffort) == "" {
		request.ReasoningEffort = strings.TrimSpace(binding.ReasoningEffort)
	}
}
