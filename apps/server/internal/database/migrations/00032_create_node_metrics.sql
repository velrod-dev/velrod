-- What Velrod reads from each node's kubelet every 15 seconds. node_samples keeps every read for 48 hours, in a
-- partition a day, which the collector creates as it writes and the metrics job drops once the day is old enough;
-- node_samples_5m keeps their 5-minute averages for 30 days. node_health is the latest of each node.

-- +goose Up
CREATE TABLE node_samples (
    node_id uuid NOT NULL CONSTRAINT node_samples_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    at timestamptz NOT NULL,
    -- Rates are averages since the read before, so the first read after Velrod logs in to the node has none
    cpu_cores real,
    memory_working_set bigint,
    memory_available bigint,
    swap_used bigint,
    filesystem_used bigint,
    filesystem_capacity bigint,
    image_filesystem_used bigint,
    image_filesystem_capacity bigint,
    -- Bytes a second, and errors a second, across the node's network interfaces
    network_receive real,
    network_transmit real,
    network_errors real,
    processes integer,
    processes_max integer,
    -- The share of the time some tasks waited for the CPU, memory or I/O, from 0 to 1
    cpu_pressure real,
    memory_pressure real,
    io_pressure real
) PARTITION BY RANGE (at);
CREATE INDEX node_samples_node_id_at_idx ON node_samples (node_id, at);

CREATE TABLE node_samples_5m (
    node_id uuid NOT NULL CONSTRAINT node_samples_5m_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    bucket timestamptz NOT NULL,
    cpu_cores real,
    cpu_cores_peak real,
    memory_working_set bigint,
    memory_working_set_peak bigint,
    memory_available bigint,
    swap_used bigint,
    filesystem_used bigint,
    filesystem_capacity bigint,
    image_filesystem_used bigint,
    image_filesystem_capacity bigint,
    network_receive real,
    network_transmit real,
    network_errors real,
    processes integer,
    processes_max integer,
    cpu_pressure real,
    memory_pressure real,
    io_pressure real,
    CONSTRAINT node_samples_5m_pkey PRIMARY KEY (node_id, bucket)
);
-- For finding where averaging left off, and the averages old enough to delete
CREATE INDEX node_samples_5m_bucket_idx ON node_samples_5m (bucket);

CREATE TABLE node_health (
    node_id uuid PRIMARY KEY CONSTRAINT node_health_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    -- When Velrod last read the node's kubelet
    read_at timestamptz,
    -- Why the latest try failed, and since when tries have, or NULL once one works
    problem text,
    problem_since timestamptz,
    -- The node's Node, as the API server last gave it, and when
    kubernetes jsonb,
    kubernetes_read_at timestamptz
);

-- +goose Down
DROP TABLE node_health;
DROP TABLE node_samples_5m;
DROP TABLE node_samples;
