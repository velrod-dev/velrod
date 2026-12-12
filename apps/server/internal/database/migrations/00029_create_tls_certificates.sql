-- The TLS certificate Velrod makes and signs for itself, which the API serves unless it's given one in files.

-- +goose Up
CREATE TABLE tls_certificates (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    -- DER-encoded
    certificate bytea NOT NULL,
    -- The PKCS #8 private key, encrypted with VELROD_ENCRYPTION_KEY (see internal/secrets)
    private_key bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Velrod keeps one, which a new one replaces
CREATE UNIQUE INDEX tls_certificates_single_certificate ON tls_certificates ((true));

-- +goose Down
DROP TABLE tls_certificates;
