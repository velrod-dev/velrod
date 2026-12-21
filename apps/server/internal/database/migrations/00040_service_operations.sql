-- Operating services: a service may be stopped in an environment, a deploy cancelled, and each service keeps a feed of
-- what happened to it, from people's actions and its deploys to replicas that stopped on their own.

-- +goose Up
ALTER TABLE service_settings ADD COLUMN stopped boolean NOT NULL DEFAULT false;

-- Set on a deploying release once someone cancels it, which its deploy notices at its next step
ALTER TABLE releases
    ADD COLUMN cancelled_by uuid CONSTRAINT releases_cancelled_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN cancelled_by_name text,
    ADD COLUMN cancel_requested_at timestamptz,
    DROP CONSTRAINT releases_status_check,
    ADD CONSTRAINT releases_status_check
        CHECK (status IN ('queued', 'deploying', 'live', 'failed', 'cancelled', 'superseded', 'replaced'));

CREATE TABLE service_events (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    service_id uuid NOT NULL CONSTRAINT service_events_service_id_fkey REFERENCES services (id) ON DELETE CASCADE,
    environment_id uuid NOT NULL CONSTRAINT service_events_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    at timestamptz NOT NULL DEFAULT now(),
    kind text NOT NULL,
    -- What happened, in a sentence, and the release it's about, if any
    message text NOT NULL,
    release_number integer,
    -- Who did it, for what people do
    actor_id uuid CONSTRAINT service_events_actor_id_fkey REFERENCES users (id) ON DELETE SET NULL,
    actor_name text,
    CONSTRAINT service_events_kind_check CHECK (kind IN ('deployed', 'deploy_failed', 'deploy_cancelled', 'restarted',
        'stopped', 'started', 'replica_crashed', 'replica_out_of_memory'))
);
CREATE INDEX service_events_service_id_at ON service_events (service_id, environment_id, at DESC);

-- +goose Down
DROP TABLE service_events;
UPDATE releases SET status = 'failed' WHERE status = 'cancelled';
ALTER TABLE releases
    DROP CONSTRAINT releases_status_check,
    ADD CONSTRAINT releases_status_check
        CHECK (status IN ('queued', 'deploying', 'live', 'failed', 'superseded', 'replaced')),
    DROP COLUMN cancel_requested_at,
    DROP COLUMN cancelled_by_name,
    DROP COLUMN cancelled_by;
ALTER TABLE service_settings DROP COLUMN stopped;
