-- Rolling a cluster's upgrade back restores what the cluster ran before it, so Velrod then puts its services back: each
-- live release again, and what was deleted since is deleted again, which removed_workloads remembers.

-- +goose Up
-- Whether the release puts back the one that was live: it skips the pre-deploy command, and a stopped service stays so
ALTER TABLE releases ADD COLUMN puts_back boolean NOT NULL DEFAULT false;

CREATE TABLE removed_workloads (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    cluster_id uuid NOT NULL CONSTRAINT removed_workloads_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    -- Of the project, kept as they were once it's gone
    environment_id uuid NOT NULL,
    namespace text NOT NULL,
    -- NULL for a whole project
    service_id uuid,
    removed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX removed_workloads_cluster_id_removed_at ON removed_workloads (cluster_id, removed_at);

-- +goose Down
DROP TABLE removed_workloads;
ALTER TABLE releases DROP COLUMN puts_back;
