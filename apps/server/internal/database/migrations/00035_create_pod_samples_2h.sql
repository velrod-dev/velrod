-- pod_samples_2h keeps 2-hour averages of pod_samples_5m for 30 days, which a Pod's or workload's 30 days read: every
-- Pod's 5-minute averages over 30 days take seconds to read.

-- +goose Up
CREATE TABLE pod_samples_2h (
    node_id uuid NOT NULL CONSTRAINT pod_samples_2h_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    bucket timestamptz NOT NULL,
    namespace text NOT NULL,
    name text NOT NULL,
    workload_kind text NOT NULL,
    workload_name text NOT NULL,
    cpu_cores real,
    memory_working_set bigint,
    CONSTRAINT pod_samples_2h_pkey PRIMARY KEY (node_id, namespace, name, bucket)
);
-- For finding where averaging left off, and the averages old enough to delete
CREATE INDEX pod_samples_2h_bucket_idx ON pod_samples_2h (bucket);

-- +goose Down
DROP TABLE pod_samples_2h;
