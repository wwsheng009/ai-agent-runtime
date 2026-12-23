package runtimeapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func newLoopbackTeamTestRequest(method, target string, body io.Reader) *http.Request {
	request := httptest.NewRequest(method, target, body)
	request.RemoteAddr = "127.0.0.1:4321"
	return request
}

func TestUpdateAgentControlTaskEndpointUsesTaskUpdateWriter(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:agentcontrol-update-endpoint?mode=memory&cache=shared")

	teamID, err := store.CreateRun(ctx, team.RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "old control title",
		Status: team.TaskStatusPending,
	})
	require.NoError(t, err)

	body := `{"workflow":"spawn_team","team_id":"` + teamID + `","title":"patched control title","difficulty":"hard","difficulty_rationale":"requires shared context review","summary":"patched through control endpoint"}`
	req := newLoopbackTeamTestRequest(http.MethodPatch, "/api/runtime/agent-control/tasks/"+taskID, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Task agentcontrol.TaskRecord `json:"task"`
	}
	require.NoError(t, decodeJSONResponse(rec, &resp))
	require.Equal(t, taskID, resp.Task.ID)
	require.Equal(t, "pending", resp.Task.Status)
	require.Equal(t, "patched control title", resp.Task.Title)
	require.Equal(t, "hard", resp.Task.Difficulty)
	require.Equal(t, "requires shared context review", resp.Task.DifficultyRationale)
	require.Equal(t, "patched through control endpoint", resp.Task.Summary)

	updated, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Equal(t, team.TaskStatusPending, updated.Status)
	require.Equal(t, "patched control title", updated.Title)
	require.Equal(t, team.TaskDifficultyHard, updated.Difficulty)
	require.Equal(t, "requires shared context review", updated.DifficultyRationale)
	require.Equal(t, "patched through control endpoint", updated.Summary)
}

func TestUpdateAgentControlTaskEndpointRejectsInvalidDifficulty(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:agentcontrol-update-invalid-difficulty?mode=memory&cache=shared")

	teamID, err := store.CreateRun(ctx, team.RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "old control title",
		Status: team.TaskStatusPending,
	})
	require.NoError(t, err)

	body := `{"workflow":"spawn_team","team_id":"` + teamID + `","difficulty":"impossible"}`
	req := newLoopbackTeamTestRequest(http.MethodPatch, "/api/runtime/agent-control/tasks/"+taskID, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "invalid task difficulty")

	updated, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Empty(t, updated.Difficulty)
}

func TestUpdateTaskTerminalStatusesReleaseLease(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:task-terminal-update-release?mode=memory&cache=shared")

	teamID, err := store.CreateRun(ctx, team.RunRecord{})
	require.NoError(t, err)
	assignee := "mate-1"
	leaseUntil := time.Now().UTC().Add(time.Minute)
	legacyTaskID, err := store.CreateTask(ctx, team.Task{
		TeamID:     teamID,
		Title:      "legacy terminal update",
		Status:     team.TaskStatusRunning,
		Assignee:   &assignee,
		LeaseUntil: &leaseUntil,
	})
	require.NoError(t, err)
	controlTaskID, err := store.CreateTask(ctx, team.Task{
		TeamID:     teamID,
		Title:      "control terminal update",
		Status:     team.TaskStatusRunning,
		Assignee:   &assignee,
		LeaseUntil: &leaseUntil,
	})
	require.NoError(t, err)

	req := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/"+legacyTaskID+"/terminal", strings.NewReader(`{"team_id":"`+teamID+`","status":"done","summary":"legacy done"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	legacyTask, err := store.GetTask(ctx, legacyTaskID)
	require.NoError(t, err)
	require.NotNil(t, legacyTask)
	require.Equal(t, team.TaskStatusDone, legacyTask.Status)
	require.Equal(t, "legacy done", legacyTask.Summary)
	require.Nil(t, legacyTask.Assignee)
	require.Nil(t, legacyTask.LeaseUntil)

	req = newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/"+controlTaskID+"/terminal", strings.NewReader(`{"workflow":"spawn_team","team_id":"`+teamID+`","status":"failed","summary":"control failed"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Task agentcontrol.TaskRecord `json:"task"`
	}
	require.NoError(t, decodeJSONResponse(rec, &resp))
	require.Equal(t, controlTaskID, resp.Task.ID)
	require.Equal(t, "failed", resp.Task.Status)
	require.Empty(t, resp.Task.Assignee)

	controlTask, err := store.GetTask(ctx, controlTaskID)
	require.NoError(t, err)
	require.NotNil(t, controlTask)
	require.Equal(t, team.TaskStatusFailed, controlTask.Status)
	require.Equal(t, "control failed", controlTask.Summary)
	require.Nil(t, controlTask.Assignee)
	require.Nil(t, controlTask.LeaseUntil)
}

