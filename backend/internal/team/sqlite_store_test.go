package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

const (
	teamRunProcessDBEnv      = "AI_AGENT_TEAM_RUN_PROCESS_DB"
	teamRunProcessOutputEnv  = "AI_AGENT_TEAM_RUN_PROCESS_OUTPUT"
	teamRunProcessBarrierEnv = "AI_AGENT_TEAM_RUN_PROCESS_BARRIER"
)

type failingGlobalMailboxWriter struct{}

func (failingGlobalMailboxWriter) AppendGlobalMailboxRecord(context.Context, string, agentcontrol.MailboxRecord) (int64, error) {
	return 0, fmt.Errorf("global mailbox writer unavailable")
}

func TestSQLiteStoreBlockTask(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	assignee := "mate-1"
	leaseUntil := time.Now().UTC().Add(5 * time.Minute)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "blocked-task",
		Status:     TaskStatusRunning,
		Assignee:   &assignee,
		LeaseUntil: &leaseUntil,
		Version:    7,
	})
	require.NoError(t, err)

	err = store.BlockTask(ctx, taskID, "waiting for review")
	require.NoError(t, err)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusBlocked, task.Status)
	assert.Equal(t, "waiting for review", task.Summary)
	assert.Nil(t, task.LeaseUntil)
	require.NotNil(t, task.Assignee)
	assert.Equal(t, assignee, *task.Assignee)
	assert.Equal(t, int64(8), task.Version)
}

func TestSQLiteStoreGetAndListTasksUseAgentControlRecordsWithoutLegacyTaskMirror(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateAgentControlTaskRecord(ctx, Task{
		TeamID:              teamID,
		Title:               "agent-control-primary",
		Goal:                "read from AgentControl",
		Difficulty:          TaskDifficultyHard,
		DifficultyRationale: "Requires cross-table persistence.",
		Status:              TaskStatusReady,
		Priority:            4,
		Summary:             "agent-control summary",
	})
	require.NoError(t, err)

	assertSQLiteTableMissing(t, store.db, "team_tasks")

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusReady, task.Status)
	assert.Equal(t, "agent-control summary", task.Summary)
	assert.Equal(t, 4, task.Priority)
	assert.Equal(t, TaskDifficultyHard, task.Difficulty)
	assert.Equal(t, "Requires cross-table persistence.", task.DifficultyRationale)

	tasks, err := store.ListTasks(ctx, TaskFilter{
		TeamID: teamID,
		Status: []TaskStatus{TaskStatusReady},
	})
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Equal(t, taskID, tasks[0].ID)
	assert.Equal(t, "agent-control-primary", tasks[0].Title)
	assert.Equal(t, TaskDifficultyHard, tasks[0].Difficulty)
	assert.Equal(t, "Requires cross-table persistence.", tasks[0].DifficultyRationale)

	records, err := store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		TeamID: teamID,
		Status: []string{string(TaskStatusReady)},
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, TaskDifficultyHard, records[0].Difficulty)
	assert.Equal(t, "Requires cross-table persistence.", records[0].DifficultyRationale)
}

