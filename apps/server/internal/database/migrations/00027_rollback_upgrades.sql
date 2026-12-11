-- Rollbacks of a cluster's latest upgrade, which restore every node from the backup taken right before it.

-- +goose Up
ALTER TABLE rollbacks DROP CONSTRAINT rollbacks_step_check;
ALTER TABLE rollbacks ADD CONSTRAINT rollbacks_step_check CHECK (step IN ('setup', 'checks', 'upgrade'));

-- +goose Down
DELETE FROM rollbacks WHERE step = 'upgrade';
ALTER TABLE rollbacks DROP CONSTRAINT rollbacks_step_check;
ALTER TABLE rollbacks ADD CONSTRAINT rollbacks_step_check CHECK (step IN ('setup', 'checks'));
