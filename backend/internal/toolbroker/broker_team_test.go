package toolbroker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type plannerSessionClient struct {
	response string
}

func (c *plannerSessionClient) SubmitPrompt(ctx context.Context, sessionID, prompt string, runMeta *team.RunMeta) (*team.SessionResult, error) {
	return &team.SessionResult{
		Success: true,
		Output:  c.response,
	}, nil
}

func newTeamStore(t *testing.T) *team.SQLiteStore {
	t.Helper()
	return teamTestStore(t)
}

func teamTestStore(t *testing.T) *team.SQLiteStore {
	t.Helper()
	store, err := team.NewSQLiteStore(&team.StoreConfig{
		DSN: "file:toolbroker-team-test-" + time.Now().UTC().Format("150405.000000000") + "?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestBrokerExecuteSendTeamMessageUsesRunMetaDefaults(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "task-1",
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamSend, map[string]interface{}{
		"to_agent": "lead",
		"kind":     "question",
		"body":     "blocked on tests",
	})
	require.NoError(t, err)

	result, ok := raw.(SendTeamMessageResult)
	require.True(t, ok)
	assert.Equal(t, teamID, result.TeamID)
	assert.Equal(t, "mate-1", result.FromAgent)
	assert.Equal(t, "lead", result.ToAgent)
	assert.Equal(t, taskID, result.TaskID)

	messages, err := store.ListMail(ctx, team.MailFilter{
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "mate-1", messages[0].FromAgent)
	assert.Equal(t, "lead", messages[0].ToAgent)
	require.NotNil(t, messages[0].TaskID)
	assert.Equal(t, taskID, *messages[0].TaskID)
}

func TestBrokerDefinitionsMarkCanonicalAndCompatibilityOutcomeTools(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}

	defs := broker.Definitions()
	var reportDef, blockDef *types.ToolDefinition
	for i := range defs {
		switch defs[i].Name {
		case ToolTeamTaskReport:
			reportDef = &defs[i]
		case ToolTeamTaskBlock:
			blockDef = &defs[i]
		}
	}

	require.NotNil(t, reportDef)
	require.NotNil(t, blockDef)
	require.NotNil(t, reportDef.Metadata)
	require.NotNil(t, blockDef.Metadata)
	assert.Equal(t, true, reportDef.Metadata["canonical"])
	assert.Contains(t, reportDef.Description, "structured done, failed, blocked, or handoff")
	assert.Equal(t, true, blockDef.Metadata["compatibility_alias"])
	assert.Equal(t, ToolTeamTaskReport, blockDef.Metadata["canonical_tool"])
	assert.Contains(t, blockDef.Description, "Compatibility alias")

	reportParams, ok := reportDef.Parameters["properties"].(map[string]interface{})
	require.True(t, ok)
	reportTaskStatus, ok := reportParams["task_status"].(map[string]interface{})
	require.True(t, ok)
	reportEnum, ok := reportTaskStatus["enum"].([]string)
	require.True(t, ok)
	assert.Equal(t, []string{"done", "failed", "blocked", "handoff"}, reportEnum)

	blockParams, ok := blockDef.Parameters["properties"].(map[string]interface{})
	require.True(t, ok)
	blockTaskStatus, ok := blockParams["task_status"].(map[string]interface{})
	require.True(t, ok)
	blockEnum, ok := blockTaskStatus["enum"].([]string)
	require.True(t, ok)
	assert.Equal(t, []string{"blocked", "handoff"}, blockEnum)
}

func TestBrokerDefinitionsIncludeBrokerSourceMetadata(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}

	defs := broker.Definitions()
	require.NotEmpty(t, defs)
	for _, def := range defs {
		require.NotNilf(t, def.Metadata, "expected metadata for %s", def.Name)
		assert.Equalf(t, toolresult.SourceBroker, def.Metadata[toolresult.SourceKey], "unexpected %s for %s", toolresult.SourceKey, def.Name)
	}
}

func TestBrokerDefinitionsDisableEmptyReplayCacheForVolatileReads(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store, AgentSessions: &fakeAgentSessionController{}}
	wantVolatile := map[string]bool{
		ToolJobOutput:       false,
		ToolSubagentList:    false,
		ToolSubagentWait:    false,
		ToolSubagentEvents:  false,
		ToolTeamWait:        false,
		ToolTeamMailbox:     false,
		ToolTeamTaskSpec:    false,
		ToolTeamTaskContext: false,
	}
	for _, def := range broker.Definitions() {
		if _, tracked := wantVolatile[def.Name]; !tracked {
			continue
		}
		enabled, ok := types.BoolMetadataValue(def.Metadata, types.ToolMetadataEmptyReplayCacheKey)
		if !ok || enabled {
			t.Fatalf("expected %s=false for volatile tool %s, metadata=%#v", types.ToolMetadataEmptyReplayCacheKey, def.Name, def.Metadata)
		}
		wantVolatile[def.Name] = true
	}
	for name, found := range wantVolatile {
		if !found {
			t.Fatalf("expected volatile tool definition %s", name)
		}
	}
}

func TestBrokerDefinitionsAnnotateActiveTeamRunRequirements(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}

	defs := broker.Definitions()
	required := map[string]bool{
		ToolTeamSend:        false,
		ToolTeamMailbox:     false,
		ToolTeamTaskSpec:    false,
		ToolTeamTaskContext: false,
		ToolTeamTaskReport:  false,
		ToolTeamTaskBlock:   false,
	}

	for _, def := range defs {
		if _, ok := required[def.Name]; !ok {
			continue
		}
		required[def.Name] = true
		require.NotNil(t, def.Metadata)
		assert.Equal(t, "requires_active_team_run", def.Metadata["availability"])
		assert.Equal(t, true, def.Metadata["defer_loading"])
		assert.Contains(t, def.Description, "Requires an active Team Run")
		assert.Contains(t, def.Description, "team_run_create")
	}

	for name, found := range required {
		assert.True(t, found, "expected definition for %s", name)
	}
}