func TestSQLiteStoreMigratesAgentControlTaskDifficultyMetadata(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "team-v20.db")
	db, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `
		CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at TEXT NOT NULL
		);
		CREATE TABLE teams (
			id TEXT PRIMARY KEY,
			workspace_id TEXT,
			lead_session_id TEXT,
			status TEXT NOT NULL,
			strategy TEXT,
			max_teammates INTEGER NOT NULL DEFAULT 0,
			max_writers INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE TABLE agent_control_task_records (
			workflow TEXT NOT NULL,
			task_id TEXT NOT NULL,
			team_id TEXT NOT NULL,
			parent_task_id TEXT,
			assignee TEXT,
			session_id TEXT,
			agent_path TEXT,
			title TEXT,
			summary TEXT,
			status TEXT,
			priority INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			goal TEXT,
			inputs_json TEXT NOT NULL DEFAULT '[]',
			read_paths_json TEXT NOT NULL DEFAULT '[]',
			write_paths_json TEXT NOT NULL DEFAULT '[]',
			deliverables_json TEXT NOT NULL DEFAULT '[]',
			lease_until TEXT,
			retry_count INTEGER NOT NULL DEFAULT 0,
			result_ref TEXT,
			version INTEGER NOT NULL DEFAULT 1,
			PRIMARY KEY (workflow, task_id)
		);
		CREATE TABLE team_definitions (
			id TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL,
			workspace_id TEXT NOT NULL,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			version INTEGER NOT NULL CHECK (version > 0),
			config_json TEXT NOT NULL CHECK (json_valid(config_json)),
			archived_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		INSERT INTO team_definitions (
			id, owner_id, workspace_id, name, description, version, config_json,
			archived_at, created_at, updated_at
		) VALUES
			('legacy-active', 'owner-a', 'workspace-a', 'Active legacy', '', 2, '{}', NULL, '2026-06-21T00:00:00Z', '2026-06-21T00:00:00Z'),
			('legacy-archived', 'owner-a', 'workspace-a', 'Archived legacy', '', 3, '{}', '2026-06-22T00:00:00Z', '2026-06-21T00:00:00Z', '2026-06-22T00:00:00Z');
		INSERT INTO agent_control_task_records (
			workflow, task_id, team_id, parent_task_id, assignee, session_id, agent_path,
			title, summary, status, priority, created_at, updated_at, goal, inputs_json,
			read_paths_json, write_paths_json, deliverables_json, lease_until, retry_count,
			result_ref, version
		) VALUES (
			'spawn_team', 'legacy-task', 'team-legacy', NULL, NULL, NULL, NULL,
			'legacy title', 'legacy summary', 'pending', 4, '2026-06-21T00:00:00Z',
			'2026-06-21T00:00:00Z', 'legacy goal', '[]', '[]', '[]', '[]', NULL, 0, NULL, 1
		);
	`)
	require.NoError(t, err)
	for version := 1; version <= 20; version++ {
		_, err = db.ExecContext(ctx, `
			INSERT INTO schema_migrations (version, name, applied_at)
			VALUES (?, ?, ?)
		`, version, fmt.Sprintf("legacy_%d", version), "2026-06-21T00:00:00Z")
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())

	store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	// Path-backed stores open lazily; force open before inspecting schema.
	require.NoError(t, store.ensure())
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "difficulty"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "difficulty_rationale"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "route_provider"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "route_model"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "route_reasoning_effort"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "route_source"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "route_warnings_json"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "fallback_used"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "fallback_reason"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "route_resolved_at"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "route_attempt"))
	require.False(t, sqliteTableExists(t, store.db, "team_definitions"))
	require.True(t, sqliteTableExists(t, store.db, "team_templates"))
	require.True(t, sqliteTableExists(t, store.db, "team_runs"))
	require.False(t, sqliteTableExists(t, store.db, "team_profiles"))
	require.False(t, sqliteTableExists(t, store.db, "team_profile_versions"))
	require.False(t, sqliteTableExists(t, store.db, "team_workflows"))
	require.False(t, sqliteTableExists(t, store.db, "team_workflow_versions"))
	require.False(t, sqliteTableExists(t, store.db, "team_plans"))
	require.False(t, sqliteTableExists(t, store.db, "team_plan_revisions"))
	require.False(t, sqliteTableExists(t, store.db, "team_plan_idempotency"))
	require.False(t, sqliteTableExists(t, store.db, "team_run_plan_edits"))
	require.False(t, sqliteTableExists(t, store.db, "team_run_execution_snapshots"))
	require.False(t, sqliteColumnExists(t, store.db, "team_runs", "plan_edit_revision"))
	require.False(t, sqliteColumnExists(t, store.db, "team_runs", "execution_snapshot_id"))
	require.False(t, sqliteColumnExists(t, store.db, "team_runs", "execution_snapshot_checksum"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "start_idempotency_key_hash"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "start_request_digest"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "start_operation_id"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "start_operation_request_id"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "source_session_id"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "requested_by"))
	require.False(t, sqliteTableExists(t, store.db, "teams"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "updated_at"))
	require.True(t, sqliteColumnExists(t, store.db, "team_templates", "status"))
	require.True(t, sqliteColumnExists(t, store.db, "team_templates", "published_version"))
	require.False(t, sqliteTableExists(t, store.db, "team_definition_versions"))
	require.True(t, sqliteTableExists(t, store.db, "team_template_versions"))
	require.True(t, sqliteColumnExists(t, store.db, "team_template_versions", "template_id"))
	require.False(t, sqliteColumnExists(t, store.db, "team_template_versions", "definition_id"))
	require.False(t, sqliteColumnExists(t, store.db, "team_template_versions", "resolved_workflow_json"))
	require.False(t, sqliteColumnExists(t, store.db, "team_template_versions", "resolved_profiles_json"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "template_id"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "template_version"))
	require.False(t, sqliteColumnExists(t, store.db, "team_runs", "definition_id"))
	require.False(t, sqliteColumnExists(t, store.db, "team_runs", "definition_version"))
	require.True(t, sqliteTableExists(t, store.db, "team_member_bindings"))
	require.True(t, sqliteColumnExists(t, store.db, "team_member_bindings", "member_key"))
	require.False(t, sqliteColumnExists(t, store.db, "team_member_bindings", "profile_key"))
	var latestMigration int
	require.NoError(t, store.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&latestMigration))
	require.Equal(t, 54, latestMigration)
	require.False(t, sqliteColumnExists(t, store.db, "team_runs", "compatibility_mode"))
	require.True(t, sqliteColumnExists(t, store.db, "agent_control_task_records", "best_effort"))
	require.True(t, sqliteTableExists(t, store.db, "team_run_budget_state"))
	require.True(t, sqliteTableExists(t, store.db, "team_run_usage"))
	require.True(t, sqliteTableExists(t, store.db, "team_run_artifacts"))
	require.False(t, sqliteTableExists(t, store.db, "teammates"))
	require.True(t, sqliteTableExists(t, store.db, "team_run_workers"))
	require.True(t, sqliteColumnExists(t, store.db, "team_run_workers", "run_id"))
	require.True(t, sqliteColumnExists(t, store.db, "team_run_workers", "member_key"))
	require.False(t, sqliteTableExists(t, store.db, "team_task_signals"))
	require.False(t, sqliteTableExists(t, store.db, "teams"))
	require.True(t, sqliteColumnExists(t, store.db, "team_runs", "updated_at"))
	var activeStatus, archivedStatus string
	var activePublishedVersion, archivedPublishedVersion sql.NullInt64
	require.NoError(t, store.db.QueryRowContext(ctx, `
		SELECT status, published_version FROM team_templates WHERE id = 'legacy-active'
	`).Scan(&activeStatus, &activePublishedVersion))
	require.NoError(t, store.db.QueryRowContext(ctx, `
		SELECT status, published_version FROM team_templates WHERE id = 'legacy-archived'
	`).Scan(&archivedStatus, &archivedPublishedVersion))
	require.Equal(t, TeamTemplateStatusDraft, activeStatus)
	require.False(t, activePublishedVersion.Valid)
	require.Equal(t, TeamTemplateStatusArchived, archivedStatus)
	require.False(t, archivedPublishedVersion.Valid)

	legacy, err := store.GetTask(ctx, "legacy-task")
	require.NoError(t, err)
	require.NotNil(t, legacy)
	assert.Equal(t, "legacy title", legacy.Title)
	assert.Equal(t, "", legacy.Difficulty)
	assert.Equal(t, "", legacy.DifficultyRationale)

	records, err := store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		TeamID: "team-legacy",
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "", records[0].Difficulty)
	assert.Equal(t, "", records[0].DifficultyRationale)
	assert.Equal(t, "", records[0].RouteProvider)
	assert.Equal(t, "", records[0].RouteModel)
	assert.Equal(t, "", records[0].RouteReasoningEffort)
	assert.Equal(t, "", records[0].RouteSource)
	assert.Empty(t, records[0].RouteWarnings)
	assert.False(t, records[0].FallbackUsed)
	assert.Equal(t, "", records[0].FallbackReason)
	assert.True(t, records[0].RouteResolvedAt.IsZero())
	assert.Equal(t, 0, records[0].RouteAttempt)

	_, err = store.CreateAgentControlTaskRecord(ctx, Task{
		ID:                  "new-task",
		TeamID:              "team-legacy",
		Title:               "new task",
		Difficulty:          TaskDifficultyExpert,
		DifficultyRationale: "Written after migration.",
		Status:              TaskStatusPending,
	})
	require.NoError(t, err)
	created, err := store.GetTask(ctx, "new-task")
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, TaskDifficultyExpert, created.Difficulty)
	assert.Equal(t, "Written after migration.", created.DifficultyRationale)

	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-migrated",
		WorkspaceID: "workspace-migrated",
		Name:        "Migrated Template",
		Config:      validTeamTemplateConfigConfig(),
	})
	require.NoError(t, err)
	published, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: definition.OwnerID, WorkspaceID: definition.WorkspaceID,
		TemplateID: definition.ID, ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	runRequest := TeamRunCreateRequest{
		OwnerID:                 "owner-migrated",
		WorkspaceID:             "workspace-migrated",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "Validate post-migration persistence",
		IdempotencyKey:          "migration-reopen-run",
	}
	run, err := store.CreateTeamRunDraft(ctx, runRequest)
	require.NoError(t, err)
	require.NotNil(t, run)
	require.NoError(t, store.Close())

	reopened, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	migratedTask, err := reopened.GetTask(ctx, "legacy-task")
	require.NoError(t, err)
	require.NotNil(t, migratedTask)
	assert.Equal(t, "legacy title", migratedTask.Title)
	createdTask, err := reopened.GetTask(ctx, "new-task")
	require.NoError(t, err)
	require.NotNil(t, createdTask)
	assert.Equal(t, TaskDifficultyExpert, createdTask.Difficulty)

	persistedDefinition, err := reopened.GetTeamTemplate(ctx, "owner-migrated", definition.ID)
	require.NoError(t, err)
	require.NotNil(t, persistedDefinition)
	assert.Equal(t, definition.Version, persistedDefinition.Version)
	assert.JSONEq(t, string(published.Config), string(persistedDefinition.Config))
	persistedRun, err := reopened.GetTeamRun(ctx, "owner-migrated", run.ID)
	require.NoError(t, err)
	require.NotNil(t, persistedRun)
	assert.Equal(t, revision.ID, persistedRun.TemplateRevisionID)
	assert.Equal(t, revision.ContentHash, persistedRun.TemplateContentHash)
	assert.Equal(t, run.SnapshotChecksum, persistedRun.SnapshotChecksum)
	replayedRun, err := reopened.CreateTeamRunDraft(ctx, runRequest)
	require.NoError(t, err)
	require.NotNil(t, replayedRun)
	assert.Equal(t, run.ID, replayedRun.ID)
}

