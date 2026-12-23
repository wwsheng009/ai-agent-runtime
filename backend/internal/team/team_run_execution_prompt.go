package team

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// composeTeamRunExecutionPrompt returns the shared snapshot composition for
// Plan-derived Runs that have an embedded member RoleSpec. Non-product runtime
// Runs without a frozen Template snapshot retain the base task prompt.
func (b *ContextBuilder) composeTeamRunExecutionPrompt(ctx context.Context, team RunRecord, mate RunWorker, task Task) (string, bool, error) {
	if len(team.ExecutionPromptSnapshot) == 0 {
		if _, isRun := teamRunProjectionRunID(team.ID); isRun {
			return "", true, fmt.Errorf("%w: missing execution snapshot", ErrTeamRunSnapshotCorrupt)
		}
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
	if _, err := NormalizeTeamProductConfigJSON(envelope.Config, maxTeamTemplateConfigBytes); err != nil {
		return "", true, fmt.Errorf("%w: invalid execution snapshot config: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if err := validateTeamRunPlanSnapshot(envelope); err != nil {
		return "", true, err
	}
	if len(envelope.PlanConfig) == 0 {
		return "", false, nil
	}

	var config teamRunStartConfig
	if err := json.Unmarshal(envelope.Config, &config); err != nil {
		return "", true, fmt.Errorf("%w: decode execution snapshot config: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	memberID, found := teamRunProjectionMemberID(team.ID, mate.ID, teamRunMemberSpecs(config, envelope))
	if !found {
		return "", true, fmt.Errorf("%w: projected teammate does not match the Run snapshot", ErrTeamRunSnapshotCorrupt)
	}
	role, _, err := frozenTeamRunRoleForMember(envelope, memberID)
	if err != nil {
		return "", true, err
	}
	var promptTask TeamPromptTask
	if taskID, projected := teamRunProjectionTaskID(team.ID, task.ID, config.Tasks); projected {
		var ok bool
		promptTask, ok = teamRunPromptTask(config.Tasks, config.Dependencies, taskID)
		if !ok || promptTask.TaskType != task.TaskType || promptTask.TaskSubject != task.TaskSubject {
			return "", true, fmt.Errorf("%w: projected task does not match the Run snapshot", ErrTeamRunSnapshotCorrupt)
		}
	} else {
		promptTask, err = b.gateReworkPromptTask(ctx, team.ID, mate.ID, memberID, task, envelope, config)
		if err != nil {
			return "", true, err
		}
	}
	if assignee := strings.TrimSpace(promptTask.Assignee); assignee != "" && assignee != memberID {
		return "", true, fmt.Errorf("%w: projected task is assigned to a different member", ErrTeamRunSnapshotCorrupt)
	}
	var note string
	if promptTask.TaskType == "review_gate" && envelope.SchemaVersion >= 4 {
		note, err = b.gateUnverifiedNote(ctx, team.ID, promptTask.TaskSubject, envelope.PlanConfig, config.Tasks)
		if err != nil {
			return "", true, err
		}
	}
	if role == nil {
		return note, false, nil
	}
	composition, err := composeTeamRunPromptFromSnapshot(envelope, 0, memberID, promptTask)
	if err != nil {
		return "", true, err
	}
	if len(composition.Manifest.UnavailableSections) > 0 {
		return note, false, nil
	}
	if note != "" {
		return composition.EffectivePrompt + "\n\n" + note, true, nil
	}
	return composition.EffectivePrompt, true, nil
}

// A deterministic ID alone is not authorization: the persisted gate must
// currently point at this exact pair and be at the corresponding step.
func (b *ContextBuilder) gateReworkPromptTask(ctx context.Context, teamID, mateID, memberID string, task Task, envelope teamRunSnapshotEnvelope, config teamRunStartConfig) (TeamPromptTask, error) {
	invalid := fmt.Errorf("%w: projected task does not match current gate rework", ErrTeamRunSnapshotCorrupt)
	runID, ok := teamRunProjectionRunID(teamID)
	if !ok || b == nil || task.TeamID != teamID || taskAssigneeID(task) != mateID ||
		(task.TaskType != "gate_fix" && task.TaskType != "review_gate") {
		return TeamPromptTask{}, invalid
	}
	reader, ok := b.Store.(TeamRunGateReader)
	if !ok {
		return TeamPromptTask{}, invalid
	}
	gates, err := reader.ListTeamRunGates(ctx, envelope.OwnerID, envelope.WorkspaceID, runID)
	if err != nil {
		return TeamPromptTask{}, err
	}
	var plan TeamPlanConfig
	if err := json.Unmarshal(envelope.PlanConfig, &plan); err != nil {
		return TeamPromptTask{}, invalid
	}
	for _, gate := range gates {
		if gate.RunID != runID || gate.RunID != teamID || gate.GateKey != task.TaskSubject ||
			gate.Verdict != "changes_requested" {
			continue
		}
		fix, review, err := projectGateRework(gate, config, plan, time.Time{})
		if err != nil {
			return TeamPromptTask{}, err
		}
		want := fix
		switch gate.Status {
		case TeamRunGateStatusFixRequired:
		case TeamRunGateStatusWaitingReview:
			want = review
		default:
			return TeamPromptTask{}, invalid
		}
		if gate.ReviewTaskID != review.ID || task.ID != want.ID || task.TaskType != want.TaskType ||
			taskAssigneeID(want) != mateID || task.Title != want.Title || task.Goal != want.Goal ||
			task.BestEffort || task.ParentTaskID != nil || task.Priority != want.Priority ||
			task.Difficulty != want.Difficulty || task.DifficultyRationale != want.DifficultyRationale ||
			!slices.Equal(task.Inputs, want.Inputs) || !slices.Equal(task.ReadPaths, want.ReadPaths) ||
			!slices.Equal(task.WritePaths, want.WritePaths) || !slices.Equal(task.Deliverables, want.Deliverables) {
			return TeamPromptTask{}, invalid
		}
		return TeamPromptTask{
			ID: want.ID, Title: want.Title, Goal: want.Goal, Assignee: memberID,
			TaskType: want.TaskType, TaskSubject: want.TaskSubject, ReadPaths: want.ReadPaths,
			WritePaths: want.WritePaths, Deliverables: want.Deliverables,
		}, nil
	}
	return TeamPromptTask{}, invalid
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
	// Product Runs use their own trun_ ID as the runtime execution identity.
	// Non-Run runtime Teams keep their own team_ IDs.
	const prefix = "trun_"
	if !strings.HasPrefix(teamID, prefix) || strings.TrimSpace(strings.TrimPrefix(teamID, prefix)) == "" {
		return "", false
	}
	return teamID, true
}
