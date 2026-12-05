-- Rollbacks of a step on a cluster's nodes: each undoes what the step changed, newest first, then removes the step,
-- as if it never ran. Also each rollback's log, line by line, for people to follow live.

-- +goose Up
CREATE TABLE rollbacks (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    cluster_id uuid NOT NULL
        CONSTRAINT rollbacks_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    -- The step it rolls back
    step text NOT NULL,
    status text NOT NULL DEFAULT 'queued',
    -- Why the rollback failed: which nodes, or what stopped it before any
    error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    CONSTRAINT rollbacks_step_check CHECK (step IN ('setup')),
    CONSTRAINT rollbacks_status_check CHECK (status IN ('queued', 'running', 'done', 'failed'))
);

-- A cluster has at most one rollback waiting or in progress
CREATE UNIQUE INDEX rollbacks_one_active ON rollbacks (cluster_id) WHERE status IN ('queued', 'running');
CREATE INDEX rollbacks_cluster_id_created_at ON rollbacks (cluster_id, created_at DESC);

CREATE TABLE rollback_logs (
    -- Increases with every line, so a reader can ask for the lines after the last one it has
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id uuid NOT NULL
        CONSTRAINT rollback_logs_run_id_fkey REFERENCES rollbacks (id) ON DELETE CASCADE,
    -- The node a line is about; empty for lines about the whole rollback
    node_id uuid
        CONSTRAINT rollback_logs_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    level text NOT NULL,
    message text NOT NULL,
    CONSTRAINT rollback_logs_level_check CHECK (level IN ('info', 'success', 'warning', 'error'))
);

CREATE INDEX rollback_logs_run_id_id ON rollback_logs (run_id, id);
CREATE INDEX rollback_logs_node_id ON rollback_logs (node_id);

-- +goose Down
DROP TABLE rollback_logs;
DROP TABLE rollbacks;
