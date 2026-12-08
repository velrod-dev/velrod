#!/bin/bash
# Prints what connecting a cluster needs from its kubeadm control plane, each read under a line "=== name status" that
# names it and says how its command exited. Runs as root and changes nothing; kubectl keeps no cache.
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

k() { kubectl --kubeconfig /etc/kubernetes/admin.conf --cache-dir /dev/null --request-timeout 10s "$@"; }

section() {
  local name=$1 out status
  shift
  out=$("$@" 2>&1)
  status=$?
  printf '=== %s %d\n%s\n' "$name" "$status" "$out"
}

# Cilium's config, in the namespace its agent runs in, when it runs
cilium_config() {
  local ns
  # items[*], since items[0] fails on an empty list
  ns=$(k get daemonsets -A --field-selector metadata.name=cilium -o 'jsonpath={.items[*].metadata.namespace}') || return
  ns=${ns%% *}
  [ -z "$ns" ] || k -n "$ns" get configmap cilium-config --ignore-not-found -o json
}

section machine-id cat /etc/machine-id
section apt command -v apt-get
section admin.conf test -r /etc/kubernetes/admin.conf
section version k get --raw /version
section kubeadm-config k -n kube-system get configmap kubeadm-config -o 'jsonpath={.data.ClusterConfiguration}'
section nodes k get nodes -o json
section daemonsets k get daemonsets -A -o 'jsonpath={range .items[*]}{.metadata.name}{"\n"}{end}'
section cilium-config cilium_config
