-- River migration 003 (river_job_tags_non_null), exported from River v0.51.2 with:
--   river migrate-get --line main --version 3 --up|--down --schema river
-- Do not edit. Each direction runs as one statement, the way River's own migrator applies it.

-- +goose Up
-- +goose StatementBegin
-- River main migration 003 [up]
ALTER TABLE river.river_job ALTER COLUMN tags SET DEFAULT '{}';
UPDATE river.river_job SET tags = '{}' WHERE tags IS NULL;
ALTER TABLE river.river_job ALTER COLUMN tags SET NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- River main migration 003 [down]
ALTER TABLE river.river_job
    ALTER COLUMN tags DROP NOT NULL,
    ALTER COLUMN tags DROP DEFAULT;
-- +goose StatementEnd
