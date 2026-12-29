-- People can delete a service's earlier releases. The next one's number still follows the highest there ever was, as its
-- replicas, events and objects go by it.

-- +goose Up
-- The highest number of a release that was deleted, 0 for none
ALTER TABLE service_settings ADD COLUMN deleted_number integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE service_settings DROP COLUMN deleted_number;
