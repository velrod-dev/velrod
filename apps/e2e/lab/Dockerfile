# syntax=docker/dockerfile:1

# What the browser tests run Velrod on: its Postgres, and Kubernetes nodes it logs in to over SSH as it does to servers

# As it is, and named here for Dependabot to find
FROM postgres:18-trixie@sha256:64c8b0d31e4ab6ea665e8426ea406a94bf52de3c05b3a4a8bf713704eefa9328 AS postgres

# Cilium, fetched once rather than by each node of each run. Flannel would need br_netfilter loaded on the host
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS cilium
ARG TARGETARCH
RUN apk add --no-cache crane helm
# Images by tag, as a digest names every platform's build and only one is fetched
RUN helm template cilium oci://quay.io/cilium/charts/cilium --version 1.20.6 --namespace kube-system \
      --set ipam.mode=kubernetes --set hubble.enabled=false --set envoy.enabled=false --set operator.replicas=1 \
      --set image.useDigest=false --set operator.image.useDigest=false > /cilium.yaml \
    && crane pull --platform "linux/$TARGETARCH" $(grep -oE 'quay\.io/cilium/[^" ]+' /cilium.yaml | sort -u) /cilium.tar

# For the kind release start.ts runs, with an SSH server that makes its host keys as it first starts
FROM kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5 AS node
RUN apt-get update \
    && apt-get install -y --no-install-recommends openssh-server \
    && rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_*
COPY <<EOT /etc/systemd/system/ssh.service.d/host-keys.conf
[Service]
ExecStartPre=
ExecStartPre=/usr/bin/ssh-keygen -A
ExecStartPre=/usr/sbin/sshd -t
EOT
# Containers in user namespaces, as Velrod's are, can mount a sysfs only if the node has one kind covers no part of
COPY <<EOT /etc/systemd/system/mnt-sysfs.mount
[Mount]
What=sysfs
Where=/mnt/sysfs
Type=sysfs

[Install]
WantedBy=multi-user.target
EOT
RUN systemctl enable ssh.service mnt-sysfs.mount
COPY --from=cilium /cilium.yaml /cilium.tar /kind/
