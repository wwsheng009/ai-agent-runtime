package team

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// FindRunWorkerBySession locates the Run worker that owns a runtime session.
// It is used by AgentControl registry reads without requiring a separate
// worker registry table.
func FindRunWorkerBySession(ctx context.Context, store Store, sessionID string) (*RunRecord, *RunWorker, error) {
	if store == nil {
		return nil, nil, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, nil, nil
	}
	teams, err := store.ListRuns(ctx, RunFilter{})
	if err != nil {
		return nil, nil, err
	}
	for _, record := range teams {
		teamID := strings.TrimSpace(record.ID)
		if teamID == "" {
			continue
		}
		teammates, err := store.ListRunWorkers(ctx, teamID)
		if err != nil {
			return nil, nil, err
		}
		for _, mate := range teammates {
			if !strings.EqualFold(strings.TrimSpace(mate.SessionID), sessionID) {
				continue
			}
			teamCopy := record
			mateCopy := mate
			return &teamCopy, &mateCopy, nil
		}
	}
	return nil, nil, nil
}

// ActiveTaskForAssignee returns the most relevant active task for a teammate.
func ActiveTaskForAssignee(ctx context.Context, store Store, teamID, assignee string) (*Task, error) {
	if store == nil {
		return nil, nil
	}
	teamID = strings.TrimSpace(teamID)
	assignee = strings.TrimSpace(assignee)
	if teamID == "" || assignee == "" {
		return nil, nil
	}
	tasks, err := store.ListTasks(ctx, TaskFilter{
		TeamID:   teamID,
		Assignee: &assignee,
		Status: []TaskStatus{
			TaskStatusRunning,
			TaskStatusReclaimPending,
			TaskStatusReady,
			TaskStatusBlocked,
			TaskStatusPending,
		},
	})
	if err != nil {
		return nil, err
	}
	var selected *Task
	for _, task := range tasks {
		taskCopy := task
		if selected == nil || activeTaskStatusRank(taskCopy.Status) < activeTaskStatusRank(selected.Status) {
			selected = &taskCopy
		}
	}
	return selected, nil
}

// ActiveAgentControlTaskRecordForAssignee returns the current active task as a
// shared AgentControl read-model record.
func ActiveAgentControlTaskRecordForAssignee(ctx context.Context, store Store, teamID, assignee string) (*agentcontrol.TaskRecord, error) {
	return NewAgentControlTaskRegistry(store).ActiveTaskForAssignee(ctx, teamID, assignee)
}

// AgentControlTaskRecord maps one native task into the shared AgentControl
// task record during its transactional write.
func AgentControlTaskRecord(task Task, teammate *RunWorker) agentcontrol.TaskRecord {
	record := agentcontrol.TaskRecord{
		ID:                  task.ID,
		Workflow:            agentcontrol.WorkflowSpawnTeam,
		TeamID:              task.TeamID,
		Assignee:            taskAssigneeID(task),
		Title:               task.Title,
		Summary:             task.Summary,
		Difficulty:          task.Difficulty,
		DifficultyRationale: task.DifficultyRationale,
		TaskType:            task.TaskType,
		TaskSubject:         task.TaskSubject,
		BestEffort:          task.BestEffort,
		Status:              string(task.Status),
		Priority:            task.Priority,
		Attempt:             task.Attempt,
		FencingToken:        task.FencingToken,
		CreatedAt:           task.CreatedAt,
		UpdatedAt:           task.UpdatedAt,
	}
	if task.ParentTaskID != nil {
		record.ParentTaskID = strings.TrimSpace(*task.ParentTaskID)
	}
	if teammate != nil {
		record.SessionID = strings.TrimSpace(teammate.SessionID)
		record.Path = agentcontrol.TeamTeammatePath(task.TeamID, teammate.ID, teammate.Name, teammate.SessionID)
	} else if record.Assignee != "" {
		record.Path = agentcontrol.TeamTeammatePath(task.TeamID, record.Assignee, "", "")
	}
	return record.Normalize()
}

func taskAssigneeID(task Task) string {
	if task.Assignee == nil {
		return ""
	}
	return strings.TrimSpace(*task.Assignee)
}

func activeTaskStatusRank(status TaskStatus) int {
	switch status {
	case TaskStatusRunning:
		return 0
	case TaskStatusReclaimPending:
		return 1
	case TaskStatusReady:
		return 2
	case TaskStatusBlocked:
		return 3
	case TaskStatusPending:
		return 4
	default:
		return 100
	}
}
