package team

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLiteTeamTemplateCRUDIsOwnerScopedAndVersioned(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Name:        "Research team",
		Description: "Reusable research setup",
		Config:      json.RawMessage(`{"members":[{"role":"researcher"}]}`),
	})
	require.NoError(t, err)
	require.NotNil(t, definition)
	assert.Equal(t, int64(1), definition.Version)
	assert.JSONEq(t, `{"members":[{"role":"researcher"}]}`, string(definition.Config))

	otherOwner, err := store.GetTeamTemplate(ctx, "owner-b", definition.ID)
	require.NoError(t, err)
	assert.Nil(t, otherOwner)

	ownerList, err := store.ListTeamTemplates(ctx, "owner-a", "workspace-a", 10)
	require.NoError(t, err)
	require.Len(t, ownerList, 1)
	assert.Equal(t, definition.ID, ownerList[0].ID)

	otherOwnerList, err := store.ListTeamTemplates(ctx, "owner-b", "workspace-a", 10)
	require.NoError(t, err)
	assert.Empty(t, otherOwnerList)

	updated, err := store.UpdateTeamTemplate(ctx, TeamTemplateUpdateRequest{
		ID:              definition.ID,
		OwnerID:         "owner-a",
		ExpectedVersion: 1,
		Name:            "Research team v2",
		Description:     "Updated reusable setup",
		Config:          json.RawMessage(`{"members":[{"role":"researcher"},{"role":"reviewer"}]}`),
	})
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, int64(2), updated.Version)
	assert.Equal(t, "Research team v2", updated.Name)

	_, err = store.UpdateTeamTemplate(ctx, TeamTemplateUpdateRequest{
		ID:              definition.ID,
		OwnerID:         "owner-a",
		ExpectedVersion: 1,
		Name:            "Stale update",
		Config:          json.RawMessage(`{"members":[]}`),
	})
	require.ErrorIs(t, err, ErrTeamTemplateVersionConflict)
}

