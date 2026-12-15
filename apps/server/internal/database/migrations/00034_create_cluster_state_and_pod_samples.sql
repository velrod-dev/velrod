-- What Velrod reads of each cluster as a whole, once a minute. cluster_state is the latest read: its Nodes'
-- readiness, its control plane's health, its workloads and Pods with what they use, and its latest warnings.
-- pod_samples keeps what each Pod used at each read for 24 hours, in a partition a day, as node_samples does;
-- pod_samples_5m keeps their 5-minute averages for 7 days.

-- +goose Up
CREATE TABLE cluster_state (
    cluster_id uuid PRIMARY KEY CONSTRAINT cluster_state_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    -- When Velrod last read the cluster
    read_at timestamptz,
    -- Why the latest read failed, and since when reads have, or NULL once one works
    problem text,
    problem_since timestamptz,
    -- What the latest read that worked found
    snapshot jsonb
);

CREATE TABLE pod_samples (
    node_id uuid NOT NULL CONSTRAINT pod_samples_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    at timestamptz NOT NULL,
    namespace text NOT NULL,
    name text NOT NULL,
    -- What runs the Pod, such as Deployment and its name; empty for a Pod of its own
    workload_kind text NOT NULL,
    workload_name text NOT NULL,
    -- Cores, and bytes of memory the Pod can't free, as its kubelet reported them
    cpu_cores real,
    memory_working_set bigint
) PARTITION BY RANGE (at);
CREATE INDEX pod_samples_node_id_at_idx ON pod_samples (node_id, at);

CREATE TABLE pod_samples_5m (
    node_id uuid NOT NULL CONSTRAINT pod_samples_5m_node_id_fkey REFERENCES nodes (id) ON DELETE CASCADE,
    bucket timestamptz NOT NULL,
    namespace text NOT NULL,
    name text NOT NULL,
    workload_kind text NOT NULL,
    workload_name text NOT NULL,
    cpu_cores real,
    memory_working_set bigint,
    CONSTRAINT pod_samples_5m_pkey PRIMARY KEY (node_id, namespace, name, bucket)
);
-- For finding where averaging left off, and the averages old enough to delete
CREATE INDEX pod_samples_5m_bucket_idx ON pod_samples_5m (bucket);

-- +goose Down
DROP TABLE pod_samples_5m;
DROP TABLE pod_samples;
DROP TABLE cluster_state;
