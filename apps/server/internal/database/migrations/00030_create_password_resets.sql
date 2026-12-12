-- Links that let someone set a new password without the old one, which an admin makes, or the velrod CLI on the
-- server. Like invitations, each keeps only a SHA-256 of its token, and how long it lasts is in the code.

-- +goose Up
CREATE TABLE password_resets (
    token_hash bytea PRIMARY KEY,
    -- One open link per account: making another replaces it
    user_id uuid NOT NULL CONSTRAINT password_resets_user_id_fkey REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT password_resets_user_id_key UNIQUE (user_id),
    CONSTRAINT password_resets_token_hash_check CHECK (length(token_hash) = 32)
);

-- +goose Down
DROP TABLE password_resets;
