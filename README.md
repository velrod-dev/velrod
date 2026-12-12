# Velrod | Self-Hosted Kubernetes Platform

<div align="center">

<img src="./.github/images/velrod.svg" alt="logo" width="200"/>

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg?style=for-the-badge)](https://www.apache.org/licenses/LICENSE-2.0)

</div>

**Velrod** is a self-hosted platform for creating and managing Kubernetes clusters on your own servers. Describe a cluster in the web dashboard, with its control plane, its workers and how they're networked, and Velrod sets it up with kubeadm over SSH on apt-based Linux, such as Debian and Ubuntu. Velrod is in early development: today it checks and fixes nodes, sets clusters up with kubeadm and Flannel or Cilium, connects clusters kubeadm made without it, joins more workers to them later, upgrades them, and rolls any of it back.

## Features

- **Guided cluster creation**: Five steps with a review, for Kubernetes 1.37, 1.36 or 1.35, containerd or CRI-O, and Flannel or Cilium.
- **Connecting existing clusters**: Read a kubeadm cluster from its control plane over SSH, see every reason Velrod can't manage it, and connect it with a login for each node.
- **Node checks over SSH**: Read-only checks for everything that would make kubeadm fail, in a live log.
- **Fixes you approve**: Velrod shows the exact commands for what it can fix, and runs only the ones you pick.
- **Setup in recorded stages**: Runtime and Kubernetes packages, kubeadm init, the Pod network and kubeadm join, with every change recorded.
- **Upgrades**: To the next release the version skew policy allows, one node at a time with drains or every worker at once, after a backup that rolls the whole upgrade back.
- **Full rollback**: Undo setup and any upgrades since, or the checks and their fixes, until every node is as it was.
- **Deleting clusters**: Remove a cluster from Velrod only, or roll its nodes back first.
- **Nodes by cluster**: Every node under its cluster with its own page; workers joining a set-up cluster are checked, fixed and set up on their own, at its exact Kubernetes release; any worker can be removed, rolled back first or left as it is.
- **Its own SSH key**: An Ed25519 key, stored encrypted and authorized on a server with one command.
- **API**: Everything goes through a REST API described by an OpenAPI contract.

## Running Velrod

Velrod is one image, `ghcr.io/velrod-dev/velrod`, for linux/amd64 and linux/arm64. It runs the API with the dashboard built in, the worker that sets your nodes up, and the database migrations. [`deploy/compose.yaml`](./deploy/compose.yaml) runs all three on one server, with Postgres.

> [!WARNING]
> Velrod has no sign-in yet, and anyone who can reach it can run commands as root on the servers you add. The compose file makes the dashboard listen on 127.0.0.1 only: reach it through an SSH tunnel or a VPN, and never publish the port.

1. On the server, put [`compose.yaml`](./deploy/compose.yaml) in a directory of its own, with a `.env` beside it that only you can read (`chmod 600 .env`):

   ```sh
   # A release, like 0.4.0, or edge for the latest commit on main
   VELROD_VERSION=0.4.0
   # Generate with: openssl rand -hex 24
   POSTGRES_PASSWORD=
   # Generate with: openssl rand -base64 32
   VELROD_ENCRYPTION_KEY=
   ```

2. Start it with `docker compose up -d`. The migrations run first, then the API and the worker.
3. From your own machine, open a tunnel with `ssh -L 8443:127.0.0.1:8443 your-server`, then go to https://localhost:8443. Velrod serves HTTPS with a certificate it makes for itself, which your browser warns about once: the API's log shows its fingerprint, to check against the one your browser shows before you go on. To reach it by a name instead, such as your VPN's name for the server, add the name to `VELROD_ALLOWED_HOSTS` in `.env` (separate several with commas). Velrod's API only answers at localhost, IP addresses and those names, so a page elsewhere can't reach it by pointing a name of its own at your server.

Keep a copy of `VELROD_ENCRYPTION_KEY` somewhere safe, and back up the database: the key encrypts the SSH key Velrod logs in to your nodes with, and without it Velrod can't read that key. To upgrade, change `VELROD_VERSION`, then run `docker compose pull && docker compose up -d`. An edge build is deleted a week after a newer one replaces it, so pin a release, not an edge digest, to keep running the same image.

Each image is built by this repository's CI and comes with build provenance, an SBOM and a signed attestation. To check where an image came from:

```sh
gh attestation verify oci://ghcr.io/velrod-dev/velrod:0.4.0 --owner velrod-dev
```

To build the image yourself, run `docker buildx build -t velrod .` in this repository.

## Screenshots

<div align="center">
  <h3> Connect Cluster </h3>
  <img src="./.github/images/connect-cluster.png" alt="A cluster as its control plane describes it, while connecting it: its settings, its four Ready nodes and the name Velrod will show it by" width="100%"/>
</div>

<div align="center">
  <h3> Node Checks </h3>
  <img src="./.github/images/cluster-checks.png" alt="A cluster's node checks, with the nodes that need fixing beside Resolve issues, above a live log of every result" width="100%"/>
</div>

<div align="center">
  <h3> Resolve Issues </h3>
  <img src="./.github/images/resolve-issues.png" alt="Picked fixes for a worker, each with what it does and the commands it runs" width="100%"/>
</div>

<div align="center">
  <h3> Setup </h3>
  <img src="./.github/images/setup.png" alt="A finished setup: each node's stages and changes, above the setup log" width="100%"/>
</div>

<div align="center">
  <h3> Upgrade </h3>
  <img src="./.github/images/upgrade.png" alt="Upgrading a cluster from Kubernetes 1.36.8 to 1.37.4: one node at a time or every worker at once, each with its warnings, above what the upgrade does" width="100%"/>
</div>

## License

Velrod is released under the [Apache License 2.0](./LICENSE). Contributions are welcome: fork the repository and open a pull request.
