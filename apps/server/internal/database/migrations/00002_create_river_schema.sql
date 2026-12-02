-- River's job queue tables live in their own schema, apart from Velrod's tables.

-- +goose Up
CREATE SCHEMA river;

-- +goose Down
DROP SCHEMA river;
