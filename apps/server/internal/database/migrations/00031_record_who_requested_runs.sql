-- Who asked for each run: their account, and the name it had then, which stays once the account is removed. Runs from
-- before Velrod recorded it have neither.

-- +goose Up
ALTER TABLE precheck_runs
    ADD COLUMN requested_by uuid CONSTRAINT precheck_runs_requested_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN requested_by_name text;
ALTER TABLE setup_runs
    ADD COLUMN requested_by uuid CONSTRAINT setup_runs_requested_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN requested_by_name text;
ALTER TABLE rollbacks
    ADD COLUMN requested_by uuid CONSTRAINT rollbacks_requested_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN requested_by_name text;

-- +goose Down
ALTER TABLE rollbacks DROP COLUMN requested_by, DROP COLUMN requested_by_name;
ALTER TABLE setup_runs DROP COLUMN requested_by, DROP COLUMN requested_by_name;
ALTER TABLE precheck_runs DROP COLUMN requested_by, DROP COLUMN requested_by_name;
