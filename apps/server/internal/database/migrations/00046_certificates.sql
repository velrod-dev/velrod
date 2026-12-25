-- When the certificates kubeadm made for each cluster's control plane expire, as Velrod last read them. A setup run of its
-- own kind renews them.

-- +goose Up
ALTER TABLE setup_runs DROP CONSTRAINT setup_runs_gateway_check, DROP CONSTRAINT setup_runs_kind_check;
ALTER TABLE setup_runs
    ADD CONSTRAINT setup_runs_kind_check CHECK (kind IN ('setup', 'upgrade', 'gateway', 'certificates')),
    ADD CONSTRAINT setup_runs_whole_cluster_check CHECK (kind = 'setup' OR node_id IS NULL);

CREATE TABLE cluster_certificates (
    cluster_id uuid CONSTRAINT cluster_certificates_pkey PRIMARY KEY
        CONSTRAINT cluster_certificates_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    -- When Velrod last tried to read them, and when it last could, NULL before it has
    tried_at timestamptz NOT NULL,
    read_at timestamptz,
    -- Why the last try failed, NULL when it didn't
    problem text,
    -- Each one's name, as kubeadm has it, when it expires, and whether its authority's key is kept elsewhere
    certificates jsonb NOT NULL DEFAULT '[]',
    authorities jsonb NOT NULL DEFAULT '[]'
);

-- +goose Down
DROP TABLE cluster_certificates;
DELETE FROM setup_runs WHERE kind = 'certificates';
ALTER TABLE setup_runs DROP CONSTRAINT setup_runs_whole_cluster_check, DROP CONSTRAINT setup_runs_kind_check;
ALTER TABLE setup_runs
    ADD CONSTRAINT setup_runs_kind_check CHECK (kind IN ('setup', 'upgrade', 'gateway')),
    ADD CONSTRAINT setup_runs_gateway_check CHECK (kind <> 'gateway' OR node_id IS NULL);
