package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrTeamPromptPreviewInvalid     = errors.New("invalid Team Run prompt preview selection")
	ErrTeamPromptPreviewUnavailable = errors.New("Team Run prompt preview is unavailable")
)

// TeamRunPromptPreview is a safe projection of one member/task composition.
// It intentionally omits member identifiers, session identifiers, and profile
// references; the caller supplies those only to select snapshot-local inputs.
type TeamRunPromptPreview struct {
	RunID       string                `json:"run_id"`
	Version     int64                 `json:"version"`
	TaskID      string                `json:"task_id"`
	Composition TeamPromptComposition `json:"composition"`
}

// PreviewTeamRunPrompt composes only values frozen in the Run snapshot. It
// never resolves mutable Teammate Profile registry entries, runtime sessions,
// system prompts, mailboxes, files, or live policy state.
func PreviewTeamRunPrompt(run TeamRun, memberID, taskID string) (*TeamRunPromptPreview, error) {
	memberID = strings.TrimSpace(memberID)
	taskID = strings.TrimSpace(taskID)
	if memberID == "" || taskID == "" {
		return nil, fmt.Errorf("%w: member_id and task_id are required", ErrTeamPromptPreviewInvalid)
	}

	envelope, err := decodeTeamRunSnapshotForPromptPreview(run)
	if err != nil {
		return nil, err
	}
	var config teamRunStartConfig
	if err := json.Unmarshal(envelope.Config, &config); err != nil {
		return nil, fmt.Errorf("%w: snapshot config cannot be read", ErrTeamPromptPreviewUnavailable)
	}

	memberSpecs := make([]teamRunMemberSpec, 0, len(config.Members)+len(config.Teammates))
	memberSpecs = append(memberSpecs, config.Members...)
	memberSpecs = append(memberSpecs, config.Teammates...)
	if !teamRunPromptMemberExists(memberSpecs, memberID) {
		return nil, fmt.Errorf("%w: selected member is not in the Run snapshot", ErrTeamPromptPreviewInvalid)
	}
	task, ok := teamRunPromptTask(config.Tasks, config.Dependencies, taskID)
	if !ok {
		return nil, fmt.Errorf("%w: selected task is not in the Run snapshot", ErrTeamPromptPreviewInvalid)
	}
	if strings.TrimSpace(envelope.PlanID) != "" {
		if assignee := strings.TrimSpace(task.Assignee); assignee != "" && assignee != memberID {
			return nil, fmt.Errorf("%w: selected task is assigned to a different member", ErrTeamPromptPreviewInvalid)
		}
	}

	composition, err := composeTeamRunPromptFromSnapshot(envelope, run.Version, memberID, task)
	if err != nil {
		return nil, err
	}
	return &TeamRunPromptPreview{
		RunID:       run.ID,
		Version:     run.Version,
		TaskID:      task.ID,
		Composition: *composition,
	}, nil
}

