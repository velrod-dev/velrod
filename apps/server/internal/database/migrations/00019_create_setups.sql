-- Runs of setup on a cluster's nodes, the stage each node is at, and what each stage changed on it, so a failed
-- setup can be reported, undone or picked up again. Also each run's log, line by line, for people to follow live.

-- +goose Up
CREATE TABLE setup_runs (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    cluster_id uuid NOT NULL
        CONSTRAINT setup_runs_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    status text NOT NULL DEFAULT 'queued',
    -- Why the run failed: which nodes, or what stopped it before any
    error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    CONSTRAINT setup_runs_status_check CHECK (status IN ('queued', 'running', 'done', 'failed'))
);

-- A cluster has at most one setup waiting or in progress
CREATE UNIQUE INDEX setup_runs_one_active ON setup_runs (cluster_id) WHERE status IN ('queued', 'running');
CREATE INDEX setup_runs_cluster_id_created_at ON setup_runs (cluster_id, created_at DESC);

CREATE TABLE setup_stages (
    run_id uuid NOT NULL
        CONSTRAINT setup_stages_run_id_fkey REFERENCES setup_runs (id) ON DELETE CASCADE,
    node_id uuid NOT NULL
        CONSTRAINT setup_stages_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    -- Identifies the stage, like "system"; position is the order a node goes through them in
    stage text NOT NULL,
    position integer NOT NULL,
    status text NOT NULL DEFAULT 'pending',
    -- Why the stage failed on the node
    error text,
    started_at timestamptz,
    finished_at timestamptz,
    -- What the stage changed on the node, with what was there before, in the order it changed them
    changes jsonb NOT NULL DEFAULT '[]',
    PRIMARY KEY (run_id, node_id, stage),
    CONSTRAINT setup_stages_status_check CHECK (status IN ('pending', 'running', 'done', 'failed'))
);

CREATE INDEX setup_stages_node_id ON setup_stages (node_id);

CREATE TABLE setup_logs (
    -- Increases with every line, so a reader can ask for the lines after the last one it has
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id uuid NOT NULL
        CONSTRAINT setup_logs_run_id_fkey REFERENCES setup_runs (id) ON DELETE CASCADE,
    -- The node a line is about; empty for lines about the whole run
    node_id uuid
        CONSTRAINT setup_logs_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    level text NOT NULL,
    message text NOT NULL,
    CONSTRAINT setup_logs_level_check CHECK (level IN ('info', 'success', 'warning', 'error'))
);

CREATE INDEX setup_logs_run_id_id ON setup_logs (run_id, id);
CREATE INDEX setup_logs_node_id ON setup_logs (node_id);

-- +goose Down
DROP TABLE setup_logs;
DROP TABLE setup_stages;
DROP TABLE setup_runs;
