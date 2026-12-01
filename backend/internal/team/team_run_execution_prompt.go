package team

import (
	"encoding/json"
	"fmt"
	"strings"
)

// composeTeamRunExecutionPrompt returns the shared snapshot composition for
// Plan-derived Runs that have a stable frozen Profile mapping. Legacy Teams,
// inline Runs, and older Plan snapshots without MemberKey retain the historical
// task prompt unchanged.
func composeTeamRunExecutionPrompt(team Team, mate Teammate, task Task) (string, bool, error) {
	if len(team.ExecutionPromptSnapshot) == 0 {
		return "", false, nil
	}
	if len(team.ExecutionPromptSnapshot) > maxTeamRunSnapshotBytes ||
		digestTeamResource(team.ExecutionPromptSnapshot) != team.ExecutionPromptChecksum {
		return "", true, ErrTeamRunSnapshotCorrupt
	}

	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(team.ExecutionPromptSnapshot, &envelope); err != nil {
		return "", true, fmt.Errorf("%w: decode execution snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if !isSupportedTeamRunSnapshotSchema(envelope.SchemaVersion) {
		return "", true, fmt.Errorf("%w: unsupported execution snapshot schema", ErrTeamRunSnapshotCorrupt)
	}
	if _, err := NormalizeTeamProductConfigJSON(envelope.Config, maxTeamDefinitionConfigBytes); err != nil {
		return "", true, fmt.Errorf("%w: invalid execution snapshot config: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if err := validateTeamRunPlanSnapshot(envelope); err != nil {
		return "", true, err
	}
	if strings.TrimSpace(envelope.PlanID) == "" {
		return "", false, nil
	}

	var config teamRunStartConfig
	if err := json.Unmarshal(envelope.Config, &config); err != nil {
		return "", true, fmt.Errorf("%w: decode execution snapshot config: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	memberID, found := teamRunProjectionMemberID(team.ID, mate.ID, teamRunMemberSpecs(config))
	if !found {
		return "", true, fmt.Errorf("%w: projected teammate does not match the Run snapshot", ErrTeamRunSnapshotCorrupt)
	}
	profile, _, err := frozenTeamRunProfileForMember(envelope, memberID)
	if err != nil {
		return "", true, err
	}
	if profile == nil {
		return "", false, nil
	}

	taskID, ok := teamRunProjectionTaskID(team.ID, task.ID, config.Tasks)
	if !ok {
		return "", true, fmt.Errorf("%w: projected task does not match the Run snapshot", ErrTeamRunSnapshotCorrupt)
	}
	promptTask, ok := teamRunPromptTask(config.Tasks, config.Dependencies, taskID)
	if !ok {
		return "", true, fmt.Errorf("%w: projected task is not executable in the Run snapshot", ErrTeamRunSnapshotCorrupt)
	}
	if assignee := strings.TrimSpace(promptTask.Assignee); assignee != "" && assignee != memberID {
		return "", true, fmt.Errorf("%w: projected task is assigned to a different member", ErrTeamRunSnapshotCorrupt)
	}
	composition, err := composeTeamRunPromptFromSnapshot(envelope, 0, memberID, promptTask)
	if err != nil {
		return "", true, err
	}
	if len(composition.Manifest.UnavailableSections) > 0 {
		return "", false, nil
	}
	return composition.EffectivePrompt, true, nil
}

func teamRunMemberSpecs(config teamRunStartConfig) []teamRunMemberSpec {
	members := make([]teamRunMemberSpec, 0, len(config.Members)+len(config.Teammates))
	members = append(members, config.Members...)
	members = append(members, config.Teammates...)
	return members
}

func teamRunProjectionMemberID(teamID, projectedID string, members []teamRunMemberSpec) (string, bool) {
	runID, ok := teamRunProjectionRunID(teamID)
	if !ok || strings.TrimSpace(projectedID) == "" {
		return "", false
	}
	for index, member := range members {
		memberID := strings.TrimSpace(member.ID)
		if memberID == "" {
			memberID = fmt.Sprintf("member-%d", index+1)
		}
		if deterministicTeamRunProjectionID("mate_", runID, memberID, index) == projectedID {
			return memberID, true
		}
	}
	return "", false
}

func teamRunProjectionTaskID(teamID, projectedID string, tasks []teamRunTaskSpec) (string, bool) {
	runID, ok := teamRunProjectionRunID(teamID)
	if !ok || strings.TrimSpace(projectedID) == "" {
		return "", false
	}
	for index, task := range tasks {
		taskID := strings.TrimSpace(task.ID)
		if taskID == "" {
			taskID = fmt.Sprintf("task-%d", index+1)
		}
		if deterministicTeamRunProjectionID("task_", runID, taskID, index) == projectedID {
			return taskID, true
		}
	}
	return "", false
}

func teamRunProjectionRunID(teamID string) (string, bool) {
	teamID = strings.TrimSpace(teamID)
	const prefix = "teamrun_"
	if !strings.HasPrefix(teamID, prefix) || strings.TrimSpace(strings.TrimPrefix(teamID, prefix)) == "" {
		return "", false
	}
	return strings.TrimPrefix(teamID, prefix), true
}