func TestBrokerDefinitionsForContext_HidesTeamOnlyToolsWithoutActiveRun(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}

	names := toolDefinitionNames(broker.DefinitionsForContext(context.Background()))
	assert.Contains(t, names, ToolTeamWait)
	for _, hidden := range []string{
		ToolTeamSend,
		ToolTeamMailbox,
		ToolTeamTaskSpec,
		ToolTeamTaskContext,
		ToolTeamTaskReport,
		ToolTeamTaskBlock,
	} {
		assert.NotContains(t, names, hidden)
	}
}

func TestBrokerTeamWaitDefinitionExplainsCursorAndSummaryContract(t *testing.T) {
	broker := &Broker{TeamStore: newTeamStore(t)}
	var waitDefinition *types.ToolDefinition
	for _, definition := range broker.Definitions() {
		if definition.Name == ToolTeamWait {
			waitDefinition = &definition
			break
		}
	}
	require.NotNil(t, waitDefinition)
	assert.Contains(t, waitDefinition.Description, "pass the returned next_cursor back as after_seq")
	assert.Contains(t, waitDefinition.Description, "never use latest_seq as the continuation cursor")
	assert.Contains(t, waitDefinition.Description, "timeout only ends this observation")
	assert.Contains(t, waitDefinition.Description, "only when summary_state=ready")

	properties, ok := waitDefinition.Parameters["properties"].(map[string]interface{})
	require.True(t, ok)
	afterSeq, ok := properties["after_seq"].(map[string]interface{})
	require.True(t, ok)
	assert.Contains(t, afterSeq["description"], "previous result's next_cursor")
	assert.Contains(t, afterSeq["description"], "latest_seq is a high-water mark")
}

func TestBrokerDefinitionsForContext_IncludesTeamOnlyToolsWithActiveRun(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}

	runCtx := team.WithRunMeta(context.Background(), &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:  "team-1",
			AgentID: "lead",
		},
	})

	names := toolDefinitionNames(broker.DefinitionsForContext(runCtx))
	for _, required := range []string{
		ToolTeamWait,
		ToolTeamSend,
		ToolTeamMailbox,
		ToolTeamTaskSpec,
		ToolTeamTaskContext,
		ToolTeamTaskReport,
		ToolTeamTaskBlock,
	} {
		assert.Contains(t, names, required)
	}
}

func TestBrokerDefinitionsForContext_HidesOutcomeToolsWithoutActiveTeamRun(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(context.Background(), &team.RunMeta{
		CompletionRequirement: "complete_task",
	})

	names := toolDefinitionNames(broker.DefinitionsForContext(runCtx))
	for _, hidden := range []string{
		ToolTeamTaskReport,
		ToolTeamTaskBlock,
		ToolTeamSend,
		ToolTeamMailbox,
		ToolTeamTaskSpec,
		ToolTeamTaskContext,
	} {
		assert.NotContains(t, names, hidden)
	}

	_, _, err := broker.Execute(runCtx, "standalone-child", ToolTeamTaskReport, map[string]interface{}{
		"task_status": "done",
		"summary":     "review completed",
	})
	require.Error(t, err)
}

func TestBrokerExecuteWaitTeamReturnsDurableSummary(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:     "team-wait-summary",
		Status: team.TeamStatusDone,
	})
	require.NoError(t, err)
	_, err = store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:   "team.completed",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"status": string(team.TeamStatusDone),
		},
	})
	require.NoError(t, err)
	summarySeq, err := store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:   "team.summary",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"summary":        "all docs reviewed",
			"summary_source": "lead",
		},
	})
	require.NoError(t, err)
	highWaterSeq, err := store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:    "team.note",
		TeamID:  teamID,
		Payload: map[string]interface{}{"note": "newer than the summary"},
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	// Terminal + summary are already durable before the call, so the wait
	// returns immediately on the first snapshot read. The budget only needs to
	// be large enough that the context cannot expire before that first read on
	// a slow/scheduled CI machine: timeout_ms=1 made this flaky (TimedOut was
	// observed spuriously). 5s keeps the success path instant.
	raw, meta, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"team_id":    teamID,
		"after_seq":  int64(0),
		"limit":      1,
		"timeout_ms": 5000,
	})
	require.NoError(t, err)
	result, ok := raw.(WaitTeamResult)
	require.True(t, ok)
	assert.Equal(t, teamID, result.TeamID)
	assert.Equal(t, string(team.TeamStatusDone), result.Status)
	assert.True(t, result.Terminal)
	assert.False(t, result.TimedOut)
	assert.True(t, result.SummaryReady)
	assert.Equal(t, "ready", result.SummaryState)
	assert.Equal(t, "all docs reviewed", result.Summary)
	assert.Equal(t, "lead", result.SummarySource)
	assert.Equal(t, "all docs reviewed", result.SummaryPayload["summary"])
	assert.Equal(t, summarySeq, result.SummaryEventSeq)
	require.Len(t, result.Events, 1)
	assert.Equal(t, int64(1), result.Events[0].Seq)
	assert.Equal(t, int64(1), result.NextCursor, "cursor advances only through returned events")
	assert.Equal(t, highWaterSeq, result.LatestSeq, "high-water includes events beyond this page")
	require.NotNil(t, meta)
	assert.Contains(t, meta[cacheSafeSummaryMetadataKey], "Final summary is ready")
	assert.Contains(t, meta[cacheSafeSummaryMetadataKey], "next_cursor=1")
	assert.Contains(t, meta[cacheSafeSummaryMetadataKey], "latest_seq=3")
}

