-- What Velrod can run to resolve a check's warning or failure. It's kept with the result, so what runs once a
-- person allows it is what they saw.

-- +goose Up
ALTER TABLE precheck_results ADD COLUMN fix jsonb;

-- +goose Down
ALTER TABLE precheck_results DROP COLUMN fix;
