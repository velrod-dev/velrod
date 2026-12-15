#!/bin/bash
# Prints a token for Velrod's account that lasts an hour, the API server's address, and the certificate of the CA that
# signs the API server's, each under a line "=== name". Setting the cluster up or connecting it gave the account its
# access; when it's missing, or not at $revision, as in a cluster from an older Velrod, this gives it the access the
# manifest on stdin describes first. Runs as root on the control plane, as kubectl with kubeadm's admin.conf.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

k() { kubectl --kubeconfig /etc/kubernetes/admin.conf --cache-dir /dev/null --request-timeout 10s "$@"; }

manifest=$(cat)
# kubectl get fails when any of the objects is missing
if ! have=$(printf '%s\n' "$manifest" | k get -f - -o 'jsonpath={range .items[*]}{.metadata.annotations.velrod\.dev/revision}{"\n"}{end}' 2>/dev/null | sort -u) ||
  [ "$have" != "$revision" ]; then
  printf '%s\n' "$manifest" | k apply --server-side --field-manager velrod --force-conflicts -f - >/dev/null
fi
echo '=== token'
# kubectl ends neither the token nor the server with a newline
k -n kube-system create token velrod-observer --duration 1h
echo
echo '=== server'
k config view --minify --raw -o 'jsonpath={.clusters[0].cluster.server}'
echo
echo '=== ca'
k config view --minify --raw -o 'jsonpath={.clusters[0].cluster.certificate-authority-data}' | base64 -d