func TestSQLiteTeamRunDraftSnapshotIsImmutableAcrossDefinitionUpdateAndReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "team-product-resources.db")
	store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)

	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Name:        "Builder",
		Config:      validTeamTemplateConfigConfig(),
	})
	require.NoError(t, err)

	request := TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "Build a tested feature",
		IdempotencyKey:          "create-run-001",
		RequestID:               "request-001",
	}
	_, err = store.CreateTeamRunDraft(ctx, request)
	require.ErrorIs(t, err, ErrTeamResourceInvalid)
	_, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: request.OwnerID, WorkspaceID: request.WorkspaceID,
		TemplateID: definition.ID, ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	// Simulate a divergent mutable row; creation must use only the revision.
	_, err = store.db.ExecContext(ctx, `UPDATE team_templates SET config_json = '{}' WHERE id = ?`, definition.ID)
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, run)
	assert.Equal(t, TeamRunStatusDraft, run.Status)
	assert.Equal(t, TeamRunPhaseDraft, run.Phase)
	assert.Equal(t, definition.ID, run.TemplateID)
	require.NotNil(t, run.TemplateVersion)
	assert.Equal(t, definition.Version, *run.TemplateVersion)
	assert.Equal(t, revision.ID, run.TemplateRevisionID)
	assert.Equal(t, revision.ContentHash, run.TemplateContentHash)
	assert.Equal(t, digestTeamResource(run.Snapshot), run.SnapshotChecksum)

	replayed, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, replayed)
	assert.Equal(t, run.ID, replayed.ID)

	replayedWithNewRequestID := request
	replayedWithNewRequestID.RequestID = "request-retry"
	replayedAfterNetworkRetry, err := store.CreateTeamRunDraft(ctx, replayedWithNewRequestID)
	require.NoError(t, err)
	assert.Equal(t, run.ID, replayedAfterNetworkRetry.ID, "request correlation IDs must not change idempotency")

	conflictingRequest := request
	conflictingRequest.Goal = "Different goal"
	_, err = store.CreateTeamRunDraft(ctx, conflictingRequest)
	require.ErrorIs(t, err, ErrTeamRunIdempotencyConflict)

	updated, err := store.UpdateTeamTemplate(ctx, TeamTemplateUpdateRequest{
		ID:              definition.ID,
		OwnerID:         "owner-a",
		ExpectedVersion: definition.Version,
		Name:            definition.Name,
		Config:          json.RawMessage(`{"roles":["planner","builder","reviewer"]}`),
	})
	require.NoError(t, err)
	assert.Equal(t, definition.Version+1, updated.Version)
	fresh := request
	fresh.IdempotencyKey = "new-request"
	_, err = store.CreateTeamRunDraft(ctx, fresh)
	require.ErrorIs(t, err, ErrTeamTemplateVersionConflict)
	fresh.ExpectedTemplateVersion = updated.Version
	_, err = store.CreateTeamRunDraft(ctx, fresh)
	require.ErrorIs(t, err, ErrTeamResourceInvalid)

	require.NoError(t, store.Close())
	reopened, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })

	persistedDefinition, err := reopened.GetTeamTemplate(ctx, "owner-a", definition.ID)
	require.NoError(t, err)
	require.NotNil(t, persistedDefinition)
	assert.Equal(t, definition.Version+1, persistedDefinition.Version)
	assert.JSONEq(t, `{"roles":["planner","builder","reviewer"]}`, string(persistedDefinition.Config))

	persistedRun, err := reopened.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.NotNil(t, persistedRun)
	assert.Equal(t, run.SnapshotChecksum, persistedRun.SnapshotChecksum)
	assert.JSONEq(t, string(run.Snapshot), string(persistedRun.Snapshot))

	replayedAfterReopen, err := reopened.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, replayedAfterReopen)
	assert.Equal(t, run.ID, replayedAfterReopen.ID)
	assert.Equal(t, run.SnapshotChecksum, replayedAfterReopen.SnapshotChecksum)

	var snapshot teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(persistedRun.Snapshot, &snapshot))
	assert.JSONEq(t, `{}`, string(snapshot.Config))
	assert.JSONEq(t, string(revision.Config), string(snapshot.TemplateConfig))
	assert.Empty(t, snapshot.PlanSource)
	snapshot.TemplateContentHash = "mismatch"
	require.ErrorIs(t, validateTeamRunPlanSnapshot(snapshot), ErrTeamRunSnapshotCorrupt)
	snapshot.TemplateContentHash = ""
	require.ErrorIs(t, validateTeamRunPlanSnapshot(snapshot), ErrTeamRunSnapshotCorrupt)
	snapshot.TemplateRevisionID = ""
	require.NoError(t, validateTeamRunPlanSnapshot(snapshot), "legacy goal-driven draft")

	inaccessibleRun, err := reopened.GetTeamRun(ctx, "owner-b", run.ID)
	require.NoError(t, err)
	assert.Nil(t, inaccessibleRun)

	ownerRuns, err := reopened.ListTeamRuns(ctx, "owner-a", "workspace-a", 10)
	require.NoError(t, err)
	require.Len(t, ownerRuns, 1)
	assert.Equal(t, run.ID, ownerRuns[0].ID)

	otherOwnerRuns, err := reopened.ListTeamRuns(ctx, "owner-b", "workspace-a", 10)
	require.NoError(t, err)
	assert.Empty(t, otherOwnerRuns)
}

func TestSQLiteTeamRunIdempotencyKeyIsScopedToOwner(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	request := TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Run once",
		Config:         json.RawMessage(`{"mode":"quick"}`),
		IdempotencyKey: "shared-key",
	}
	ownerARun, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)

	request.OwnerID = "owner-b"
	ownerBRun, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotEqual(t, ownerARun.ID, ownerBRun.ID)

	replayed, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	assert.Equal(t, ownerBRun.ID, replayed.ID)
}