func TestSQLiteTeamRunDraftReplayAcrossProcessesCreatesSingleRun(t *testing.T) {
	ctx := context.Background()
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "team-run-process.db")
	bootstrap, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	require.NoError(t, bootstrap.ensure())
	require.NoError(t, bootstrap.Close())

	const processCount = 4
	barrierPath := filepath.Join(tempDir, "start.signal")
	commands := make([]*exec.Cmd, 0, processCount)
	outputs := make([]*bytes.Buffer, 0, processCount)
	outputPaths := make([]string, 0, processCount)
	defer func() {
		for _, command := range commands {
			if command.Process != nil {
				_ = command.Process.Kill()
				_ = command.Wait()
			}
		}
	}()

	for index := range processCount {
		outputPath := filepath.Join(tempDir, fmt.Sprintf("process-%d.run-id", index))
		outputPaths = append(outputPaths, outputPath)
		command := exec.Command(os.Args[0], "-test.run=^TestSQLiteTeamRunDraftReplayProcessWorker$")
		command.Env = append(os.Environ(),
			teamRunProcessDBEnv+"="+dbPath,
			teamRunProcessOutputEnv+"="+outputPath,
			teamRunProcessBarrierEnv+"="+barrierPath,
		)
		output := &bytes.Buffer{}
		command.Stdout = output
		command.Stderr = output
		require.NoError(t, command.Start())
		commands = append(commands, command)
		outputs = append(outputs, output)
	}

	require.NoError(t, os.WriteFile(barrierPath, []byte("go"), 0o600))
	for index, command := range commands {
		require.NoErrorf(t, command.Wait(), "worker %d output: %s", index, outputs[index].String())
	}

	var runID string
	for _, outputPath := range outputPaths {
		contents, err := os.ReadFile(outputPath)
		require.NoError(t, err)
		if runID == "" {
			runID = string(contents)
		}
		assert.Equal(t, runID, string(contents))
	}
	require.NotEmpty(t, runID)

	reopened, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	runs, err := reopened.ListTeamRuns(ctx, "owner-process", "workspace-process", 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, runID, runs[0].ID)
}

