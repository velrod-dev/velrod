-- Machines Velrod reaches over SSH, which become the nodes of the clusters it builds.

-- +goose Up
CREATE TABLE machines (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    name text NOT NULL,
    address text NOT NULL,
    ssh_port integer NOT NULL,
    ssh_user text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT machines_name_key UNIQUE (name),
    CONSTRAINT machines_address_ssh_port_key UNIQUE (address, ssh_port),
    CONSTRAINT machines_ssh_port_check CHECK (ssh_port BETWEEN 1 AND 65535)
);

-- +goose Down
DROP TABLE machines;
