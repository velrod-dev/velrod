# Deletes what Velrod put in the cluster for services' domains, in its own namespace and in projects', with their
# certificates' keys. Runs after prelude.sh, as root on the control plane.

for type in httproutes.gateway.networking.k8s.io listenersets.gateway.networking.k8s.io certificates.cert-manager.io networkpolicies.networking.k8s.io; do
  # A type the cluster doesn't have has no objects, and Kubernetes' own is always there
  if [ "$type" = networkpolicies.networking.k8s.io ] || [ -n "$(k get customresourcedefinition "$type" --ignore-not-found -o name)" ]; then
    k delete "$type" -A -l velrod.dev/domain --request-timeout 60s
  fi
done
k -n velrod-system delete secrets -l velrod.dev/domain --request-timeout 60s
