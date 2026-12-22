package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// migrateTeamTemplateNaming is migration 48. It converges the persisted
// TeamDefinition/Blueprint naming to the single TeamTemplate/TemplateConfig
// model: tables, columns, indexes, triggers, config JSON keys, and Run
// snapshots (including their derived content hashes).
func migrateTeamTemplateNaming(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
		DROP TRIGGER IF EXISTS team_definition_versions_immutable_update;
		DROP TRIGGER IF EXISTS team_definition_versions_immutable_delete;
	`); err != nil {
		return fmt.Errorf("lift Team Template version immutability guards: %w", err)
	}

	if err := migrationRenameTableIfExists(ctx, tx, "team_definitions", "team_templates"); err != nil {
		return err
	}
	if err := migrationRenameTableIfExists(ctx, tx, "team_definition_versions", "team_template_versions"); err != nil {
		return err
	}
	if err := migrationRenameColumnIfExists(ctx, tx, "team_template_versions", "definition_id", "template_id"); err != nil {
		return err
	}
	if err := migrationRenameColumnIfExists(ctx, tx, "team_runs", "definition_id", "template_id"); err != nil {
		return err
	}
	if err := migrationRenameColumnIfExists(ctx, tx, "team_runs", "definition_version", "template_version"); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		DROP INDEX IF EXISTS idx_team_definitions_owner_workspace_updated;
		DROP INDEX IF EXISTS idx_team_definition_versions_scope_version;
		DROP INDEX IF EXISTS idx_team_runs_definition_version;
		CREATE INDEX IF NOT EXISTS idx_team_templates_owner_workspace_updated
		ON team_templates(owner_id, workspace_id, archived_at, updated_at DESC);
		CREATE INDEX IF NOT EXISTS idx_team_template_versions_scope_version
		ON team_template_versions(owner_id, workspace_id, template_id, version DESC);
		CREATE INDEX IF NOT EXISTS idx_team_runs_template_version
		ON team_runs(owner_id, template_id, template_version);
		DROP TRIGGER IF EXISTS team_template_versions_immutable_update;
		DROP TRIGGER IF EXISTS team_template_versions_immutable_delete;
		CREATE TRIGGER IF NOT EXISTS team_template_versions_immutable_update
		BEFORE UPDATE ON team_template_versions
		BEGIN
			SELECT RAISE(ABORT, 'team template versions are immutable');
		END;
		CREATE TRIGGER IF NOT EXISTS team_template_versions_immutable_delete
		BEFORE DELETE ON team_template_versions
		BEGIN
			SELECT RAISE(ABORT, 'team template versions are immutable');
		END;
	`); err != nil {
		return fmt.Errorf("rebuild Team Template indexes and guards: %w", err)
	}

	if err := migrationRewriteTemplateConfigKeys(ctx, tx); err != nil {
		return err
	}
	return migrationRewriteRunSnapshotsForTeamTemplates(ctx, tx)
}

func migrationRenameTableIfExists(ctx context.Context, tx *sql.Tx, oldName, newName string) error {
	exists, err := migrationTableExistsTx(ctx, tx, oldName)
	if err != nil || !exists {
		return err
	}
	targetExists, err := migrationTableExistsTx(ctx, tx, newName)
	if err != nil || targetExists {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s RENAME TO %s`, oldName, newName)); err != nil {
		return fmt.Errorf("rename table %s to %s: %w", oldName, newName, err)
	}
	return nil
}

func migrationRewriteTemplateConfigKeys(ctx context.Context, tx *sql.Tx) error {
	type configRow struct {
		id, config string
	}
	loadRows := func(query string) ([]configRow, error) {
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := make([]configRow, 0)
		for rows.Next() {
			var item configRow
			if err := rows.Scan(&item.id, &item.config); err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, rows.Err()
	}

	templates, err := loadRows(`SELECT id, config_json FROM team_templates`)
	if err != nil {
		return fmt.Errorf("load Team Template configs for migration: %w", err)
	}
	for _, item := range templates {
		normalized := migrationNormalizeTemplateKeyJSON(json.RawMessage(item.config))
		if bytes.Equal(bytes.TrimSpace(normalized), bytes.TrimSpace([]byte(item.config))) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE team_templates SET config_json = ? WHERE id = ?`, string(normalized), item.id); err != nil {
			return fmt.Errorf("rewrite Team Template config %s: %w", item.id, err)
		}
	}

	type versionRow struct {
		id, config, contentHash string
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, config_json, content_hash FROM team_template_versions`)
	if err != nil {
		return fmt.Errorf("load Team Template version configs for migration: %w", err)
	}
	versions := make([]versionRow, 0)
	for rows.Next() {
		var item versionRow
		if err := rows.Scan(&item.id, &item.config, &item.contentHash); err != nil {
			_ = rows.Close()
			return err
		}
		versions = append(versions, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range versions {
		normalized := migrationNormalizeTemplateKeyJSON(json.RawMessage(item.config))
		newHash := digestTeamResource(normalized)
		if bytes.Equal(bytes.TrimSpace(normalized), bytes.TrimSpace([]byte(item.config))) && newHash == item.contentHash {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_template_versions SET config_json = ?, content_hash = ? WHERE id = ?
		`, string(normalized), newHash, item.id); err != nil {
			return fmt.Errorf("rewrite Team Template version config %s: %w", item.id, err)
		}
	}
	return nil
}

