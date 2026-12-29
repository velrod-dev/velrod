-- What volumes held over the last week, to show how they grow.

-- +goose Up
CREATE TABLE volume_samples (
    volume_id uuid NOT NULL CONSTRAINT volume_samples_volume_id_fkey REFERENCES volumes (id) ON DELETE CASCADE,
    at timestamptz NOT NULL,
    -- In bytes
    used bigint NOT NULL,
    CONSTRAINT volume_samples_pkey PRIMARY KEY (volume_id, at)
);
-- From what's known of each already, so its graph has a start
INSERT INTO volume_samples (volume_id, at, used) SELECT id, read_at, used FROM volumes WHERE read_at IS NOT NULL AND used IS NOT NULL;

-- +goose Down
DROP TABLE volume_samples;