func TestSQLiteTeamRunDraftReplayProcessWorker(t *testing.T) {
	dbPath := os.Getenv(teamRunProcessDBEnv)
	if dbPath == "" {
		t.Skip("subprocess helper")
	}
	outputPath := os.Getenv(teamRunProcessOutputEnv)
	barrierPath := os.Getenv(teamRunProcessBarrierEnv)
	require.NotEmpty(t, outputPath)
	require.NotEmpty(t, barrierPath)

	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(barrierPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for process start barrier")
		}
		time.Sleep(5 * time.Millisecond)
	}

	store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	run, err := store.CreateTeamRunDraft(context.Background(), TeamRunCreateRequest{
		OwnerID:        "owner-process",
		WorkspaceID:    "workspace-process",
		Goal:           "Concurrent process idempotency",
		Config:         json.RawMessage(`{"workers":4}`),
		IdempotencyKey: "process-replay-key",
	})
	require.NoError(t, err)
	require.NotNil(t, run)
	require.NoError(t, os.WriteFile(outputPath, []byte(run.ID), 0o600))
}

func sqliteColumnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		require.NoError(t, rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk))
		if name == column {
			return true
		}
	}
	require.NoError(t, rows.Err())
	return false
}

func sqliteTableExists(t *testing.T, db *sql.DB, table string) bool {
	t.Helper()
	var exists int
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, table).Scan(&exists)
	require.NoError(t, err)
	return exists == 1
}

func TestSQLiteStoreClaimTaskDoesNotRequireLegacyTaskMirror(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "planner",
		TeamID:    teamID,
		Name:      "Planner",
		SessionID: "planner-session",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateAgentControlTaskRecord(ctx, Task{
		TeamID:  teamID,
		Title:   "claim from AgentControl",
		Status:  TaskStatusReady,
		Version: 3,
	})
	require.NoError(t, err)

	assertSQLiteTableMissing(t, store.db, "team_tasks")

	leaseUntil := time.Now().UTC().Add(5 * time.Minute)
	claimed, err := store.ClaimTask(ctx, taskID, "planner", leaseUntil, 3)
	require.NoError(t, err)
	require.True(t, claimed)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusRunning, task.Status)
	assert.Equal(t, int64(4), task.Version)
	require.NotNil(t, task.Assignee)
	assert.Equal(t, "planner", *task.Assignee)
	require.NotNil(t, task.LeaseUntil)
	assert.WithinDuration(t, leaseUntil, *task.LeaseUntil, time.Second)

	records, err := store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		TeamID: teamID,
		Status: []string{string(TaskStatusRunning)},
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "planner-session", records[0].SessionID)
	assert.Equal(t, agentcontrol.TeamTeammatePath(teamID, "planner", "Planner", "planner-session"), records[0].Path)
}

