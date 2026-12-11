-- Upgrades of a cluster's Kubernetes. Each takes the nodes through stages as a setup does, so it's a setup run of its
-- own kind, with the release it upgrades from and to, and whether its workers go one at a time or all at once.

-- +goose Up
ALTER TABLE setup_runs
    ADD COLUMN kind text NOT NULL DEFAULT 'setup',
    ADD COLUMN from_release text,
    ADD COLUMN to_release text,
    ADD COLUMN mode text,
    ADD CONSTRAINT setup_runs_kind_check CHECK (kind IN ('setup', 'upgrade')),
    -- An upgrade covers the whole cluster and says what it does; a setup has none of it
    ADD CONSTRAINT setup_runs_upgrade_check CHECK (CASE kind
        WHEN 'upgrade' THEN node_id IS NULL AND from_release ~ '^1\.[0-9]{1,3}\.[0-9]{1,3}$' AND to_release ~ '^1\.[0-9]{1,3}\.[0-9]{1,3}$'
            AND mode IN ('one-at-a-time', 'all-at-once')
        ELSE from_release IS NULL AND to_release IS NULL AND mode IS NULL
    END);

-- +goose Down
-- Upgrades have no place without the columns
DELETE FROM setup_runs WHERE kind = 'upgrade';
ALTER TABLE setup_runs DROP COLUMN mode, DROP COLUMN to_release, DROP COLUMN from_release, DROP COLUMN kind;
