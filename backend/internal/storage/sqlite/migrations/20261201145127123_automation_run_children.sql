-- +goose Up
CREATE TABLE automation_run_children (
    session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    automation_run_id TEXT NOT NULL REFERENCES automation_runs(id) ON DELETE CASCADE,
    created_at TIMESTAMP NOT NULL
);

CREATE INDEX idx_automation_run_children_run_id
    ON automation_run_children(automation_run_id);

-- +goose Down
DROP TABLE automation_run_children;
