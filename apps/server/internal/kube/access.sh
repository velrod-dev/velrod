# Prints a token that lasts an hour for $account, one of Velrod's accounts in kube-system, the API server's address, and
# the certificate of the CA that signs the API server's, each under a line "=== name". Runs after prelude.sh, once the
# account has its access.

echo '=== token'
# kubectl ends neither the token nor the server with a newline
k -n kube-system create token "$account" --duration 1h
echo
echo '=== server'
k config view --minify --raw -o 'jsonpath={.clusters[0].cluster.server}'
echo
echo '=== ca'
k config view --minify --raw -o 'jsonpath={.clusters[0].cluster.certificate-authority-data}' | base64 -d
