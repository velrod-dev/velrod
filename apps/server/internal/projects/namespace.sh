# Makes the namespace of environment $environment, $namespace, ready for services, from the manifest on stdin. It runs
# after prelude.sh, once Velrod's deployer has its access, and applies the manifest again to a namespace Velrod made
# for the environment. It prints "=== taken" and changes nothing when the cluster has a namespace of that name that
# isn't the environment's, and "=== ready" once it's made.

found=$(k get namespace "$namespace" --ignore-not-found -o 'jsonpath={.metadata.name}/{.metadata.labels.velrod\.dev/environment}')
if [ -n "$found" ] && [ "$found" != "$namespace/$environment" ]; then
  echo '=== taken'
  exit 0
fi
apply >/dev/null
# The ServiceAccount controller makes the namespace's default account a moment after the namespace, and no Pod can be
# made there until it has. A namespace whose account comes later works as well, once it has.
for _ in $(seq 10); do
  k -n "$namespace" get serviceaccount default >/dev/null 2>&1 && break
  sleep 1
done
echo '=== ready'
