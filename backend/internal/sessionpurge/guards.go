package sessionpurge

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"
)

func hasColumn(ctx context.Context, q rowQueryer, table, column string) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)`, table, column).Scan(&found)
	return found, err
}

// A mailbox-only store has no registry. Never gate one table on the other.
func protectAgentActivity(ctx context.Context, db *sql.DB, cutoff time.Time, add func(string, string)) error {
	for _, source := range []struct{ table, clock, owners string }{
		{"agent_control_agents", "updated_at", "parent_session_id, root_session_id"},
		{"agent_control_agent_wake_events", "created_at", "parent_session_id, root_session_id"},
		{"agent_control_global_mailbox_records", "created_at", "NULL, NULL"},
	} {
		ok, err := tableExists(ctx, db, source.table)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		other := source.clock
		if source.table == "agent_control_global_mailbox_records" {
			if updated, err := hasColumn(ctx, db, source.table, "updated_at"); err != nil {
				return err
			} else if updated {
				other = "updated_at"
			}
		}
		query := fmt.Sprintf("SELECT session_id, %s, %s, %s FROM %s", source.owners, source.clock, other, source.table)
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, parent, root, created, updated sql.NullString
			if err := rows.Scan(&id, &parent, &root, &created, &updated); err != nil {
				rows.Close()
				return err
			}
			for _, raw := range []string{created.String, updated.String} {
				t, valid := parseRuntimeTime(raw)
				if valid && t.Before(cutoff) {
					continue
				}
				reason := "agent_recent"
				if !valid {
					reason = "agent_unknown_time"
				}
				add(id.String, reason)
				add(parent.String, reason)
				add(root.String, reason)
				break
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func protectHistoryOwners(ctx context.Context, paths Paths, add func(string, string)) error {
	for _, path := range append([]string{paths.History}, paths.ProfileHistories...) {
		if path == "" {
			continue
		}
		db, err := openRuntimeDB(path, true)
		if os.IsNotExist(err) && path == paths.History {
			continue
		}
		if err != nil {
			return err
		}
		err = protectHistoryDB(ctx, db, path != paths.History, add)
		db.Close()
		if err != nil {
			return fmt.Errorf("verify session owners %s: %w", path, err)
		}
	}
	return nil
}

func protectHistoryDB(ctx context.Context, db rowQueryer, profile bool, add func(string, string)) error {
	mark := func(query, reason string) error {
		ids, err := queryStringIDs(ctx, db, query)
		for _, id := range ids {
			add(id, reason)
		}
		return err
	}
	if profile {
		if err := mark(`SELECT id FROM sessions`, "profile_owner"); err != nil {
			return err
		}
	} else if ok, err := hasColumn(ctx, db, "sessions", "purge_state"); err != nil {
		return err
	} else if ok {
		if err := mark(`SELECT id FROM sessions WHERE purge_state IS NOT 'active'`, "purge_in_progress"); err != nil {
			return err
		}
	}
	if ok, err := tableExists(ctx, db, "session_purge_journal"); err != nil || !ok {
		return err
	}
	return mark(`SELECT session_id FROM session_purge_journal WHERE COALESCE(state,'') NOT IN ('complete','purged')`, "purge_in_progress")
}