func TestBrokerExecuteWaitTeamContinuesFromNextCursorNotHighWater(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:     "team-wait-paged-cursor",
		Status: team.TeamStatusDone,
	})
	require.NoError(t, err)
	for _, eventType := range []string{"team.completed", "team.summary", "team.note"} {
		_, err = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:   eventType,
			TeamID: teamID,
			Payload: map[string]interface{}{
				"summary": "ready",
			},
		})
		require.NoError(t, err)
	}

	broker := &Broker{TeamStore: store}
	readPage := func(afterSeq int64) WaitTeamResult {
		t.Helper()
		raw, _, executeErr := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
			"team_id":    teamID,
			"after_seq":  afterSeq,
			"limit":      1,
			"timeout_ms": 5000,
		})
		require.NoError(t, executeErr)
		result, ok := raw.(WaitTeamResult)
		require.True(t, ok)
		require.Len(t, result.Events, 1)
		return result
	}

	first := readPage(0)
	require.Equal(t, int64(1), first.Events[0].Seq)
	require.Equal(t, int64(1), first.NextCursor)
	require.Equal(t, int64(3), first.LatestSeq, "the high-water mark is intentionally ahead of the page")

	second := readPage(first.NextCursor)
	require.Equal(t, int64(2), second.Events[0].Seq, "continuation must not skip the event after the first page")
	require.Equal(t, int64(2), second.NextCursor)
	require.Equal(t, int64(3), second.LatestSeq)

	third := readPage(second.NextCursor)
	require.Equal(t, int64(3), third.Events[0].Seq)
	require.Equal(t, int64(3), third.NextCursor)
}

func TestWaitTeamCacheSafeSummarySeparatesSummaryStateAndCursor(t *testing.T) {
	for _, summaryState := range []string{"pending", "failed", "ready"} {
		t.Run(summaryState, func(t *testing.T) {
			summary := waitTeamCacheSafeSummary(WaitTeamResult{
				TeamID:       "team-summary-state",
				Status:       string(team.TeamStatusDone),
				Terminal:     true,
				SummaryReady: true,
				SummaryState: summaryState,
				Summary:      "candidate summary",
				EventCount:   1,
				NextCursor:   2,
				LatestSeq:    9,
			})
			assert.Contains(t, summary, "Summary state: "+summaryState+".")
			assert.Contains(t, summary, "next_cursor=2")
			assert.Contains(t, summary, "latest_seq=9 is only the durable high-water mark")
			if summaryState == "ready" {
				assert.Contains(t, summary, "Final summary: candidate summary")
			} else {
				assert.NotContains(t, summary, "candidate summary")
			}
		})
	}
}

func TestWaitTeamCacheSafeSummaryReportsReadyTasksAsReady(t *testing.T) {
	// P0-3 回归：ready-only team（有任务可派发但没有 worker 在跑）必须在摘要里
	// 读作 ready=N，不能被折叠成 running，也不该只剩「N pending」这一种说法。
	summary := waitTeamCacheSafeSummary(WaitTeamResult{
		TeamID:        "team-ready-only",
		Status:        string(team.TeamStatusActive),
		TimedOut:      true,
		PendingCount:  2,
		TerminalCount: 0,
		Obligations: []AgentWaitObligation{
			{ObligationID: "task-1", SubjectKind: "team_task", State: string(team.TaskStatusReady)},
			{ObligationID: "task-2", SubjectKind: "team_task", State: string(team.TaskStatusReady)},
		},
	})

	assert.Contains(t, summary, "Task states: ready=2.")
	assert.NotContains(t, summary, "running=")
	assert.Contains(t, summary, "Task ledger: 2 rows, 2 pending, 0 terminal.")
}

func TestWaitTeamCacheSafeSummaryOmitsEmptyStateBreakdown(t *testing.T) {
	summary := waitTeamCacheSafeSummary(WaitTeamResult{
		TeamID:       "team-no-states",
		Status:       string(team.TeamStatusActive),
		PendingCount: 1,
		Obligations:  []AgentWaitObligation{{ObligationID: "task-1"}},
	})

	assert.NotContains(t, summary, "Task states:")
	assert.Contains(t, summary, "Task ledger: 1 rows, 1 pending, 0 terminal.")
}

