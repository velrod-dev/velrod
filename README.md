# Velrod | Self-Hosted Kubernetes Platform

<div align="center">

<img src="./.github/images/velrod.svg" alt="logo" width="200"/>

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg?style=for-the-badge)](https://www.apache.org/licenses/LICENSE-2.0)

</div>

**Velrod** is a self-hosted platform as a service (PaaS) for Kubernetes. It creates clusters from scratch on your own servers, fixing the issues it finds along the way, then upgrades them and rolls them back when you need it to. It also connects existing clusters that were bootstrapped with kubeadm, and deploys your apps to any of them from container images. You run it all from a web dashboard. Velrod works over SSH and needs apt-based Linux servers. It is in early development.

## Features

- Guided cluster creation with kubeadm
- Kubernetes 1.35 to 1.37, containerd or CRI-O, Flannel or Cilium
- Connecting existing kubeadm clusters
- Node checks, with fixes you approve
- Adding and removing workers
- Cluster upgrades
- Certificate renewal
- Full rollback
- Projects on a visual canvas
- Deploys from public and private images
- Staged changes, reviewed and deployed together
- Releases with automatic rollback
- Shared variables and references between services
- PostgreSQL, MySQL, MariaDB, Redis, Valkey and MongoDB databases
- Private S3-compatible buckets
- Volumes, with their disk usage over time
- Moving a service and its data to another node
- Custom domains with automatic HTTPS
- Live logs
- Cluster, node and service metrics
- User invitations and roles
- REST API with an OpenAPI contract

## Screenshots

<div align="center">
  <h3> Project canvas </h3>
  <img src="./.github/images/project-canvas.png" alt="A commerce platform on its project's canvas, with an arrow from each service to those its variables refer to: an edge proxy leads to the storefront and admin sites, those to the catalog and API, and these and a worker to Postgres, Redis, search and an event queue, each with its volume below it" width="100%"/>
</div>

<div align="center">
  <h3> Cluster creation </h3>
  <img src="./.github/images/setup.png" alt="A finished cluster setup: each node's stages and changes, above the setup log" width="100%"/>
</div>

<div align="center">
  <h3> Fixing node issues </h3>
  <img src="./.github/images/resolve-issues.png" alt="Issues found on a cluster's nodes, with the picked fixes, what each does and the commands it runs" width="100%"/>
</div>

## Quick start

On a Linux server (amd64 or arm64) with [Docker Engine](https://docs.docker.com/engine/install/), run [`deploy/install.sh`](./deploy/install.sh):

```sh
curl -fsSL https://raw.githubusercontent.com/velrod-dev/velrod/main/deploy/install.sh | sudo bash
```

It asks for a port and the names you reach Velrod at, and installs to `/opt/velrod`. Then it prints the address to open, the fingerprint of Velrod's certificate and the setup code for the first admin.

Run it again to upgrade: it keeps your settings and backs the database up first. To pass options, such as `--version` and `--dir`, put them after `bash -s --`; `--help` lists them all.

### Manual setup

1. Put [`compose.yaml`](./deploy/compose.yaml) in a directory of its own, with a `.env` beside it that only you can read (`chmod 600 .env`):

   ```sh
   # A release, like 0.14.0, or edge for the latest commit on main
   VELROD_VERSION=0.14.0
   # Generate with: openssl rand -hex 24
   POSTGRES_PASSWORD=
   # Generate with: openssl rand -base64 32
   VELROD_ENCRYPTION_KEY=
   ```

2. Run `docker compose up -d`. It starts Postgres, runs the database migrations, then starts the API with the dashboard, and the worker.
3. Run `docker compose logs api` for the certificate's fingerprint and the setup code.
4. Open `https://your-server:8443`. Your browser warns once about the certificate, which Velrod makes for itself: check that the fingerprint matches before you go on.
5. Create the first admin with the setup code, then invite everyone else from Users. Velrod sends no mail, so you send each invitation link yourself.

### Configuration

> [!IMPORTANT]
> Velrod listens on every address the server has, and its accounts can run commands as root on the servers you add. Keep it behind a firewall or a VPN.

Set these in `.env`, then run `docker compose up -d`:

- `VELROD_PORT`: the port to serve on, 8443 by default. To listen on one address alone, include it, like `127.0.0.1:8443`, and reach Velrod through an SSH tunnel.
- `VELROD_ALLOWED_HOSTS`: the names you reach Velrod at, separated by commas. It answers only at these, localhost and IP addresses.
- `VELROD_TLS_CERT_FILE` and `VELROD_TLS_KEY_FILE`: your own certificate and its key, as paths inside the container. Mount the directory that holds them, not the files, into the `api` service, as [`compose.yaml`](./deploy/compose.yaml) shows, and make the key readable by UID 65532. Renewals need no restart.

Put your own changes to the services in a `compose.override.yaml` beside `compose.yaml`. The installer replaces `compose.yaml` on each upgrade, and won't while it has changes.

Admins make password reset links on the Users page. If you're the only admin, make one on the server:

```sh
docker compose exec api /velrod users reset-password you@example.com --url https://your-server:8443
```

### Upgrades and backups

Keep a copy of `VELROD_ENCRYPTION_KEY` somewhere safe, and back up the database. Without the key, Velrod can't read the SSH key it logs in to your nodes with.

To upgrade by hand, change `VELROD_VERSION` in `.env`, then run `docker compose pull && docker compose up -d`. Pin a release rather than an edge digest: an edge build is deleted a week after a newer one replaces it.

The installer backs the database up to `backups/`, beside `compose.yaml`, before each upgrade. It keeps the last three, without the nodes' and Pods' metrics. To restore one, run these in the directory of `compose.yaml`:

```sh
docker compose stop api worker
docker compose exec -T postgres sh -c 'dropdb -U "$POSTGRES_USER" --force "$POSTGRES_DB" && createdb -U "$POSTGRES_USER" "$POSTGRES_DB"'
docker compose exec -T postgres sh -c 'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --single-transaction' < backups/BACKUP.dump
```

Then set `VELROD_VERSION` in `.env` to the version in the backup's name and run `docker compose up -d`.

### Container image

Each image comes with build provenance, an SBOM and a signed attestation. To check where one came from:

```sh
gh attestation verify oci://ghcr.io/velrod-dev/velrod:0.14.0 --owner velrod-dev
```

To build it yourself, run `docker buildx build -t velrod .` in this repository.

## License

Velrod is released under the [Apache License 2.0](./LICENSE). Contributions are welcome: fork the repository and open a pull request.
