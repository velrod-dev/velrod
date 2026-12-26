# Prints what each node's kubelet says its Pods' volumes hold, after "=== node" and its name. It runs after prelude.sh, as root
# on the control plane.

for node in $(k get nodes -o 'jsonpath={.items[*].metadata.name}'); do
  echo "=== node $node"
  k get --raw "/api/v1/nodes/$node/proxy/stats/summary" 2>/dev/null || true
done
