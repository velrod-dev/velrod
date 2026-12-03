-- Cluster names keep the case they were typed in. Names that differ only in case would be easy to
-- mix up, so uniqueness ignores case.

-- +goose Up
ALTER TABLE clusters DROP CONSTRAINT clusters_name_key;
-- Same name as the constraint it replaces, so a clash still reports clusters_name_key
CREATE UNIQUE INDEX clusters_name_key ON clusters (lower(name));

-- +goose Down
DROP INDEX clusters_name_key;
ALTER TABLE clusters ADD CONSTRAINT clusters_name_key UNIQUE (name);
