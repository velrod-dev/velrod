-- How public traffic reaches a cluster's services: Envoy Gateway and cert-manager, and the nodes whose own addresses it
-- comes in at. A setup run of its own kind brings the cluster to the nodes recorded here, or with none, takes public
-- traffic out of it.

-- +goose Up
ALTER TABLE setup_runs DROP CONSTRAINT setup_runs_kind_check;
ALTER TABLE setup_runs
    ADD CONSTRAINT setup_runs_kind_check CHECK (kind IN ('setup', 'upgrade', 'gateway')),
    ADD CONSTRAINT setup_runs_gateway_check CHECK (kind <> 'gateway' OR node_id IS NULL);

CREATE TABLE gateways (
    cluster_id uuid CONSTRAINT gateways_pkey PRIMARY KEY
        CONSTRAINT gateways_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    -- What the last run that got through put there, which tells it from what this Velrod would; NULL before one has, and
    -- once public traffic is out
    revision text,
    -- Whether any of it may be in the cluster: from the first run until one that takes it out gets through
    there boolean NOT NULL DEFAULT true,
    -- What Velrod has put in the cluster for it, each with its objects. It stays once they're deleted, since rolling back
    -- an upgrade from before that brings them back
    add_ons jsonb NOT NULL DEFAULT '[]'
);

-- The nodes public traffic should come in through, and those it still does until a run that leaves them gets through
CREATE TABLE gateway_nodes (
    node_id uuid CONSTRAINT gateway_nodes_pkey PRIMARY KEY,
    cluster_id uuid NOT NULL CONSTRAINT gateway_nodes_cluster_id_fkey REFERENCES gateways (cluster_id) ON DELETE CASCADE,
    -- The node's own, as its network links have them, empty until a run reads them
    addresses inet[] NOT NULL DEFAULT '{}',
    -- Whether it should come in here, and whether a run has let it in at the node's addresses
    picked boolean NOT NULL DEFAULT true,
    serving boolean NOT NULL DEFAULT false,
    -- Whether someone asked for the node to leave the cluster, so it's no way in to count on
    leaving boolean NOT NULL DEFAULT false,
    CONSTRAINT gateway_nodes_node_id_fkey FOREIGN KEY (node_id, cluster_id) REFERENCES nodes (id, cluster_id) ON DELETE CASCADE
);
CREATE INDEX gateway_nodes_cluster_id ON gateway_nodes (cluster_id);

-- +goose Down
DROP TABLE gateway_nodes;
DROP TABLE gateways;
DELETE FROM setup_runs WHERE kind = 'gateway';
ALTER TABLE setup_runs DROP CONSTRAINT setup_runs_gateway_check, DROP CONSTRAINT setup_runs_kind_check;
ALTER TABLE setup_runs ADD CONSTRAINT setup_runs_kind_check CHECK (kind IN ('setup', 'upgrade'));
