#!/bin/bash
# Prints what says where the node's kubelet serves its certificate from, each under a line "=== name": its flags, one a
# line, and the path and contents of its config file. Runs as root.
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

pid=$(pidof -s kubelet)
args=$([ -n "$pid" ] && tr '\0' '\n' < "/proc/$pid/cmdline")
# --config, given as --config=path or --config path, kubeadm's file when it's not given
config=$(printf '%s\n' "$args" | awk '$0 == "--config" { getline; print; next } index($0, "--config=") == 1 { print substr($0, 10) }' | tail -n 1)
config=${config:-/var/lib/kubelet/config.yaml}
echo '=== args'
printf '%s\n' "$args"
echo '=== configPath'
echo "$config"
echo '=== config'
cat "$config" 2>/dev/null
true