func TestBrokerExecuteWaitTeamCursorIsScopedToRequestedTeam(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamA, err := store.CreateTeam(ctx, team.Team{
		ID:     "team-wait-cursor-a",
		Status: team.TeamStatusActive,
	})
	require.NoError(t, err)
	teamB, err := store.CreateTeam(ctx, team.Team{
		ID:     "team-wait-cursor-b",
		Status: team.TeamStatusActive,
	})
	require.NoError(t, err)
	for _, teamID := range []string{teamA, teamB} {
		_, err = store.CreateTask(ctx, team.Task{
			ID:     teamID + "-task",
			TeamID: teamID,
			Status: team.TaskStatusRunning,
		})
		require.NoError(t, err)
	}
	for _, eventType := range []string{"team.started", "task.progress"} {
		_, err = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:    eventType,
			TeamID:  teamA,
			Payload: map[string]interface{}{"owner": "team-a"},
		})
		require.NoError(t, err)
	}
	for _, eventType := range []string{"team.started", "task.progress", "task.note"} {
		_, err = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:    eventType,
			TeamID:  teamB,
			Payload: map[string]interface{}{"owner": "team-b"},
		})
		require.NoError(t, err)
	}

	broker := &Broker{
		TeamStore: store,
		WaitTimeoutPolicy: func() agentcontrol.WaitTimeoutPolicy {
			return agentcontrol.WaitTimeoutPolicy{DefaultMs: 1, MinMs: 1, MaxMs: 1}
		},
	}
	raw, _, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"team_id":    teamA,
		"after_seq":  int64(1),
		"limit":      10,
		"timeout_ms": 1,
	})
	require.NoError(t, err)
	result, ok := raw.(WaitTeamResult)
	require.True(t, ok)
	require.True(t, result.TimedOut)
	require.False(t, result.Terminal)
	require.Len(t, result.Events, 1)
	assert.Equal(t, teamA, result.Events[0].TeamID)
	assert.Equal(t, int64(2), result.Events[0].Seq)
	assert.Equal(t, int64(2), result.NextCursor)
	assert.Equal(t, int64(2), result.LatestSeq,
		"team B events must not affect team A's cursor high-water")
}

func TestBrokerWaitTeamSnapshotReturnsDurableSummaryFailureAndLaterSuccess(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:     "team-wait-summary-failed",
		Status: team.TeamStatusDone,
	})
	require.NoError(t, err)
	_, err = store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:    "team.completed",
		TeamID:  teamID,
		Payload: map[string]interface{}{"status": string(team.TeamStatusDone)},
	})
	require.NoError(t, err)
	previousSummarySeq, err := store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:   "team.summary",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"summary":        "previous completed summary",
			"summary_source": "lead",
		},
	})
	require.NoError(t, err)
	failedSeq, err := store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:   "team.summary.failed",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"error_type": "lead_session_error",
			"error":      "lead session unavailable",
		},
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	failedResult, err := broker.readWaitTeamSnapshot(ctx, teamID, WaitTeamArgs{
		TeamID:   teamID,
		AfterSeq: previousSummarySeq - 1,
		Limit:    1,
	})
	require.NoError(t, err)
	assert.True(t, failedResult.Terminal)
	assert.False(t, failedResult.SummaryReady)
	assert.Equal(t, "failed", failedResult.SummaryState)
	assert.Equal(t, failedSeq, failedResult.SummaryEventSeq)
	assert.Empty(t, failedResult.Summary)
	assert.Empty(t, failedResult.SummarySource)
	assert.Equal(t, "lead_session_error", failedResult.SummaryPayload["error_type"])
	assert.True(t, waitTeamSummaryResolved(failedResult), "a durable summary failure resolves the summary wait")
	assert.Equal(t, previousSummarySeq, failedResult.NextCursor, "cursor advances only through the returned event page")
	assert.Equal(t, failedSeq, failedResult.LatestSeq, "high-water includes the summary failure beyond the page")

	fallbackSummarySeq, err := store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:   "team.summary",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"summary":        "fallback summary available",
			"summary_source": "fallback",
			"used_fallback":  true,
			"error_type":     "lead_session_error",
		},
	})
	require.NoError(t, err)
	fallbackResult, err := broker.readWaitTeamSnapshot(ctx, teamID, WaitTeamArgs{
		TeamID:   teamID,
		AfterSeq: failedSeq,
		Limit:    24,
	})
	require.NoError(t, err)
	assert.True(t, fallbackResult.SummaryReady, "a fallback summary is usable even when its primary generation failed")
	assert.Equal(t, "failed", fallbackResult.SummaryState)
	assert.True(t, waitTeamSummaryResolved(fallbackResult))
	assert.Equal(t, fallbackSummarySeq, fallbackResult.SummaryEventSeq)
	assert.Equal(t, "fallback summary available", fallbackResult.Summary)
	assert.Equal(t, fallbackSummarySeq, fallbackResult.NextCursor)

	summarySeq, err := store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:   "team.summary",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"summary":        "summary retry succeeded",
			"summary_source": "lead",
		},
	})
	require.NoError(t, err)
	readyResult, err := broker.readWaitTeamSnapshot(ctx, teamID, WaitTeamArgs{
		TeamID:   teamID,
		AfterSeq: fallbackSummarySeq,
		Limit:    24,
	})
	require.NoError(t, err)
	assert.True(t, readyResult.SummaryReady)
	assert.Equal(t, "ready", readyResult.SummaryState, "a later successful summary supersedes earlier failure metadata")
	assert.Equal(t, summarySeq, readyResult.SummaryEventSeq)
	assert.Equal(t, "summary retry succeeded", readyResult.Summary)
	assert.Equal(t, summarySeq, readyResult.NextCursor)
}

func TestBrokerExecuteWaitTeamReturnsPartialStructuredSummary(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{ID: "team-partial", Status: team.TeamStatusPartiallyCompleted})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, team.Task{ID: "task-ok", TeamID: teamID, Status: team.TaskStatusDone, Summary: "usable result"})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, team.Task{ID: "task-failed", TeamID: teamID, Status: team.TaskStatusFailed, Summary: "retry evidence"})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	raw, _, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"team_id": teamID, "timeout_ms": 1000,
	})
	require.NoError(t, err)
	result := raw.(WaitTeamResult)
	assert.True(t, result.Terminal)
	assert.Equal(t, string(team.TeamStatusPartiallyCompleted), result.Status)
	assert.True(t, result.SummaryReady)
	assert.Contains(t, result.Summary, "usable result")
	require.NotNil(t, result.SummaryPayload)
	assert.Equal(t, "partially_completed", result.SummaryPayload["status"])
	assert.Len(t, result.SummaryPayload["successful_tasks"], 1)
	assert.Len(t, result.SummaryPayload["failed_tasks"], 1)
	assert.Len(t, result.SummaryPayload["retryable_tasks"], 1)
}

