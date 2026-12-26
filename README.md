# Velrod | Self-Hosted Kubernetes Platform

<div align="center">

<img src="./.github/images/velrod.svg" alt="logo" width="200"/>

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg?style=for-the-badge)](https://www.apache.org/licenses/LICENSE-2.0)

</div>

**Velrod** is a self-hosted platform for creating and managing Kubernetes clusters on your own servers. Describe a cluster in the web dashboard, with its control plane, its workers and how they're networked, and Velrod sets it up with kubeadm over SSH on apt-based Linux, such as Debian and Ubuntu. Velrod is in early development: today it checks and fixes nodes, sets clusters up with kubeadm and Flannel or Cilium, connects clusters kubeadm made without it, joins more workers to them later, upgrades them, rolls any of it back, shows how each cluster, node and workload is doing, and deploys apps from their images into projects, with volumes for their data, at your own domains over HTTPS, for the people you invite, each with a role.

## Features

- **Guided cluster creation**: Five steps with a review, for Kubernetes 1.37, 1.36 or 1.35, containerd or CRI-O, and Flannel or Cilium.
- **Connecting existing clusters**: Read a kubeadm cluster from its control plane over SSH, see every reason Velrod can't manage it, and connect it with a login for each node.
- **Node checks over SSH**: Read-only checks for everything that would make kubeadm fail, in a live log.
- **Fixes you approve**: Velrod shows the exact commands for what it can fix, and runs only the ones you pick.
- **Setup in recorded stages**: Runtime and Kubernetes packages, kubeadm init, the Pod network and kubeadm join, with every change recorded.
- **Upgrades**: To the next release the version skew policy allows, one node at a time with drains or every worker at once, after a backup that rolls the whole upgrade back, with your services put back as they last ran.
- **Certificate renewal**: See when a cluster's control plane certificates expire, get told on the Overview from a month before, and renew them with one click, even once they've expired. Its API server is away for some seconds, and the workloads keep running.
- **Public traffic**: Let visitors into a cluster on ports 80 and 443 through the nodes you pick, at the nodes' own addresses, with no load balancer or spare IP address. Velrod makes sure the ports are free, then puts Envoy Gateway and cert-manager in the cluster, or uses the cert-manager that's there, and keeps visitors getting through while it's updated, moved to other nodes or the cluster is upgraded. Turned off, what Velrod put there goes.
- **Domains with automatic HTTPS**: Give a service your own domain, or one Velrod generates, with no deploy: Velrod shows the DNS record to add, gets and renews the certificate, and redirects HTTP to HTTPS.
- **Full rollback**: Undo setup and any upgrades since, or the checks and their fixes, until every node is as it was.
- **Deleting clusters**: Remove a cluster from Velrod only, or roll its nodes back first.
- **Projects**: Each a namespace of its own on a cluster, with Pod Security, resource defaults, network isolation and an admission policy in place, its services and how many run on its card, and the ones you opened last on the Overview.
- **Services from an image**: Name an image and Velrod reads it from its registry as you type, with a login for a private one, then deploys it pinned to its digest. You never write YAML: Velrod renders the Deployment with health checks, rollouts that keep every replica serving, resource limits, a disruption budget and, where the nodes can, a user namespace for root in the container. Ports are reached by name in the project, or on every node's address.
- **Volumes**: Keep what a service writes across its releases, in a folder on a node's disk, with nothing to install in the cluster, or on a disk of one of the cluster's storage classes. Velrod offers one when an image says it keeps data, puts it on the node with the most room or the one you pick, and shows how much it holds. The data stays when the service is deleted, for another to take, and when an upgrade is rolled back; only you delete it, and a node that holds some can't be removed by accident.
- **Releases with automatic rollback**: Each deploy is a numbered release with a live log. A replica that crashes, runs out of memory, can't pull its image or can't be placed fails the deploy with the reason in plain words, and the release before goes back on while its replicas keep running. Any earlier release can be deployed again with its exact image, and a deploy on its way can be cancelled, going back to what ran before.
- **Project canvas**: Each project opens to a canvas of its services in a window of its own, with a rail to its Observability, Logs and Settings. Cards show each service's state, replicas, domains, image, address and latest release; drag them, or move them with the arrow keys or from a card's menu, and where they sit is saved for everyone. Right-click the canvas to add a service, or a card for its releases, metrics, logs, variables, settings, a redeploy, restarting, stopping or starting it, cancelling its deploy or deleting it.
- **Logs**: What every service's replicas print, live, read from their containers through the cluster's API, with what a crashed replica printed before it stopped and its pre-deploy command's output, to filter by service and text; each service's panel shows its own.
- **Observability**: Each service's CPU and memory against what it asks for and its limit, the network traffic it receives and sends, and what it holds on disk, over the last hour to 30 days, with its replicas and restarts.
- **Operating services**: Restart a service's replicas without dropping a request (one with a volume stops for a few seconds), stop it and start it again, and give it a pre-deploy command, such as its migrations, that each deploy runs with its image and variables before any new replica starts, and that stops the deploy when it fails. Each service's Activity says who did what, how each deploy ended, and which replicas crashed or ran out of memory, with how each last stopped.
- **Staged changes**: Settings and variables, pasted as a .env file, change a service's draft, and Deploy changes ships every service's changes together.
- **Clusters**: Each cluster with what it runs and its capacity, its nodes by name with how each is, and Velrod's latest run on it, linking to that run's log.
- **Nodes**: Every node of every cluster in one table, to search, filter and sort by how each is and what it uses now, each with its own page; workers joining a set-up cluster are checked, fixed and set up on their own, at its exact Kubernetes release; any worker can be removed, rolled back first or left as it is.
- **Overview**: The home page says what needs attention, down to the node, then shows every cluster's status, workloads, warnings and CPU and memory over the last hour, each opening to its nodes and what each uses now.
- **Node metrics**: Each node's health, its filesystems and Pods, and charts of its CPU, load, memory, disk space and I/O, network and pressure, read every 15 seconds over SSH: from its kubelet, as a read-only account, and from the node itself, without sudo.
- **Cluster overview**: Each cluster's control plane, nodes, workloads and warnings of the last hour, read once a minute, with each node's CPU and memory over time. These pages and the Nodes table update as Velrod reads.
- **Its own SSH key**: An Ed25519 key, stored encrypted and authorized on a server with one command.
- **Sign-in and roles**: Accounts by invitation link, each an admin, operator or viewer, with reset links for forgotten passwords and a record of who asked for each run.
- **HTTPS built in**: A certificate Velrod makes and keeps for itself, or yours, read again whenever it's renewed.
- **API**: Everything goes through a REST API described by an OpenAPI contract.

## Running Velrod

Velrod is one image, `ghcr.io/velrod-dev/velrod`, for linux/amd64 and linux/arm64. It runs the API with the dashboard built in, the worker that sets your nodes up, and the database migrations. [`deploy/compose.yaml`](./deploy/compose.yaml) runs all three on one server, with Postgres.

On a Linux server with [Docker Engine](https://docs.docker.com/engine/install/), install it with [`deploy/install.sh`](./deploy/install.sh):

```sh
curl -fsSL https://raw.githubusercontent.com/velrod-dev/velrod/main/deploy/install.sh | sudo bash
```

It asks which port to serve Velrod on and the names you reach it at, makes the database password and encryption key, and puts `compose.yaml` and `.env` in `/opt/velrod`. Then it prints the address to open, the fingerprint of Velrod's certificate and the setup code for the first admin. Run it again to upgrade: it keeps your settings, and backs the database up first. `--help` lists its options, such as `--version` and `--dir`; pass them after `bash -s --`.

To set it up by hand instead:

1. On the server, put [`compose.yaml`](./deploy/compose.yaml) in a directory of its own, with a `.env` beside it that only you can read (`chmod 600 .env`):

   ```sh
   # A release, like 0.10.0, or edge for the latest commit on main
   VELROD_VERSION=0.10.0
   # Generate with: openssl rand -hex 24
   POSTGRES_PASSWORD=
   # Generate with: openssl rand -base64 32
   VELROD_ENCRYPTION_KEY=
   ```

2. Start it with `docker compose up -d`. The migrations run first, then the API and the worker.
3. Go to `https://your-server:8443`. Velrod serves HTTPS with a certificate it makes for itself, which your browser warns about once: `docker compose logs api` shows its fingerprint, to check against the one your browser shows before you go on. To reach it by a name, such as your VPN's name for the server, add the name to `VELROD_ALLOWED_HOSTS` in `.env` (separate several with commas). Velrod only answers at localhost, IP addresses and those names, so a page elsewhere can't reach it by pointing a name of its own at your server.
4. Create the first account, an admin, with the setup code from `docker compose logs api`, then invite everyone else from Users. Each invitation is a link you send yourself, as Velrod sends no mail.

Velrod listens on every address the server has. An account can run commands as root on the servers you add, so keep it where only your people reach it, behind a firewall or a VPN. To listen on one address alone, set `VELROD_PORT` to it with the port, like `127.0.0.1:8443`, and reach it through an SSH tunnel.

To serve your own certificate, such as one from Let's Encrypt or your own CA, mount the directory that holds it and its key into the `api` service with a `compose.override.yaml` beside `compose.yaml`, as [`compose.yaml`](./deploy/compose.yaml) shows, and set `VELROD_TLS_CERT_FILE` and `VELROD_TLS_KEY_FILE` to their paths inside the container. Velrod reads them again whenever they change, so a renewal needs no restart. Mount the directory rather than the files, which a renewal replaces, and make the key readable by the container's user, UID 65532.

Anyone who forgets their password gets a reset link from an admin, on the Users page. If you're the only admin, make one on the server with `docker compose exec api /velrod users reset-password you@example.com --url https://your-server:8443`.

Put changes of your own in `compose.override.yaml`, which Compose reads too: the installer replaces `compose.yaml` on each upgrade, and won't while it has changes.

Keep a copy of `VELROD_ENCRYPTION_KEY` somewhere safe, and back up the database: the key encrypts the SSH key Velrod logs in to your nodes with, and without it Velrod can't read that key. To upgrade by hand, change `VELROD_VERSION`, then run `docker compose pull && docker compose up -d`. An edge build is deleted a week after a newer one replaces it, so pin a release, not an edge digest, to keep running the same image.

Before each upgrade, the installer backs the database up to `backups/` beside `compose.yaml`, keeping the last three. The backups leave out the nodes' and Pods' metrics. To go back to one, run these there, then set `VELROD_VERSION` in `.env` to the version in the backup's name and run `docker compose up -d`:

```sh
docker compose stop api worker
docker compose exec -T postgres sh -c 'dropdb -U "$POSTGRES_USER" --force "$POSTGRES_DB" && createdb -U "$POSTGRES_USER" "$POSTGRES_DB"'
docker compose exec -T postgres sh -c 'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --single-transaction' < backups/BACKUP.dump
```

Each image is built by this repository's CI and comes with build provenance, an SBOM and a signed attestation. To check where an image came from:

```sh
gh attestation verify oci://ghcr.io/velrod-dev/velrod:0.10.0 --owner velrod-dev
```

To build the image yourself, run `docker buildx build -t velrod .` in this repository.

## Screenshots

<div align="center">
  <h3> Overview </h3>
  <img src="./.github/images/overview.png" alt="The home page: everything ready, and two clusters, each with its status, nodes, workloads, warnings and CPU and memory over the last hour, opened to its nodes and what each uses now" width="100%"/>
</div>

<div align="center">
  <h3> Project canvas </h3>
  <img src="./.github/images/project-canvas.png" alt="A project's canvas filling its window: two service cards, Edge and Web, each running with its replicas, image, private address and latest release, the project's rail on the left and a dock with Add service and zoom" width="100%"/>
</div>

<div align="center">
  <h3> A service's activity </h3>
  <img src="./.github/images/service-activity.png" alt="A service's panel beside the canvas: Restart and Stop buttons, its address, image, size and pre-deploy command, its two ready replicas, and its Activity, with deploys that were cancelled, one whose pre-deploy command failed, and who did each" width="100%"/>
</div>

<div align="center">
  <h3> Project observability </h3>
  <img src="./.github/images/project-observability.png" alt="A project's Observability: for each service, its state, replicas and restarts, and charts of its CPU and memory against what it asks for and its limit, its network traffic received and sent, and its disk use, over the last hour" width="100%"/>
</div>

<div align="center">
  <h3> Project logs </h3>
  <img src="./.github/images/project-logs.png" alt="A project's Logs: every service's replica lines with time and source, filterable by service and text, following new lines live" width="100%"/>
</div>

<div align="center">
  <h3> Cluster </h3>
  <img src="./.github/images/cluster-overview.png" alt="A cluster's Overview: its control plane, nodes and workloads ready, each node's and workload's CPU and memory over the last hour, and no warnings from Kubernetes in that hour" width="100%"/>
</div>

<div align="center">
  <h3> Node </h3>
  <img src="./.github/images/node-overview.png" alt="A node's Overview: its health and facts, its filesystems, and charts of its CPU, load, memory and disk space over the last hour" width="100%"/>
</div>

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
  <h3> Domains </h3>
  <img src="./.github/images/domains.png" alt="A service's panel beside the canvas: its three domains, each ready with a link, the port it leads to and a certificate from Let's Encrypt, and the service cards with their domains" width="100%"/>
</div>

<div align="center">
  <h3> Volumes </h3>
  <img src="./.github/images/volumes.png" alt="A Postgres service's panel beside the canvas: its volume, mounted at /var/lib/postgresql, with the 91 MiB it holds on worker-1's disk, and its card on the canvas with the same" width="100%"/>
</div>

<div align="center">
  <h3> Upgrade </h3>
  <img src="./.github/images/upgrade.png" alt="Upgrading a cluster from Kubernetes 1.36.8 to 1.37.4: one node at a time or every worker at once, each with its warnings, above what the upgrade does" width="100%"/>
</div>

## License

Velrod is released under the [Apache License 2.0](./LICENSE). Contributions are welcome: fork the repository and open a pull request.
