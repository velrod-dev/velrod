-- What changed a service's cluster outlives what else happened to it: which of its releases began to, as a later one that
-- never reached it didn't, and when someone last stopped or started it, past the 30 days its feed goes back.

-- +goose Up
-- Set as the release's deploy begins to change the cluster
ALTER TABLE releases ADD COLUMN applied boolean NOT NULL DEFAULT false;
UPDATE releases SET applied = started_at IS NOT NULL;
-- NULL until someone does
ALTER TABLE service_settings ADD COLUMN stopped_changed_at timestamptz;
UPDATE service_settings st SET stopped_changed_at = (SELECT max(at) FROM service_events e
    WHERE e.service_id = st.service_id AND e.environment_id = st.environment_id AND e.kind IN ('stopped', 'started'));

-- +goose Down
ALTER TABLE service_settings DROP COLUMN stopped_changed_at;
ALTER TABLE releases DROP COLUMN applied;
