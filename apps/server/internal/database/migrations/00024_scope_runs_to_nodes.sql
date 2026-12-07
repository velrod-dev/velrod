-- Checks, setups and rollbacks of one node, rather than every node of its cluster, as when a worker joins a cluster
-- that's set up already. A run without a node is the whole cluster's, as before.

-- +goose Up
-- What a run of one node names must be a node of its own cluster
ALTER TABLE nodes ADD CONSTRAINT nodes_id_cluster_id_key UNIQUE (id, cluster_id);

ALTER TABLE precheck_runs ADD COLUMN node_id uuid,
    ADD CONSTRAINT precheck_runs_node_id_fkey FOREIGN KEY (node_id, cluster_id) REFERENCES nodes (id, cluster_id) ON DELETE CASCADE;
ALTER TABLE setup_runs ADD COLUMN node_id uuid,
    ADD CONSTRAINT setup_runs_node_id_fkey FOREIGN KEY (node_id, cluster_id) REFERENCES nodes (id, cluster_id) ON DELETE CASCADE;
ALTER TABLE rollbacks ADD COLUMN node_id uuid,
    ADD CONSTRAINT rollbacks_node_id_fkey FOREIGN KEY (node_id, cluster_id) REFERENCES nodes (id, cluster_id) ON DELETE CASCADE;

-- At most one run of each kind waits or runs for the whole cluster, and one for each node; the same names keep the
-- cluster's, which the code tells conflicts by
DROP INDEX precheck_runs_one_active;
CREATE UNIQUE INDEX precheck_runs_one_active ON precheck_runs (cluster_id) WHERE node_id IS NULL AND status IN ('queued', 'running');
CREATE UNIQUE INDEX precheck_runs_one_active_per_node ON precheck_runs (node_id) WHERE node_id IS NOT NULL AND status IN ('queued', 'running');
DROP INDEX setup_runs_one_active;
CREATE UNIQUE INDEX setup_runs_one_active ON setup_runs (cluster_id) WHERE node_id IS NULL AND status IN ('queued', 'running');
CREATE UNIQUE INDEX setup_runs_one_active_per_node ON setup_runs (node_id) WHERE node_id IS NOT NULL AND status IN ('queued', 'running');
DROP INDEX rollbacks_one_active;
CREATE UNIQUE INDEX rollbacks_one_active ON rollbacks (cluster_id) WHERE node_id IS NULL AND status IN ('queued', 'running');
CREATE UNIQUE INDEX rollbacks_one_active_per_node ON rollbacks (node_id) WHERE node_id IS NOT NULL AND status IN ('queued', 'running');

-- A node's latest run of each kind, as its page and status read them
CREATE INDEX precheck_runs_node_id_created_at ON precheck_runs (node_id, created_at DESC) WHERE node_id IS NOT NULL;
CREATE INDEX setup_runs_node_id_created_at ON setup_runs (node_id, created_at DESC) WHERE node_id IS NOT NULL;
CREATE INDEX rollbacks_node_id_created_at ON rollbacks (node_id, created_at DESC) WHERE node_id IS NOT NULL;

-- +goose Down
-- Runs of one node have no place without the column
DELETE FROM rollbacks WHERE node_id IS NOT NULL;
DELETE FROM setup_runs WHERE node_id IS NOT NULL;
DELETE FROM precheck_runs WHERE node_id IS NOT NULL;

DROP INDEX rollbacks_node_id_created_at;
DROP INDEX setup_runs_node_id_created_at;
DROP INDEX precheck_runs_node_id_created_at;

DROP INDEX rollbacks_one_active_per_node;
DROP INDEX rollbacks_one_active;
CREATE UNIQUE INDEX rollbacks_one_active ON rollbacks (cluster_id) WHERE status IN ('queued', 'running');
DROP INDEX setup_runs_one_active_per_node;
DROP INDEX setup_runs_one_active;
CREATE UNIQUE INDEX setup_runs_one_active ON setup_runs (cluster_id) WHERE status IN ('queued', 'running');
DROP INDEX precheck_runs_one_active_per_node;
DROP INDEX precheck_runs_one_active;
CREATE UNIQUE INDEX precheck_runs_one_active ON precheck_runs (cluster_id) WHERE status IN ('queued', 'running');

ALTER TABLE rollbacks DROP COLUMN node_id;
ALTER TABLE setup_runs DROP COLUMN node_id;
ALTER TABLE precheck_runs DROP COLUMN node_id;
ALTER TABLE nodes DROP CONSTRAINT nodes_id_cluster_id_key;
