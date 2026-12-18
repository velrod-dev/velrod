#!/bin/bash
# Prints the certificates the node's kubelet may serve, leaving out the private key one of the files holds too: the
# file its flags or its config name, which kubeadm's name none, then the files it serves from otherwise, its own and
# the one the cluster's CA signs once serverTLSBootstrap is on. Runs as root.
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

pid=$(pidof -s kubelet)
args=$([ -n "$pid" ] && tr '\0' '\n' < "/proc/$pid/cmdline")
# A flag's value, given as --name=value or --name value, the last one winning as it does for the kubelet
flag() { printf '%s\n' "$args" | awk -v f="--$1" '$0 == f { getline; print; next } index($0, f "=") == 1 { print substr($0, length(f) + 2) }' | tail -n 1; }

cert=$(flag tls-cert-file)
if [ -z "$cert" ]; then
  config=$(flag config)
  config=${config:-/var/lib/kubelet/config.yaml}
  cert=$(sed -n 's/^tlsCertFile:[[:space:]]*//p' "$config" 2>/dev/null | tr -d "\"'" | tail -n 1)
  # A relative path in the config is from the config's directory
  case $cert in '' | /*) ;; *) cert=$(dirname "$config")/$cert ;; esac
fi
sed -n '/-----BEGIN CERTIFICATE-----/,/-----END CERTIFICATE-----/p' ${cert:+"$cert"} \
  /var/lib/kubelet/pki/kubelet.crt /var/lib/kubelet/pki/kubelet-server-current.pem 2>/dev/null
true
