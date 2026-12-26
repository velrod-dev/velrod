# Has the disks StorageClasses made for the volumes with Velrod's IDs $ids, with commas between, outlive their claims, which
# Velrod's own deletion alone undoes, and labels each with its ID. It prints each disk there is so far as a PersistentVolume,
# after "=== disk" and the ID. It runs after prelude.sh, as root on the control plane.

claims=$(k get pvc -A -l "velrod.dev/volume in ($ids)" -o 'jsonpath={range .items[*]}{.metadata.labels.velrod\.dev/volume} {.spec.volumeName}{"\n"}{end}')
while read -r id volume; do
  [ -n "$volume" ] || continue
  echo "=== disk $id"
  k patch pv "$volume" --type merge -o json -p \
    '{"metadata":{"labels":{"app.kubernetes.io/managed-by":"velrod","velrod.dev/volume":"'"$id"'"}},"spec":{"persistentVolumeReclaimPolicy":"Retain"}}'
done <<<"$claims"