func TestBrokerExecuteWaitTeamWaitsForSummaryWhenPlannerConfigured(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:            "team-wait-async",
		LeadSessionID: "lead-session",
		Status:        team.TeamStatusActive,
	})
	require.NoError(t, err)

	broker := &Broker{
		TeamStore:   store,
		TeamPlanner: &team.LeadPlanner{},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(50 * time.Millisecond)
		_ = store.UpdateTeamStatus(ctx, teamID, team.TeamStatusDone)
		_, _ = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:   "team.completed",
			TeamID: teamID,
			Payload: map[string]interface{}{
				"status": string(team.TeamStatusDone),
			},
		})
		time.Sleep(50 * time.Millisecond)
		_, _ = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:   "team.summary",
			TeamID: teamID,
			Payload: map[string]interface{}{
				"summary": "async final summary",
			},
		})
	}()

	raw, _, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"team_id":    teamID,
		"timeout_ms": 2000,
	})
	require.NoError(t, err)
	<-done
	result, ok := raw.(WaitTeamResult)
	require.True(t, ok)
	assert.True(t, result.Terminal)
	assert.False(t, result.TimedOut)
	assert.True(t, result.SummaryReady)
	assert.Equal(t, "async final summary", result.Summary)
}

func TestBrokerExecuteWaitTeamTerminalSummaryPendingTimesOutWithoutExecutionClaim(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:            "team-wait-terminal-summary-pending",
		LeadSessionID: "lead-session",
		Status:        team.TeamStatusActive,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		ID:     "task-terminal-summary-pending",
		TeamID: teamID,
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)

	broker := &Broker{
		TeamStore: store,
		WaitTimeoutPolicy: func() agentcontrol.WaitTimeoutPolicy {
			return agentcontrol.WaitTimeoutPolicy{DefaultMs: 250, MinMs: 1, MaxMs: 1000}
		},
	}
	completed := make(chan struct{})
	go func() {
		defer close(completed)
		time.Sleep(20 * time.Millisecond)
		_ = store.UpdateTaskStatus(ctx, taskID, team.TaskStatusDone, "task completed")
		_ = store.UpdateTeamStatus(ctx, teamID, team.TeamStatusDone)
		_, _ = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:   "team.completed",
			TeamID: teamID,
			Payload: map[string]interface{}{
				"status": string(team.TeamStatusDone),
			},
		})
	}()

	raw, _, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"team_id":         teamID,
		"timeout_ms":      250,
		"require_summary": true,
	})
	require.NoError(t, err)
	<-completed
	result, ok := raw.(WaitTeamResult)
	require.True(t, ok)
	assert.True(t, result.TimedOut)
	assert.True(t, result.Terminal)
	assert.False(t, result.SummaryReady)
	assert.Equal(t, "pending", result.SummaryState)
	assert.False(t, result.ExecutionContinues,
		"summary observation can time out after Team execution has already terminated")
	assert.Contains(t, result.NextAction, "team execution is terminal but summary is not ready")
}

// TestBrokerExecuteWaitTeamEventDrivenWakeReturnsFast verifies P6-1: team_wait
// returns on the durable team wake event instead of waiting for the fallback
// poll ticker. The terminal event is written at ~100ms; the fallback ticker
// only fires at ~1s, so a polling-only implementation would fail the timing
// assertion below.
func TestBrokerExecuteWaitTeamEventDrivenWakeReturnsFast(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:            "team-wait-event-driven",
		LeadSessionID: "lead-session",
		Status:        team.TeamStatusActive,
	})
	require.NoError(t, err)

	broker := &Broker{
		TeamStore:   store,
		TeamPlanner: &team.LeadPlanner{},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(100 * time.Millisecond)
		_ = store.UpdateTeamStatus(ctx, teamID, team.TeamStatusDone)
		_, _ = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:   "team.completed",
			TeamID: teamID,
			Payload: map[string]interface{}{
				"status": string(team.TeamStatusDone),
			},
		})
		_, _ = store.AppendTeamEvent(ctx, team.TeamEvent{
			Type:   "team.summary",
			TeamID: teamID,
			Payload: map[string]interface{}{
				"summary": "event driven",
			},
		})
	}()

	started := time.Now()
	raw, _, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"team_id":    teamID,
		"timeout_ms": 5000,
	})
	require.NoError(t, err)
	<-done
	elapsed := time.Since(started)
	result, ok := raw.(WaitTeamResult)
	require.True(t, ok)
	assert.True(t, result.Terminal)
	assert.False(t, result.TimedOut)
	assert.True(t, result.SummaryReady)
	assert.Equal(t, "event driven", result.Summary)
	assert.Less(t, elapsed, 900*time.Millisecond,
		"team_wait should return on the wake event, not the fallback ticker")
}