func composeTeamRunPromptFromSnapshot(
	envelope teamRunSnapshotEnvelope,
	runVersion int64,
	memberID string,
	task TeamPromptTask,
) (*TeamPromptComposition, error) {
	var config teamRunStartConfig
	if err := json.Unmarshal(envelope.Config, &config); err != nil {
		return nil, fmt.Errorf("%w: snapshot config cannot be read", ErrTeamPromptPreviewUnavailable)
	}

	var policy *TeamPolicy
	if rawPolicy := teamRunConfigSection(envelope.Config, "policy"); len(rawPolicy) > 0 {
		var decoded TeamPolicy
		if err := json.Unmarshal(rawPolicy, &decoded); err != nil {
			return nil, fmt.Errorf("%w: snapshot policy cannot be read", ErrTeamPromptPreviewUnavailable)
		}
		policy = &decoded
	}
	var preferences *TeamPreferences
	if rawPreferences := teamRunConfigSection(envelope.Config, "preferences"); len(rawPreferences) > 0 {
		var decoded TeamPreferences
		if err := json.Unmarshal(rawPreferences, &decoded); err != nil {
			return nil, fmt.Errorf("%w: snapshot preferences cannot be read", ErrTeamPromptPreviewUnavailable)
		}
		preferences = &decoded
	}

	profile, profileReference, err := frozenTeamRunProfileForMember(envelope, memberID)
	if err != nil {
		return nil, err
	}
	unavailableSections := make([]TeamPromptUnavailableSection, 0, 1)
	if profile == nil {
		reason := "teammate_profile_not_frozen_in_run_snapshot"
		source := "team_run.snapshot.config.members[].profile"
		if strings.TrimSpace(envelope.PlanID) != "" {
			reason = "legacy_plan_profile_member_key_not_frozen_in_snapshot"
			source = "team_run.snapshot.resolved_profiles"
		}
		unavailableSections = append(unavailableSections, TeamPromptUnavailableSection{
			Key:    "profile_role",
			Source: source,
			Reason: reason,
		})
	}

	profileVersion := int64(0)
	if profileReference != nil {
		profileVersion = profileReference.Version
	}
	composition, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:                   envelope.Goal,
		TeamInstructions:       config.Instructions,
		TeamInstructionsSource: "team_run.snapshot.config.instructions",
		Policy:                 policy,
		Preferences:            preferences,
		Profile:                profile,
		ProfileSource:          "team_run.snapshot.resolved_profiles.config",
		ProfileVersion:         profileVersion,
		ProfileVersionPinned:   profileReference != nil,
		DefinitionVersion:      optionalTeamRunDefinitionVersion(envelope.DefinitionVersion),
		RunVersion:             runVersion,
		Task:                   task,
		UnavailableSections:    unavailableSections,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: required user-visible prompt sections are incomplete", ErrTeamPromptPreviewUnavailable)
	}
	return composition, nil
}

func frozenTeamRunProfileForMember(
	envelope teamRunSnapshotEnvelope,
	memberID string,
) (*TeammateProfile, *TeamBlueprintResolvedProfileReference, error) {
	if strings.TrimSpace(envelope.PlanID) == "" {
		return nil, nil, nil
	}
	var match *TeamBlueprintResolvedProfileReference
	memberKeyCount := 0
	for index := range envelope.ResolvedProfiles {
		reference := &envelope.ResolvedProfiles[index]
		memberKey := strings.TrimSpace(reference.MemberKey)
		if memberKey == "" {
			continue
		}
		memberKeyCount++
		if memberKey != memberID {
			continue
		}
		if match != nil {
			return nil, nil, fmt.Errorf("%w: more than one frozen Profile maps to member %q", ErrTeamRunSnapshotCorrupt, memberID)
		}
		match = reference
	}
	if match == nil {
		if memberKeyCount == 0 {
			return nil, nil, nil
		}
		var planConfig TeamPlanConfig
		if err := json.Unmarshal(envelope.PlanConfig, &planConfig); err != nil {
			return nil, nil, fmt.Errorf("%w: pinned Plan config cannot be read", ErrTeamRunSnapshotCorrupt)
		}
		for _, assignment := range planConfig.RoleAssignments {
			if strings.TrimSpace(assignment.MemberKey) == memberID {
				return nil, nil, fmt.Errorf("%w: no frozen Profile maps to Plan member %q", ErrTeamRunSnapshotCorrupt, memberID)
			}
		}
		return nil, nil, nil
	}

	canonical, err := NormalizeTeammateProfileJSON(match.Config)
	if err != nil || digestTeamResource(canonical) != match.ContentHash {
		return nil, nil, fmt.Errorf("%w: frozen Profile for member %q is invalid", ErrTeamRunSnapshotCorrupt, memberID)
	}
	var profile TeammateProfile
	if err := json.Unmarshal(canonical, &profile); err != nil {
		return nil, nil, fmt.Errorf("%w: frozen Profile for member %q cannot be decoded", ErrTeamRunSnapshotCorrupt, memberID)
	}
	return &profile, match, nil
}

