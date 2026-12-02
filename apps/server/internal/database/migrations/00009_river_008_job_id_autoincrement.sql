-- River migration 008 (job_id_autoincrement), exported from River v0.51.2 with:
--   river migrate-get --line main --version 8 --up|--down --schema river
-- Do not edit. Each direction runs as one statement, the way River's own migrator applies it.

-- +goose Up
-- +goose StatementBegin
-- River main migration 008 [up]
-- No-op. Postgres sequences already prevent automatically generated job IDs
-- from being reused.
SELECT 1;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- River main migration 008 [down]
-- No-op. Postgres sequences already prevent automatically generated job IDs
-- from being reused.
SELECT 1;
-- +goose StatementEnd
