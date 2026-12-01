package sqlite

import (
	"database/sql"
	"reflect"
	"testing"

	"github.com/pressly/goose/v3"
)

const (
	automationRunChildrenMigrationVersion int64 = 20261201145127123
	legacyChildRelationMigrationVersion   int64 = 20261201140000000
)

// TestMigrateRecognizesExistingAutomationRunChildren exercises the same Open
// path as daemon startup against the earlier local child-relation schema. Its
// legacy migration receipt is intentionally unknown to this branch, just as a
// foreign interleaved migration is, and its existing membership must survive.
func TestMigrateRecognizesExistingAutomationRunChildren(t *testing.T) {
	dataDir := t.TempDir()
	db := openMigratedDatabaseCopyAt(t, dataDir, automationRunChildrenMigrationVersion-1, pragmas)
	seedAutomationRunChildParents(t, db)
	mustExec(t, db, `
INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1);
CREATE TABLE automation_run_children (
    session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    automation_run_id TEXT NOT NULL REFERENCES automation_runs(id) ON DELETE CASCADE,
    created_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_automation_run_children_run
    ON automation_run_children(automation_run_id);
INSERT INTO automation_run_children (session_id, automation_run_id, created_at)
VALUES ('legacy-child', 'legacy-run', '2026-12-01T14:00:00Z');
`, legacyChildRelationMigrationVersion)
	var primaryIndexBefore string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master
WHERE type = 'index' AND name = 'idx_sessions_automation_run'`).Scan(&primaryIndexBefore); err != nil {
		t.Fatalf("read primary run index before migration: %v", err)
	}
	assertAutomationRunChildRelation(t, db, "legacy-child", "legacy-run")
	if err := db.Close(); err != nil {
		t.Fatalf("close old-schema database: %v", err)
	}

	store, err := Open(dataDir)
	if err != nil {
		t.Fatalf("open old child-relation schema: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close upgraded store: %v", err)
	}

	db, err = sql.Open("sqlite", databaseURI(dataDir)+pragmas)
	if err != nil {
		t.Fatalf("reopen upgraded database: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	assertAutomationRunChildrenSchema(t, db, []string{
		"idx_automation_run_children_run",
		"idx_automation_run_children_run_id",
	})
	assertAutomationRunChildRelation(t, db, "legacy-child", "legacy-run")
	var primaryIndexAfter string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master
WHERE type = 'index' AND name = 'idx_sessions_automation_run'`).Scan(&primaryIndexAfter); err != nil {
		t.Fatalf("read primary run index after migration: %v", err)
	}
	if primaryIndexAfter != primaryIndexBefore {
		t.Fatalf("primary run index changed:\nbefore: %s\nafter: %s", primaryIndexBefore, primaryIndexAfter)
	}

	var currentVersion int64
	if err := db.QueryRow(`SELECT MAX(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&currentVersion); err != nil {
		t.Fatalf("read migration ledger: %v", err)
	}
	if currentVersion != automationRunChildrenMigrationVersion {
		t.Fatalf("ledger current version = %d, want %d", currentVersion, automationRunChildrenMigrationVersion)
	}

	// This migration cannot tell whether it created the table or adopted an
	// existing one, so rollback deliberately preserves the relation in either
	// case. In particular, it must not erase the earlier local membership.
	// Roll back only this migration: the intentionally foreign legacy receipt
	// cannot itself be rolled back by this binary's migration collection.
	gooseMu.Lock()
	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	err = goose.SetDialect("sqlite3")
	if err == nil {
		err = goose.Down(db, "migrations")
	}
	gooseMu.Unlock()
	if err != nil {
		t.Fatalf("roll back child-relation migration: %v", err)
	}
	assertAutomationRunChildRelation(t, db, "legacy-child", "legacy-run")
}

func seedAutomationRunChildParents(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, `
INSERT INTO projects (id, path, display_name, registered_at)
VALUES ('legacy-project', '/tmp/legacy-project', 'Legacy project', CURRENT_TIMESTAMP);
INSERT INTO sessions (
    id, project_id, num, kind, harness, activity_last_at, workspace_path, created_at, updated_at
) VALUES (
    'legacy-child', 'legacy-project', 1, 'worker', 'codex', CURRENT_TIMESTAMP,
    '/tmp/legacy-child-worktree', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
);
INSERT INTO automations (
    id, project_id, display_name, prompt, kind, rrule_text, timezone,
    enabled, next_run_at, created_at, updated_at
) VALUES (
    'legacy-automation', 'legacy-project', 'Legacy schedule', 'Keep enabled', 'orchestrator',
    'FREQ=DAILY', 'UTC', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
);
INSERT INTO automation_runs (
    id, automation_id, scheduled_for, status, created_at, updated_at
) VALUES (
    'legacy-run', 'legacy-automation', CURRENT_TIMESTAMP, 'completed', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
);
`)
}

func assertAutomationRunChildRelation(t *testing.T, db *sql.DB, wantSession, wantRun string) {
	t.Helper()
	var sessionID, runID, projectID, workspacePath, automationID, createdAt string
	var enabled bool
	err := db.QueryRow(`
SELECT c.session_id, c.automation_run_id, s.project_id, s.workspace_path,
       r.automation_id, a.enabled, CAST(c.created_at AS TEXT)
FROM automation_run_children c
JOIN sessions s ON s.id = c.session_id
JOIN automation_runs r ON r.id = c.automation_run_id
JOIN automations a ON a.id = r.automation_id
WHERE c.session_id = ?`, wantSession).Scan(
		&sessionID, &runID, &projectID, &workspacePath, &automationID, &enabled, &createdAt,
	)
	if err != nil {
		t.Fatalf("read preserved child relation: %v", err)
	}
	if runID != wantRun || projectID != "legacy-project" ||
		workspacePath != "/tmp/legacy-child-worktree" ||
		automationID != "legacy-automation" || !enabled || createdAt != "2026-12-01T14:00:00Z" {
		t.Fatalf("preserved relation = session:%q run:%q project:%q workspace:%q automation:%q enabled:%v created:%q",
			sessionID, runID, projectID, workspacePath, automationID, enabled, createdAt)
	}
}

func assertAutomationRunChildrenSchema(t *testing.T, db *sql.DB, wantIndexes []string) {
	t.Helper()
	wantColumns := []string{"session_id", "automation_run_id", "created_at"}
	if got := tableColumns(t, db, "automation_run_children"); !reflect.DeepEqual(got, wantColumns) {
		t.Fatalf("child relation columns = %v, want %v", got, wantColumns)
	}
	type foreignKey struct {
		table, from, to, onDelete string
	}
	rows, err := db.Query(`PRAGMA foreign_key_list('automation_run_children')`)
	if err != nil {
		t.Fatalf("read child relation foreign keys: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var gotKeys []foreignKey
	for rows.Next() {
		var id, sequence int
		var key foreignKey
		var onUpdate, match string
		if err := rows.Scan(&id, &sequence, &key.table, &key.from, &key.to, &onUpdate, &key.onDelete, &match); err != nil {
			t.Fatalf("scan child relation foreign key: %v", err)
		}
		gotKeys = append(gotKeys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate child relation foreign keys: %v", err)
	}
	wantKeys := []foreignKey{
		{table: "automation_runs", from: "automation_run_id", to: "id", onDelete: "CASCADE"},
		{table: "sessions", from: "session_id", to: "id", onDelete: "CASCADE"},
	}
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("child relation foreign keys = %#v, want %#v", gotKeys, wantKeys)
	}
	for _, name := range wantIndexes {
		var unique int
		if err := db.QueryRow(`SELECT "unique" FROM pragma_index_list('automation_run_children')
WHERE name = ?`, name).Scan(&unique); err != nil {
			t.Fatalf("read child relation index %s: %v", name, err)
		}
		var columns string
		if err := db.QueryRow(`SELECT group_concat(name, ',') FROM pragma_index_info(?)`, name).Scan(&columns); err != nil {
			t.Fatalf("read child relation index %s columns: %v", name, err)
		}
		if unique != 0 || columns != "automation_run_id" {
			t.Fatalf("child relation index %s = unique:%d columns:%q", name, unique, columns)
		}
	}
}
