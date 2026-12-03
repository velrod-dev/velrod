-- Clusters Velrod creates, and the nodes they are made of: at least one control plane, and any
-- number of workers.

-- +goose Up
CREATE TABLE clusters (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    name text NOT NULL,
    kubernetes_version text NOT NULL,
    container_runtime text NOT NULL,
    cni text NOT NULL,
    pod_network_cidr cidr NOT NULL,
    service_cidr cidr NOT NULL,
    dns_domain text NOT NULL,
    -- kubeadm's --control-plane-endpoint: a DNS name or IP, with an optional port
    control_plane_endpoint text,
    -- Whether workloads may run on control plane nodes (kubeadm taints them by default)
    schedule_on_control_plane boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT clusters_name_key UNIQUE (name),
    CONSTRAINT clusters_kubernetes_version_check CHECK (kubernetes_version ~ '^1\.[0-9]{1,3}$'),
    CONSTRAINT clusters_container_runtime_check CHECK (container_runtime IN ('containerd', 'cri-o')),
    CONSTRAINT clusters_cni_check CHECK (cni IN ('flannel', 'cilium')),
    CONSTRAINT clusters_networks_check CHECK (NOT (pod_network_cidr && service_cidr))
);

-- Nodes recorded before clusters existed belong to none, and nothing has ever connected to them
DELETE FROM nodes;

ALTER TABLE nodes
    ADD COLUMN cluster_id uuid NOT NULL
        CONSTRAINT nodes_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    ADD COLUMN role text NOT NULL,
    -- The kubelet's --node-ip, and for a control plane the API server's advertise address.
    -- Without it, kubeadm uses the IP of the node's default route.
    ADD COLUMN internal_ip inet,
    ADD CONSTRAINT nodes_role_check CHECK (role IN ('control-plane', 'worker')),
    ADD CONSTRAINT nodes_internal_ip_check CHECK (masklen(internal_ip) = CASE family(internal_ip) WHEN 4 THEN 32 ELSE 128 END),
    -- Kubernetes node names are unique within a cluster; the same server can't be in two clusters
    DROP CONSTRAINT nodes_name_key,
    ADD CONSTRAINT nodes_cluster_id_name_key UNIQUE (cluster_id, name);

-- +goose StatementBegin
CREATE FUNCTION clusters_require_control_plane() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    checked uuid;
BEGIN
    -- Separate branches: PL/pgSQL resolves a record's fields only in the branch that runs
    IF TG_TABLE_NAME = 'clusters' THEN
        checked := NEW.id;
    ELSE
        checked := OLD.cluster_id;
    END IF;
    -- A cluster deleted in the same transaction takes its nodes with it, so it needs no check
    IF EXISTS (SELECT 1 FROM clusters WHERE id = checked)
       AND NOT EXISTS (SELECT 1 FROM nodes WHERE cluster_id = checked AND role = 'control-plane') THEN
        RAISE EXCEPTION 'cluster % has no control plane node', checked
            USING ERRCODE = 'check_violation', CONSTRAINT = 'clusters_control_plane_check';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- Checked at commit, so a cluster and its nodes can be inserted in one transaction in any order
CREATE CONSTRAINT TRIGGER clusters_control_plane_check
    AFTER INSERT ON clusters
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION clusters_require_control_plane();

CREATE CONSTRAINT TRIGGER nodes_control_plane_check
    AFTER DELETE OR UPDATE OF role, cluster_id ON nodes
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION clusters_require_control_plane();

-- +goose Down
DROP TRIGGER nodes_control_plane_check ON nodes;
DROP TRIGGER clusters_control_plane_check ON clusters;
DROP FUNCTION clusters_require_control_plane();

-- Names were unique per cluster, so restoring the global constraint needs an empty table
DELETE FROM nodes;

ALTER TABLE nodes
    DROP CONSTRAINT nodes_cluster_id_name_key,
    ADD CONSTRAINT nodes_name_key UNIQUE (name),
    DROP COLUMN internal_ip,
    DROP COLUMN role,
    DROP COLUMN cluster_id;

DROP TABLE clusters;
