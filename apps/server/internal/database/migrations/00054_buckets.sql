-- What Velrod last read of each bucket from its Garage server, and the revoking of a bucket's old keys among what happens to
-- a service.

-- +goose Up
CREATE TABLE bucket_usage (
    service_id uuid NOT NULL CONSTRAINT bucket_usage_service_id_fkey REFERENCES services (id) ON DELETE CASCADE,
    environment_id uuid NOT NULL CONSTRAINT bucket_usage_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    objects bigint NOT NULL,
    bytes bigint NOT NULL,
    -- The IDs of the keys it can be used with, not their secrets
    keys text[] NOT NULL,
    read_at timestamptz NOT NULL,
    CONSTRAINT bucket_usage_pkey PRIMARY KEY (service_id, environment_id)
);
ALTER TABLE service_events
    DROP CONSTRAINT service_events_kind_check,
    ADD CONSTRAINT service_events_kind_check
        CHECK (kind IN ('deployed', 'deploy_failed', 'deploy_cancelled', 'restarted',
            'stopped', 'started', 'replica_crashed', 'replica_out_of_memory', 'keys_revoked'));

-- +goose Down
DELETE FROM service_events WHERE kind = 'keys_revoked';
ALTER TABLE service_events
    DROP CONSTRAINT service_events_kind_check,
    ADD CONSTRAINT service_events_kind_check
        CHECK (kind IN ('deployed', 'deploy_failed', 'deploy_cancelled', 'restarted',
            'stopped', 'started', 'replica_crashed', 'replica_out_of_memory'));
DROP TABLE bucket_usage;
