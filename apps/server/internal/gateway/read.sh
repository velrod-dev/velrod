# Prints what the cluster has that bears on public traffic, each under a line "=== name". Runs after prelude.sh, as root
# on the control plane, and changes nothing.

echo '=== version'
k get --raw /version
echo
# Each Node's name, whether it's Ready, whether it's cordoned, and its taints' effects
echo '=== nodes'
k get nodes -o 'jsonpath={range .items[*]}{.metadata.name}{"\t"}{.status.conditions[?(@.type=="Ready")].status}{"\t"}{.spec.unschedulable}{"\t"}{.spec.taints[*].effect}{"\n"}{end}'
# Where the namespace of Velrod's name is, as Terminating while it's being deleted, and whose
echo '=== namespace'
k get namespace velrod-system --ignore-not-found -o 'jsonpath={.status.phase}{"\t"}{.metadata.labels.velrod\.dev/add-on}{"\n"}'
# The mode kube-proxy's config names, empty for its default
echo '=== proxy-mode'
k -n kube-system get configmap kube-proxy --ignore-not-found -o 'jsonpath={.data.config\.conf}' | sed -n 's/^mode: *//p' | tr -d "\"'"
# Where curl is, which what Velrod installs is downloaded with
echo '=== curl'
command -v curl || true
# Whose the Gateway API is, its version, if it says, and when it was made, then which versions of ListenerSets it serves
echo '=== gateway-api'
k get customresourcedefinition gateways.gateway.networking.k8s.io --ignore-not-found \
  -o 'jsonpath={.metadata.name}{"\t"}{.metadata.labels.velrod\.dev/add-on}{"\t"}{.metadata.annotations.gateway\.networking\.k8s\.io/bundle-version}{"\t"}{.metadata.creationTimestamp}{"\n"}'
echo '=== listener-sets'
k get customresourcedefinition listenersets.gateway.networking.k8s.io --ignore-not-found -o 'jsonpath={.spec.versions[?(@.served==true)].name}{"\t"}{.metadata.creationTimestamp}{"\n"}'
# Whose Envoy Gateway's types are, if the cluster has them
echo '=== envoy-gateway'
k get customresourcedefinition envoyproxies.gateway.envoyproxy.io --ignore-not-found -o 'jsonpath={.metadata.name}{"\t"}{.metadata.labels.velrod\.dev/add-on}{"\n"}'
# Whose cert-manager's types are, then its controller: its namespace and version, its arguments and config, and when the
# oldest of its Pods started
echo '=== cert-manager'
k get customresourcedefinition certificates.cert-manager.io --ignore-not-found -o 'jsonpath={.metadata.name}{"\t"}{.metadata.labels.velrod\.dev/add-on}{"\n"}'
echo '=== cert-manager-controller'
controller=$(k get deployments -A -l app.kubernetes.io/component=controller,app.kubernetes.io/name=cert-manager \
  -o 'jsonpath={range .items[*]}{.metadata.namespace}{"\t"}{.metadata.name}{"\t"}{.metadata.labels.app\.kubernetes\.io/version}{"\n"}{end}' | head -n 1)
printf '%s\n' "$controller"
echo '=== cert-manager-config'
if [ -n "$controller" ]; then
  namespace=$(cut -f 1 <<<"$controller") name=$(cut -f 2 <<<"$controller")
  k -n "$namespace" get deployment "$name" -o 'jsonpath={range .spec.template.spec.containers[*].args[*]}{@}{"\n"}{end}'
  for config in $(k -n "$namespace" get deployment "$name" -o 'jsonpath={.spec.template.spec.volumes[*].configMap.name}'); do
    k -n "$namespace" get configmap "$config" --ignore-not-found -o 'jsonpath={.data.*}'
    echo
  done
  echo '=== cert-manager-started'
  k -n "$namespace" get pods -l app.kubernetes.io/component=controller,app.kubernetes.io/name=cert-manager \
    -o 'jsonpath={range .items[*]}{.status.startTime}{"\n"}{end}' | sort | sed -n 1p
fi
# What may answer at ports 80 or 443 of a node, over TCP as public traffic comes: the Services, each with the addresses of
# its load balancer and those it was given, its ports there, and its ports on every node; then such Pods, with their node
echo '=== services'
k get services -A -o 'jsonpath={range .items[*]}{.metadata.namespace}/{.metadata.name}{"\t"}{.status.loadBalancer.ingress[*].ip} {.spec.externalIPs[*]}{"\t"}{.spec.ports[?(@.protocol=="TCP")].port}{"\t"}{.spec.ports[?(@.protocol=="TCP")].nodePort}{"\n"}{end}'
echo '=== host-ports'
k get pods -A --field-selector=status.phase=Running \
  -o 'jsonpath={range .items[*]}{.metadata.namespace}/{.metadata.name}{"\t"}{.spec.nodeName}{"\t"}{.spec.containers[*].ports[?(@.protocol=="TCP")].hostPort}{"\n"}{end}'
