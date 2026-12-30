-- Services made from a template, such as a database, can have a TLS certificate, which an authority of their environment's
-- signs; and a node says whether its CPU has AVX, which some of them need.

-- +goose Up
CREATE TABLE environment_authorities (
    environment_id uuid PRIMARY KEY CONSTRAINT environment_authorities_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    -- As PEM
    certificate text NOT NULL,
    -- Sealed
    key bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE service_certificates (
    service_id uuid PRIMARY KEY CONSTRAINT service_certificates_service_id_fkey REFERENCES services (id) ON DELETE CASCADE,
    environment_id uuid NOT NULL CONSTRAINT service_certificates_environment_id_fkey REFERENCES environment_authorities (environment_id) ON DELETE CASCADE,
    certificate text NOT NULL,
    key bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX service_certificates_environment_id_idx ON service_certificates (environment_id);
-- NULL until Velrod has read it, and for a CPU that isn't x86
ALTER TABLE node_health ADD COLUMN avx boolean;

-- +goose Down
ALTER TABLE node_health DROP COLUMN avx;
DROP TABLE service_certificates;
DROP TABLE environment_authorities;
