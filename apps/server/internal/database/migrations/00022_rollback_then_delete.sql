-- Rollbacks that delete their cluster once every change Velrod made on its nodes is undone.

-- +goose Up
-- Whether the cluster goes once the rollback is done: a setup's rolls the checks back next, the checks' deletes it
ALTER TABLE rollbacks ADD COLUMN then_delete boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE rollbacks DROP COLUMN then_delete;
