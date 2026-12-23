# Prints a few objects of $types, the kinds a release brings, that something else in the cluster put there: whatever is in
# neither Velrod's own namespace nor a project's. Runs after prelude.sh, as root on the control plane, and changes nothing.

ours=" velrod-system $(k get namespaces -l app.kubernetes.io/managed-by=velrod -o 'jsonpath={.items[*].metadata.name}') "
for type in $types; do
  # A type the cluster doesn't have has no objects
  k get "$type" -A -o 'jsonpath={range .items[*]}{.kind}{"\t"}{.metadata.namespace}{"\t"}{.metadata.name}{"\n"}{end}' 2>/dev/null || true
done | awk -F '\t' -v ours="$ours" '$2 == "" || !index(ours, " " $2 " ")' | sed -n 1,5p
