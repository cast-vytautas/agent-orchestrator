package sqlite

import (
	"database/sql"
	"strings"
	"testing"
)

func TestAutomationRunChildrenFreshSchemaForeignKeysAndRollback(t *testing.T) {
	db := openMigratedTestDB(t)
	seedAutomationRunChildParents(t, db)
	mustExec(t, db, `
INSERT INTO automation_run_children (session_id, automation_run_id, created_at)
VALUES ('legacy-child', 'legacy-run', '2026-12-01T14:00:00Z');
INSERT INTO sessions (
    id, project_id, num, kind, harness, activity_last_at, created_at, updated_at
) VALUES (
    'second-child', 'legacy-project', 2, 'worker', 'codex', CURRENT_TIMESTAMP,
    CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
);
INSERT INTO automation_runs (
    id, automation_id, scheduled_for, status, created_at, updated_at
) VALUES (
    'new-run', 'legacy-automation', '2026-12-02T14:00:00Z', 'completed',
    CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
);
`)
	assertAutomationRunChildrenSchema(t, db, []string{"idx_automation_run_children_run_id"})
	assertAutomationRunChildRelation(t, db, "legacy-child", "legacy-run")

	var primaryIndex string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master
WHERE type = 'index' AND name = 'idx_sessions_automation_run'`).Scan(&primaryIndex); err != nil {
		t.Fatalf("read primary run index: %v", err)
	}
	if normalized := strings.ToLower(strings.Join(strings.Fields(primaryIndex), " ")); !strings.Contains(normalized, "create unique index") ||
		!strings.Contains(normalized, "(automation_run_id)") ||
		!strings.Contains(normalized, "where automation_run_id is not null") {
		t.Fatalf("primary run index lost its uniqueness or partial predicate: %s", primaryIndex)
	}

	// Precisely one parent is absent in each insert, so neither failure can be
	// mistaken for the child table's session PRIMARY KEY rejecting a duplicate.
	if _, err := db.Exec(`
INSERT INTO automation_run_children (session_id, automation_run_id, created_at)
VALUES ('missing-session', 'legacy-run', CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("child relation accepted a missing session")
	}
	if _, err := db.Exec(`
INSERT INTO automation_run_children (session_id, automation_run_id, created_at)
VALUES ('second-child', 'missing-run', CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("child relation accepted a missing run")
	}

	mustExec(t, db, `
INSERT INTO automation_run_children (session_id, automation_run_id, created_at)
VALUES ('second-child', 'new-run', CURRENT_TIMESTAMP);
DELETE FROM automation_runs WHERE id = 'new-run';
`)
	assertAutomationRunChildAbsent(t, db, "second-child")
	// Session-created CDC rows also reference the session and are removed
	// separately by normal store deletion; clear them for this schema check.
	mustExec(t, db, `
DELETE FROM change_log WHERE session_id = 'legacy-child';
DELETE FROM sessions WHERE id = 'legacy-child';
`)
	assertAutomationRunChildAbsent(t, db, "legacy-child")

	// Restore one membership so both rollback and re-adoption prove the
	// non-destructive policy for a table created by this migration as well as
	// one that existed before it.
	mustExec(t, db, `
INSERT INTO sessions (
    id, project_id, num, kind, harness, activity_last_at, workspace_path, created_at, updated_at
) VALUES (
    'legacy-child', 'legacy-project', 1, 'worker', 'codex', CURRENT_TIMESTAMP,
    '/tmp/legacy-child-worktree', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
);
INSERT INTO automation_run_children (session_id, automation_run_id, created_at)
VALUES ('legacy-child', 'legacy-run', '2026-12-01T14:00:00Z');
`)
	if err := migrate(db); err != nil {
		t.Fatalf("repeat migration on fresh schema: %v", err)
	}
	downTo(t, db, automationRunChildrenMigrationVersion-1)
	assertAutomationRunChildRelation(t, db, "legacy-child", "legacy-run")
	if err := migrate(db); err != nil {
		t.Fatalf("re-adopt preserved child relation: %v", err)
	}
	assertAutomationRunChildRelation(t, db, "legacy-child", "legacy-run")
}

func assertAutomationRunChildAbsent(t *testing.T, db *sql.DB, sessionID string) {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM automation_run_children
WHERE session_id = ?`, sessionID).Scan(&count); err != nil {
		t.Fatalf("count child relations after parent deletion: %v", err)
	}
	if count != 0 {
		t.Fatalf("child relation for %s survived parent deletion", sessionID)
	}
}
