-- When a service's volumes last moved to another node. A cluster that's rolled back to before then has them where they were,
-- also when the release that moved them never went live, so nothing else tells.

-- +goose Up
ALTER TABLE service_settings ADD COLUMN moved_at timestamptz;

-- +goose Down
ALTER TABLE service_settings DROP COLUMN moved_at;
