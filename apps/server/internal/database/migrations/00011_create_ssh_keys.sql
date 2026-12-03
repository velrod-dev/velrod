-- Velrod's own SSH key pair, which it logs in to machines with.

-- +goose Up
CREATE TABLE ssh_keys (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    -- One authorized_keys line, for example "ssh-ed25519 AAAA... velrod"
    public_key text NOT NULL,
    -- The OpenSSH private key, encrypted with VELROD_ENCRYPTION_KEY (see internal/secrets)
    private_key bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Velrod uses a single key for now; key rotation will lift this
CREATE UNIQUE INDEX ssh_keys_single_key ON ssh_keys ((true));

-- +goose Down
DROP TABLE ssh_keys;
