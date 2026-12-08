-- Nodes Velrod found in their cluster, set up by someone else, as it connected a cluster it didn't create. Velrod
-- neither checks nor sets them up, and has nothing of its own to undo on them. Every node a connected cluster has then
-- is one, its control plane included, which stays for good: so a cluster is connected when any of its nodes is.

-- +goose Up
ALTER TABLE nodes ADD COLUMN connected boolean NOT NULL DEFAULT false;

-- +goose Down
-- Checked as the nodes go rather than at commit, since ALTER TABLE refuses pending trigger events
SET CONSTRAINTS nodes_control_plane_check IMMEDIATE;
-- Without the column a connected cluster would look never set up, so it leaves Velrod, still running on its nodes
DELETE FROM clusters WHERE id IN (SELECT cluster_id FROM nodes WHERE connected);
ALTER TABLE nodes DROP COLUMN connected;
