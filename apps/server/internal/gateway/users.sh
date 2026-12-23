# Prints a few objects that need a release and that something else in the cluster put there: those of $types, the kinds it
# brings, and the GatewayClasses that ask for $controller, unless that's empty. Something else's are in neither Velrod's
# own namespace nor a project's. Runs after prelude.sh, as root on the control plane, and changes nothing. It fails when it
# can't tell, since what it doesn't find is deleted.

ours=" velrod-system $(k get namespaces -l app.kubernetes.io/managed-by=velrod -o 'jsonpath={.items[*].metadata.name}') "

# list prints the objects of type $1 that $2 picks, as jsonpath picks items
list() {
  local there
  # A type the cluster doesn't have has no objects
  there=$(k get customresourcedefinition "$1" --ignore-not-found -o name)
  [ -z "$there" ] || k get "$1" -A -o 'jsonpath={range .items['"$2"']}{.kind}{"\t"}{.metadata.namespace}{"\t"}{.metadata.name}{"\n"}{end}'
}

{
  for type in $types; do list "$type" '*'; done
  [ -z "$controller" ] || list gatewayclasses.gateway.networking.k8s.io "?(@.spec.controllerName==\"$controller\")"
} | awk -F '\t' -v ours="$ours" '$2 == "" || !index(ours, " " $2 " ")' | sed -n 1,5p
