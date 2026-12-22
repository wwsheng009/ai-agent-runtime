package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigration47EmbedsRolesAndDropsProfileRegistry(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "team-migration47.db")

	// Create the current schema first so we can derive the pre-47 layout by
	// putting the legacy profile columns/tables back. This keeps the test
	// focused on migration 47 instead of copying migrations 1..46.
	store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	require.NoError(t, store.ensure())
	require.NoError(t, store.Close())

	legacyBlueprint := map[string]any{
		"schema_version":   1,
		"blueprint_key":    "legacy-blueprint",
		"name":             "Legacy Blueprint",
		"description":      "Legacy profile-backed Blueprint",
		"goal_template":    "Deliver the change",
		"lead_profile_ref": map[string]any{"profile_key": "team-lead", "version": 1},
		"workflow_ref":     map[string]any{"workflow_key": "legacy-workflow", "version": 1},
		"members": []map[string]any{
			{
				"member_key":           "backend",
				"display_name":         "Backend Engineer",
				"profile_ref":          map[string]any{"profile_key": "backend-role", "version": 1},
				"capacity":             1,
				"task_assignment_mode": "pinned-or-role-match",
				"enabled":              true,
			},
		},
		"limits": map[string]any{
			"max_teammates":     2,
			"max_tasks":         10,
			"max_replan_cycles": 1,
		},
	}
	legacyBlueprintJSON, err := json.Marshal(legacyBlueprint)
	require.NoError(t, err)

	leadConfig := map[string]any{
		"profile_key": "team-lead",
		"name":        "Team Lead",
		"description": "Coordinates the team",
		"role_prompt": "Coordinate the team.",
	}
	backendConfig := map[string]any{
		"profile_key": "backend-role",
		"name":        "Backend Role",
		"description": "Implements backend changes",
		"role_prompt": "Implement backend changes.",
	}
	leadConfigJSON, err := json.Marshal(leadConfig)
	require.NoError(t, err)
	backendConfigJSON, err := json.Marshal(backendConfig)
	require.NoError(t, err)
	resolvedProfilesJSON, err := json.Marshal([]map[string]any{
		{"member_key": "lead", "profile_key": "team-lead", "config": leadConfig},
		{"member_key": "backend", "profile_key": "backend-role", "config": backendConfig},
	})
	require.NoError(t, err)

	// The old goal-driven draft stored the Blueprint JSON in the runtime config
	// field and accumulated runtime bindings on its member entries.
	runtimeConfig := map[string]any{
		"schema_version":   1,
		"blueprint_key":    "legacy-blueprint",
		"name":             "Legacy Blueprint",
		"goal_template":    "Deliver the change",
		"lead_profile_ref": map[string]any{"profile_key": "team-lead", "version": 1},
		"workflow_ref":     map[string]any{"workflow_key": "legacy-workflow", "version": 1},
		"lead_session_id":  "sess-lead",
		"members": []map[string]any{
			{
				"member_key":           "backend",
				"display_name":         "Backend Engineer",
				"profile_ref":          map[string]any{"profile_key": "backend-role", "version": 1},
				"capacity":             1,
				"task_assignment_mode": "pinned-or-role-match",
				"enabled":              true,
				"id":                   "backend",
				"name":                 "Backend Engineer",
				"role":                 "backend",
				"state":                "idle",
				"session_id":           "sess-backend",
			},
		},
		"limits": map[string]any{
			"max_teammates":     2,
			"max_tasks":         10,
			"max_replan_cycles": 1,
		},
	}
	runtimeConfigJSON, err := json.Marshal(runtimeConfig)
	require.NoError(t, err)

	runID := "trun_legacy"
	idempotencyHash := "legacy-key-hash"
	snapshot := map[string]any{
		"schema_version":           4,
		"owner_id":                 "owner-migrate",
		"workspace_id":             "ws-migrate",
		"requested_by":             "owner-migrate",
		"goal":                     "Migrated run goal",
		"definition_id":            "tdef_legacy",
		"definition_version":       1,
		"blueprint_config":         legacyBlueprint,
		"resolved_workflow":        map[string]any{"workflow_key": "legacy-workflow", "version": 1},
		"config":                   json.RawMessage(runtimeConfigJSON),
		"resolved_profiles":        json.RawMessage(resolvedProfilesJSON),
		"resolved_member_bindings": []map[string]any{{"binding_id": "tb_legacy", "member_key": "backend", "profile_key": "backend-role", "user_id": "user-1", "display_name": "User One", "capacity": 1}},
		"idempotency_key_hash":     idempotencyHash,
	}
	snapshotJSON, err := json.Marshal(snapshot)
	require.NoError(t, err)

	raw, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	_, err = raw.ExecContext(ctx, `
		DELETE FROM schema_migrations WHERE version IN (47, 48, 49, 50, 51, 52, 53, 54);
		ALTER TABLE team_runs ADD COLUMN compatibility_mode TEXT NOT NULL DEFAULT 'none';
		ALTER TABLE team_runs ADD COLUMN legacy_team_id TEXT;
		ALTER TABLE team_run_gates ADD COLUMN legacy_team_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE team_run_budget_state ADD COLUMN legacy_team_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE team_run_usage ADD COLUMN legacy_team_id TEXT NOT NULL DEFAULT '';
		DROP TRIGGER IF EXISTS team_template_versions_immutable_update;
		DROP TRIGGER IF EXISTS team_template_versions_immutable_delete;
		DROP INDEX IF EXISTS idx_team_templates_owner_workspace_updated;
		DROP INDEX IF EXISTS idx_team_template_versions_scope_version;
		DROP INDEX IF EXISTS idx_team_runs_template_version;
		ALTER TABLE team_templates RENAME TO team_definitions;
		ALTER TABLE team_template_versions RENAME TO team_definition_versions;
		ALTER TABLE team_definition_versions RENAME COLUMN template_id TO definition_id;
		ALTER TABLE team_runs RENAME COLUMN template_id TO definition_id;
		ALTER TABLE team_runs RENAME COLUMN template_version TO definition_version;
		DROP INDEX IF EXISTS idx_team_member_bindings_workspace_member;
		ALTER TABLE team_member_bindings RENAME COLUMN member_key TO profile_key;
		CREATE INDEX IF NOT EXISTS idx_team_member_bindings_workspace_profile
		ON team_member_bindings(workspace_id, profile_key, enabled, display_name);
		DROP INDEX IF EXISTS idx_team_run_workers_run_state;
		DROP INDEX IF EXISTS idx_team_run_workers_session;
		DROP INDEX IF EXISTS idx_team_run_events_run_seq;
		DROP INDEX IF EXISTS idx_team_run_path_claims_run;
		DROP INDEX IF EXISTS idx_team_run_mailbox_receipts_message;
		DROP INDEX IF EXISTS idx_team_run_owner_leases_owner;
		ALTER TABLE team_run_events RENAME TO team_events;
		ALTER TABLE team_events RENAME COLUMN run_id TO team_id;
		ALTER TABLE team_run_path_claims RENAME TO team_path_claims;
		ALTER TABLE team_path_claims RENAME COLUMN run_id TO team_id;
		ALTER TABLE team_run_mailbox_receipts RENAME TO team_mailbox_receipts;
		ALTER TABLE team_mailbox_receipts RENAME COLUMN run_id TO team_id;
		ALTER TABLE team_run_owner_leases RENAME TO orchestrator_owner_leases;
		ALTER TABLE orchestrator_owner_leases RENAME COLUMN run_id TO team_id;
		ALTER TABLE team_run_workers RENAME TO teammates;
		ALTER TABLE teammates RENAME COLUMN run_id TO team_id;
		ALTER TABLE teammates RENAME COLUMN member_key TO profile;
		CREATE TABLE teams (
			id TEXT PRIMARY KEY,
			workspace_id TEXT,
			lead_session_id TEXT,
			status TEXT NOT NULL,
			strategy TEXT,
			max_teammates INTEGER NOT NULL DEFAULT 0,
			max_concurrency INTEGER NOT NULL DEFAULT 0,
			max_writers INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		ALTER TABLE team_definition_versions
			ADD COLUMN resolved_profiles_json TEXT NOT NULL DEFAULT '[]';
		CREATE TABLE team_profiles (
			id TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL,
			workspace_id TEXT NOT NULL,
			profile_key TEXT NOT NULL,
			published_version INTEGER,
			latest_version INTEGER NOT NULL DEFAULT 1,
			name TEXT NOT NULL
		);
	    CREATE TABLE team_profile_versions (
			id TEXT PRIMARY KEY,
			profile_id TEXT NOT NULL REFERENCES team_profiles(id),
			version INTEGER NOT NULL,
			config_json TEXT NOT NULL
		);
	`)
	require.NoError(t, err)
	_, err = raw.ExecContext(ctx, `
		CREATE TRIGGER IF NOT EXISTS team_definition_versions_immutable_update
		BEFORE UPDATE ON team_definition_versions
		BEGIN
			SELECT RAISE(ABORT, 'team definition versions are immutable');
		END;
		CREATE TRIGGER IF NOT EXISTS team_definition_versions_immutable_delete
		BEFORE DELETE ON team_definition_versions
		BEGIN
			SELECT RAISE(ABORT, 'team definition versions are immutable');
		END;
		CREATE INDEX IF NOT EXISTS idx_team_definition_versions_scope_version
		ON team_definition_versions(owner_id, workspace_id, definition_id, version DESC);
		CREATE INDEX IF NOT EXISTS idx_team_definitions_owner_workspace_updated
		ON team_definitions(owner_id, workspace_id, archived_at, updated_at DESC);
		CREATE INDEX IF NOT EXISTS idx_team_runs_definition_version
		ON team_runs(owner_id, definition_id, definition_version);
	`)
	require.NoError(t, err)

	_, err = raw.ExecContext(ctx, `
		INSERT INTO team_profiles (id, owner_id, workspace_id, profile_key, published_version, latest_version, name)
		VALUES
			('prof_lead', 'owner-migrate', 'ws-migrate', 'team-lead', 1, 1, 'Team Lead'),
			('prof_backend', 'owner-migrate', 'ws-migrate', 'backend-role', 1, 1, 'Backend Role')
	`)
	require.NoError(t, err)
	_, err = raw.ExecContext(ctx, `
		INSERT INTO team_profile_versions (id, profile_id, version, config_json) VALUES
			('profv_lead', 'prof_lead', 1, ?)
	`, string(leadConfigJSON))
	require.NoError(t, err)
	_, err = raw.ExecContext(ctx, `
		INSERT INTO team_profile_versions (id, profile_id, version, config_json) VALUES
			('profv_backend', 'prof_backend', 1, ?)
	`, string(backendConfigJSON))
	require.NoError(t, err)

	_, err = raw.ExecContext(ctx, `
		INSERT INTO team_definitions (
			id, owner_id, workspace_id, name, description, status, version,
			published_version, config_json, archived_at, created_at, updated_at
		) VALUES (
			'tdef_legacy', 'owner-migrate', 'ws-migrate', 'Legacy Blueprint', '',
			'published', 1, 1, ?, NULL, '2026-12-19T00:00:00Z', '2026-12-19T00:00:00Z'
		)
	`, string(legacyBlueprintJSON))
	require.NoError(t, err)

	_, err = raw.ExecContext(ctx, `
		INSERT INTO team_definition_versions (
			id, definition_id, owner_id, workspace_id, version, schema_version,
			config_json, resolved_profiles_json, content_hash, created_by, created_at
		) VALUES (
			'tdefv_legacy', 'tdef_legacy', 'owner-migrate', 'ws-migrate', 1, 1,
			?, ?, 'legacy-hash', 'owner-migrate', '2026-12-19T00:00:00Z'
		)
	`, string(legacyBlueprintJSON), string(resolvedProfilesJSON))
	require.NoError(t, err)

	_, err = raw.ExecContext(ctx, `
		INSERT INTO team_member_bindings (
			id, workspace_id, user_id, profile_key, display_name, capacity,
			enabled, version, created_at, updated_at
		) VALUES (
			'tb_legacy', 'ws-migrate', 'user-1', 'backend-role', 'User One',
			1, 1, 1, '2026-12-19T00:00:00Z', '2026-12-19T00:00:00Z'
		)
	`)
	require.NoError(t, err)

	_, err = raw.ExecContext(ctx, `
		INSERT INTO teams (
			id, workspace_id, lead_session_id, status, strategy,
			max_teammates, max_writers, created_at, updated_at
		) VALUES (
			?, 'ws-migrate', 'sess-lead', 'active', 'manual',
			2, 1, '2026-12-19T00:00:00Z', '2026-12-19T00:00:00Z'
		)
	`, "teamrun_"+runID)
	require.NoError(t, err)

	_, err = raw.ExecContext(ctx, `
		INSERT INTO teammates (
			id, team_id, name, profile, session_id, state, last_heartbeat,
			capabilities_json, created_at, updated_at
		) VALUES (
			'mate_backend', ?, 'Backend Engineer', 'backend', 'sess-backend', 'idle', NULL,
			'[]', '2026-12-19T00:00:00Z', '2026-12-19T00:00:00Z'
		)
	`, "teamrun_"+runID)
	require.NoError(t, err)

	_, err = raw.ExecContext(ctx, `
		INSERT INTO team_runs (
			id, owner_id, workspace_id, definition_id, definition_version,
			legacy_team_id, goal, status, phase, compatibility_mode,
			snapshot_schema_version, config_snapshot_json, snapshot_checksum,
			version, event_seq, summary_state, idempotency_key_hash,
			request_digest, request_id, created_at, started_at, terminal_at,
			source_session_id, requested_by, start_operation_id,
			start_operation_request_id, retry_of_run_id, attempt_number,
			last_operation_id
		) VALUES (
			?, 'owner-migrate', 'ws-migrate', 'tdef_legacy', 1,
			'', 'Migrated run goal', 'draft', 'draft', 'none',
			4, ?, 'legacy-checksum',
			1, 0, 'not_applicable', ?,
			'legacy-request-digest', NULL, '2026-12-19T00:00:00Z', NULL, NULL,
			NULL, 'owner-migrate', '', '', '', 1, ''
		)
	`, runID, string(snapshotJSON), idempotencyHash)
	require.NoError(t, err)
	require.NoError(t, raw.Close())

	migrated, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = migrated.Close() })
	require.NoError(t, migrated.ensure())

	// Registry schema is gone.
	require.False(t, sqliteTableExists(t, migrated.db, "team_profiles"))
	require.False(t, sqliteTableExists(t, migrated.db, "team_profile_versions"))
	require.False(t, sqliteTableExists(t, migrated.db, "team_definitions"))
	require.False(t, sqliteTableExists(t, migrated.db, "team_definition_versions"))
	require.True(t, sqliteTableExists(t, migrated.db, "team_templates"))
	require.True(t, sqliteTableExists(t, migrated.db, "team_template_versions"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_template_versions", "resolved_profiles_json"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_template_versions", "template_id"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_template_versions", "definition_id"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_runs", "template_id"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_runs", "template_version"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_runs", "definition_id"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_runs", "definition_version"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_member_bindings", "member_key"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_member_bindings", "profile_key"))
	require.False(t, sqliteTableExists(t, migrated.db, "teammates"))
	require.True(t, sqliteTableExists(t, migrated.db, "team_run_workers"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_run_workers", "member_key"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_run_workers", "profile"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_run_workers", "team_id"))
	require.False(t, sqliteTableExists(t, migrated.db, "teams"))
	require.False(t, sqliteTableExists(t, migrated.db, "team_events"))
	require.False(t, sqliteTableExists(t, migrated.db, "team_path_claims"))
	require.False(t, sqliteTableExists(t, migrated.db, "team_mailbox_receipts"))
	require.False(t, sqliteTableExists(t, migrated.db, "orchestrator_owner_leases"))
	require.True(t, sqliteTableExists(t, migrated.db, "team_run_events"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_run_events", "run_id"))
	require.True(t, sqliteTableExists(t, migrated.db, "team_run_path_claims"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_run_path_claims", "run_id"))
	require.True(t, sqliteTableExists(t, migrated.db, "team_run_mailbox_receipts"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_run_mailbox_receipts", "run_id"))
	require.True(t, sqliteTableExists(t, migrated.db, "team_run_owner_leases"))
	require.True(t, sqliteColumnExists(t, migrated.db, "team_run_owner_leases", "run_id"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_runs", "compatibility_mode"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_runs", "legacy_team_id"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_run_gates", "legacy_team_id"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_run_budget_state", "legacy_team_id"))
	require.False(t, sqliteColumnExists(t, migrated.db, "team_run_usage", "legacy_team_id"))

	// Runtime execution identity is now the Run ID, not a stored projection ID.
	var workerRunID string
	require.NoError(t, migrated.db.QueryRowContext(ctx, `
		SELECT run_id FROM team_run_workers WHERE id = 'mate_backend'
	`).Scan(&workerRunID))
	assert.Equal(t, runID, workerRunID)
	var runtimeUpdatedAt string
	require.NoError(t, migrated.db.QueryRowContext(ctx, `
		SELECT updated_at FROM team_runs WHERE id = ?
	`, runID).Scan(&runtimeUpdatedAt))
	assert.Equal(t, "2026-12-19T00:00:00Z", runtimeUpdatedAt)

	// Template config now embeds RoleSpecs under template_key.
	definition, err := migrated.GetTeamTemplate(ctx, "owner-migrate", "tdef_legacy")
	require.NoError(t, err)
	require.NotNil(t, definition)
	var definitionConfig map[string]any
	require.NoError(t, json.Unmarshal(definition.Config, &definitionConfig))
	assert.Contains(t, definitionConfig, "template_key")
	assert.NotContains(t, definitionConfig, "blueprint_key")
	assert.NotContains(t, definitionConfig, "workflow_ref")
	assert.Equal(t, TeamTemplatePlanningModeGoalDriven, definitionConfig["planning_mode"])
	_, hasLeadRef := definitionConfig["lead_profile_ref"]
	assert.False(t, hasLeadRef)
	lead, ok := definitionConfig["lead"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Team Lead", lead["name"])
	members, _ := definitionConfig["members"].([]any)
	require.Len(t, members, 1)
	member, _ := members[0].(map[string]any)
	_, hasMemberRef := member["profile_ref"]
	assert.False(t, hasMemberRef)
	role, ok := member["role"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Backend Role", role["name"])

	// Published revision embeds the same roles and was re-hashed.
	revision, err := migrated.GetTeamTemplateVersion(ctx, "owner-migrate", "ws-migrate", "tdef_legacy", 1)
	require.NoError(t, err)
	require.NotNil(t, revision)
	assert.Equal(t, digestTeamResource(revision.Config), revision.ContentHash)
	var revisionConfig map[string]any
	require.NoError(t, json.Unmarshal(revision.Config, &revisionConfig))
	assert.Contains(t, revisionConfig, "template_key")
	assert.NotContains(t, revisionConfig, "blueprint_key")
	assert.NotContains(t, revisionConfig, "lead_profile_ref")
	assert.NotContains(t, revisionConfig, "workflow_ref")
	assert.Equal(t, TeamTemplatePlanningModeGoalDriven, revisionConfig["planning_mode"])
	revisionLead, ok := revisionConfig["lead"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Team Lead", revisionLead["name"])

	// Member binding references the Blueprint member key, not the old profile key.
	var bindingMemberKey string
	require.NoError(t, migrated.db.QueryRowContext(ctx, `
		SELECT member_key FROM team_member_bindings WHERE id = 'tb_legacy'
	`).Scan(&bindingMemberKey))
	assert.Equal(t, "backend", bindingMemberKey)

	// Projected teammate carries the member key.
	var teammateMemberKey string
	require.NoError(t, migrated.db.QueryRowContext(ctx, `
		SELECT member_key FROM team_run_workers WHERE id = 'mate_backend'
	`).Scan(&teammateMemberKey))
	assert.Equal(t, "backend", teammateMemberKey)

	// Run snapshot is upgraded to the embedded-role schema and its runtime
	// config is decodable by teamRunStartConfig.
	run, err := migrated.GetTeamRun(ctx, "owner-migrate", runID)
	require.NoError(t, err)
	require.NotNil(t, run)
	assert.Equal(t, TeamRunSnapshotSchemaVersion, run.SnapshotSchema)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	assert.Equal(t, TeamRunSnapshotSchemaVersion, envelope.SchemaVersion)
	assert.NotContains(t, string(run.Snapshot), "resolved_profiles")
	assert.NotContains(t, string(run.Snapshot), "workflow_ref")
	assert.NotContains(t, string(run.Snapshot), "resolved_workflow")
	assert.Empty(t, envelope.PlanSource)
	assert.Empty(t, envelope.TemplateContentHash)
	assert.Equal(t, "tdef_legacy", envelope.TemplateID)
	require.NotNil(t, envelope.TemplateVersion)
	assert.Equal(t, int64(1), *envelope.TemplateVersion)

	config, err := decodeTeamRunStartConfig(envelope.Config)
	require.NoError(t, err)
	assert.Equal(t, "sess-lead", config.LeadSessionID)
	require.Len(t, config.Members, 1)
	assert.Equal(t, "backend", config.Members[0].ID)
	assert.Equal(t, "Backend Engineer", config.Members[0].Name)
	assert.Equal(t, "backend", config.Members[0].Role)
	assert.Equal(t, "sess-backend", config.Members[0].SessionID)

	var runtimeObject map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(envelope.Config, &runtimeObject))
	assert.NotContains(t, runtimeObject, "template_key")
	assert.NotContains(t, runtimeObject, "blueprint_key")
	assert.NotContains(t, runtimeObject, "lead")
	memberEntries, err := firstJSONArray(runtimeObject["members"])
	require.NoError(t, err)
	require.Len(t, memberEntries, 1)
	var roleValue string
	require.NoError(t, json.Unmarshal(memberEntries[0]["role"], &roleValue))
	assert.Equal(t, "backend", roleValue)

	templateConfig, _, err := TeamTemplateConfigFromJSON(envelope.TemplateConfig)
	require.NoError(t, err)
	require.NotNil(t, templateConfig)
	assert.Equal(t, "Team Lead", templateConfig.Lead.Name)
	require.Len(t, templateConfig.Members, 1)
	assert.Equal(t, "Backend Role", templateConfig.Members[0].Role.Name)

	// The rebuilt effective settings remain self-consistent.
	if envelope.EffectiveSettings != nil {
		assert.Equal(t, EffectiveTeamRunSettingsHash(envelope.EffectiveSettings), envelope.EffectiveSettingsHash)
	}
}

func firstJSONArray(raw json.RawMessage) ([]map[string]json.RawMessage, error) {
	var values []map[string]json.RawMessage
	err := json.Unmarshal(raw, &values)
	return values, err
}
