-- Pre-checks Velrod runs on a cluster's nodes over SSH before setup, and what each one found. Also the
-- SSH host key each node presented at Velrod's first login, which later logins must match.

-- +goose Up
ALTER TABLE nodes
    -- An authorized_keys-style line, like "ssh-ed25519 AAAA..."; empty until Velrod first logs in
    ADD COLUMN ssh_host_key text;

CREATE TABLE precheck_runs (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    cluster_id uuid NOT NULL
        CONSTRAINT precheck_runs_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    status text NOT NULL DEFAULT 'queued',
    -- Why a failed run couldn't check the nodes; problems found on the nodes are results instead
    error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    CONSTRAINT precheck_runs_status_check CHECK (status IN ('queued', 'running', 'done', 'failed'))
);

-- A cluster has at most one run waiting or in progress
CREATE UNIQUE INDEX precheck_runs_one_active ON precheck_runs (cluster_id) WHERE status IN ('queued', 'running');
CREATE INDEX precheck_runs_cluster_id_created_at ON precheck_runs (cluster_id, created_at DESC);

CREATE TABLE precheck_results (
    run_id uuid NOT NULL
        CONSTRAINT precheck_results_run_id_fkey REFERENCES precheck_runs (id) ON DELETE CASCADE,
    node_id uuid NOT NULL
        CONSTRAINT precheck_results_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    -- The order the checks ran in, which is the order to read them in
    position integer NOT NULL,
    -- Identifies the check, like "memory"
    check_id text NOT NULL,
    title text NOT NULL,
    status text NOT NULL,
    message text NOT NULL,
    PRIMARY KEY (run_id, node_id, position),
    CONSTRAINT precheck_results_status_check CHECK (status IN ('passed', 'warning', 'failed'))
);

CREATE INDEX precheck_results_node_id ON precheck_results (node_id);

-- +goose Down
DROP TABLE precheck_results;
DROP TABLE precheck_runs;
ALTER TABLE nodes DROP COLUMN ssh_host_key;
