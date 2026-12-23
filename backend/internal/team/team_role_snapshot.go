package team

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

// FrozenTeamRoleSnapshot returns the role snapshot for a Team worker from the
// Run snapshot frozen into the runtime execution state. It never consults a
// mutable registry: the role prompt, tool policy, skills, model preference,
// and runtime role fields are decoded from the Blueprint's embedded RoleSpec.
func FrozenTeamRoleSnapshot(teamRecord RunRecord, memberKey string) (*agentdef.RoleSnapshot, error) {
	memberKey = strings.TrimSpace(memberKey)
	if memberKey == "" || len(teamRecord.ExecutionPromptSnapshot) == 0 {
		return nil, nil
	}
	raw := teamRecord.ExecutionPromptSnapshot
	if len(raw) > maxTeamRunSnapshotBytes || digestTeamResource(raw) != teamRecord.ExecutionPromptChecksum {
		return nil, fmt.Errorf("%w: invalid Team Run prompt snapshot", ErrTeamRunSnapshotCorrupt)
	}
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("%w: decode Team Run prompt snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if !isSupportedTeamRunSnapshotSchema(envelope.SchemaVersion) {
		return nil, fmt.Errorf("%w: unsupported Team Run prompt snapshot schema", ErrTeamRunSnapshotCorrupt)
	}
	blueprint, err := templateConfigFromSnapshot(envelope.TemplateConfig)
	if err != nil {
		return nil, err
	}
	if blueprint == nil {
		return nil, nil
	}

	role, _, found := templateMemberRole(blueprint, memberKey)
	if !found {
		return nil, nil
	}
	normalized, err := agentdef.NormalizeRoleSpec(role)
	if err != nil {
		return nil, fmt.Errorf("%w: frozen Team role %q is invalid: %v", ErrTeamRunSnapshotCorrupt, memberKey, err)
	}
	canonical, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("%w: encode frozen Team role %q: %v", ErrTeamRunSnapshotCorrupt, memberKey, err)
	}
	return &agentdef.RoleSnapshot{
		Ref: agentdef.RoleRef{
			Source: string(agentdef.SourceTeamRole),
			Key:    memberKey,
		},
		Spec:        normalized,
		ContentHash: digestTeamResource(canonical),
	}, nil
}

func templateMemberRole(blueprint *TeamTemplateConfig, memberKey string) (agentdef.RoleSpec, string, bool) {
	if blueprint == nil {
		return agentdef.RoleSpec{}, "", false
	}
	memberKey = strings.TrimSpace(memberKey)
	if strings.EqualFold(memberKey, "lead") {
		return blueprint.Lead, "lead", true
	}
	for index, member := range blueprint.Members {
		if strings.EqualFold(strings.TrimSpace(member.MemberKey), memberKey) {
			return member.Role, fmt.Sprintf("members[%d].role", index), true
		}
	}
	return agentdef.RoleSpec{}, "", false
}
