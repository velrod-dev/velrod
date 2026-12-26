# Deletes claim $claim of namespace $namespace, and its volume, by Velrod's ID of it, $id: a folder's PersistentVolume, or the
# disk a StorageClass made. It runs after prelude.sh, as root on the control plane. Kubernetes keeps both while a Pod still
# uses them, so it waits a while for them to go, and fails when they don't.

volume=$(k get pv -l "velrod.dev/volume=$id" -o 'jsonpath={.items[*].metadata.name}')
[ -n "$volume" ] || volume=$(k -n "$namespace" get pvc "$claim" --ignore-not-found -o 'jsonpath={.spec.volumeName}')
[ -z "$volume" ] || volume=$(k get pv "$volume" --ignore-not-found -o 'jsonpath={.metadata.name}')
folder=
if [ -n "$volume" ]; then
  folder=$(k get pv "$volume" -o 'jsonpath={.spec.local.path}')
  # Velrod had a disk kept, whatever became of its claim: now it goes with it
  [ -n "$folder" ] || k patch pv "$volume" --type merge -p '{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}' >/dev/null
fi
k -n "$namespace" delete pvc "$claim" --ignore-not-found --wait=false >/dev/null
[ -z "$folder" ] || k delete pv "$volume" --ignore-not-found --wait=false >/dev/null
for _ in $(seq 30); do
  left=$(k -n "$namespace" get pvc "$claim" --ignore-not-found -o name)
  [ -z "$volume" ] || left+=" $(k get pv "$volume" --ignore-not-found -o name)"
  [ -n "${left// /}" ] || exit 0
  sleep 2
done
echo "the cluster still has $(echo $left | sed 's/ / and /') after a minute, as while a replica that uses it is stopping" >&2
exit 1
