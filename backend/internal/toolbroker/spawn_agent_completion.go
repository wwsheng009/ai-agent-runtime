package toolbroker

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// UnmarshalJSON handles the legacy completion alias and preserves the distinction
// between an omitted workspace and an explicitly empty one on direct API calls.
func (args *SpawnAgentArgs) UnmarshalJSON(data []byte) error {
	type spawnAgentArgsJSON SpawnAgentArgs
	var decoded spawnAgentArgsJSON
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	alias := struct {
		CompletionRequirementAlias string          `json:"completionRequirement,omitempty"`
		WorkspacePath              json.RawMessage `json:"workspace_path"`
	}{}
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	result := SpawnAgentArgs(decoded)
	if alias.WorkspacePath != nil {
		if string(alias.WorkspacePath) == "null" {
			return fmt.Errorf("subagent_spawn invalid argument %q: must be a JSON string", "workspace_path")
		}
		if err := result.validateExplicitWorkspacePath(); err != nil {
			return err
		}
	}
	if strings.TrimSpace(result.CompletionRequirement) == "" {
		result.CompletionRequirement = strings.TrimSpace(alias.CompletionRequirementAlias)
	}
	*args = result
	return nil
}

// NormalizeOrdinarySpawnAgentArgs validates the workspace request and applies
// the ordinary child completion contract. complete_task (including historical
// aliases and agentdef defaults) is rejected before any ordinary child session
// is created.
func NormalizeOrdinarySpawnAgentArgs(args SpawnAgentArgs) (SpawnAgentArgs, error) {
	if err := args.ValidateWorkspacePath(); err != nil {
		return args, err
	}
	if strings.TrimSpace(args.CompletionRequirement) == "" && strings.TrimSpace(args.AgentType) != "" {
		requirement, err := resolveSpawnAgentCompletionRequirement(args.AgentType)
		if err != nil {
			return args, err
		}
		args.CompletionRequirement = requirement
	}
	requirement, err := normalizeSpawnAgentCompletionRequirement(args.CompletionRequirement)
	if err != nil {
		return args, err
	}
	args.CompletionRequirement = requirement
	return args, nil
}

// SpawnAgentRunMetaFromContext constructs run metadata from the child session's
// own persisted route context. Spawn/follow-up/resume paths must not recover a
// parent Team worker completion contract from ambient context.
func SpawnAgentRunMetaFromContext(session agentcontrol.ContextGetter) *team.RunMeta {
	return SpawnAgentRunMeta(SpawnAgentArgs{
		PermissionMode:        agentcontrol.ContextString(session, AgentSessionContextPermissionMode),
		CompletionRequirement: agentcontrol.ContextString(session, AgentSessionContextCompletionRequirement),
	})
}