func TestSQLiteStoreClaimTaskKeepsSessionReservedDuringReclaimGrace(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamA, err := store.CreateRun(ctx, RunRecord{ID: "team-claim-session-a"})
	require.NoError(t, err)
	teamB, err := store.CreateRun(ctx, RunRecord{ID: "team-claim-session-b"})
	require.NoError(t, err)
	for _, mate := range []RunWorker{
		{ID: "mate-a", TeamID: teamA, SessionID: "session-shared", State: RunWorkerStateIdle},
		{ID: "mate-b", TeamID: teamB, SessionID: "session-shared", State: RunWorkerStateIdle},
	} {
		_, err = store.UpsertRunWorker(ctx, mate)
		require.NoError(t, err)
	}
	taskA, err := store.CreateAgentControlTaskRecord(ctx, Task{
		ID: "task-claim-session-a", TeamID: teamA, Status: TaskStatusReady,
	})
	require.NoError(t, err)
	taskB, err := store.CreateAgentControlTaskRecord(ctx, Task{
		ID: "task-claim-session-b", TeamID: teamB, Status: TaskStatusReady,
	})
	require.NoError(t, err)

	claimed, err := store.ClaimTask(ctx, taskA, "mate-a", time.Now().UTC().Add(5*time.Minute), 0)
	require.NoError(t, err)
	require.True(t, claimed)
	active, err := store.GetTask(ctx, taskA)
	require.NoError(t, err)
	require.NotNil(t, active)
	require.NoError(t, store.RenewTaskLeaseWithFencing(
		ctx, taskA, time.Now().UTC().Add(-time.Minute), active.FencingToken,
	))
	require.NoError(t, store.UpdateTaskStatusWithFencing(ctx, taskA, TaskStatusReclaimPending, "", active.FencingToken))

	claimed, err = store.ClaimTask(ctx, taskB, "mate-b", time.Now().UTC().Add(5*time.Minute), 0)
	require.NoError(t, err)
	require.False(t, claimed, "a different Team cannot reuse the runtime session before reclaim grace expires")
	queued, err := store.GetTask(ctx, taskB)
	require.NoError(t, err)
	require.NotNil(t, queued)
	require.Equal(t, TaskStatusReady, queued.Status)
}

func TestSQLiteStoreConcurrentClaimsShareOneRuntimeSession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{ID: "team-claim-session-concurrent"})
	require.NoError(t, err)
	for _, mate := range []RunWorker{
		{ID: "mate-a", TeamID: teamID, SessionID: "session-shared", State: RunWorkerStateIdle},
		{ID: "mate-b", TeamID: teamID, SessionID: "session-shared", State: RunWorkerStateIdle},
	} {
		_, err = store.UpsertRunWorker(ctx, mate)
		require.NoError(t, err)
	}
	taskA, err := store.CreateAgentControlTaskRecord(ctx, Task{
		ID: "task-claim-concurrent-a", TeamID: teamID, Status: TaskStatusReady,
	})
	require.NoError(t, err)
	taskB, err := store.CreateAgentControlTaskRecord(ctx, Task{
		ID: "task-claim-concurrent-b", TeamID: teamID, Status: TaskStatusReady,
	})
	require.NoError(t, err)

	type claimResult struct {
		claimed bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan claimResult, 2)
	var workers sync.WaitGroup
	for _, candidate := range []struct {
		taskID   string
		assignee string
	}{
		{taskID: taskA, assignee: "mate-a"},
		{taskID: taskB, assignee: "mate-b"},
	} {
		workers.Add(1)
		go func(candidate struct {
			taskID   string
			assignee string
		}) {
			defer workers.Done()
			<-start
			claimed, claimErr := store.ClaimTask(ctx, candidate.taskID, candidate.assignee, time.Now().UTC().Add(5*time.Minute), 0)
			results <- claimResult{claimed: claimed, err: claimErr}
		}(candidate)
	}
	close(start)
	workers.Wait()
	close(results)

	claimedCount := 0
	for result := range results {
		require.NoError(t, result.err)
		if result.claimed {
			claimedCount++
		}
	}
	require.Equal(t, 1, claimedCount, "one atomic claim must win for a shared runtime session")
}

func TestSQLiteStoreWithImmediateTxRollsBackOnError(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	errBoom := store.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		now := formatTime(time.Now().UTC())
		_, err := tx.ExecContext(ctx, `
			INSERT INTO team_runs (
				id, owner_id, workspace_id, goal, status, phase,
				snapshot_schema_version, config_snapshot_json, snapshot_checksum,
				version, event_seq, summary_state, idempotency_key_hash, request_digest,
				created_at, started_at, updated_at
			) VALUES (?, 'owner', 'workspace', '', 'active', 'running',
				6, '{"schema_version":6,"config":{}}', 'checksum', 1, 0, 'pending',
				'idempotency', '', ?, ?, ?)
		`, "team-tx", now, now, now)
		require.NoError(t, err)
		return assert.AnError
	})
	require.ErrorIs(t, errBoom, assert.AnError)

	teamRecord, err := store.GetRun(ctx, "team-tx")
	require.NoError(t, err)
	assert.Nil(t, teamRecord)
}

