# Makes the claims of a service's volumes in namespace $namespace, each a call of claim that's added after this. It runs
# after prelude.sh, as root on the control plane, and applies what's there already again, which changes nothing.

# claim makes claim $1 and its PersistentVolume $2, empty when a StorageClass is still to make one, from the manifests on
# stdin: the claim's, and the volume's after a line "=== volume". $3 is keep when the volume is one a StorageClass made,
# which stays as it is while the cluster has it, and made when one did that Velrod doesn't know: another in its place would
# start the service without its data, so a claim that's gone isn't made again.
claim() {
  local manifests ours bound going there
  manifests=$(cat)
  going=$(k -n "$namespace" get pvc "$1" --ignore-not-found -o 'jsonpath={.metadata.deletionTimestamp}')
  if [ -n "$going" ]; then
    echo '=== leaving'
    echo "$1"
    exit 0
  fi
  if [ "$3" = made ]; then
    # Read on its own, as in a test a read that fails would pass for a claim that's gone
    there=$(k -n "$namespace" get pvc "$1" --ignore-not-found -o name)
    if [ -z "$there" ]; then
      echo '=== lost'
      echo "$1"
      exit 0
    fi
  fi
  if [ -n "$2" ]; then
    # A volume stays bound to the claim it had, by its UID, which one made again in its place hasn't got
    ours=$(k -n "$namespace" get pvc "$1" --ignore-not-found -o 'jsonpath={.metadata.uid}')
    bound=$(k get pv "$2" --ignore-not-found -o 'jsonpath={.metadata.name} {.spec.claimRef.uid}')
    if [ -n "${bound#* }" ] && [ "${bound#* }" != "$ours" ]; then
      k patch pv "$2" --type json -p '[{"op":"remove","path":"/spec/claimRef/uid"}]' >/dev/null
    fi
    if [ -z "$bound" ] || [ "$3" != keep ]; then
      printf '%s\n' "${manifests#*=== volume}" | apply >/dev/null
    fi
  fi
  printf '%s\n' "${manifests%%=== volume*}" | apply >/dev/null
}