func TestBrokerExecuteWaitTeamTimeoutReportsExecutionContinues(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:            "team-wait-timeout-continues",
		LeadSessionID: "lead-session",
		Status:        team.TeamStatusActive,
	})
	require.NoError(t, err)

	// This test is about the expired-window path, not about the shared bounds:
	// pin a sub-second policy so the wait expires immediately. Bounds behavior
	// itself is covered by broker_team_wait_policy_test.go.
	broker := &Broker{
		TeamStore: store,
		WaitTimeoutPolicy: func() agentcontrol.WaitTimeoutPolicy {
			return agentcontrol.WaitTimeoutPolicy{DefaultMs: 1, MinMs: 1, MaxMs: 1000}
		},
	}
	raw, meta, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"team_id":    teamID,
		"timeout_ms": 1,
	})
	require.NoError(t, err)
	result, ok := raw.(WaitTeamResult)
	require.True(t, ok)
	assert.True(t, result.TimedOut)
	assert.False(t, result.Terminal)
	assert.Equal(t, 1, result.WaitTimeoutMs)
	assert.Equal(t, 1, result.WaitTimeoutRequestedMs)
	assert.False(t, result.WaitTimeoutClamped)
	assert.True(t, result.ExecutionContinues)
	assert.Contains(t, result.NextAction, "wait timeout only ended this observation")
	assert.Equal(t, string(team.TeamStatusActive), result.Status)
	require.NotNil(t, meta)
	assert.Contains(t, meta[cacheSafeSummaryMetadataKey], "team execution continues")
}

func TestBrokerExecuteWaitTeamInfersSingleLeadTeam(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()
	teamID, err := store.CreateTeam(ctx, team.Team{
		ID:            "team-lead-default",
		LeadSessionID: "lead-session",
		Status:        team.TeamStatusDone,
	})
	require.NoError(t, err)
	_, err = store.AppendTeamEvent(ctx, team.TeamEvent{
		Type:   "team.completed",
		TeamID: teamID,
		Payload: map[string]interface{}{
			"status": string(team.TeamStatusDone),
		},
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	// Terminal state is already durable, so the wait resolves on the first
	// snapshot read. Use a generous budget (5s) instead of timeout_ms=1: the
	// 1ms budget could expire before that first read on a slow/scheduled CI
	// machine, spuriously flipping the result to the timeout path.
	raw, _, err := broker.Execute(ctx, "lead-session", ToolTeamWait, map[string]interface{}{
		"timeout_ms": 5000,
	})
	require.NoError(t, err)
	result, ok := raw.(WaitTeamResult)
	require.True(t, ok)
	assert.Equal(t, teamID, result.TeamID)
	assert.True(t, result.Terminal)
}

func TestBrokerExecuteTeamToolRequiresRunMeta(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	_, _, err = broker.Execute(ctx, "session-1", ToolTeamSend, map[string]interface{}{
		"team_id": teamID,
		"body":    "should fail without run meta",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "team tools require an active team run")
}

func toolDefinitionNames(defs []types.ToolDefinition) []string {
	names := make([]string, 0, len(defs))
	for _, def := range defs {
		names = append(names, def.Name)
	}
	return names
}

func TestBrokerExecuteReadMailboxDigestUsesUnreadMessagesForCurrentAgent(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	_, err = store.InsertMail(ctx, team.MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "*",
		Kind:      "info",
		Body:      "broadcast",
	})
	require.NoError(t, err)
	directID, err := store.InsertMail(ctx, team.MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "mate-1",
		Kind:      "question",
		Body:      "direct ask",
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:  teamID,
			AgentID: "mate-1",
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamMailbox, map[string]interface{}{"limit": 5})
	require.NoError(t, err)

	result, ok := raw.(ReadMailboxDigestResult)
	require.True(t, ok)
	assert.Equal(t, teamID, result.TeamID)
	assert.Equal(t, "mate-1", result.AgentID)
	assert.Equal(t, 2, result.MessageCount)
	assert.True(t, result.MarkedRead)
	assert.Contains(t, result.Digest, "broadcast")
	assert.Contains(t, result.Digest, "direct ask")
	assert.Contains(t, result.MessageIDs, directID)

	remaining, err := store.ListMail(ctx, team.MailFilter{
		TeamID:           teamID,
		ToAgent:          "mate-1",
		IncludeBroadcast: true,
		UnreadOnly:       true,
	})
	require.NoError(t, err)
	require.Len(t, remaining, 0)
}

func TestBrokerExecuteReadTaskSpecUsesCurrentTaskRunMeta(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID:              teamID,
		Title:               "fix-team-gap",
		Goal:                "wire toolbroker",
		Difficulty:          team.TaskDifficultyExpert,
		DifficultyRationale: "Touches shared team execution state.",
		Inputs:              []string{"analysis.md"},
		ReadPaths:           []string{"internal/runtime/toolbroker"},
		WritePaths:          []string{"internal/team"},
		Deliverables:        []string{"tests"},
		Status:              team.TaskStatusRunning,
		Priority:            3,
		Summary:             "in progress",
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamTaskSpec, map[string]interface{}{})
	require.NoError(t, err)

	result, ok := raw.(ReadTaskSpecResult)
	require.True(t, ok)
	assert.Equal(t, taskID, result.TaskID)
	assert.Equal(t, teamID, result.TeamID)
	assert.Equal(t, "fix-team-gap", result.Title)
	assert.Equal(t, "wire toolbroker", result.Goal)
	assert.Equal(t, team.TaskDifficultyExpert, result.Difficulty)
	assert.Equal(t, "Touches shared team execution state.", result.DifficultyRationale)
	assert.Equal(t, []string{"analysis.md"}, result.Inputs)
	assert.Equal(t, []string{"internal/runtime/toolbroker"}, result.ReadPaths)
	assert.Equal(t, []string{"internal/team"}, result.WritePaths)
	assert.Equal(t, []string{"tests"}, result.Deliverables)
	assert.Equal(t, string(team.TaskStatusRunning), result.Status)
}

func TestBrokerExecuteReadTaskSpecFallsBackToCurrentRunTeamForUnknownExplicitTeamID(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "fix-team-gap",
		Status: team.TaskStatusPending,
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamTaskSpec, map[string]interface{}{
		"team_id": "team-hallucinated",
		"task_id": taskID,
	})
	require.NoError(t, err)

	result, ok := raw.(ReadTaskSpecResult)
	require.True(t, ok)
	assert.Equal(t, taskID, result.TaskID)
	assert.Equal(t, teamID, result.TeamID)
}

