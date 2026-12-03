-- What a run of the pre-checks did, line by line as it happened, for people to follow live.

-- +goose Up
CREATE TABLE precheck_logs (
    -- Increases with every line, so a reader can ask for the lines after the last one it has
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id uuid NOT NULL
        CONSTRAINT precheck_logs_run_id_fkey REFERENCES precheck_runs (id) ON DELETE CASCADE,
    -- The node a line is about; empty for lines about the whole run
    node_id uuid
        CONSTRAINT precheck_logs_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    level text NOT NULL,
    message text NOT NULL,
    CONSTRAINT precheck_logs_level_check CHECK (level IN ('info', 'success', 'warning', 'error'))
);

CREATE INDEX precheck_logs_run_id_id ON precheck_logs (run_id, id);
CREATE INDEX precheck_logs_node_id ON precheck_logs (node_id);

-- +goose Down
DROP TABLE precheck_logs;
