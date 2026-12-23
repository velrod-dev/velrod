# Prints, on a node, what listens on ports 80 and 443, and its IPv4 addresses with the links that have them. It fails when
# it can't tell, since ports it says nothing of count as free.
set -e
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
echo '=== listening'
ss -Hltnp '( sport = :80 or sport = :443 )'
echo '=== addresses'
ip -j -4 address show scope global
