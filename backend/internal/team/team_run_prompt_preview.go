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

	composition, err := ComposeTeamPrompt(TeamPromptCompositionInput{
		Goal:                   envelope.Goal,
		TeamInstructions:       config.Instructions,
		TeamInstructionsSource: "team_run.snapshot.config.instructions",
		Policy:                 policy,
		Preferences:            preferences,
		DefinitionVersion:      optionalTeamRunDefinitionVersion(envelope.DefinitionVersion),
		RunVersion:             run.Version,
		Task:                   task,
		UnavailableSections: []TeamPromptUnavailableSection{
			{
				Key:    "profile_role",
				Source: "team_run.snapshot.config.members[].profile",
				Reason: "teammate_profile_not_frozen_in_run_snapshot",
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: required user-visible prompt sections are incomplete", ErrTeamPromptPreviewUnavailable)
	}
	return &TeamRunPromptPreview{
		RunID:       run.ID,
		Version:     run.Version,
		TaskID:      task.ID,
		Composition: *composition,
	}, nil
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
		envelope.SchemaVersion != TeamRunSnapshotSchemaVersion ||
		envelope.OwnerID != run.OwnerID ||
		envelope.WorkspaceID != run.WorkspaceID ||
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
