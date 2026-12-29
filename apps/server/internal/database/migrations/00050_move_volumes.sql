-- What a service keeps on a node's disk can move to another's: its next deploy copies it there, and deletes what that
-- leaves behind once it's over.

-- +goose Up
-- The node a service's draft has its volumes move to, and the one a release of it does, NULL when they stay where they are
ALTER TABLE service_settings ADD COLUMN move_to uuid CONSTRAINT service_settings_move_to_fkey REFERENCES nodes (id) ON DELETE SET NULL;
ALTER TABLE releases ADD COLUMN move_to uuid CONSTRAINT releases_move_to_fkey REFERENCES nodes (id) ON DELETE SET NULL;

-- Volumes' folders on nodes other than the one each is on: what a release copies there, and what it left where the volume
-- was. They go once that release is over, even when the volume or the release has gone first, so neither is a foreign key
CREATE TABLE volume_copies (
    volume_id uuid NOT NULL,
    node_id uuid NOT NULL CONSTRAINT volume_copies_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    release_id uuid NOT NULL,
    -- How many bytes the release's last try at copying it had to copy, and when it began
    bytes_left bigint,
    tried_at timestamptz,
    PRIMARY KEY (volume_id, node_id)
);
CREATE INDEX volume_copies_node_id_idx ON volume_copies (node_id);

-- +goose Down
DROP TABLE volume_copies;
ALTER TABLE releases DROP COLUMN move_to;
ALTER TABLE service_settings DROP COLUMN move_to;