func decodeTeamRunSnapshotForPromptPreview(run TeamRun) (teamRunSnapshotEnvelope, error) {
	if len(run.Snapshot) == 0 ||
		len(run.Snapshot) > maxTeamRunSnapshotBytes ||
		digestTeamResource(run.Snapshot) != run.SnapshotChecksum {
		return teamRunSnapshotEnvelope{}, ErrTeamRunSnapshotCorrupt
	}
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(run.Snapshot, &envelope); err != nil {
		return teamRunSnapshotEnvelope{}, fmt.Errorf("%w: snapshot envelope cannot be read", ErrTeamRunSnapshotCorrupt)
	}
	if envelope.SchemaVersion != run.SnapshotSchema ||
		!isSupportedTeamRunSnapshotSchema(envelope.SchemaVersion) ||
		envelope.OwnerID != run.OwnerID ||
		envelope.WorkspaceID != run.WorkspaceID ||
		envelope.SourceSessionID != run.SourceSessionID ||
		envelope.RequestedBy != run.RequestedBy ||
		envelope.Goal != run.Goal ||
		envelope.DefinitionID != run.DefinitionID ||
		!sameOptionalInt64(envelope.DefinitionVersion, run.DefinitionVersion) ||
		envelope.IdempotencyHash != run.IdempotencyKeyHash ||
		envelope.RequestID != run.RequestID {
		return teamRunSnapshotEnvelope{}, fmt.Errorf("%w: snapshot metadata does not match Run", ErrTeamRunSnapshotCorrupt)
	}
	if _, err := NormalizeTeamProductConfigJSON(envelope.Config, maxTeamDefinitionConfigBytes); err != nil {
		return teamRunSnapshotEnvelope{}, fmt.Errorf("%w: snapshot config is invalid", ErrTeamRunSnapshotCorrupt)
	}
	if err := validateTeamRunPlanSnapshot(envelope); err != nil {
		return teamRunSnapshotEnvelope{}, err
	}
	return envelope, nil
}

func teamRunPromptMemberExists(members []teamRunMemberSpec, selectedID string) bool {
	matches := 0
	for index, member := range members {
		id := strings.TrimSpace(member.ID)
		if id == "" {
			id = fmt.Sprintf("member-%d", index+1)
		}
		if id == selectedID {
			matches++
		}
	}
	return matches == 1
}

func teamRunPromptTask(tasks []teamRunTaskSpec, dependencies []teamRunDependencySpec, selectedID string) (TeamPromptTask, bool) {
	matchIndex := -1
	for index, spec := range tasks {
		id := strings.TrimSpace(spec.ID)
		if id == "" {
			id = fmt.Sprintf("task-%d", index+1)
		}
		if id == selectedID {
			if matchIndex >= 0 {
				return TeamPromptTask{}, false
			}
			matchIndex = index
		}
	}
	if matchIndex < 0 {
		return TeamPromptTask{}, false
	}

	spec := tasks[matchIndex]
	id := strings.TrimSpace(spec.ID)
	if id == "" {
		id = fmt.Sprintf("task-%d", matchIndex+1)
	}
	dependsOn := make([]string, 0)
	seenDependencies := make(map[string]struct{})
	for _, dependency := range dependencies {
		taskRef := firstNonEmptyString(dependency.TaskID, dependency.Task)
		if strings.TrimSpace(taskRef) != id {
			continue
		}
		dependencyRef := strings.TrimSpace(firstNonEmptyString(dependency.DependsOnID, dependency.DependsOn))
		if dependencyRef == "" {
			continue
		}
		if _, exists := seenDependencies[dependencyRef]; exists {
			continue
		}
		seenDependencies[dependencyRef] = struct{}{}
		dependsOn = append(dependsOn, dependencyRef)
	}
	return TeamPromptTask{
		ID:                  id,
		Title:               spec.Title,
		Goal:                spec.Goal,
		Assignee:            strings.TrimSpace(spec.Assignee),
		TaskType:            spec.TaskType,
		TaskSubject:         spec.TaskSubject,
		Difficulty:          spec.Difficulty,
		DifficultyRationale: spec.DifficultyRationale,
		Constraints:         spec.Constraints,
		DependsOn:           dependsOn,
		Inputs:              spec.Inputs,
		ReadPaths:           spec.ReadPaths,
		WritePaths:          spec.WritePaths,
		Deliverables:        spec.Deliverables,
		Verification:        spec.Verification,
	}, true
}

func teamRunConfigSection(config json.RawMessage, key string) json.RawMessage {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(config, &object); err != nil {
		return nil
	}
	return object[key]
}

func optionalTeamRunDefinitionVersion(version *int64) int64 {
	if version == nil {
		return 0
	}
	return *version
}
