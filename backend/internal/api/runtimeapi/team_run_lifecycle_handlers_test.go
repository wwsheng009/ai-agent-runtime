package runtimeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	runtimeagent "github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestTeamRunLifecycleAPIAndEventCursor(t *testing.T) {
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team-lifecycle-api.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	handler.SetTeamStore(store)
	handler.SetScopeResolverConfig(ScopeResolverConfig{
		Enabled: true,
		APIKeyScopes: map[string]UsageScope{
			"alice-workspace-a": {UserID: "alice", WorkspaceID: "workspace-a"},
		},
	})
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	t.Cleanup(func() {
		if lifecycle := handler.teamLifecycleService(); lifecycle != nil && lifecycle.supervisor != nil {
			lifecycle.supervisor.Stop()
		}
	})
	doRequest := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-API-Key", "alice-workspace-a")
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	created := doRequest(http.MethodPost, "/api/runtime/team-runs", `{
		"goal":"Lifecycle API",
		"config":{
			"members":[{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"Do the work","assignee":"lead"}]
		}
	}`, map[string]string{"Idempotency-Key": "lifecycle-api-run"})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var createPayload struct {
		Run          team.TeamRun      `json:"run"`
		Capabilities map[string]string `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createPayload))
	require.Equal(t, "supported", createPayload.Capabilities["run_pause"])
	require.Equal(t, "supported", createPayload.Capabilities["run_resume"])
	require.Equal(t, "supported", createPayload.Capabilities["run_cancel"])
	require.Equal(t, "supported", createPayload.Capabilities["run_event_cursor"])
	require.Equal(t, "supported", createPayload.Capabilities["attempt_lineage"])

	started := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/start",
		`{"expected_version":1}`, map[string]string{"Idempotency-Key": "lifecycle-api-start"})
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())
	var startPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(started.Body.Bytes(), &startPayload))

	paused := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/pause",
		`{"expected_version":2,"reason":"maintenance"}`,
		map[string]string{"Idempotency-Key": "lifecycle-api-pause"})
	require.Equal(t, http.StatusOK, paused.Code, paused.Body.String())
	var pausePayload struct {
		Run       team.TeamRun          `json:"run"`
		Operation team.TeamRunOperation `json:"operation"`
	}
	require.NoError(t, json.Unmarshal(paused.Body.Bytes(), &pausePayload))
	require.Equal(t, "paused", pausePayload.Run.Status)
	require.Equal(t, team.TeamRunOperationStatusCompleted, pausePayload.Operation.Status)

	resumed := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/resume",
		`{"expected_version":3}`, map[string]string{"Idempotency-Key": "lifecycle-api-resume"})
	require.Equal(t, http.StatusOK, resumed.Code, resumed.Body.String())
	var resumePayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(resumed.Body.Bytes(), &resumePayload))
	require.Equal(t, team.TeamRunStatusActive, resumePayload.Run.Status)

	canceled := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/cancel",
		`{"expected_version":4,"reason":"user_cancel"}`,
		map[string]string{"Idempotency-Key": "lifecycle-api-cancel"})
	require.Equal(t, http.StatusOK, canceled.Code, canceled.Body.String())
	var cancelPayload struct {
		Run team.TeamRun `json:"run"`
	}
	require.NoError(t, json.Unmarshal(canceled.Body.Bytes(), &cancelPayload))
	require.Equal(t, string(team.RunStatusCanceled), cancelPayload.Run.Status)

	events := doRequest(http.MethodGet,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/events?after_seq=0&limit=100", "", nil)
	require.Equal(t, http.StatusOK, events.Code, events.Body.String())
	var eventsPayload struct {
		Events     []team.TeamEventRecord `json:"events"`
		NextCursor int64                  `json:"next_cursor"`
	}
	assert.NotContains(t, events.Body.String(), `"team_id"`)
	assert.Contains(t, events.Body.String(), `"run_id":"`+createPayload.Run.ID+`"`)
	require.NoError(t, json.Unmarshal(events.Body.Bytes(), &eventsPayload))
	require.NotEmpty(t, eventsPayload.Events)
	require.Greater(t, eventsPayload.NextCursor, int64(0))
	types := map[string]bool{}
	for _, event := range eventsPayload.Events {
		types[event.Type] = true
	}
	require.True(t, types["team.run.started"])
	require.True(t, types["team.run.paused"])
	require.True(t, types["team.run.resumed"])
	require.True(t, types["team.run.canceled"])

	retry := doRequest(http.MethodPost,
		"/api/runtime/team-runs/"+createPayload.Run.ID+"/retry",
		`{"expected_version":5,"reason":"after_cancel"}`,
		map[string]string{"Idempotency-Key": "lifecycle-api-retry"})
	require.Equal(t, http.StatusCreated, retry.Code, retry.Body.String())
	var retryPayload struct {
		Run       team.TeamRun          `json:"run"`
		Operation team.TeamRunOperation `json:"operation"`
	}
	require.NoError(t, json.Unmarshal(retry.Body.Bytes(), &retryPayload))
	require.Equal(t, createPayload.Run.ID, retryPayload.Run.RetryOfRunID)
	require.Equal(t, retryPayload.Run.ID, retryPayload.Operation.ResultRunID)

	attempts := doRequest(http.MethodGet,
		"/api/runtime/team-runs/"+retryPayload.Run.ID+"/attempts", "", nil)
	require.Equal(t, http.StatusOK, attempts.Code, attempts.Body.String())
	var attemptsPayload struct {
		Attempts []team.TeamRunAttempt `json:"attempts"`
	}
	require.NoError(t, json.Unmarshal(attempts.Body.Bytes(), &attemptsPayload))
	require.Len(t, attemptsPayload.Attempts, 2)
}

func newChatTeamRunForLifecycleTest(t *testing.T, path string) (*team.SQLiteStore, *team.TeamRun) {
	t.Helper()
	ctx := t.Context()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	// Only a trusted chat draft has a parent; the HTTP caller cannot supply one.
	draft, err := store.CreateTeamRunDraft(ctx, team.TeamRunCreateRequest{
		OwnerID: "alice", WorkspaceID: "ws", SourceSessionID: "parent", Goal: "verify", IdempotencyKey: "create",
		Config: json.RawMessage(`{
			"members":[{"id":"worker","session_id":"session-1"}],
			"tasks":[{"id":"work","title":"Work","assignee":"worker"}]
		}`),
	})
	require.NoError(t, err)
	run, err := store.StartTeamRun(ctx, team.TeamRunStartRequest{
		OwnerID: draft.OwnerID, WorkspaceID: draft.WorkspaceID, RunID: draft.ID,
		ExpectedVersion: draft.Version, IdempotencyKey: "start",
	})
	require.NoError(t, err)
	return store, run
}

func TestTeamRunDetailAndLifecycleReplayUseCurrentSummary(t *testing.T) {
	for _, tc := range []struct {
		name, state, text string
	}{
		{"failure", team.TeamRunSummaryFailed, ""},
		{"fallback", team.TeamRunSummaryFailed, "partial evidence"},
		{"fallback-ready", team.TeamRunSummaryReady, "task rollup"},
		{"ready", team.TeamRunSummaryReady, "latest"},
		{"cancel", team.TeamRunSummaryNotApplicable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store, run := newChatTeamRunForLifecycleTest(t, filepath.Join(t.TempDir(), "detail.db"))
			id := run.ID
			appendEvent := func(kind string, payload map[string]any) int64 {
				t.Helper()
				seq, err := store.AppendTeamEvent(ctx, team.TeamEvent{TeamID: id, Type: kind, Payload: payload})
				require.NoError(t, err)
				return seq
			}
			if tc.name == "cancel" {
				_, _, err := store.CancelTeamRun(ctx, team.TeamRunLifecycleRequest{
					OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
					ExpectedVersion: run.Version, IdempotencyKey: "cancel",
				})
				require.NoError(t, err)
			} else {
				require.NoError(t, store.UpdateRunStatus(ctx, id, team.RunStatusDone))
			}
			appendEvent("task.completed", map[string]any{"task_id": "work"})
			appendEvent("team.summary", map[string]any{"summary": "obsolete"})
			require.NoError(t, store.SyncTeamRunTerminalState(ctx, id))
			before, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
			require.NoError(t, err)
			for range 18 {
				appendEvent("team.progress", nil)
			}
			var seq int64
			switch tc.name {
			case "failure":
				appendEvent("team.summary.failed", map[string]any{"summary": "diagnostic"})
			case "fallback":
				seq = appendEvent("team.summary", map[string]any{"summary": tc.text, "error_type": "lead_session_error", "summary_source": "fallback"})
			case "fallback-ready":
				seq = appendEvent("team.summary", map[string]any{"summary": tc.text, "used_fallback": true})
			case "ready":
				seq = appendEvent("team.summary", map[string]any{"summary": tc.text})
			case "cancel":
				appendEvent("team.summary", map[string]any{"summary": "late"})
			}
			appendEvent("team.progress", nil)

			h := NewHandler(skill.NewRegistry(nil), nil, nil)
			h.teamStore = store
			h.SetScopeResolverConfig(ScopeResolverConfig{Enabled: true, APIKeyScopes: map[string]UsageScope{
				"alice-ws":    {UserID: run.OwnerID, WorkspaceID: run.WorkspaceID},
				"alice-other": {UserID: run.OwnerID, WorkspaceID: "other"},
			}})
			router := mux.NewRouter()
			h.RegisterRoutes(router)
			t.Cleanup(func() { h.teamLifecycleService().supervisor.Stop() })
			get := func(key string, status int) []byte {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, "/api/runtime/team-runs/"+run.ID, nil)
				req.Header.Set("X-API-Key", key)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, status, rec.Code, rec.Body.String())
				return rec.Body.Bytes()
			}
			require.NotContains(t, string(get("alice-other", http.StatusNotFound)), "latest_summary")
			var result struct {
				Run                   team.TeamRun `json:"run"`
				LatestSummary         string       `json:"latest_summary"`
				LatestSummarySeq      int64        `json:"latest_summary_seq"`
				LatestSummaryFallback bool         `json:"latest_summary_fallback"`
			}
			require.NoError(t, json.Unmarshal(get("alice-ws", http.StatusOK), &result))
			after, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
			require.NoError(t, err)
			require.Equal(t, before, after, "reading the current summary must not project the Run")
			require.Equal(t, before.EventSeq, result.Run.EventSeq)
			assert.Equal(t, tc.state, result.Run.SummaryState)
			assert.Equal(t, tc.text, result.LatestSummary)
			assert.Equal(t, seq, result.LatestSummarySeq)
			assert.Equal(t, tc.name == "fallback" || tc.name == "fallback-ready", result.LatestSummaryFallback)

			h.teamLifecycleService().ReplayStoredTerminalEvents(id)
			bus := h.getRuntimeEventBus()
			require.Len(t, bus.Query(runtimeevents.QueryFilter{TeamID: id, EventType: "team.task.completed", Limit: 10}), 1)
			replayed := bus.Query(runtimeevents.QueryFilter{TeamID: id, EventType: "team.summary", Limit: 10})
			if tc.text == "" {
				require.Empty(t, replayed)
			} else {
				require.Len(t, replayed, 1)
				require.Equal(t, tc.text, replayed[0].Payload["summary"])
			}
		})
	}
}

func TestTeamWaitAPIReportsRecoveredOutcomeFromBrokerStore(t *testing.T) {
	ctx := t.Context()
	store, run := newChatTeamRunForLifecycleTest(t, filepath.Join(t.TempDir(), "wait.db"))
	require.NoError(t, store.UpdateRunStatus(ctx, run.ID, team.RunStatusDone))
	_, err := store.AppendTeamEvent(ctx, team.TeamEvent{TeamID: run.ID, Type: "team.completed",
		Payload: map[string]any{"status": "done"}})
	require.NoError(t, err)
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	h.teamStore = store
	a := runtimeagent.NewAgent(&runtimeagent.Config{Name: "team-wait", Model: "test-model"}, nil)
	h.applyAgentRuntimeServices(a, nil)
	broker := a.GetToolBroker()
	require.NotNil(t, broker)
	// The waiting broker still owns the first live handle. The new mailbox
	// must receive its result, not replay a Team ID against the second handle.
	other, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "other.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	h.SetTeamStore(other)
	mailbox := agentmailbox.NewMemoryStore()
	h.SetAgentMailboxStore(mailbox)
	t.Cleanup(func() { h.teamLifecycleService().supervisor.Stop() })
	for i := 0; i < 2; i++ {
		result, _, err := broker.ExecuteToolCall(ctx, run.SourceSessionID, types.ToolCall{
			ID: "wait", Name: toolbroker.ToolTeamWait, Args: map[string]any{"team_id": run.ID},
		})
		require.NoError(t, err)
		require.True(t, result.(toolbroker.WaitTeamResult).SummaryReady)
		page, err := mailbox.ReadAfter(ctx, run.SourceSessionID, agentmailbox.ConsumerParent, 0, 10)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Equal(t, "team:"+run.ID, page[0].TaskID)
	}
}

func TestTeamStoreReloadReplaysCommittedRunToExistingMailbox(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "reload.db")
	store, run := newChatTeamRunForLifecycleTest(t, path)
	_, _, err := store.CancelTeamRun(ctx, team.TeamRunLifecycleRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, IdempotencyKey: "cancel",
	})
	require.NoError(t, err)
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	mailbox := agentmailbox.NewMemoryStore()
	h.SetAgentMailboxStore(mailbox)
	h.runtimeConfig = runtimecfg.DefaultRuntimeConfig()
	h.runtimeConfig.Team.StorePath = path
	h.runtimeConfig.Team.StoreDSN = ""
	t.Cleanup(func() {
		h.teamLifecycleService().supervisor.Stop()
		if current := h.getTeamStore(); current != nil {
			_ = current.Close()
		}
	})
	reloaded, err := h.refreshTeamStore(h.runtimeConfig, "", "", "")
	require.NoError(t, err)
	require.True(t, reloaded)
	require.Eventually(t, func() bool {
		page, err := mailbox.ReadAfter(ctx, run.SourceSessionID, agentmailbox.ConsumerParent, 0, 10)
		return err == nil && len(page) == 1 && page[0].TaskID == "team:"+run.ID && page[0].Status == agentmailbox.StatusCanceled
	}, 2*time.Second, 10*time.Millisecond)
}

func TestTeamRunCancelAPIReportsCommittedCancellationToChatParent(t *testing.T) {
	ctx := t.Context()
	store, run := newChatTeamRunForLifecycleTest(t, filepath.Join(t.TempDir(), "cancel.db"))
	h := NewHandler(skill.NewRegistry(nil), nil, nil)
	mailbox := agentmailbox.NewMemoryStore()
	// No asynchronous startup replay: only the HTTP path can deliver here.
	h.teamStore, h.agentMailbox = store, mailbox
	h.SetScopeResolverConfig(ScopeResolverConfig{Enabled: true, APIKeyScopes: map[string]UsageScope{
		"alice-ws": {UserID: run.OwnerID, WorkspaceID: run.WorkspaceID},
	}})
	router := mux.NewRouter()
	h.RegisterRoutes(router)
	t.Cleanup(func() { h.teamLifecycleService().supervisor.Stop() })
	cancel := func(body string, expected int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/runtime/team-runs/"+run.ID+"/cancel", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "alice-ws")
		req.Header.Set("Idempotency-Key", "cancel")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, expected, rec.Code, rec.Body.String())
	}
	read := func() []agentmailbox.Message {
		t.Helper()
		page, err := mailbox.ReadAfter(ctx, run.SourceSessionID, agentmailbox.ConsumerParent, 0, 10)
		require.NoError(t, err)
		return page
	}
	cancel(`{"expected_version":1}`, http.StatusConflict)
	require.Empty(t, read())
	cancel(`{"expected_version":2}`, http.StatusOK)
	page := read()
	require.Len(t, page, 1)
	require.Equal(t, agentmailbox.StatusCanceled, page[0].Status)
	require.Equal(t, "team:"+run.ID, page[0].TaskID)
	cancel(`{"expected_version":2}`, http.StatusOK)
	h.replayTerminalTeamReports(ctx, store)
	require.Equal(t, page, read())
	current, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.Equal(t, run.Version+1, current.Version)
}
