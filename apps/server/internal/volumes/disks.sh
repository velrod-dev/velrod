# Prints the volumes StorageClasses made for Velrod's claims, and what each node's kubelet says its Pods' volumes hold. It
# runs after prelude.sh, as root on the control plane, and has each such volume kept when its claim goes, which Velrod's own
# deletion alone undoes, and labelled with Velrod's ID of it.

claims=$(k get pvc -A -l velrod.dev/volume -o 'jsonpath={range .items[?(@.spec.storageClassName!="")]}{.metadata.labels.velrod\.dev/volume} {.spec.volumeName}{"\n"}{end}')
while read -r id volume; do
  [ -n "$volume" ] || continue
  k label pv "$volume" --overwrite app.kubernetes.io/managed-by=velrod "velrod.dev/volume=$id" >/dev/null
  k patch pv "$volume" --type merge -p '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}' >/dev/null
  echo "=== disk $id"
  k get pv "$volume" -o json
done <<<"$claims"
[ -n "$claims" ] || exit 0
for node in $(k get nodes -o 'jsonpath={.items[*].metadata.name}'); do
  echo "=== node $node"
  k get --raw "/api/v1/nodes/$node/proxy/stats/summary" 2>/dev/null || true
done
