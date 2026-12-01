package sqlite

import (
	"strings"
	"testing"
)

func TestMigrateRejectsIncompatibleAutomationRunChildren(t *testing.T) {
	db := openMigratedDatabaseCopy(t, automationRunChildrenMigrationVersion-1)
	seedAutomationRunChildParents(t, db)
	mustExec(t, db, `
INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1);
CREATE TABLE automation_run_children (
    session_id TEXT PRIMARY KEY,
    automation_run_id TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL
);
CREATE UNIQUE INDEX idx_automation_run_children_run
    ON automation_run_children(automation_run_id);
INSERT INTO automation_run_children (session_id, automation_run_id, created_at)
VALUES ('legacy-child', 'legacy-run', '2026-12-01T14:00:00Z');
`, legacyChildRelationMigrationVersion)

	err := migrate(db)
	if err == nil {
		t.Fatal("migration accepted a same-named table without child-relation foreign keys")
	}
	if !strings.Contains(err.Error(), "incompatible automation_run_children") {
		t.Fatalf("migration error = %q, want an explicit compatibility failure", err)
	}
	assertAutomationRunChildRelation(t, db, "legacy-child", "legacy-run")
}