func TestSQLiteTeamRunSourceAttributionPersistsAndFiltersBySession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	create := func(idempotencyKey, sourceSessionID, requestedBy string) *TeamRun {
		t.Helper()
		run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
			OwnerID:         "owner-a",
			WorkspaceID:     "workspace-a",
			SourceSessionID: sourceSessionID,
			RequestedBy:     requestedBy,
			Goal:            "trace this run",
			Config:          json.RawMessage(`{"mode":"guided"}`),
			IdempotencyKey:  idempotencyKey,
		})
		require.NoError(t, err)
		return run
	}

	sessionRun := create("source-session-a", "session-a", "owner-a")
	create("source-session-b", "session-b", "owner-a")
	ownerDefaultRun := create("source-session-empty", "", "")
	assert.Equal(t, "owner-a", ownerDefaultRun.RequestedBy)

	filtered, err := store.ListTeamRunsBySourceSession(ctx, "owner-a", "workspace-a", "session-a", 20)
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	assert.Equal(t, sessionRun.ID, filtered[0].ID)
	assert.Equal(t, "session-a", filtered[0].SourceSessionID)
	assert.Equal(t, "owner-a", filtered[0].RequestedBy)

	foreignOwner, err := store.ListTeamRunsBySourceSession(ctx, "owner-b", "workspace-a", "session-a", 20)
	require.NoError(t, err)
	assert.Empty(t, foreignOwner)

	persisted, err := store.GetTeamRun(ctx, "owner-a", sessionRun.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	assert.Equal(t, "session-a", persisted.SourceSessionID)
	assert.Equal(t, "owner-a", persisted.RequestedBy)
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(persisted.Snapshot, &envelope))
	assert.Equal(t, "session-a", envelope.SourceSessionID)
	assert.Equal(t, "owner-a", envelope.RequestedBy)
}

func TestSQLiteTeamRunConcurrentDraftReplayCreatesSingleRun(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	const requestCount = 12
	request := TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Concurrent idempotent draft",
		Config:         json.RawMessage(`{"mode":"guided"}`),
		IdempotencyKey: "concurrent-create",
	}

	type result struct {
		run *TeamRun
		err error
	}
	results := make(chan result, requestCount)
	var wg sync.WaitGroup
	for range requestCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run, err := store.CreateTeamRunDraft(ctx, request)
			results <- result{run: run, err: err}
		}()
	}
	wg.Wait()
	close(results)

	var runID string
	for result := range results {
		require.NoError(t, result.err)
		require.NotNil(t, result.run)
		if runID == "" {
			runID = result.run.ID
		}
		assert.Equal(t, runID, result.run.ID)
	}
	runs, err := store.ListTeamRuns(ctx, "owner-a", "workspace-a", 20)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, runID, runs[0].ID)
}

func TestSQLiteTeamRunConcurrentDraftReplayAcrossStoreInstancesCreatesSingleRun(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "team-product-multi-instance.db")
	bootstrap, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	_, err = bootstrap.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Name:        "Bootstrap",
		Config:      json.RawMessage(`{"mode":"shared-db"}`),
	})
	require.NoError(t, err)
	require.NoError(t, bootstrap.Close())

	const instanceCount = 8
	stores := make([]*SQLiteStore, 0, instanceCount)
	for range instanceCount {
		store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
		require.NoError(t, err)
		stores = append(stores, store)
		t.Cleanup(func() { _ = store.Close() })
	}
	// Open and migrate each independent store handle before racing writes. This
	// keeps the test focused on cross-instance transaction/idempotency behavior
	// rather than first-open migration coordination.
	for _, store := range stores {
		_, err := store.ListTeamRuns(ctx, "owner-a", "workspace-a", 10)
		require.NoError(t, err)
	}

	request := TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Concurrent multi-instance draft",
		Config:         json.RawMessage(`{"mode":"shared-db"}`),
		IdempotencyKey: "multi-instance-create",
	}
	type result struct {
		run *TeamRun
		err error
	}
	results := make(chan result, instanceCount)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, store := range stores {
		wg.Add(1)
		go func(store *SQLiteStore) {
			defer wg.Done()
			<-start
			run, err := store.CreateTeamRunDraft(ctx, request)
			results <- result{run: run, err: err}
		}(store)
	}
	close(start)
	wg.Wait()
	close(results)

	var runID string
	for result := range results {
		require.NoError(t, result.err)
		require.NotNil(t, result.run)
		if runID == "" {
			runID = result.run.ID
		}
		assert.Equal(t, runID, result.run.ID)
	}
	runs, err := stores[0].ListTeamRuns(ctx, "owner-a", "workspace-a", 20)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, runID, runs[0].ID)
}

func TestSQLiteTeamRunDetectsSnapshotChecksumCorruption(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Detect corruption",
		Config:         json.RawMessage(`{"mode":"advanced"}`),
		IdempotencyKey: "corruption-check",
	})
	require.NoError(t, err)

	_, err = store.db.ExecContext(ctx, `
		UPDATE team_runs SET config_snapshot_json = ?
		WHERE owner_id = ? AND id = ?
	`, `{"tampered":true}`, "owner-a", run.ID)
	require.NoError(t, err)

	_, err = store.GetTeamRun(ctx, "owner-a", run.ID)
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
}

