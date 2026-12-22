# Lets Velrod's deployer back into the namespace of environment $environment, $namespace, from its binding on stdin, to
# delete what's in it. It runs after prelude.sh, once the deployer has its access. It prints "=== gone" and makes nothing
# when the cluster has no such namespace, or is deleting it with everything in it, and "=== ready" once the deployer's in.

found=$(k get namespace "$namespace" --ignore-not-found -o 'jsonpath={.metadata.name}/{.metadata.labels.velrod\.dev/environment}/{.status.phase}')
if [ "$found" != "$namespace/$environment/Active" ]; then
  echo '=== gone'
  exit 0
fi
apply >/dev/null
echo '=== ready'