func TestSQLiteStoreRepairsMailboxGlobalProjection(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	messageID, err := store.InsertMail(ctx, MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "mate",
		Kind:      "info",
		Body:      "repair team backlink",
		Metadata: map[string]interface{}{
			"purpose": "repair-test",
		},
	})
	require.NoError(t, err)

	records, err := store.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, int64(0), records[0].GlobalSeq)

	globalStore, err := agentcontrol.NewSQLiteGlobalMailboxRegistryStore(&agentcontrol.GlobalMailboxStoreConfig{
		Path: filepath.Join(t.TempDir(), "global-mailbox.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = globalStore.Close() })
	store.SetGlobalMailboxWriter(globalStore)

	repaired, err := store.RepairAgentControlMailboxProjection(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), repaired)

	globalRecords, err := globalStore.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, globalRecords, 1)
	require.Equal(t, messageID, globalRecords[0].MessageID)

	records, err = store.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, globalRecords[0].Seq, records[0].GlobalSeq)
}

func TestSQLiteStoreWriteThroughFailureKeepsLocalProjectionRepairable(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	store.SetGlobalMailboxWriter(failingGlobalMailboxWriter{})

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	messageID, err := store.InsertMail(ctx, MailMessage{
		ID:        "mailbox-write-through-failure-team",
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "mate",
		Kind:      "info",
		Body:      "repairable team local row",
	})
	require.NoError(t, err)
	require.Equal(t, "mailbox-write-through-failure-team", messageID)
	records, err := store.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, int64(0), records[0].GlobalSeq)

	globalStore, err := agentcontrol.NewSQLiteGlobalMailboxRegistryStore(&agentcontrol.GlobalMailboxStoreConfig{
		Path: filepath.Join(t.TempDir(), "global-mailbox.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = globalStore.Close() })
	store.SetGlobalMailboxWriter(globalStore)
	repaired, err := store.RepairAgentControlMailboxProjection(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), repaired)
	globalRecords, err := globalStore.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, globalRecords, 1)
	require.Equal(t, "mailbox-write-through-failure-team", globalRecords[0].MessageID)
}

func TestSQLiteStoreRepairsMailboxLocalProjectionFromGlobal(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	globalStore, err := agentcontrol.NewSQLiteGlobalMailboxRegistryStore(&agentcontrol.GlobalMailboxStoreConfig{
		Path: filepath.Join(t.TempDir(), "global-mailbox.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = globalStore.Close() })
	store.SetGlobalMailboxWriter(globalStore)

	globalRecord, err := globalStore.AppendPrimaryGlobalMailboxRecord(ctx, agentcontrol.MailboxRecord{
		Workflow:  agentcontrol.WorkflowSpawnTeam,
		Scope:     agentcontrol.MailboxScopeTeam,
		TeamID:    teamID,
		TeamSeq:   3,
		MessageID: "global-only-team",
		FromAgent: "lead",
		ToAgent:   "mate",
		Kind:      "info",
		Body:      "global only team",
		Metadata: map[string]interface{}{
			"purpose": "local-repair",
		},
		CreatedAt: time.Unix(31, 0).UTC(),
	})
	require.NoError(t, err)

	localRecords, err := store.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Empty(t, localRecords)

	repaired, err := store.RepairAgentControlMailboxLocalProjection(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), repaired)

	localRecords, err = store.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, localRecords, 1)
	require.Equal(t, globalRecord.Seq, localRecords[0].GlobalSeq)
	require.Equal(t, int64(3), localRecords[0].TeamSeq)

	repaired, err = store.RepairAgentControlMailboxLocalProjection(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(0), repaired)
}

func TestSQLiteStoreInsertMailCanCommitGlobalAndLocalInOneTx(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := NewSQLiteStore(&StoreConfig{Path: filepath.Join(dir, "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	globalStore, err := agentcontrol.NewSQLiteGlobalMailboxRegistryStore(&agentcontrol.GlobalMailboxStoreConfig{
		Path: filepath.Join(dir, "agent-control.sqlite"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = globalStore.Close() })
	store.SetGlobalMailboxWriter(globalStore)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	messageID, err := store.InsertMail(ctx, MailMessage{
		ID:        "atomic-team-mailbox",
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "mate",
		Kind:      "info",
		Body:      "atomic team mailbox",
	})
	require.NoError(t, err)
	require.Equal(t, "atomic-team-mailbox", messageID)

	localRecords, err := store.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, localRecords, 1)
	require.Greater(t, localRecords[0].GlobalSeq, int64(0))
	globalRecords, err := globalStore.ListAgentControlMailboxRecords(ctx, agentcontrol.MailboxRecordFilter{
		Scope:  agentcontrol.MailboxScopeTeam,
		TeamID: teamID,
	})
	require.NoError(t, err)
	require.Len(t, globalRecords, 1)
	require.Equal(t, globalRecords[0].Seq, localRecords[0].GlobalSeq)
	require.Equal(t, "atomic-team-mailbox", globalRecords[0].MessageID)
}

func TestNewSQLiteStore_PathBackedIsLazyUntilFirstUse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "team_store.sqlite")

	store, err := NewSQLiteStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	require.False(t, store.Opened())
	require.Equal(t, path, store.Path())
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err), "lazy open must not create the sqlite file early")

	// Bootstrap-style projection repair must not force the first open.
	repaired, err := store.RepairAgentControlMailboxProjection(context.Background(), agentcontrol.MailboxRecordFilter{})
	require.NoError(t, err)
	require.Zero(t, repaired)
	require.False(t, store.Opened())
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err))

	// Lifecycle loop discovery on a new chat must also stay lazy.
	teams, err := store.ListRuns(context.Background(), RunFilter{Status: RunStatusActive})
	require.NoError(t, err)
	require.Empty(t, teams)
	require.False(t, store.Opened())
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err))

	// Pure reads must not invent an empty durable store.
	missingTeam, err := store.GetRun(context.Background(), "missing")
	require.NoError(t, err)
	require.Nil(t, missingTeam)
	missingTask, err := store.GetTask(context.Background(), "missing")
	require.NoError(t, err)
	require.Nil(t, missingTask)
	mail, err := store.ListMail(context.Background(), MailFilter{TeamID: "missing"})
	require.NoError(t, err)
	require.Empty(t, mail)
	seq, err := store.LastMailSeq(context.Background(), "missing")
	require.NoError(t, err)
	require.Zero(t, seq)
	require.False(t, store.Opened())
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err))

	teamID, err := store.CreateRun(context.Background(), RunRecord{ID: "lazy-team"})
	require.NoError(t, err)
	require.Equal(t, "lazy-team", teamID)
	require.True(t, store.Opened())
	_, err = os.Stat(path)
	require.NoError(t, err)

	// Resume after process restart must open existing data, not treat it as empty.
	require.NoError(t, store.Close())
	reopened, err := NewSQLiteStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	require.False(t, reopened.Opened())
	loaded, err := reopened.GetRun(context.Background(), teamID)
	require.NoError(t, err)
	require.NotNil(t, loaded)
	require.Equal(t, teamID, loaded.ID)
	require.True(t, reopened.Opened())
}