func TestSQLiteTeamRunRejectsMalformedSnapshotEvenWithUpdatedChecksum(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "Reject malformed snapshot",
		Config:         json.RawMessage(`{"mode":"advanced"}`),
		IdempotencyKey: "malformed-snapshot",
	})
	require.NoError(t, err)

	// Keep the outer JSON valid and recompute its checksum, but alter immutable
	// metadata so checksum validity alone cannot make the row trustworthy.
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	envelope["goal"] = json.RawMessage(`"some other goal"`)
	tampered, err := json.Marshal(envelope)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE team_runs SET config_snapshot_json = ?, snapshot_checksum = ?
		WHERE owner_id = ? AND id = ?
	`, string(tampered), digestTeamResource(tampered), "owner-a", run.ID)
	require.NoError(t, err)

	_, err = store.GetTeamRun(ctx, "owner-a", run.ID)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTeamRunSnapshotCorrupt))
}

func TestSQLiteTeamRunStartProjectsLegacyRuntimeAtomicallyAndReplays(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "execute a real team run",
		Config: json.RawMessage(`{
			"strategy":"guided",
			"lead_session_id":"lead-session",
			"members":[
				{"id":"planner","role":"planner","session_id":"session-planner","state":"idle"},
				{"id":"builder","role":"builder","session_id":"session-builder","state":"idle"}
			],
			"tasks":[
				{"id":"plan","title":"Plan","goal":"create a plan","assignee":"planner"},
				{"id":"build","title":"Build","goal":"build the feature","assignee":"builder"}
			],
			"dependencies":[{"task":"build","depends_on":"plan"}]
		}`),
		IdempotencyKey: "create-startable-run",
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), run.Version)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-run-1",
		RequestID:       "start-request-1",
	})
	require.NoError(t, err)
	require.NotNil(t, started)
	require.Equal(t, TeamRunStatusActive, started.Status)
	require.Equal(t, TeamRunPhaseRunning, started.Phase)
	require.Equal(t, int64(2), started.Version)
	require.NotEmpty(t, started.ID)
	require.Greater(t, started.EventSeq, int64(0))
	require.NotNil(t, started.StartedAt)
	require.NotEmpty(t, started.StartOperationID)
	require.Equal(t, "op_"+started.StartIdempotencyKeyHash, started.StartOperationID)
	require.Equal(t, "start-request-1", started.StartOperationRequestID)

	legacyTeam, err := store.GetRun(ctx, started.ID)
	require.NoError(t, err)
	require.NotNil(t, legacyTeam)
	require.Equal(t, RunStatusActive, legacyTeam.Status)
	require.Equal(t, "workspace-a", legacyTeam.WorkspaceID)
	require.Equal(t, "lead-session", legacyTeam.LeadSessionID)

	mates, err := store.ListRunWorkers(ctx, started.ID)
	require.NoError(t, err)
	require.Len(t, mates, 2)
	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.ID})
	require.NoError(t, err)
	require.Len(t, tasks, 2)
	var deps []TaskDependency
	for _, task := range tasks {
		candidate, dependencyErr := store.ListTaskDependencyRecords(ctx, TaskDependencyFilter{TaskID: task.ID})
		require.NoError(t, dependencyErr)
		if len(candidate) > 0 {
			deps = candidate
			break
		}
	}
	require.Len(t, deps, 1)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: started.ID})
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, TaskDependencyCreatedEvent, events[0].Type)
	require.Equal(t, "team.run.started", events[1].Type)
	require.Equal(t, started.EventSeq, events[1].Seq)
	require.Equal(t, started.StartOperationID, events[1].Payload["operation_id"])
	require.Equal(t, "start-request-1", events[1].Payload["request_id"])

	// Simulate a pre-correlation-column row and verify replay recovers the
	// original request ID from its durable Start event rather than the retry.
	_, err = store.db.ExecContext(ctx, `
		UPDATE team_runs
		SET start_operation_id = '', start_operation_request_id = ''
		WHERE id = ?
	`, started.ID)
	require.NoError(t, err)

	replayed, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: 1, // replay must not be rejected by the now-stale version
		IdempotencyKey:  "start-run-1",
		RequestID:       "retry-with-new-request-id",
	})
	require.NoError(t, err)
	require.Equal(t, started.ID, replayed.ID)
	require.Equal(t, started.Version, replayed.Version)
	require.Equal(t, started.StartOperationID, replayed.StartOperationID)
	require.Equal(t, started.StartOperationRequestID, replayed.StartOperationRequestID)

	teams, err := store.ListRuns(ctx, RunFilter{WorkspaceID: "workspace-a"})
	require.NoError(t, err)
	require.Len(t, teams, 1, "idempotent Start must not create a second legacy Team")

	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: 1,
		IdempotencyKey:  "start-run-1",
		RequestID:       "different-payload",
	})
	require.NoError(t, err, "request correlation id is intentionally excluded from the Start digest")

	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: 2,
		IdempotencyKey:  "different-start-key",
	})
	require.ErrorIs(t, err, ErrTeamRunInvalidTransition)
}

func TestSQLiteTeamRunStartOperationSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "team-run-start-operation.db")
	store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		Goal:           "persist the start operation",
		Config:         json.RawMessage(`{"members":[{"id":"worker","session_id":"session-worker","state":"idle"}],"tasks":[{"id":"task-1","goal":"work","assignee":"worker"}]}`),
		IdempotencyKey: "create-operation-run",
	})
	require.NoError(t, err)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-operation-1",
		RequestID:       "start-operation-request",
	})
	require.NoError(t, err)
	require.NotEmpty(t, started.StartOperationID)
	require.NoError(t, store.Close())

	reopened, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })

	persisted, err := reopened.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	require.Equal(t, started.StartOperationID, persisted.StartOperationID)
	require.Equal(t, "start-operation-request", persisted.StartOperationRequestID)

	replayed, err := reopened.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-operation-1",
		RequestID:       "replayed-request",
	})
	require.NoError(t, err)
	require.Equal(t, started.StartOperationID, replayed.StartOperationID)
	require.Equal(t, started.StartOperationRequestID, replayed.StartOperationRequestID)
	require.Equal(t, started.EventSeq, replayed.EventSeq)
}

func TestSQLiteTeamRunStartRejectsPreflightBlockerWithoutProjection(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "blocked start",
		Config: json.RawMessage(`{
			"members":[{"id":"offline","session_id":"session-offline","state":"offline"}],
			"tasks":[{"id":"task-1","title":"Blocked","goal":"cannot run","assignee":"offline"}]
		}`),
		IdempotencyKey: "blocked-start",
	})
	require.NoError(t, err)

	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: 1,
		IdempotencyKey:  "blocked-start-op",
	})
	var blocked *TeamRunPreflightBlockedError
	require.ErrorAs(t, err, &blocked)
	require.NotEmpty(t, blocked.Findings)
	require.ErrorIs(t, err, ErrTeamRunPreflightBlocked)

	unchanged, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.Equal(t, TeamRunStatusDraft, unchanged.Status)
	require.Equal(t, TeamRunPhaseDraft, unchanged.Phase)
	teams, err := store.ListRuns(ctx, RunFilter{WorkspaceID: "workspace-a"})
	require.NoError(t, err)
	require.Empty(t, teams)
}

func TestSQLiteTeamRunPreflightRejectsBusyAssigneeAndStartKeepsDraft(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "busy assignee must not start",
		Config: json.RawMessage(`{
			"members":[{"id":"busy-worker","session_id":"session-busy","state":"busy"}],
			"tasks":[{"id":"task-1","title":"Wait for worker","goal":"must remain pending","assignee":"busy-worker"}]
		}`),
		IdempotencyKey: "busy-assignee-draft",
	})
	require.NoError(t, err)

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.False(t, report.Ready)
	require.Contains(t, teamRunPreflightFindingCodes(report.Blockers), "team_run_no_ready_worker")
	require.Contains(t, teamRunPreflightFindingCodes(report.Blockers), PreflightCodeTaskAssigneeBusy)

	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "busy-assignee-start",
	})
	var blocked *TeamRunPreflightBlockedError
	require.ErrorAs(t, err, &blocked)
	require.Contains(t, teamRunPreflightFindingCodes(blocked.Findings), PreflightCodeTaskAssigneeBusy)

	unchanged, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.Equal(t, TeamRunStatusDraft, unchanged.Status)
	require.Equal(t, TeamRunPhaseDraft, unchanged.Phase)
	teams, err := store.ListRuns(ctx, RunFilter{WorkspaceID: "workspace-a"})
	require.NoError(t, err)
	require.Empty(t, teams, "a busy-only snapshot must not project an un-runnable Team")
}

func TestSQLiteTeamRunPreflightUsesBlockedAssigneeCode(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "blocked assignee must be actionable",
		Config: json.RawMessage(`{
			"members":[{"id":"blocked-worker","session_id":"session-blocked","state":"blocked"}],
			"tasks":[{"id":"task-1","title":"Unblock worker","goal":"must remain pending","assignee":"blocked-worker"}]
		}`),
		IdempotencyKey: "blocked-assignee-draft",
	})
	require.NoError(t, err)

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.False(t, report.Ready)
	require.Contains(t, teamRunPreflightFindingCodes(report.Blockers), PreflightCodeTaskAssigneeBlocked)
	require.NotContains(t, teamRunPreflightFindingCodes(report.Blockers), PreflightCodeTaskAssigneeOffline)
}

func TestSQLiteTeamRunPreflightRejectsWhenBusyMembersExhaustConcurrency(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "active members consume configured concurrency",
		Config: json.RawMessage(`{
			"max_teammates":1,
			"members":[
				{"id":"busy-worker","session_id":"session-busy","state":"busy"},
				{"id":"idle-worker","session_id":"session-idle","state":"idle"}
			],
			"tasks":[{"id":"task-1","title":"Queued work","goal":"must be claimable"}]
		}`),
		IdempotencyKey: "busy-slot-exhausted",
	})
	require.NoError(t, err)

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.False(t, report.Ready)
	require.Contains(t, teamRunPreflightFindingCodes(report.Blockers), "team_run_no_ready_worker")
}

func TestSQLiteTeamRunPreflightReportsReadinessWithoutMutation(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "preflight a valid draft",
		Config: json.RawMessage(`{
			"members":[{"id":"worker","session_id":"session-worker","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"do work","assignee":"worker"}]
		}`),
		IdempotencyKey: "preflight-ready",
	})
	require.NoError(t, err)

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.NotNil(t, report)
	require.True(t, report.Ready)
	require.Equal(t, run.ID, report.RunID)
	require.Equal(t, int64(1), report.Version)
	require.Equal(t, TeamRunStatusDraft, report.Status)
	require.Equal(t, TeamRunPhaseDraft, report.Phase)
	require.Equal(t, PreflightRouteCapabilityDisabled, report.RoutePreviewCapability)
	require.Zero(t, report.BlockerCount)
	require.Zero(t, report.WarningCount)
	require.Zero(t, report.InfoCount)

	persisted, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.Equal(t, run.Version, persisted.Version)
	require.Equal(t, run.Status, persisted.Status)
	require.Equal(t, run.Phase, persisted.Phase)
	teams, err := store.ListRuns(ctx, RunFilter{WorkspaceID: "workspace-a"})
	require.NoError(t, err)
	require.Empty(t, teams, "preflight must not create the legacy Team projection")

	_, err = store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-b",
		RunID:       run.ID,
	})
	require.ErrorIs(t, err, ErrTeamRunNotFound)
	_, err = store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-b",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.ErrorIs(t, err, ErrTeamRunNotFound)

	blockedRun, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "preflight a blocked draft",
		Config: json.RawMessage(`{
			"members":[{"id":"offline","session_id":"session-offline","state":"offline"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"do work","assignee":"offline"}]
		}`),
		IdempotencyKey: "preflight-blocked",
	})
	require.NoError(t, err)
	blockedReport, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       blockedRun.ID,
	})
	require.NoError(t, err)
	require.False(t, blockedReport.Ready)
	require.Greater(t, blockedReport.BlockerCount, 0)
	require.NotEmpty(t, blockedReport.Blockers)
	require.Contains(t, teamRunPreflightFindingCodes(blockedReport.Blockers), PreflightCodeTaskAssigneeOffline)
	blockedPersisted, err := store.GetTeamRun(ctx, "owner-a", blockedRun.ID)
	require.NoError(t, err)
	require.Equal(t, TeamRunStatusDraft, blockedPersisted.Status)
	teams, err = store.ListRuns(ctx, RunFilter{WorkspaceID: "workspace-a"})
	require.NoError(t, err)
	require.Empty(t, teams, "blocked preflight must not create a legacy Team projection")
}

func TestSQLiteTeamRunPreflightBlocksNonDraftRun(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "start then preflight",
		Config: json.RawMessage(`{
			"members":[{"id":"worker","session_id":"session-worker","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"do work","assignee":"worker"}]
		}`),
		IdempotencyKey: "preflight-nondraft",
	})
	require.NoError(t, err)
	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-before-preflight",
	})
	require.NoError(t, err)

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.False(t, report.Ready)
	require.Equal(t, started.Version, report.Version)
	require.Equal(t, started.ID, report.RunID)
	require.Contains(t, teamRunPreflightFindingCodes(report.Blockers), "team_run_not_draft")

	persisted, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.Equal(t, started.Version, persisted.Version)
	require.Equal(t, started.Status, persisted.Status)
	require.Equal(t, started.ID, persisted.ID)
}

func teamRunPreflightFindingCodes(findings []PreflightFinding) []string {
	codes := make([]string, 0, len(findings))
	for _, finding := range findings {
		codes = append(codes, finding.Code)
	}
	return codes
}

func TestSQLiteTeamRunStartConcurrentCallsCreateOneProjection(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "concurrent start",
		Config: json.RawMessage(`{
			"members":[{"id":"worker","session_id":"session-worker","state":"idle"}],
			"tasks":[{"id":"task-1","title":"Work","goal":"do work","assignee":"worker"}]
		}`),
		IdempotencyKey: "concurrent-start-draft",
	})
	require.NoError(t, err)

	const callers = 8
	results := make(chan struct {
		run *TeamRun
		err error
	}, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started, startErr := store.StartTeamRun(ctx, TeamRunStartRequest{
				OwnerID:         "owner-a",
				WorkspaceID:     "workspace-a",
				RunID:           run.ID,
				ExpectedVersion: 1,
				IdempotencyKey:  "concurrent-start-op",
			})
			results <- struct {
				run *TeamRun
				err error
			}{started, startErr}
		}()
	}
	wg.Wait()
	close(results)
	for result := range results {
		require.NoError(t, result.err)
		require.NotNil(t, result.run)
		require.Equal(t, run.ID, result.run.ID)
		require.Equal(t, int64(2), result.run.Version)
	}
	teams, err := store.ListRuns(ctx, RunFilter{WorkspaceID: "workspace-a"})
	require.NoError(t, err)
	require.Len(t, teams, 1)
	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teams[0].ID})
	require.NoError(t, err)
	startEvents := 0
	for _, event := range events {
		if event.Type == "team.run.started" {
			startEvents++
		}
	}
	require.Equal(t, 1, startEvents)
}

func TestSQLiteTeamRunPreflightUsesInstalledRouteResolver(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	store.SetTeamRunRouteResolver(preflightRouteResolverFunc(func(_ context.Context, request TaskRouteRequest) (*TaskRouteResolution, error) {
		require.Equal(t, "worker-session", request.SessionID)
		require.Equal(t, "work", request.Task.Title)
		return &TaskRouteResolution{
			Route: &TaskExecutionRoute{
				Provider:        "preview-provider",
				Model:           "preview-model",
				ReasoningEffort: "medium",
				Source:          "team-policy",
			},
		}, nil
	}))
	require.True(t, store.TeamRunRoutePreviewEnabled())

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Goal:        "preview the frozen task route",
		Config: json.RawMessage(`{
			"members":[{"id":"worker","session_id":"worker-session","state":"idle"}],
			"tasks":[{"id":"task-1","title":"work","goal":"do work","assignee":"worker"}]
		}`),
		IdempotencyKey: "route-preview-draft",
	})
	require.NoError(t, err)

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		RunID:       run.ID,
	})
	require.NoError(t, err)
	require.Equal(t, PreflightRouteCapabilityResolved, report.RoutePreviewCapability)
	require.Len(t, report.RoutePreviews, 1)
	require.NotNil(t, report.RoutePreviews[0].Route)
	require.Equal(t, PreflightRouteCapabilityResolved, report.RoutePreviews[0].Capability)
	require.Equal(t, "preview-provider", report.RoutePreviews[0].Route.Provider)
	require.Equal(t, "preview-model", report.RoutePreviews[0].Route.Model)
	require.Equal(t, "medium", report.RoutePreviews[0].Route.ReasoningEffort)
	require.Equal(t, "team-policy", report.RoutePreviews[0].Route.Source)

	persisted, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.Equal(t, run.SnapshotChecksum, persisted.SnapshotChecksum)
	require.Equal(t, TeamRunStatusDraft, persisted.Status)
}