func TestClaimAgentControlTaskRejectsInactiveTeam(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(
		t,
		"file:team-agentcontrol-claim-inactive?mode=memory&cache=shared",
	)

	teamID, err := store.CreateRun(ctx, team.RunRecord{Status: team.RunStatusPaused})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, team.RunWorker{
		ID:        "mate-paused",
		TeamID:    teamID,
		SessionID: "session-paused",
		State:     team.RunWorkerStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "must remain queued",
		Status: team.TaskStatusReady,
	})
	require.NoError(t, err)

	req := newLoopbackTeamTestRequest(
		http.MethodPost,
		"/api/runtime/agent-control/tasks/"+taskID+"/claim",
		strings.NewReader(`{"team_id":"`+teamID+`","assignee":"mate-paused","duration_sec":60}`),
	)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusConflict, rec.Code)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, team.TaskStatusReady, task.Status)
	mate, err := store.GetRunWorker(ctx, "mate-paused")
	require.NoError(t, err)
	require.NotNil(t, mate)
	require.Equal(t, team.RunWorkerStateIdle, mate.State)
}

func TestAgentControlTaskCancelledPersistsLifecycleMailbox(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{DSN: "file:team-release-cancel-lifecycle?mode=memory&cache=shared"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	eventStore := chat.NewInMemoryRuntimeStore(64)
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.sessionEventStore = eventStore
	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	teamID, err := store.CreateRun(ctx, team.RunRecord{ID: "team-release-cancel"})
	require.NoError(t, err)
	for _, mate := range []team.RunWorker{
		{ID: "mate-control", TeamID: teamID, SessionID: "control-session", State: team.RunWorkerStateBusy},
		{ID: "mate-status", TeamID: teamID, SessionID: "status-session", State: team.RunWorkerStateBusy},
		{ID: "mate-control-update", TeamID: teamID, SessionID: "control-update-session", State: team.RunWorkerStateBusy},
	} {
		_, err = store.UpsertRunWorker(ctx, mate)
		require.NoError(t, err)
	}
	controlAssignee := "mate-control"
	statusAssignee := "mate-status"
	controlUpdateAssignee := "mate-control-update"
	controlTaskID, err := store.CreateTask(ctx, team.Task{
		ID:       "task-control-cancel",
		TeamID:   teamID,
		Title:    "control cancel",
		Status:   team.TaskStatusRunning,
		Assignee: &controlAssignee,
	})
	require.NoError(t, err)
	statusTaskID, err := store.CreateTask(ctx, team.Task{
		ID:       "task-status-cancel",
		TeamID:   teamID,
		Title:    "status cancel",
		Status:   team.TaskStatusRunning,
		Assignee: &statusAssignee,
	})
	require.NoError(t, err)
	controlUpdateTaskID, err := store.CreateTask(ctx, team.Task{
		ID:       "task-control-update-cancel",
		TeamID:   teamID,
		Title:    "control update cancel",
		Status:   team.TaskStatusRunning,
		Assignee: &controlUpdateAssignee,
	})
	require.NoError(t, err)

	controlReq := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/"+controlTaskID+"/release", strings.NewReader(`{"workflow":"spawn_team","status":"cancelled","summary":"control cancelled"}`))
	controlReq.Header.Set("Content-Type", "application/json")
	controlRec := httptest.NewRecorder()
	router.ServeHTTP(controlRec, controlReq)
	require.Equal(t, http.StatusOK, controlRec.Code)

	statusReq := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/"+statusTaskID+"/status", strings.NewReader(`{"workflow":"spawn_team","status":"cancelled","summary":"status cancelled"}`))
	statusReq.Header.Set("Content-Type", "application/json")
	statusRec := httptest.NewRecorder()
	router.ServeHTTP(statusRec, statusReq)
	require.Equal(t, http.StatusOK, statusRec.Code)

	controlUpdateReq := newLoopbackTeamTestRequest(http.MethodPatch, "/api/runtime/agent-control/tasks/"+controlUpdateTaskID, strings.NewReader(`{"workflow":"spawn_team","team_id":"team-release-cancel","status":"cancelled","summary":"control update cancelled"}`))
	controlUpdateReq.Header.Set("Content-Type", "application/json")
	controlUpdateRec := httptest.NewRecorder()
	router.ServeHTTP(controlUpdateRec, controlUpdateReq)
	require.Equal(t, http.StatusOK, controlUpdateRec.Code)

	events, err := store.ListTeamEvents(ctx, team.TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.True(t, hasCancelledTaskEvent(events, controlTaskID, "mate-control"))
	require.True(t, hasCancelledTaskEvent(events, statusTaskID, "mate-status"))
	require.True(t, hasCancelledTaskEvent(events, controlUpdateTaskID, "mate-control-update"))
	require.True(t, hasCancelledMailbox(t, eventStore, "control-session", controlTaskID, "mate-control"))
	require.True(t, hasCancelledMailbox(t, eventStore, "status-session", statusTaskID, "mate-status"))
	require.True(t, hasCancelledMailbox(t, eventStore, "control-update-session", controlUpdateTaskID, "mate-control-update"))
}

func TestListAgentControlTasksHandlerProjectsTeamTasks(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:team-agentcontrol-tasks?mode=memory&cache=shared")

	teamID, err := store.CreateRun(ctx, team.RunRecord{ID: "team-1"})
	require.NoError(t, err)
	assignee := "mate-1"
	_, err = store.UpsertRunWorker(ctx, team.RunWorker{
		ID:        assignee,
		TeamID:    teamID,
		Name:      "Mate One",
		SessionID: "mate-session-1",
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, team.Task{
		ID:       "task-agentcontrol",
		TeamID:   teamID,
		Title:    "Projected task",
		Status:   team.TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	req := newLoopbackTeamTestRequest(http.MethodGet, "/api/runtime/agent-control/tasks?workflow=spawn_team&team_id="+teamID+"&status=running&limit=5", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var payload struct {
		Tasks []struct {
			ID        string `json:"id"`
			Workflow  string `json:"workflow"`
			TeamID    string `json:"team_id"`
			Assignee  string `json:"assignee"`
			SessionID string `json:"session_id"`
			Path      string `json:"path"`
			Title     string `json:"title"`
			Status    string `json:"status"`
		} `json:"tasks"`
		Count   int                    `json:"count"`
		Filters map[string]interface{} `json:"filters"`
	}
	require.NoError(t, decodeJSONResponse(rec, &payload))
	require.Equal(t, 1, payload.Count)
	require.Len(t, payload.Tasks, 1)
	task := payload.Tasks[0]
	require.Equal(t, "task-agentcontrol", task.ID)
	require.Equal(t, "spawn_team", task.Workflow)
	require.Equal(t, teamID, task.TeamID)
	require.Equal(t, assignee, task.Assignee)
	require.Equal(t, "mate-session-1", task.SessionID)
	require.Equal(t, "/root/teams/team-1/mate-1", task.Path)
	require.Equal(t, "Projected task", task.Title)
	require.Equal(t, "running", task.Status)
	require.Equal(t, "spawn_team", payload.Filters["workflow"])
	require.Equal(t, teamID, payload.Filters["team_id"])
}

func TestCreateAgentControlTaskEndpointRejectsInvalidDifficulty(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:agentcontrol-create-invalid-difficulty?mode=memory&cache=shared")

	_, err := store.CreateRun(ctx, team.RunRecord{ID: "team-1"})
	require.NoError(t, err)

	req := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks", strings.NewReader(`{"id":"task-control-invalid","workflow":"spawn_team","team_id":"team-1","title":"bad difficulty","difficulty":"extreme"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "invalid task difficulty")

	created, err := store.GetTask(ctx, "task-control-invalid")
	require.NoError(t, err)
	require.Nil(t, created)
}

func TestAgentControlTaskWriteHandlersUseTaskRegistrySeams(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:team-agentcontrol-task-write-handlers?mode=memory&cache=shared")

	teamID, err := store.CreateRun(ctx, team.RunRecord{ID: "team-1"})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, team.RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "session-mate-1",
		State:     team.RunWorkerStateIdle,
	})
	require.NoError(t, err)

	createReq := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks", strings.NewReader(`{"id":"task-control","workflow":"spawn_team","team_id":"team-1","title":"Control task","difficulty":"expert","difficulty_rationale":"Control API create path.","status":"ready","assignee":"mate-1","write_paths":["docs/plan.md"]}`))
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	router.ServeHTTP(createRec, createReq)
	require.Equal(t, http.StatusCreated, createRec.Code)
	var createPayload struct {
		Task struct {
			ID                  string `json:"id"`
			Workflow            string `json:"workflow"`
			TeamID              string `json:"team_id"`
			Difficulty          string `json:"difficulty"`
			DifficultyRationale string `json:"difficulty_rationale"`
			Status              string `json:"status"`
			Assignee            string `json:"assignee"`
		} `json:"task"`
	}
	require.NoError(t, decodeJSONResponse(createRec, &createPayload))
	require.Equal(t, "task-control", createPayload.Task.ID)
	require.Equal(t, "spawn_team", createPayload.Task.Workflow)
	require.Equal(t, teamID, createPayload.Task.TeamID)
	require.Equal(t, "expert", createPayload.Task.Difficulty)
	require.Equal(t, "Control API create path.", createPayload.Task.DifficultyRationale)
	require.Equal(t, "ready", createPayload.Task.Status)
	require.Equal(t, "mate-1", createPayload.Task.Assignee)

	task, err := store.GetTask(ctx, "task-control")
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, int64(1), task.Version)
	require.Equal(t, team.TaskDifficultyExpert, task.Difficulty)
	require.Equal(t, "Control API create path.", task.DifficultyRationale)

	depReq := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks", strings.NewReader(`{"id":"task-dependency","workflow":"spawn_team","team_id":"team-1","title":"Dependency","status":"done"}`))
	depReq.Header.Set("Content-Type", "application/json")
	depRec := httptest.NewRecorder()
	router.ServeHTTP(depRec, depReq)
	require.Equal(t, http.StatusCreated, depRec.Code)

	dependencyReq := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/task-control/dependencies", strings.NewReader(`{"workflow":"spawn_team","team_id":"team-1","depends_on_id":"task-dependency"}`))
	dependencyReq.Header.Set("Content-Type", "application/json")
	dependencyRec := httptest.NewRecorder()
	router.ServeHTTP(dependencyRec, dependencyReq)
	require.Equal(t, http.StatusOK, dependencyRec.Code)
	deps, err := store.ListTaskDependencies(ctx, "task-control")
	require.NoError(t, err)
	require.Equal(t, []string{"task-dependency"}, deps)

	listDependencyReq := newLoopbackTeamTestRequest(http.MethodGet, "/api/runtime/agent-control/tasks/task-control/dependencies?workflow=spawn_team&team_id=team-1&include_dependents=true", nil)
	listDependencyRec := httptest.NewRecorder()
	router.ServeHTTP(listDependencyRec, listDependencyReq)
	require.Equal(t, http.StatusOK, listDependencyRec.Code)
	var listDependencyPayload struct {
		TaskID       string `json:"task_id"`
		Dependencies []string
		Dependents   []string `json:"dependents"`
		Edges        []struct {
			ID          string    `json:"id"`
			Workflow    string    `json:"workflow"`
			TeamID      string    `json:"team_id"`
			TaskID      string    `json:"task_id"`
			DependsOnID string    `json:"depends_on_id"`
			CreatedAt   time.Time `json:"created_at"`
		} `json:"edges"`
		Count int `json:"count"`
	}
	require.NoError(t, decodeJSONResponse(listDependencyRec, &listDependencyPayload))
	require.Equal(t, "task-control", listDependencyPayload.TaskID)
	require.Equal(t, []string{"task-dependency"}, listDependencyPayload.Dependencies)
	require.Empty(t, listDependencyPayload.Dependents)
	require.Len(t, listDependencyPayload.Edges, 1)
	require.NotEmpty(t, listDependencyPayload.Edges[0].ID)
	require.Equal(t, "spawn_team", listDependencyPayload.Edges[0].Workflow)
	require.Equal(t, teamID, listDependencyPayload.Edges[0].TeamID)
	require.Equal(t, "task-control", listDependencyPayload.Edges[0].TaskID)
	require.Equal(t, "task-dependency", listDependencyPayload.Edges[0].DependsOnID)
	require.False(t, listDependencyPayload.Edges[0].CreatedAt.IsZero())
	require.Equal(t, 1, listDependencyPayload.Count)

	graphEventsReq := newLoopbackTeamTestRequest(http.MethodGet, "/api/runtime/agent-control/tasks/events?workflow=spawn_team&team_id=team-1&event_type=task.dependency.created&after_seq=0&limit=5", nil)
	graphEventsRec := httptest.NewRecorder()
	router.ServeHTTP(graphEventsRec, graphEventsReq)
	require.Equal(t, http.StatusOK, graphEventsRec.Code)
	var graphEventsPayload struct {
		Events []struct {
			Seq          int64     `json:"seq"`
			TeamSeq      int64     `json:"team_seq"`
			Workflow     string    `json:"workflow"`
			TeamID       string    `json:"team_id"`
			EventType    string    `json:"event_type"`
			TaskID       string    `json:"task_id"`
			DependsOnID  string    `json:"depends_on_id"`
			DependencyID string    `json:"dependency_id"`
			CreatedAt    time.Time `json:"created_at"`
		} `json:"events"`
		Count int `json:"count"`
	}
	require.NoError(t, decodeJSONResponse(graphEventsRec, &graphEventsPayload))
	require.Equal(t, 1, graphEventsPayload.Count)
	require.Len(t, graphEventsPayload.Events, 1)
	require.Equal(t, int64(1), graphEventsPayload.Events[0].Seq)
	require.Equal(t, int64(1), graphEventsPayload.Events[0].TeamSeq)
	require.Equal(t, "spawn_team", graphEventsPayload.Events[0].Workflow)
	require.Equal(t, teamID, graphEventsPayload.Events[0].TeamID)
	require.Equal(t, team.TaskDependencyCreatedEvent, graphEventsPayload.Events[0].EventType)
	require.Equal(t, "task-control", graphEventsPayload.Events[0].TaskID)
	require.Equal(t, "task-dependency", graphEventsPayload.Events[0].DependsOnID)
	require.NotEmpty(t, graphEventsPayload.Events[0].DependencyID)
	require.False(t, graphEventsPayload.Events[0].CreatedAt.IsZero())

	claimBody := `{"workflow":"spawn_team","team_id":"team-1","assignee":"mate-1","expected_version":1,"duration_sec":600,"use_path_claims":true,"write_paths":["docs/plan.md"],"workspace_root":"workspace"}`
	claimReq := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/task-control/claim", strings.NewReader(claimBody))
	claimReq.Header.Set("Content-Type", "application/json")
	claimRec := httptest.NewRecorder()
	router.ServeHTTP(claimRec, claimReq)
	require.Equal(t, http.StatusOK, claimRec.Code)
	var claimPayload struct {
		Task struct {
			ID           string `json:"id"`
			Status       string `json:"status"`
			FencingToken string `json:"fencing_token"`
		} `json:"task"`
		Claimed bool `json:"claimed"`
	}
	require.NoError(t, decodeJSONResponse(claimRec, &claimPayload))
	require.True(t, claimPayload.Claimed)
	require.Equal(t, "running", claimPayload.Task.Status)

	claims, err := store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, "workspace/docs/plan.md", claims[0].Path)

	terminalBody, err := json.Marshal(map[string]interface{}{
		"workflow":      "spawn_team",
		"run_id":        "team-1",
		"status":        "done",
		"summary":       "finished",
		"result_ref":    "artifact://done",
		"reporter_id":   "worker-1",
		"fencing_token": claimPayload.Task.FencingToken,
	})
	require.NoError(t, err)
	terminalReq := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/task-control/terminal", strings.NewReader(string(terminalBody)))
	terminalReq.Header.Set("Content-Type", "application/json")
	terminalRec := httptest.NewRecorder()
	router.ServeHTTP(terminalRec, terminalReq)
	require.Equal(t, http.StatusOK, terminalRec.Code)
	var terminalPayload struct {
		Task struct {
			ID      string `json:"id"`
			Status  string `json:"status"`
			Summary string `json:"summary"`
		} `json:"task"`
	}
	require.NoError(t, decodeJSONResponse(terminalRec, &terminalPayload))
	require.Equal(t, "done", terminalPayload.Task.Status)
	require.Equal(t, "finished", terminalPayload.Task.Summary)

	updated, err := store.GetTask(ctx, "task-control")
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Equal(t, team.TaskStatusDone, updated.Status)
	require.Nil(t, updated.Assignee)
	require.Nil(t, updated.LeaseUntil)
	require.NotNil(t, updated.ResultRef)
	require.Equal(t, "artifact://done", *updated.ResultRef)
	claims, err = store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.Empty(t, claims)

	mate, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	require.Equal(t, team.RunWorkerStateIdle, mate.State)
}

func TestAgentControlTaskBlockHandlerUsesTaskRegistrySeam(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:team-agentcontrol-task-block-handler?mode=memory&cache=shared")

	teamID, err := store.CreateRun(ctx, team.RunRecord{ID: "team-1"})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, team.RunWorker{
		ID:     "mate-1",
		TeamID: teamID,
		State:  team.RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, team.Task{
		ID:       "task-block-control",
		TeamID:   teamID,
		Title:    "Block through control",
		Status:   team.TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	req := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/"+taskID+"/block", strings.NewReader(`{"workflow":"spawn_team","run_id":"team-1","summary":"waiting on dependency","reporter_id":"worker-1"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var payload struct {
		Task struct {
			ID      string `json:"id"`
			Status  string `json:"status"`
			Summary string `json:"summary"`
		} `json:"task"`
	}
	require.NoError(t, decodeJSONResponse(rec, &payload))
	require.Equal(t, taskID, payload.Task.ID)
	require.Equal(t, "blocked", payload.Task.Status)
	require.Equal(t, "waiting on dependency", payload.Task.Summary)

	updated, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Equal(t, team.TaskStatusBlocked, updated.Status)
	require.Equal(t, "waiting on dependency", updated.Summary)
	mate, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	require.Equal(t, team.RunWorkerStateBlocked, mate.State)
}

func TestAgentControlTaskOutcomeHandlersAuditRejectedStaleFencingToken(t *testing.T) {
	ctx, store, router := newTeamTaskOutcomeTestRouter(t, "file:team-agentcontrol-stale-outcome-audit?mode=memory&cache=shared")
	teamID, err := store.CreateRun(ctx, team.RunRecord{ID: "team-stale-outcome"})
	require.NoError(t, err)

	tests := []struct {
		name      string
		taskID    string
		path      string
		body      string
		outcome   string
		requestID string
	}{
		{
			name:      "terminal",
			taskID:    "task-stale-terminal",
			path:      "/terminal",
			body:      `{"workflow":"spawn_team","run_id":"team-stale-outcome","status":"done","summary":"must not be applied","reporter_id":"untrusted-claim","fencing_token":"stale-token"}`,
			outcome:   "done",
			requestID: "req-stale-terminal",
		},
		{
			name:      "blocked",
			taskID:    "task-stale-blocked",
			path:      "/block",
			body:      `{"workflow":"spawn_team","run_id":"team-stale-outcome","summary":"must not be applied","reporter_id":"untrusted-claim","fencing_token":"stale-token"}`,
			outcome:   "blocked",
			requestID: "req-stale-blocked",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := store.CreateTask(ctx, team.Task{
				ID:           tt.taskID,
				TeamID:       teamID,
				Title:        tt.name,
				Status:       team.TaskStatusRunning,
				FencingToken: "current-token",
			})
			require.NoError(t, err)

			req := newLoopbackTeamTestRequest(http.MethodPost, "/api/runtime/agent-control/tasks/"+tt.taskID+tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-ID", tt.requestID)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

			current, err := store.GetTask(ctx, tt.taskID)
			require.NoError(t, err)
			require.NotNil(t, current)
			require.Equal(t, team.TaskStatusRunning, current.Status)
			require.Equal(t, "current-token", current.FencingToken)

			events, err := store.ListTeamEvents(ctx, team.TeamEventFilter{
				TeamID:    teamID,
				EventType: team.TaskOutcomeRejectedEvent,
			})
			require.NoError(t, err)
			var rejected *team.TeamEventRecord
			rejectedCount := 0
			for i := range events {
				if taskID, _ := events[i].Payload["task_id"].(string); taskID == tt.taskID {
					rejected = &events[i]
					rejectedCount++
				}
			}
			require.Equal(t, 1, rejectedCount, "stale outcome should produce exactly one audit event")
			require.NotNil(t, rejected)
			require.Equal(t, "fencing_token_mismatch", rejected.Payload["rejection_reason_code"])
			require.Equal(t, tt.outcome, rejected.Payload["outcome_status"])
			require.Equal(t, tt.requestID, rejected.Payload["request_id"])
			require.NotContains(t, rejected.Payload, "summary")
			require.NotContains(t, rejected.Payload, "fencing_token")
			require.NotContains(t, rejected.Payload, "reported_task_version")
			require.NotContains(t, rejected.Payload, "reported_attempt")
		})
	}
}

func newTeamTaskOutcomeTestRouter(t *testing.T, dsn string) (context.Context, team.Store, *mux.Router) {
	t.Helper()

	store, err := team.NewSQLiteStore(&team.StoreConfig{DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.sessionHub = chat.NewSessionHub(nil)

	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	return context.Background(), store, router
}

func hasCancelledTaskEvent(events []team.TeamEventRecord, taskID string, assignee string) bool {
	for _, event := range events {
		if event.Type == "task.cancelled" &&
			teamEventPayloadString(event.Payload["task_id"]) == taskID &&
			teamEventPayloadString(event.Payload["assignee"]) == assignee &&
			teamEventPayloadString(event.Payload["status"]) == string(team.TaskStatusCancelled) {
			return true
		}
	}
	return false
}

func hasCancelledMailbox(t *testing.T, eventStore *chat.InMemoryRuntimeStore, sessionID string, taskID string, assignee string) bool {
	t.Helper()
	messages, err := eventStore.ListAgentControlMailbox(context.Background(), sessionID, 0, 0)
	require.NoError(t, err)
	for _, message := range messages {
		if message.Kind == team.TaskLifecycleMailboxKind &&
			teamEventPayloadString(message.Metadata["event_type"]) == "task.cancelled" &&
			teamEventPayloadString(message.Metadata["task_id"]) == taskID &&
			teamEventPayloadString(message.Metadata["assignee"]) == assignee {
			return true
		}
	}
	return false
}

func decodeJSONResponse(rec *httptest.ResponseRecorder, target interface{}) error {
	return json.NewDecoder(rec.Body).Decode(target)
}
