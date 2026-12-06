-- Whether setup lets the control plane's SSH user run kubectl, rather than root alone.

-- +goose Up
ALTER TABLE clusters ADD COLUMN kubectl_for_ssh_user boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE clusters DROP COLUMN kubectl_for_ssh_user;
