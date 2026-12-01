-- +goose Up
-- Earlier local builds already created this relation at version
-- 20261201140000000. Adopt that compatible schema without touching its rows.
CREATE TABLE IF NOT EXISTS automation_run_children (
    session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    automation_run_id TEXT NOT NULL REFERENCES automation_runs(id) ON DELETE CASCADE,
    created_at TIMESTAMP NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_automation_run_children_run_id
    ON automation_run_children(automation_run_id);

-- +goose Down
-- The table may have predated this migration. Never erase those memberships
-- when rolling back; keeping a freshly-created empty relation is harmless.
SELECT 1;