func TestBrokerExecuteSendTeamMessageFallsBackToCurrentRunTeamForUnknownExplicitTeamID(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:  teamID,
			AgentID: "lead",
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamSend, map[string]interface{}{
		"team_id":  "team-hallucinated",
		"to_agent": "planner",
		"kind":     "info",
		"body":     "status?",
	})
	require.NoError(t, err)

	result, ok := raw.(SendTeamMessageResult)
	require.True(t, ok)
	assert.Equal(t, teamID, result.TeamID)
	assert.Equal(t, "lead", result.FromAgent)
	assert.Equal(t, "planner", result.ToAgent)
}

func TestBrokerExecuteReadTaskContextCombinesSpecContextAndMailbox(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	dependencyID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "prep",
		Status: team.TaskStatusDone,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID:       teamID,
		Title:        "implement",
		Goal:         "wire richer task context",
		Inputs:       []string{"design.md"},
		ReadPaths:    []string{"internal/runtime/toolbroker"},
		WritePaths:   []string{"internal/team"},
		Deliverables: []string{"tests"},
		Status:       team.TaskStatusRunning,
	})
	require.NoError(t, err)
	followupID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "review",
		Status: team.TaskStatusPending,
	})
	require.NoError(t, err)
	require.NoError(t, store.AddTaskDependency(ctx, taskID, dependencyID))
	require.NoError(t, store.AddTaskDependency(ctx, followupID, taskID))
	_, err = store.InsertMail(ctx, team.MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "mate-1",
		Kind:      "info",
		Body:      "confirm the task boundary before editing",
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamTaskContext, map[string]interface{}{
		"mailbox_limit": 5,
	})
	require.NoError(t, err)

	result, ok := raw.(ReadTaskContextResult)
	require.True(t, ok)
	assert.Equal(t, taskID, result.Spec.TaskID)
	assert.Equal(t, "implement", result.Spec.Title)
	assert.Contains(t, result.TeamContext, "Team context:")
	assert.Contains(t, result.TeamContext, "current[running]: implement")
	assert.Contains(t, result.MailboxDigest, "confirm the task boundary")
	assert.Equal(t, 1, result.MessageCount)
	assert.True(t, result.MarkedRead)
	assert.Equal(t, []string{dependencyID}, result.Dependencies)
	assert.Equal(t, []string{followupID}, result.Dependents)

	remaining, err := store.ListMail(ctx, team.MailFilter{
		TeamID:           teamID,
		ToAgent:          "mate-1",
		IncludeBroadcast: true,
		UnreadOnly:       true,
	})
	require.NoError(t, err)
	require.Len(t, remaining, 0)
}

func TestBrokerExecuteBlockCurrentTaskBlocksAndReplans(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertTeammate(ctx, team.Teammate{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     team.TeammateStateBusy,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "blocked task",
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)

	planPayload := map[string]interface{}{
		"tasks": []map[string]interface{}{
			{
				"id":    "followup-1",
				"title": "investigate blocker",
				"goal":  "collect missing info",
			},
		},
		"dependencies": []map[string]interface{}{},
	}
	rawPayload, err := json.Marshal(planPayload)
	require.NoError(t, err)

	broker := &Broker{
		TeamStore: store,
		TeamPlanner: &team.LeadPlanner{
			Sessions:    &plannerSessionClient{response: string(rawPayload)},
			Store:       store,
			AutoPersist: true,
		},
	}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamTaskBlock, map[string]interface{}{
		"task_status": "blocked",
		"summary":     "waiting on architecture decision",
		"blocker":     "waiting on architecture decision",
	})
	require.NoError(t, err)

	result, ok := raw.(BlockCurrentTaskResult)
	require.True(t, ok)
	assert.Equal(t, taskID, result.TaskID)
	assert.Equal(t, string(team.TaskStatusBlocked), result.Status)
	assert.Equal(t, string(team.TaskOutcomeBlocked), result.Outcome)
	assert.Equal(t, "mate-1", result.BlockedBy)
	assert.True(t, result.Replanned)
	assert.Len(t, result.PlannedTaskIDs, 1)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, team.TaskStatusBlocked, task.Status)

	teammate, err := store.GetTeammate(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, teammate)
	assert.Equal(t, team.TeammateStateBusy, teammate.State)

	messages, err := store.ListMail(ctx, team.MailFilter{
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "lead", messages[0].ToAgent)
}

func TestBrokerExecuteBlockCurrentTaskAcceptsStructuredHandoffOutcome(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertTeammate(ctx, team.Teammate{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session-1",
		State:     team.TeammateStateBusy,
	})
	require.NoError(t, err)
	_, err = store.UpsertTeammate(ctx, team.Teammate{
		ID:        "mate-2",
		TeamID:    teamID,
		SessionID: "mate-session-2",
		State:     team.TeammateStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "handoff task",
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)

	broker := &Broker{
		TeamStore: store,
		TeamPlanner: &team.LeadPlanner{
			Sessions:    &plannerSessionClient{response: `{"tasks":[{"id":"should-not-run"}]}`},
			Store:       store,
			AutoPersist: true,
		},
	}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamTaskBlock, map[string]interface{}{
		"task_status": "handoff",
		"summary":     "pass to reviewer",
		"blocker":     "need review",
		"handoff_to":  "mate-2",
	})
	require.NoError(t, err)

	result, ok := raw.(BlockCurrentTaskResult)
	require.True(t, ok)
	assert.Equal(t, string(team.TaskStatusBlocked), result.Status)
	assert.Equal(t, string(team.TaskOutcomeHandoff), result.Outcome)
	assert.Equal(t, "mate-2", result.HandoffTo)
	assert.False(t, result.Replanned)
	assert.Empty(t, result.PlannedTaskIDs)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, team.TaskStatusBlocked, task.Status)
	assert.Equal(t, "pass to reviewer", task.Summary)

	messages, err := store.ListMail(ctx, team.MailFilter{
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "mate-2", messages[0].ToAgent)
	assert.Equal(t, "handoff", messages[0].Kind)
}

