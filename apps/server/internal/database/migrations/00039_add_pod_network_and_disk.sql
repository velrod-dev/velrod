-- What each Pod sends and receives, in bytes a second over the kubelet's last two reads of it, and the bytes it holds
-- on its node's disk: its containers' writable layers and logs and its emptyDir volumes, its ephemeral storage.

-- +goose Up
ALTER TABLE pod_samples
    ADD COLUMN network_receive real,
    ADD COLUMN network_transmit real,
    ADD COLUMN ephemeral_storage bigint;
ALTER TABLE pod_samples_5m
    ADD COLUMN network_receive real,
    ADD COLUMN network_transmit real,
    ADD COLUMN ephemeral_storage bigint;
ALTER TABLE pod_samples_2h
    ADD COLUMN network_receive real,
    ADD COLUMN network_transmit real,
    ADD COLUMN ephemeral_storage bigint;

-- +goose Down
ALTER TABLE pod_samples_2h DROP COLUMN ephemeral_storage, DROP COLUMN network_transmit, DROP COLUMN network_receive;
ALTER TABLE pod_samples_5m DROP COLUMN ephemeral_storage, DROP COLUMN network_transmit, DROP COLUMN network_receive;
ALTER TABLE pod_samples DROP COLUMN ephemeral_storage, DROP COLUMN network_transmit, DROP COLUMN network_receive;
