-- The names visitors reach services at through public traffic: any of one's own, or one generated under the cluster's
-- base domain. The worker keeps each cluster in step with them, and keeps here what it last read of each.

-- +goose Up
CREATE TABLE domains (
    id uuid CONSTRAINT domains_pkey PRIMARY KEY DEFAULT uuidv7(),
    service_id uuid NOT NULL,
    environment_id uuid NOT NULL,
    -- In lowercase, as DNS has it. One name leads to one service, whichever cluster it's on
    hostname text NOT NULL CONSTRAINT domains_hostname_key UNIQUE,
    -- The first label of one generated under the cluster's base domain, which it moves with; NULL for one's own
    label text,
    -- The service's port it leads to, or NULL for its first, whichever that is
    port integer CONSTRAINT domains_port_check CHECK (port BETWEEN 1 AND 65535),
    -- Whose certificate it has: Let's Encrypt's, or the cluster's own authority's
    certificate text NOT NULL CONSTRAINT domains_certificate_check CHECK (certificate IN ('public', 'private')),
    created_by uuid CONSTRAINT domains_created_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    created_by_name text,
    created_at timestamptz NOT NULL DEFAULT now(),
    -- When someone last changed it or asked for its check, which the worker follows closely for a while after
    changed_at timestamptz NOT NULL DEFAULT now(),
    -- Where DNS leads it, NULL until Velrod has looked, and how it is in the cluster, NULL until Velrod has read it
    dns jsonb,
    state jsonb,
    CONSTRAINT domains_service_id_fkey FOREIGN KEY (service_id, environment_id)
        REFERENCES service_settings (service_id, environment_id) ON DELETE CASCADE
);
CREATE INDEX domains_service_id ON domains (service_id, environment_id);

ALTER TABLE gateways
    -- The domain services' generated names are under, NULL for none, whose certificates they have, and where DNS leads a
    -- name under it. base_changed_at is as domains' changed_at
    ADD COLUMN base_domain text,
    ADD COLUMN base_changed_at timestamptz,
    ADD COLUMN base_certificate text NOT NULL DEFAULT 'public' CONSTRAINT gateways_base_certificate_check CHECK (base_certificate IN ('public', 'private')),
    ADD COLUMN base_dns jsonb,
    -- The certificate of the cluster's own authority, in PEM, NULL until a run has read it
    ADD COLUMN authority text,
    -- When the worker next brings the cluster in step with its domains: at once after a change, and NULL for not before one,
    -- as while it has none
    ADD COLUMN domains_due_at timestamptz,
    -- Why its latest try couldn't, NULL when it could
    ADD COLUMN domains_problem text;

-- The first port of the release whose replicas answer now, which domains lead to: a deploy that changes it moves it once
-- enough of the new replicas are ready. NULL with none
ALTER TABLE service_settings ADD COLUMN main_port integer;
UPDATE service_settings st SET main_port = (r.settings -> 'ports' -> 0 ->> 'number')::integer
    FROM releases r WHERE r.service_id = st.service_id AND r.environment_id = st.environment_id AND r.status = 'live';

-- +goose Down
ALTER TABLE service_settings DROP COLUMN main_port;
ALTER TABLE gateways DROP COLUMN base_domain, DROP COLUMN base_changed_at, DROP COLUMN base_certificate, DROP COLUMN base_dns, DROP COLUMN authority,
    DROP COLUMN domains_due_at, DROP COLUMN domains_problem;
DROP TABLE domains;