func migrationRewriteRunSnapshotsForTeamTemplates(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, snapshot_schema_version, config_snapshot_json FROM team_runs`)
	if err != nil {
		return fmt.Errorf("load Team Runs for template migration: %w", err)
	}
	type runSnapshotRow struct {
		id       string
		schema   int
		snapshot string
	}
	items := make([]runSnapshotRow, 0)
	for rows.Next() {
		var item runSnapshotRow
		if err := rows.Scan(&item.id, &item.schema, &item.snapshot); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range items {
		if item.schema >= TeamRunSnapshotSchemaVersion {
			continue
		}
		rewritten, err := migrationRewriteRunSnapshotTeamTemplateNames(json.RawMessage(item.snapshot))
		if err != nil {
			return fmt.Errorf("rewrite Team Run snapshot %s for template migration: %w", item.id, err)
		}
		checksum := digestTeamResource(rewritten)
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET snapshot_schema_version = ?, config_snapshot_json = ?, snapshot_checksum = ?
			WHERE id = ?
		`, TeamRunSnapshotSchemaVersion, string(rewritten), checksum, item.id); err != nil {
			return fmt.Errorf("update Team Run snapshot %s for template migration: %w", item.id, err)
		}
	}
	return nil
}

func migrationRewriteRunSnapshotTeamTemplateNames(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot == nil {
		return nil, fmt.Errorf("decode Run snapshot: %w", err)
	}

	templateConfigRaw := snapshot["blueprint_config"]
	if len(bytes.TrimSpace(templateConfigRaw)) == 0 {
		templateConfigRaw = snapshot["template_config"]
	}
	if len(bytes.TrimSpace(templateConfigRaw)) > 0 && !bytes.Equal(bytes.TrimSpace(templateConfigRaw), []byte("null")) {
		templateConfigRaw = migrationNormalizeTemplateKeyJSON(templateConfigRaw)
		snapshot["template_config"] = templateConfigRaw
	}
	delete(snapshot, "blueprint_config")

	templateID := migrationRawJSONString(snapshot["definition_id"])
	if templateID == "" {
		templateID = migrationRawJSONString(snapshot["blueprint_definition_id"])
	}
	templateVersion := migrationRawJSONInt64(snapshot["definition_version"])
	if templateVersion == 0 {
		templateVersion = migrationRawJSONInt64(snapshot["blueprint_version"])
	}
	templateRevisionID := migrationRawJSONString(snapshot["blueprint_revision_id"])
	hasRevisionMetadata := flagHasKey(snapshot, "blueprint_definition_id") ||
		flagHasKey(snapshot, "blueprint_version") ||
		flagHasKey(snapshot, "blueprint_revision_id") ||
		flagHasKey(snapshot, "blueprint_content_hash")
	templateContentHash := digestTeamResource(templateConfigRaw)
	if !hasRevisionMetadata || len(bytes.TrimSpace(templateConfigRaw)) == 0 ||
		bytes.Equal(bytes.TrimSpace(templateConfigRaw), []byte("null")) {
		templateContentHash = ""
	}
	for _, key := range []string{
		"definition_id", "definition_version", "blueprint_definition_id", "blueprint_version",
		"blueprint_revision_id", "blueprint_content_hash",
	} {
		delete(snapshot, key)
	}
	if templateID != "" {
		snapshot["template_id"] = json.RawMessage(strconv.Quote(templateID))
	}
	if templateVersion > 0 {
		snapshot["template_version"] = json.RawMessage(strconv.FormatInt(templateVersion, 10))
	}
	if templateRevisionID != "" {
		snapshot["template_revision_id"] = json.RawMessage(strconv.Quote(templateRevisionID))
	}
	if templateContentHash != "" {
		snapshot["template_content_hash"] = json.RawMessage(strconv.Quote(templateContentHash))
	}

	planSource := strings.ToLower(migrationRawJSONString(snapshot["plan_source"]))
	if planRaw, ok := snapshot["plan_config"]; ok && len(bytes.TrimSpace(planRaw)) > 0 && !bytes.Equal(bytes.TrimSpace(planRaw), []byte("null")) {
		planRaw = migrationNormalizeTemplateKeyJSON(planRaw)
		canonicalPlan, _, findings := ValidateTeamPlanJSON(planRaw)
		if len(findings) > 0 {
			return nil, fmt.Errorf("%w: migrated plan_config is invalid: %s", ErrTeamRunSnapshotCorrupt, findings[0].Message)
		}
		snapshot["plan_config"] = canonicalPlan
		switch planSource {
		case TeamRunPlanSourceManual:
			snapshot["plan_content_hash"] = json.RawMessage(strconv.Quote(digestTeamResource(canonicalPlan)))
		case TeamRunPlanSourceCompiled:
			templateConfig, _, err := TeamTemplateConfigFromJSON(templateConfigRaw)
			if err != nil || templateConfig == nil || templateConfig.Workflow == nil {
				return nil, fmt.Errorf("%w: migrated compiled plan has no Workflow snapshot", ErrTeamRunSnapshotCorrupt)
			}
			if templateRevisionID == "" || templateContentHash == "" {
				return nil, fmt.Errorf("%w: migrated compiled plan has no Template revision metadata", ErrTeamRunSnapshotCorrupt)
			}
			planHash, err := teamCompiledPlanContentHash(templateRevisionID, templateContentHash, templateConfig.Workflow, canonicalPlan)
			if err != nil {
				return nil, err
			}
			snapshot["plan_content_hash"] = json.RawMessage(strconv.Quote(planHash))
		}
	}
	snapshot["schema_version"] = json.RawMessage(strconv.Itoa(TeamRunSnapshotSchemaVersion))
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}
