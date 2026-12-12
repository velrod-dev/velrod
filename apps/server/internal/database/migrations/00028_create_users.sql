-- The people who sign in to Velrod, each with one role over the whole install, their sessions, and the invitations
-- that let someone new join. Sessions and invitations keep only a SHA-256 of their token: the token itself is in the
-- browser's cookie or the invitation link, so a leaked database can't be used to sign in. How long each lasts is in
-- the code, from when it was created or last used.

-- +goose Up
CREATE TABLE users (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    -- Kept as typed; uniqueness ignores case
    email text NOT NULL,
    name text NOT NULL,
    -- Argon2id in the PHC string format (see internal/passwords)
    password_hash text NOT NULL,
    role text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT users_email_check CHECK (email ~ '^[^@[:space:]]+@[^@[:space:]]+$'),
    CONSTRAINT users_name_check CHECK (btrim(name) <> ''),
    CONSTRAINT users_password_hash_check CHECK (password_hash LIKE '$argon2id$%'),
    CONSTRAINT users_role_check CHECK (role IN ('admin', 'operator', 'viewer'))
);

CREATE UNIQUE INDEX users_email_key ON users (lower(email));

CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    user_id uuid NOT NULL CONSTRAINT sessions_user_id_fkey REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sessions_token_hash_check CHECK (length(token_hash) = 32)
);

-- Signing a user out everywhere deletes their sessions by user
CREATE INDEX sessions_user_id_idx ON sessions (user_id);

CREATE TABLE invites (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    token_hash bytea NOT NULL,
    -- Who it's for, and the role they get on accepting it
    email text NOT NULL,
    role text NOT NULL,
    -- An admin's invitations go with them, should they be removed before they're accepted
    created_by uuid NOT NULL CONSTRAINT invites_created_by_fkey REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT invites_token_hash_key UNIQUE (token_hash),
    CONSTRAINT invites_token_hash_check CHECK (length(token_hash) = 32),
    CONSTRAINT invites_email_check CHECK (email ~ '^[^@[:space:]]+@[^@[:space:]]+$'),
    CONSTRAINT invites_role_check CHECK (role IN ('admin', 'operator', 'viewer'))
);

-- One open invitation per person: inviting them again replaces it
CREATE UNIQUE INDEX invites_email_key ON invites (lower(email));

-- +goose Down
DROP TABLE invites;
DROP TABLE sessions;
DROP TABLE users;
