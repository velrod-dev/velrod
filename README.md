# Velrod | Self-Hosted Kubernetes Platform

<div align="center">

<img src="./.github/images/velrod.svg" alt="logo" width="200"/>

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg?style=for-the-badge)](https://www.apache.org/licenses/LICENSE-2.0)

</div>

**Velrod** is a self-hosted platform for creating and managing Kubernetes clusters on your own servers. Describe a cluster in the web dashboard, with its control plane, its workers and how they're networked, and Velrod sets it up with kubeadm over SSH on apt-based Linux, such as Debian and Ubuntu. Velrod is in early development: today it saves clusters, checks their nodes over SSH, fixes the problems it can, installs each node's container runtime and Kubernetes packages, creates the cluster's control plane with kubeadm, installs Flannel or Cilium as its Pod network and joins the workers, all of which it can roll back, and deletes clusters, rolling their nodes back first if you choose.

## Features

- **Guided cluster creation**: Five steps for the cluster, its network, the control plane and the workers, with a review before anything is saved. Choose Kubernetes 1.37, 1.36 or 1.35, containerd or CRI-O, and Flannel or Cilium. What you enter, and the step you're on, stay in the page's address, so reloading or going back loses nothing.
- **Checks before anything is saved**: Velrod catches Pod and Service networks that overlap or are too small, nodes inside them, repeated names and servers that belong to another cluster, and shows each problem on the field it belongs to.
- **Node checks over SSH**: Creating a cluster starts checking every node for anything that would make setup fail: SSH access and sudo, the system and kernel, cgroups, CPUs, memory and disk, swap, IPv4 forwarding and the kernel modules the network add-on needs, now and after a restart, leftovers from an earlier install, conflicting packages, busy ports, overlapping networks, internet access, name servers that don't answer, clocks and cloned servers. Results come in as they're found, in a live log you can filter, copy and download, which keeps your filter through a reload, and the checks change nothing on the nodes.
- **Fixes for what the checks find**: Resolve issues lists every warning and failure by node. For the ones Velrod can fix, like swap that's on, IPv4 forwarding that's off, br_netfilter that isn't loaded at boot, time sync that's off, an interrupted package install, kubelet, kubeadm and kubectl held at an older release, or a machine ID, host name and SSH host keys copied from a cloned server, it shows the exact commands. Pick the fixes and confirm their commands, and Velrod runs them as root over SSH, restarts a node when a fix needs it, records a node's new host key once it has logged in with it, then checks every node again.
- **Setup in recorded stages**: Once every node passes its checks, and you confirm what it changes, setup installs what kubeadm needs on each node over SSH, in a Packages stage. First the container runtime: the latest containerd and runc from their projects' releases on GitHub, checked against their published SHA-256 sums and set up as containerd's guide does, with its CRI plugin on and the systemd cgroup driver; or CRI-O for the cluster's Kubernetes version. Then kubelet, kubeadm and kubectl from the Kubernetes project's repository, held at the cluster's version so upgrades leave them to kubeadm, with crictl. Each node's stages show as they go, with every change and what it replaced, which is what undoing a setup needs.
- **Control plane with kubeadm**: Once its packages are in, the control plane creates the cluster with kubeadm init, from a config Velrod writes from the cluster's settings: its name, Kubernetes version, Pod and Service networks, DNS domain and control plane endpoint, the node's internal IP, and whether workloads may run on it. The images are pulled first, the join token kubeadm init makes stays out of the log and is deleted, and setup waits for etcd, the API server, the controller manager and the scheduler to be ready. Root can then run kubectl there, with KUBECONFIG=/etc/kubernetes/admin.conf; allow it when you create the cluster, and the SSH user can too, from its own copy of that kubeconfig in ~/.kube/config, which rolling back removes.
- **Pod network**: Setup then installs the cluster's Pod network and waits for the control plane to be Ready, and CoreDNS with it. For Flannel, it applies the manifest of its latest release, with the cluster's Pod network in it. For Cilium, it renders the chart of its latest release with Helm, checked against its published SHA-256 sum and removed once it's done, with IPAM from the cluster's Pod network and Hubble's certificates made in the cluster, so no private key is recorded.
- **Workers join**: Once the control plane and its Pod network are up, each worker joins with kubeadm join, from a config with a join token the control plane creates for them, which stays out of the log, lasts an hour at most and is deleted once they've joined, and the control plane's CA pinned. Setup waits for each worker to be Ready, with no taint keeping Pods off it, then rebalances CoreDNS across the nodes, moving its Pods one at a time. Flannel talks between nodes over the network of the control plane's internal IP, when it has one.
- **Setup rollback**: A finished or failed setup can be rolled back, after you confirm what that undoes. Velrod undoes every change any setup made on each node, newest first: it deletes the Pod network from the cluster, resets the control plane and the workers with kubeadm reset and removes what that leaves, from the iptables rules of kube-proxy and the Pod network to its network links, routing rules, CNI files, mounts and the cluster's images, and puts back the kernel settings the cluster changed, but for any the kernel keeps until the node restarts; it purges the packages setup installed, once apt confirms nothing else needs them, reinstalls the ones it removed at the versions they were, releases its holds, turns off the services it turned on, puts back the files it replaced from the copies it kept, removes the directories it made and the data the container runtime keeps, unless they were there before, and keeps the directories that were. Once every node is as it was, the setup is removed, as if it never ran, and the cluster is ready to set up again. A node that can't be rolled back keeps what's left recorded, and rolling back again picks up from there.
- **Node checks rollback**: Once no setup rests on them, the node checks can be rolled back too, so the cluster shows as never checked. A box in the confirmation says whether the fixes Velrod ran are undone as well, newest first, from what each check found before: it shows each fix's undo commands before anything runs, and which fixes can't be undone, such as finishing an interrupted package install. Velrod even puts back a node's old SSH host keys and goes on recognizing it by them.
- **Deleting clusters**: Each cluster's row on the list has a menu whose Delete deletes it, once nothing runs on its nodes. Choose whether Velrod rolls the nodes back first: it rolls the setup back, then the node checks with the fixes they ran, as their own rollbacks do, and deletes the cluster once every node is back as it was, while the row shows it deleting and the cluster's page follows each rollback. If a node can't be rolled back, the cluster stays, and deleting it again picks up from there. Or delete it from Velrod only, and the cluster keeps running on your nodes.
- **Nodes across clusters**: See every node grouped by its cluster, under what the cluster runs, with each node's role, address and SSH settings. Add a worker to a cluster that isn't set up yet in three steps, with a review before it's saved, and what you enter kept the same way; from a cluster's own Add node, the form opens with that cluster chosen.
- **Its own SSH key**: Velrod creates an Ed25519 key on first start and stores it encrypted. The dashboard shows the one command that authorizes it on a server, for root or a user with passwordless sudo.
- **API**: Everything the dashboard does goes through a REST API described by an OpenAPI contract.

## Running Velrod

Velrod is one image, `ghcr.io/velrod-dev/velrod`, for linux/amd64 and linux/arm64. It runs the API with the dashboard built in, the worker that sets your nodes up, and the database migrations. [`deploy/compose.yaml`](./deploy/compose.yaml) runs all three on one server, with Postgres.

> [!WARNING]
> Velrod has no sign-in yet, and anyone who can reach it can run commands as root on the servers you add. The compose file makes the dashboard listen on 127.0.0.1 only: reach it through an SSH tunnel or a VPN, and never publish the port.

1. On the server, put [`compose.yaml`](./deploy/compose.yaml) in a directory of its own, with a `.env` beside it that only you can read (`chmod 600 .env`):

   ```sh
   # A release, like 0.1.0, or edge for the latest commit on main
   VELROD_VERSION=0.1.0
   # Generate with: openssl rand -hex 24
   POSTGRES_PASSWORD=
   # Generate with: openssl rand -base64 32
   VELROD_ENCRYPTION_KEY=
   ```

2. Start it with `docker compose up -d`. The migrations run first, then the API and the worker.
3. From your own machine, open a tunnel with `ssh -L 8080:127.0.0.1:8080 your-server`, then go to http://localhost:8080. To reach it by a name instead, such as your VPN's name for the server, add the name to `VELROD_ALLOWED_HOSTS` in `.env` (separate several with commas). Velrod's API only answers at localhost, IP addresses and those names, so a page elsewhere can't reach it by pointing a name of its own at your server.

Keep a copy of `VELROD_ENCRYPTION_KEY` somewhere safe, and back up the database: the key encrypts the SSH key Velrod logs in to your nodes with, and without it Velrod can't read that key. To upgrade, change `VELROD_VERSION`, then run `docker compose pull && docker compose up -d`. An edge build is deleted a week after a newer one replaces it, so pin a release, not an edge digest, to keep running the same image.

Each image is built by this repository's CI and comes with build provenance, an SBOM and a signed attestation. To check where an image came from:

```sh
gh attestation verify oci://ghcr.io/velrod-dev/velrod:0.1.0 --owner velrod-dev
```

To build the image yourself, run `docker buildx build -t velrod .` in this repository.

## Screenshots

<div align="center">
  <h3> Clusters </h3>
  <img src="./.github/images/clusters.png" alt="Three clusters with their Kubernetes version, container runtime, CNI and nodes, and a menu button on each row" width="100%"/>
  <img src="./.github/images/delete-cluster.png" alt="The dialog that deletes a cluster, asking whether to roll its nodes back first or delete it from Velrod only" width="100%"/>
</div>

<div align="center">
  <h3> Create Cluster </h3>
  <img src="./.github/images/create-cluster.png" alt="The first step of creating a cluster: its name, Kubernetes version and container runtime" width="100%"/>
  <img src="./.github/images/create-cluster-workers.png" alt="The workers step, with Velrod's SSH key and two workers" width="100%"/>
  <img src="./.github/images/create-cluster-review.png" alt="The review step, summing up the cluster, network, control plane and workers" width="100%"/>
</div>

<div align="center">
  <h3> Cluster </h3>
  <img src="./.github/images/cluster-checks.png" alt="A cluster's node checks: the three nodes that need fixing, named in the status row beside the Resolve issues button, above a log of every result that fills the page" width="100%"/>
  <img src="./.github/images/resolve-issues.png" alt="The Resolve issues dialog at a worker, with an interrupted package install and br_netfilter not loaded, each with a picked fix, what it does and its commands" width="100%"/>
  <img src="./.github/images/resolve-issues-confirm.png" alt="The confirmation before the fixes run as root: each one's commands for the worker, in order, and the restart that follows them" width="100%"/>
  <img src="./.github/images/checks-rollback.png" alt="The confirmation before rolling the node checks back, with the box ticked that undoes the fixes Velrod ran: each node's undo commands, newest first" width="100%"/>
  <img src="./.github/images/setup-confirm.png" alt="The confirmation before setup: what its Packages stage does on every node, as root, from the container runtime to kubelet, kubeadm and kubectl, then what the control plane stage does with kubeadm init, above the Pod network's" width="100%"/>
  <img src="./.github/images/setup.png" alt="A finished setup: both nodes' Packages stage done, the control plane's Control plane and Pod network stages, and the worker's Join stage, open on its one change, above the end of the setup log, where the join token is deleted and CoreDNS rebalanced across the nodes" width="100%"/>
  <img src="./.github/images/setup-rollback.png" alt="The confirmation before rolling setup back: deleting the Pod network, resetting the control plane with kubeadm reset and cleaning up after it, then how each node's other changes are undone, newest first, and that the setup is removed once every node is as it was" width="100%"/>
</div>

<div align="center">
  <h3> Nodes </h3>
  <img src="./.github/images/nodes.png" alt="Nodes grouped by their three clusters, each under its name, what it runs and an Add node button, with every node's role, address and SSH settings" width="100%"/>
</div>

<div align="center">
  <h3> Add Node </h3>
  <img src="./.github/images/add-node-cluster.png" alt="The first step of adding a node: choosing the cluster it joins, each shown with its version, runtime, CNI and nodes" width="100%"/>
  <img src="./.github/images/add-node.png" alt="The node step, with the command that authorizes Velrod's SSH key and the node's name, address and SSH settings" width="100%"/>
</div>

## License

Velrod is released under the [Apache License 2.0](./LICENSE). Contributions are welcome: fork the repository and open a pull request.
