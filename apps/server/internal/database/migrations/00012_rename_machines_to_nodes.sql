-- Machines are called nodes, as Kubernetes calls them.

-- +goose Up
ALTER TABLE machines RENAME TO nodes;
ALTER TABLE nodes RENAME CONSTRAINT machines_pkey TO nodes_pkey;
ALTER TABLE nodes RENAME CONSTRAINT machines_name_key TO nodes_name_key;
ALTER TABLE nodes RENAME CONSTRAINT machines_address_ssh_port_key TO nodes_address_ssh_port_key;
ALTER TABLE nodes RENAME CONSTRAINT machines_ssh_port_check TO nodes_ssh_port_check;

-- +goose Down
ALTER TABLE nodes RENAME CONSTRAINT nodes_ssh_port_check TO machines_ssh_port_check;
ALTER TABLE nodes RENAME CONSTRAINT nodes_address_ssh_port_key TO machines_address_ssh_port_key;
ALTER TABLE nodes RENAME CONSTRAINT nodes_name_key TO machines_name_key;
ALTER TABLE nodes RENAME CONSTRAINT nodes_pkey TO machines_pkey;
ALTER TABLE nodes RENAME TO machines;
