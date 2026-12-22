package team

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// migrateTeamRunExecutionIdentity is migration 49. Product Runs now use their
// own ID as the runtime execution identity, so the stored legacy_team_id
// projection columns are remapped and then dropped instead of becoming a second
// identity or a compatibility branch.
func migrateTeamRunExecutionIdentity(ctx context.Context, tx *sql.Tx) error {
	mapping, err := migrationTeamRunIdentityMapping(ctx, tx)
	if err != nil {
		return err
	}
	if len(mapping) > 0 {
		tables, err := migrationTablesWithColumn(ctx, tx, "team_id")
		if err != nil {
			return err
		}
		oldIDs := make([]string, 0, len(mapping))
		for oldID := range mapping {
			oldIDs = append(oldIDs, oldID)
		}
		sort.Strings(oldIDs)
		for _, oldID := range oldIDs {
			newID := mapping[oldID]
			if oldID == newID {
				continue
			}
			oldExists, err := migrationRowExistsTx(ctx, tx, "teams", "id", oldID)
			if err != nil {
				return err
			}
			newExists, err := migrationRowExistsTx(ctx, tx, "teams", "id", newID)
			if err != nil {
				return err
			}
			if oldExists && newExists {
				return fmt.Errorf("migrate Team Run execution identity: %q conflicts with existing Team Run %q", oldID, newID)
			}
			if oldExists {
				if _, err := tx.ExecContext(ctx, `UPDATE teams SET id = ? WHERE id = ?`, newID, oldID); err != nil {
					return fmt.Errorf("remap Team Run execution identity %q: %w", oldID, err)
				}
			}
			for _, table := range tables {
				query := fmt.Sprintf(`UPDATE %s SET team_id = ? WHERE team_id = ?`, quoteMigrationIdentifier(table))
				if _, err := tx.ExecContext(ctx, query, newID, oldID); err != nil {
					return fmt.Errorf("remap %s.team_id from %q to %q: %w", table, oldID, newID, err)
				}
			}
			if err := migrationRewriteAgentControlPathTx(ctx, tx, oldID, newID); err != nil {
				return err
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `
		DROP INDEX IF EXISTS idx_team_runs_legacy_team;
		DROP INDEX IF EXISTS idx_team_run_gates_legacy_status;
		DROP INDEX IF EXISTS idx_team_run_budget_state_legacy;
		DROP INDEX IF EXISTS idx_team_run_usage_legacy;
	`); err != nil {
		return fmt.Errorf("drop legacy Team Run identity indexes: %w", err)
	}
	for _, spec := range []struct {
		table     string
		column    string
		afterDrop string
	}{
		{"team_runs", "legacy_team_id", ""},
		{"team_run_gates", "legacy_team_id", "CREATE INDEX IF NOT EXISTS idx_team_run_gates_run_status ON team_run_gates(run_id, status);"},
		{"team_run_budget_state", "legacy_team_id", ""},
		{"team_run_usage", "legacy_team_id", ""},
	} {
		exists, err := migrationColumnExistsTx(ctx, tx, spec.table, spec.column)
		if err != nil {
			return err
		}
		if exists {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s DROP COLUMN %s`, quoteMigrationIdentifier(spec.table), quoteMigrationIdentifier(spec.column))); err != nil {
				return fmt.Errorf("drop %s.%s: %w", spec.table, spec.column, err)
			}
		}
		if spec.afterDrop != "" {
			if _, err := tx.ExecContext(ctx, spec.afterDrop); err != nil {
				return fmt.Errorf("create replacement index on %s: %w", spec.table, err)
			}
		}
	}
	return nil
}

// migrationTeamRunIdentityMapping maps the old deterministic projection IDs
// (teamrun_<run_id> or a stored legacy_team_id) to the owning Run ID. When two
// historical Runs shared a projection ID, the earliest Run keeps it, matching
// the previous terminal-state lookup order.
func migrationTeamRunIdentityMapping(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	hasLegacyColumn, err := migrationColumnExistsTx(ctx, tx, "team_runs", "legacy_team_id")
	if err != nil {
		return nil, err
	}
	query := `SELECT id, '' FROM team_runs ORDER BY created_at ASC, id ASC`
	if hasLegacyColumn {
		query = `SELECT id, COALESCE(legacy_team_id, '') FROM team_runs ORDER BY created_at ASC, id ASC`
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("load Team Run execution identity mapping: %w", err)
	}
	defer rows.Close()
	mapping := make(map[string]string)
	for rows.Next() {
		var runID, legacyTeamID string
		if err := rows.Scan(&runID, &legacyTeamID); err != nil {
			return nil, err
		}
		runID = strings.TrimSpace(runID)
		if runID == "" {
			continue
		}
		legacyTeamID = strings.TrimSpace(legacyTeamID)
		if legacyTeamID != "" && legacyTeamID != runID {
			if _, exists := mapping[legacyTeamID]; !exists {
				mapping[legacyTeamID] = runID
			}
		}
		derived := "teamrun_" + runID
		if derived != runID {
			if _, exists := mapping[derived]; !exists {
				mapping[derived] = runID
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return mapping, nil
}

func migrationTablesWithColumn(ctx context.Context, tx *sql.Tx, column string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT name FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%'
		ORDER BY name ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list tables for Team Run identity migration: %w", err)
	}
	tables := make([]string, 0)
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			_ = rows.Close()
			return nil, err
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	result := make([]string, 0, len(tables))
	for _, table := range tables {
		if strings.EqualFold(table, "teams") || strings.EqualFold(table, "team_runs") {
			continue
		}
		exists, err := migrationColumnExistsTx(ctx, tx, table, column)
		if err != nil {
			return nil, err
		}
		if exists {
			result = append(result, table)
		}
	}
	return result, nil
}

func migrationRowExistsTx(ctx context.Context, tx *sql.Tx, table, column, value string) (bool, error) {
	var exists int
	query := fmt.Sprintf(`SELECT 1 FROM %s WHERE %s = ? LIMIT 1`, quoteMigrationIdentifier(table), quoteMigrationIdentifier(column))
	err := tx.QueryRowContext(ctx, query, value).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check %s.%s in Team Run identity migration: %w", table, column, err)
	}
	return true, nil
}

func migrationRewriteAgentControlPathTx(ctx context.Context, tx *sql.Tx, oldTeamID, newTeamID string) error {
	tableExists, err := migrationTableExistsTx(ctx, tx, "agent_control_task_records")
	if err != nil || !tableExists {
		return err
	}
	columnExists, err := migrationColumnExistsTx(ctx, tx, "agent_control_task_records", "agent_path")
	if err != nil || !columnExists {
		return err
	}
	oldPrefix := "/root/teams/" + oldTeamID + "/"
	newPrefix := "/root/teams/" + newTeamID + "/"
	if _, err := tx.ExecContext(ctx, `
		UPDATE agent_control_task_records
		SET agent_path = REPLACE(agent_path, ?, ?)
		WHERE agent_path LIKE ?
	`, oldPrefix, newPrefix, oldPrefix+"%"); err != nil {
		return fmt.Errorf("remap agent control task paths for %q: %w", oldTeamID, err)
	}
	return nil
}

func quoteMigrationIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