func TestSQLiteStoreMailboxProjectionStatus(t *testing.T) {
	store, err := NewSQLiteStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "team.sqlite")})
	require.NoError(t, err)
	defer store.Close()

	status := store.AgentControlMailboxProjectionStatus()
	require.Equal(t, agentcontrol.MailboxProjectionModeLocalOnly, status.Mode)
	require.Equal(t, "global_writer_not_configured", status.Reason)

	globalStore, err := agentcontrol.NewSQLiteGlobalMailboxRegistryStore(&agentcontrol.GlobalMailboxStoreConfig{
		Path: filepath.Join(t.TempDir(), "global.sqlite"),
	})
	require.NoError(t, err)
	defer globalStore.Close()
	store.SetGlobalMailboxWriter(globalStore)
	status = store.AgentControlMailboxProjectionStatus()
	require.Equal(t, agentcontrol.MailboxProjectionModeTransactional, status.Mode)
	require.True(t, status.Transactional)
	require.Equal(t, "global_registry_attachable", status.Reason)
}

func TestGetTeamHandlesClosedStore(t *testing.T) {
	store := newTestStore(t)
	require.NoError(t, store.Close())

	team, err := store.GetRun(context.Background(), "team-closed")
	require.ErrorContains(t, err, "team store is closed")
	require.Nil(t, team)
}

func TestSQLiteStoreReadAfterCloseBeforeFirstOpenReturnsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "never-opened-team.sqlite")
	store, err := NewSQLiteStore(&StoreConfig{Path: path})
	require.NoError(t, err)
	require.False(t, store.Opened())
	require.NoError(t, store.Close())

	team, err := store.GetRun(context.Background(), "team-missing")
	require.ErrorContains(t, err, "team store is closed")
	require.Nil(t, team)
	run, err := store.GetTeamRun(context.Background(), "owner-a", "run-missing")
	require.ErrorContains(t, err, "team store is closed")
	require.Nil(t, run)
	mate, err := store.GetRunWorker(context.Background(), "mate-missing")
	require.ErrorContains(t, err, "team store is closed")
	require.Nil(t, mate)
	task, err := store.GetTask(context.Background(), "task-missing")
	require.ErrorContains(t, err, "team store is closed")
	require.Nil(t, task)
	require.False(t, store.Opened())
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err), "reading a closed lazy store must not create its database")
}

func TestSQLiteStoreOperationsAreSafeWhileStoreCloses(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{ID: "team-close-race"})
	require.NoError(t, err)
	mateID, err := store.UpsertRunWorker(ctx, RunWorker{ID: "mate-close-race", TeamID: teamID})
	require.NoError(t, err)

	const readerCount = 12
	start := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(readerCount)
	for range readerCount {
		go func() {
			defer readers.Done()
			<-start
			for range 20 {
				_, _ = store.GetRun(ctx, teamID)
				_, _ = store.GetRunWorker(ctx, mateID)
				_, _ = store.GetTask(ctx, "task-missing")
				_, _ = store.GetTeamRun(ctx, "owner-a", "run-missing")
				_, _ = store.ListTeamRuns(ctx, "owner-a", "workspace-a", 10)
				_ = store.UpdateRunWorkerState(ctx, mateID, RunWorkerStateIdle)
				_ = store.UpdateRunWorkerHeartbeat(ctx, mateID, time.Now().UTC())
				_ = store.ReleasePathClaimsByTask(ctx, "task-missing")
				_ = store.RenewPathClaimsByTask(ctx, "task-missing", time.Now().UTC().Add(time.Minute))
				_, _ = store.DeleteExpiredPathClaims(ctx, teamID, time.Now().UTC())
				_, _ = store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
					OwnerID:     "owner-a",
					WorkspaceID: "workspace-a",
					RunID:       "run-missing",
				})
			}
		}()
	}
	close(start)
	require.NoError(t, store.Close())
	readers.Wait()
	require.False(t, store.Opened())
}

