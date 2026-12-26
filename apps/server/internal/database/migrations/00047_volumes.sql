-- Volumes keep a service's data across its releases: each a folder on one of its cluster's nodes, or a disk one of the
-- cluster's StorageClasses makes. A service's settings say where it mounts its volumes. One whose service was deleted
-- can stay, for another to take.

-- +goose Up
CREATE TABLE volumes (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    environment_id uuid NOT NULL CONSTRAINT volumes_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    -- NULL once its service is deleted, and it was kept
    service_id uuid CONSTRAINT volumes_service_id_fkey REFERENCES services (id) ON DELETE SET NULL,
    name text NOT NULL,
    -- Its PersistentVolumeClaim's name in the environment's namespace, fixed once made
    claim text NOT NULL,
    -- The node whose disk its folder is on, NULL until a deploy picks one; or the StorageClass its disk is of, and how
    -- many GiB that is
    node_id uuid CONSTRAINT volumes_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    storage_class text,
    size_gib integer,
    -- When a deploy first made it. From then on its data may be there, so nothing makes it anew
    made_at timestamptz,
    -- The PersistentVolume a StorageClass's disk came as, so Velrod can write it again should the cluster lose it
    disk jsonb,
    -- What it holds and could, in bytes, as last read
    used bigint,
    capacity bigint,
    read_at timestamptz,
    created_by uuid CONSTRAINT volumes_created_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    created_by_name text,
    created_at timestamptz NOT NULL DEFAULT now(),
    -- Set while Velrod deletes it, once it has; problem says why its latest try failed
    deleting boolean NOT NULL DEFAULT false,
    problem text,
    CONSTRAINT volumes_environment_id_claim_key UNIQUE (environment_id, claim),
    CONSTRAINT volumes_name_check CHECK (btrim(name) <> ''),
    CONSTRAINT volumes_storage_check CHECK ((storage_class IS NULL) = (size_gib IS NULL) AND (storage_class IS NULL OR node_id IS NULL)),
    CONSTRAINT volumes_size_gib_check CHECK (size_gib > 0)
);
CREATE UNIQUE INDEX volumes_environment_id_name_key ON volumes (environment_id, lower(name));
CREATE INDEX volumes_service_id_idx ON volumes (service_id);
CREATE INDEX volumes_node_id_idx ON volumes (node_id);

-- What was deleted, which rolling the cluster's upgrade back brings back there, as removed_workloads is for services
CREATE TABLE removed_volumes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    cluster_id uuid NOT NULL CONSTRAINT removed_volumes_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    volume_id uuid NOT NULL,
    namespace text NOT NULL,
    claim text NOT NULL,
    removed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX removed_volumes_cluster_id_removed_at ON removed_volumes (cluster_id, removed_at);

-- +goose Down
DROP TABLE removed_volumes;
DROP TABLE volumes;