func TestBrokerExecuteBlockCurrentTaskRejectsInvalidStructuredOutcome(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "invalid handoff",
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	_, _, err = broker.Execute(runCtx, "session-1", ToolTeamTaskBlock, map[string]interface{}{
		"task_status": "handoff",
		"summary":     "pass to reviewer",
		"blocker":     "need review",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "handoff_to is required")
}

func TestBrokerExecuteReportTaskOutcomeMarksTaskDone(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{})
	require.NoError(t, err)
	_, err = store.UpsertTeammate(ctx, team.Teammate{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     team.TeammateStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID:   teamID,
		Title:    "done task",
		Status:   team.TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamTaskReport, map[string]interface{}{
		"task_status": "done",
		"summary":     "task finished",
		"result_ref":  "artifact://done-task",
	})
	require.NoError(t, err)

	result, ok := raw.(ReportTaskOutcomeResult)
	require.True(t, ok)
	assert.Equal(t, string(team.TaskStatusDone), result.Status)
	assert.Equal(t, string(team.TaskOutcomeDone), result.Outcome)
	assert.Equal(t, "artifact://done-task", result.ResultRef)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, team.TaskStatusDone, task.Status)
	require.NotNil(t, task.ResultRef)
	assert.Equal(t, "artifact://done-task", *task.ResultRef)

	mate, err := store.GetTeammate(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	assert.Equal(t, team.TeammateStateBusy, mate.State)
}

func TestBrokerExecuteReportTaskOutcomeMarksTeamDoneWhenLastTaskCompletes(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{
		Status: team.TeamStatusActive,
	})
	require.NoError(t, err)
	_, err = store.UpsertTeammate(ctx, team.Teammate{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     team.TeammateStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID:   teamID,
		Title:    "final task",
		Status:   team.TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	_, _, err = broker.Execute(runCtx, "session-1", ToolTeamTaskReport, map[string]interface{}{
		"task_status": "done",
		"summary":     "final task finished",
	})
	require.NoError(t, err)

	teamRecord, err := store.GetTeam(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, teamRecord)
	assert.Equal(t, team.TeamStatusDone, teamRecord.Status)
}

func TestBrokerExecuteReportTaskOutcomeHandlesHandoff(t *testing.T) {
	store := newTeamStore(t)
	ctx := context.Background()

	teamID, err := store.CreateTeam(ctx, team.Team{LeadSessionID: "lead-session"})
	require.NoError(t, err)
	_, err = store.UpsertTeammate(ctx, team.Teammate{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session-1",
		State:     team.TeammateStateBusy,
	})
	require.NoError(t, err)
	_, err = store.UpsertTeammate(ctx, team.Teammate{
		ID:        "mate-2",
		TeamID:    teamID,
		SessionID: "mate-session-2",
		State:     team.TeammateStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, team.Task{
		TeamID: teamID,
		Title:  "handoff task",
		Status: team.TaskStatusRunning,
	})
	require.NoError(t, err)

	broker := &Broker{TeamStore: store}
	runCtx := team.WithRunMeta(ctx, &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        teamID,
			AgentID:       "mate-1",
			CurrentTaskID: taskID,
		},
	})

	raw, _, err := broker.Execute(runCtx, "session-1", ToolTeamTaskReport, map[string]interface{}{
		"task_status": "handoff",
		"summary":     "pass to reviewer",
		"blocker":     "need review",
		"handoff_to":  "mate-2",
	})
	require.NoError(t, err)

	result, ok := raw.(ReportTaskOutcomeResult)
	require.True(t, ok)
	assert.Equal(t, string(team.TaskStatusBlocked), result.Status)
	assert.Equal(t, string(team.TaskOutcomeHandoff), result.Outcome)
	assert.Equal(t, "need review", result.Blocker)
	assert.Equal(t, "mate-2", result.HandoffTo)
	assert.False(t, result.Replanned)

	messages, err := store.ListMail(ctx, team.MailFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "mate-2", messages[0].ToAgent)
	assert.Equal(t, "handoff", messages[0].Kind)
}

type teammateSessionAllocatorStub struct{}

func (teammateSessionAllocatorStub) DispatchTeamMailboxMessage(ctx context.Context, message team.MailMessage) error {
	return nil
}


type teammateProjectorStub struct {
	calls []teammateProjectorCall
}

type teammateProjectorCall struct {
	previous *team.Teammate
	teammate team.Teammate
}

func (d *teammateProjectorStub) DispatchTeamMailboxMessage(ctx context.Context, message team.MailMessage) error {
	return nil
}

func (d *teammateProjectorStub) SyncTeamTeammateAgent(ctx context.Context, previous *team.Teammate, teammate team.Teammate) error {
	d.calls = append(d.calls, teammateProjectorCall{
		previous: previous,
		teammate: teammate,
	})
	return nil
}
