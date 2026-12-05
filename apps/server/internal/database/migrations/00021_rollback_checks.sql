-- Rollbacks of the node checks too, which remove the checks and, if the person asks, undo the fixes they ran.

-- +goose Up
ALTER TABLE rollbacks DROP CONSTRAINT rollbacks_step_check;
ALTER TABLE rollbacks ADD CONSTRAINT rollbacks_step_check CHECK (step IN ('setup', 'checks'));
-- Whether a rollback of the checks undoes their fixes as well, rather than keep them
ALTER TABLE rollbacks ADD COLUMN undo_fixes boolean NOT NULL DEFAULT false;

-- +goose Down
DELETE FROM rollbacks WHERE step = 'checks';
ALTER TABLE rollbacks DROP COLUMN undo_fixes;
ALTER TABLE rollbacks DROP CONSTRAINT rollbacks_step_check;
ALTER TABLE rollbacks ADD CONSTRAINT rollbacks_step_check CHECK (step IN ('setup'));
