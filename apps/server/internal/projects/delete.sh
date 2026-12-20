# Deletes the namespace of environment $environment, $namespace, with everything in it, and waits until it's gone
# unless $wait is no. It runs after prelude.sh. A namespace of that name that isn't the environment's stays as it is.

# The namespace's name and environment, or nothing once it's gone. An assignment of it fails the script when kubectl
# does, so the API server being down never reads as the namespace being gone.
owner() { k get namespace "$namespace" --ignore-not-found -o 'jsonpath={.metadata.name}/{.metadata.labels.velrod\.dev/environment}'; }

found=$(owner)
[ "$found" = "$namespace/$environment" ] || exit 0
k delete namespace "$namespace" --wait=false >/dev/null
[ "$wait" != no ] || exit 0
# A namespace goes once everything in it has, its Pods once they've stopped
for _ in $(seq 300); do
  sleep 2
  found=$(owner)
  [ "$found" = "$namespace/$environment" ] || exit 0
done
echo "the namespace was still being deleted after 10 minutes" >&2
exit 1
