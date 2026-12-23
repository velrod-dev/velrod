-- How public traffic reaches a cluster's services: Envoy Gateway and cert-manager, and the nodes whose own addresses it
-- comes in at. Putting it there, or changing it, is a setup run of its own kind, and taking it out a rollback.

-- +goose Up
ALTER TABLE setup_runs DROP CONSTRAINT setup_runs_kind_check;
ALTER TABLE setup_runs
    ADD CONSTRAINT setup_runs_kind_check CHECK (kind IN ('setup', 'upgrade', 'gateway')),
    ADD CONSTRAINT setup_runs_gateway_check CHECK (kind <> 'gateway' OR node_id IS NULL);
ALTER TABLE rollbacks DROP CONSTRAINT rollbacks_step_check;
ALTER TABLE rollbacks ADD CONSTRAINT rollbacks_step_check CHECK (step IN ('setup', 'checks', 'upgrade', 'gateway'));

CREATE TABLE gateways (
    cluster_id uuid CONSTRAINT gateways_pkey PRIMARY KEY
        CONSTRAINT gateways_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    -- Whether someone last asked for it, or for it to go. The row stays once it's gone, since rolling back an upgrade
    -- from before that brings it back to the cluster
    wanted boolean NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT now(),
    -- What the last run that got through put there, which tells it from what this Velrod would; NULL before one has
    revision text,
    -- What taking it out deleted, as setup records changes, to delete it again if it comes back
    removed jsonb NOT NULL DEFAULT '[]',
    -- Whether the cluster was restored to before it last changed, until Velrod puts that back
    lost boolean NOT NULL DEFAULT false
);

-- The nodes public traffic comes in through
CREATE TABLE gateway_nodes (
    node_id uuid CONSTRAINT gateway_nodes_pkey PRIMARY KEY,
    cluster_id uuid NOT NULL CONSTRAINT gateway_nodes_cluster_id_fkey REFERENCES gateways (cluster_id) ON DELETE CASCADE,
    -- The node's own, as its network links have them, empty until a run reads them
    addresses inet[] NOT NULL DEFAULT '{}',
    CONSTRAINT gateway_nodes_node_id_fkey FOREIGN KEY (node_id, cluster_id) REFERENCES nodes (id, cluster_id) ON DELETE CASCADE
);
CREATE INDEX gateway_nodes_cluster_id ON gateway_nodes (cluster_id);

-- +goose Down
DROP TABLE gateway_nodes;
DROP TABLE gateways;
DELETE FROM rollbacks WHERE step = 'gateway';
ALTER TABLE rollbacks DROP CONSTRAINT rollbacks_step_check;
ALTER TABLE rollbacks ADD CONSTRAINT rollbacks_step_check CHECK (step IN ('setup', 'checks', 'upgrade'));
DELETE FROM setup_runs WHERE kind = 'gateway';
ALTER TABLE setup_runs DROP CONSTRAINT setup_runs_gateway_check, DROP CONSTRAINT setup_runs_kind_check;
ALTER TABLE setup_runs ADD CONSTRAINT setup_runs_kind_check CHECK (kind IN ('setup', 'upgrade'));
