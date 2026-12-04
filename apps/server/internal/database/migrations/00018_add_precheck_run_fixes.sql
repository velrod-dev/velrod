-- The fixes a run applies before it checks, as a person allowed them. They're copied from the results they were shown
-- with, so what runs is what was shown.

-- +goose Up
ALTER TABLE precheck_runs ADD COLUMN fixes jsonb NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE precheck_runs DROP COLUMN fixes;