func TestSQLiteStoreTaskWakePersistsInUnifiedRegistry(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	registry := NewAgentControlTaskRegistry(store)
	watch, unwatch := registry.WatchAgentControlTaskWake(ctx, agentcontrol.TaskWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
	defer unwatch()

	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "ready task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)

	select {
	case wake := <-watch:
		assert.Equal(t, int64(1), wake.Seq)
		assert.Equal(t, teamID, wake.TeamID)
		assert.Equal(t, taskID, wake.TaskID)
		assert.Equal(t, TaskSignalTaskCreated, wake.Kind)
		assert.Equal(t, string(TaskStatusReady), wake.Status)
	case <-time.After(time.Second):
		t.Fatal("expected unified AgentControl task wake")
	}

	seq, err := registry.LastAgentControlTaskWakeSeq(ctx, agentcontrol.TaskWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), seq)

	assertSQLiteTableMissing(t, store.db, "team_task_signals")
	assertSQLiteTableMissing(t, store.db, "agent_control_task_wake_signals")

	messages, err := store.ListMail(ctx, MailFilter{TeamID: teamID})
	require.NoError(t, err)
	assert.Empty(t, messages)
}

func TestSQLiteStoreAgentControlTaskRecordsMirrorTaskLifecycle(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "planner",
		TeamID:    teamID,
		Name:      "Planner",
		SessionID: "planner-session",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)

	assignee := "planner"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "mirrored task",
		Status:   TaskStatusPending,
		Assignee: &assignee,
		Priority: 7,
	})
	require.NoError(t, err)

	records, err := store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
		Assignee: "planner",
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, taskID, records[0].ID)
	assert.Equal(t, TaskStatusPending, TaskStatus(records[0].Status))
	assert.Equal(t, "planner-session", records[0].SessionID)
	assert.Equal(t, agentcontrol.TeamTeammatePath(teamID, "planner", "Planner", "planner-session"), records[0].Path)

	_, err = store.MarkReadyTasks(ctx, teamID)
	require.NoError(t, err)
	records, err = store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		TeamID: teamID,
		Status: []string{string(TaskStatusReady)},
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, taskID, records[0].ID)

	claimed, err := store.ClaimTask(ctx, taskID, "planner", time.Now().UTC().Add(time.Minute), 0)
	require.NoError(t, err)
	require.True(t, claimed)
	records, err = store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		TeamID:     teamID,
		PathPrefix: "/root/teams/" + teamID,
		Status:     []string{string(TaskStatusRunning)},
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, taskID, records[0].ID)

	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "planner",
		TeamID:    teamID,
		Name:      "Planner",
		SessionID: "planner-new-session",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	records, err = store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		TeamID:   teamID,
		Assignee: "planner",
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "planner-new-session", records[0].SessionID)
	assert.Equal(t, agentcontrol.TeamTeammatePath(teamID, "planner", "Planner", "planner-new-session"), records[0].Path)

	require.NoError(t, store.UpdateTaskStatus(ctx, taskID, TaskStatusDone, "mirror done"))
	records, err = store.ListAgentControlTaskRecords(ctx, agentcontrol.TaskFilter{
		TeamID: teamID,
		Status: []string{string(TaskStatusDone)},
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, taskID, records[0].ID)
	assert.Equal(t, "mirror done", records[0].Summary)
}

func TestSQLiteStoreMarkReadyTasksEmitsTaskSignal(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "pending task",
		Status: TaskStatusPending,
	})
	require.NoError(t, err)
	registry := NewAgentControlTaskRegistry(store)
	wakeFilter := agentcontrol.TaskWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	}
	startSeq, err := registry.LastAgentControlTaskWakeSeq(ctx, wakeFilter)
	require.NoError(t, err)

	changed, err := store.MarkReadyTasks(ctx, teamID)
	require.NoError(t, err)
	require.EqualValues(t, 1, changed)

	seq, err := registry.LastAgentControlTaskWakeSeq(ctx, wakeFilter)
	require.NoError(t, err)
	assert.Equal(t, startSeq+1, seq)
}

func TestSQLiteStorePendingTaskCreationDoesNotEmitTaskSignal(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "pending task",
		Status: TaskStatusPending,
	})
	require.NoError(t, err)

	seq, err := NewAgentControlTaskRegistry(store).LastAgentControlTaskWakeSeq(ctx, agentcontrol.TaskWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(0), seq)
}
