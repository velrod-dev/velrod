# What every script Velrod runs as root on a control plane starts with, after Velrod defines apply: k, which is kubectl
# with kubeadm's admin.conf, and ensure_account.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

k() { kubectl --kubeconfig /etc/kubernetes/admin.conf --cache-dir /dev/null --request-timeout 10s "$@"; }

# ensure_account gives one of Velrod's accounts its access, from the manifest on stdin, when the cluster's is missing or
# not at revision $1, as in a cluster from an older Velrod
ensure_account() {
  local manifest have
  manifest=$(cat)
  # kubectl get fails when any of the objects is missing
  if ! have=$(printf '%s\n' "$manifest" | k get -f - -o 'jsonpath={range .items[*]}{.metadata.annotations.velrod\.dev/revision}{"\n"}{end}' 2>/dev/null | sort -u) ||
    [ "$have" != "$1" ]; then
    printf '%s\n' "$manifest" | apply >/dev/null
  fi
}
