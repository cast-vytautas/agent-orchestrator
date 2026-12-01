package sqlite

import (
	"database/sql"
	"fmt"
	"strings"
)

// prepareAutomationRunChildrenMigration ensures CREATE TABLE IF NOT EXISTS
// adopts only the earlier child-relation schema, not an unrelated table with
// the same name. The earlier local index had a different name, so validate its
// column and uniqueness instead of requiring an exact index name.
func prepareAutomationRunChildrenMigration(db *sql.DB) error {
	var present int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master
WHERE type = 'table' AND name = 'automation_run_children'`).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		return nil
	}
	var applied int
	if err := db.QueryRow(`SELECT COUNT(*) FROM goose_db_version
WHERE version_id = 20261201145127123 AND is_applied = 1`).Scan(&applied); err != nil {
		return err
	}
	if applied != 0 {
		return nil
	}

	var columns, foreignKeys string
	if err := db.QueryRow(`
SELECT
    COALESCE((SELECT group_concat(spec, ',') FROM (
        SELECT name || ':' || type || ':' || "notnull" || ':' || pk AS spec
        FROM pragma_table_info('automation_run_children')
        ORDER BY cid
    )), ''),
    COALESCE((SELECT group_concat(spec, ',') FROM (
        SELECT "table" || ':' || "from" || ':' || COALESCE("to", '') || ':' ||
               on_update || ':' || on_delete AS spec
        FROM pragma_foreign_key_list('automation_run_children')
        ORDER BY id, seq
    )), '');`).Scan(&columns, &foreignKeys); err != nil {
		return err
	}
	const wantColumns = "session_id:TEXT:0:1,automation_run_id:TEXT:1:0,created_at:TIMESTAMP:1:0"
	if !strings.EqualFold(columns, wantColumns) {
		return fmt.Errorf("incompatible automation_run_children columns %q; want %q", columns, wantColumns)
	}
	const wantForeignKeys = "automation_runs:automation_run_id:id:NO ACTION:CASCADE,sessions:session_id:id:NO ACTION:CASCADE"
	if foreignKeys != wantForeignKeys {
		return fmt.Errorf("incompatible automation_run_children foreign keys %q; want %q", foreignKeys, wantForeignKeys)
	}

	var namedIndexes, compatibleIndexes int
	if err := db.QueryRow(`
SELECT COUNT(*), COALESCE(SUM(CASE WHEN il."unique" = 0 AND
    (SELECT group_concat(ii.name, ',') FROM pragma_index_info(il.name) ii) = 'automation_run_id'
    THEN 1 ELSE 0 END), 0)
FROM pragma_index_list('automation_run_children') il
WHERE il.name IN ('idx_automation_run_children_run', 'idx_automation_run_children_run_id');`).Scan(
		&namedIndexes, &compatibleIndexes,
	); err != nil {
		return err
	}
	if namedIndexes != compatibleIndexes {
		return fmt.Errorf(
			"incompatible automation_run_children run index: want one non-unique automation_run_id column",
		)
	}
	return nil
}
