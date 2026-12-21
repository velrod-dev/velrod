-- Services run in their project's environments, each one image with its settings: a draft, which a deploy copies into
-- a release, an immutable snapshot with the image pinned by its digest, whose log the worker writes as it goes. One
-- release of a service is live at a time. Variables' values and registry logins are sealed with VELROD_ENCRYPTION_KEY.
-- service_status is what Velrod last read of each service's Deployment and Pods.

-- +goose Up
CREATE TABLE services (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL CONSTRAINT services_project_id_fkey REFERENCES projects (id) ON DELETE CASCADE,
    -- Kept as typed; unique in its project ignoring case
    name text NOT NULL,
    -- Its objects' name in Kubernetes and its private address, made from the name and fixed once made
    hostname text NOT NULL,
    created_by uuid CONSTRAINT services_created_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    created_by_name text,
    created_at timestamptz NOT NULL DEFAULT now(),
    -- Set while Velrod deletes its objects, once it has; problem says why its latest try failed
    deleting boolean NOT NULL DEFAULT false,
    problem text,
    CONSTRAINT services_project_id_hostname_key UNIQUE (project_id, hostname),
    CONSTRAINT services_name_check CHECK (btrim(name) <> ''),
    CONSTRAINT services_hostname_check CHECK (hostname ~ '^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$')
);
CREATE UNIQUE INDEX services_project_id_name_key ON services (project_id, lower(name));

CREATE TABLE service_settings (
    service_id uuid NOT NULL CONSTRAINT service_settings_service_id_fkey REFERENCES services (id) ON DELETE CASCADE,
    environment_id uuid NOT NULL CONSTRAINT service_settings_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    settings jsonb NOT NULL,
    -- The registry login its image is read and pulled with, sealed; NULL for a public image
    login bytea,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT service_settings_pkey PRIMARY KEY (service_id, environment_id)
);

CREATE TABLE service_variables (
    service_id uuid NOT NULL CONSTRAINT service_variables_service_id_fkey REFERENCES services (id) ON DELETE CASCADE,
    environment_id uuid NOT NULL CONSTRAINT service_variables_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    key text NOT NULL,
    -- Sealed
    value bytea NOT NULL,
    CONSTRAINT service_variables_pkey PRIMARY KEY (service_id, environment_id, key),
    CONSTRAINT service_variables_key_check CHECK (key ~ '^[A-Za-z_][A-Za-z0-9_]*$')
);

CREATE TABLE releases (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    service_id uuid NOT NULL CONSTRAINT releases_service_id_fkey REFERENCES services (id) ON DELETE CASCADE,
    environment_id uuid NOT NULL CONSTRAINT releases_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    -- v1, v2, ... of the service in the environment
    number integer NOT NULL,
    status text NOT NULL DEFAULT 'queued',
    settings jsonb NOT NULL,
    -- Every variable, as a sealed JSON object, and the login, sealed, as the draft had them
    variables bytea,
    login bytea,
    -- What the deploy read of the image: the reference with its digest, the platforms it's built for, and the user its
    -- config runs it as, empty for root
    image text,
    platforms text[],
    image_user text,
    -- The port on every node each of its ports opened on, as Kubernetes assigned them, by its own port
    node_ports jsonb,
    reason text,
    redeploy_of uuid CONSTRAINT releases_redeploy_of_fkey REFERENCES releases (id) ON DELETE SET NULL,
    requested_by uuid CONSTRAINT releases_requested_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    requested_by_name text,
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    CONSTRAINT releases_service_id_environment_id_number_key UNIQUE (service_id, environment_id, number),
    CONSTRAINT releases_status_check CHECK (status IN ('queued', 'deploying', 'live', 'failed', 'superseded', 'replaced'))
);
-- One release of a service is live at a time
CREATE UNIQUE INDEX releases_live_key ON releases (service_id, environment_id) WHERE status = 'live';

CREATE TABLE release_logs (
    -- Increases with every line, so a reader can ask for the lines after the last one it has
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id uuid NOT NULL CONSTRAINT release_logs_run_id_fkey REFERENCES releases (id) ON DELETE CASCADE,
    -- Always NULL: a release isn't about one node, but runlog's tables all have the column
    node_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    level text NOT NULL,
    message text NOT NULL,
    CONSTRAINT release_logs_level_check CHECK (level IN ('info', 'success', 'warning', 'error'))
);
CREATE INDEX release_logs_run_id_id ON release_logs (run_id, id);

CREATE TABLE service_status (
    service_id uuid NOT NULL CONSTRAINT service_status_service_id_fkey REFERENCES services (id) ON DELETE CASCADE,
    environment_id uuid NOT NULL CONSTRAINT service_status_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    -- Its Deployment's replicas: wanted, ready, of the latest template, and available
    desired integer NOT NULL,
    ready integer NOT NULL,
    updated integer NOT NULL,
    available integer NOT NULL,
    -- Each of its Pods: name, node, ready, restarts, reason and when it started
    replicas jsonb NOT NULL,
    read_at timestamptz NOT NULL,
    CONSTRAINT service_status_pkey PRIMARY KEY (service_id, environment_id)
);

-- +goose Down
DROP TABLE service_status;
DROP TABLE release_logs;
DROP TABLE releases;
DROP TABLE service_variables;
DROP TABLE service_settings;
DROP TABLE services;
