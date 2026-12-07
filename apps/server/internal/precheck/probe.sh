#!/bin/bash
# Prints facts about this server for Velrod's pre-checks, one key=value per line. Runs as root and
# changes nothing. Arguments: the kernel options to report (alternatives for a regex), then the hosts
# setup downloads from.
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
kconfig_wanted=$1
shift

say() { printf '%s=%s\n' "$1" "$2"; }

say now "$(date +%s)"

if [ -r /etc/os-release ]; then
  (
    . /etc/os-release
    say os.id "$ID"
    say os.like "$ID_LIKE"
    say os.version "$VERSION_ID"
    say os.codename "${UBUNTU_CODENAME:-$VERSION_CODENAME}"
    say os.name "$PRETTY_NAME"
  )
fi
command -v apt-get >/dev/null && say apt yes
[ -d /run/systemd/system ] && say systemd yes
say glibc "$(getconf GNU_LIBC_VERSION 2>/dev/null)"
say virt "$(systemd-detect-virt --container 2>/dev/null)"
say arch "$(uname -m)"
say kernel "$(uname -r)"
say cgroupfs "$(stat -fc %T /sys/fs/cgroup 2>/dev/null)"

say cpus "$(nproc)"
say memkb "$(awk '/^MemTotal:/ { print $2 }' /proc/meminfo)"
awk 'NR > 1 { print "swap=" $1 " " $3 }' /proc/swaps
# Swap that /etc/fstab turns on at boot, on now or not: an entry whose type, the third field, is swap
grep -Eqs '^[^#[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+swap([[:space:]]|$)' /etc/fstab && say fstabswap yes
df -Pk /var/lib | awk 'NR == 2 { print "disk=" $2 " " $4 " " $6 }'

say hostname "$(hostname)"
say machineid "$(cat /etc/machine-id 2>/dev/null)"
say productuuid "$(cat /sys/class/dmi/id/product_uuid 2>/dev/null)"
# Only interfaces backed by a device: virtual ones such as bridges and veths are made per host anyway
for dev in /sys/class/net/*; do
  [ -e "$dev/device" ] && say mac "${dev##*/} $(cat "$dev/address")"
done
# The SSH server's host keys, type and key, which a cloned server shares with the one it was cloned from
for key in /etc/ssh/ssh_host_*_key.pub; do
  [ -r "$key" ] && awk 'NR == 1 { print "hostkey=" $1 " " $2 }' "$key"
done

ip -o -4 addr show | awk '{ print "addr=" $2 " " $4 ($0 ~ / dynamic / ? " dynamic" : "") }'
ip -4 route show | sed 's/^/route=/'
say defaultsrc "$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p')"
ss -Htlnp | awk '{ print "tcp=" $4 " " $6 }'
ss -Hulnp | awk '{ print "udp=" $4 " " $6 }'

modules=/lib/modules/$(uname -r)
boot_modules=$(systemd-analyze cat-config modules-load.d 2>/dev/null)
for m in br_netfilter overlay; do
  if [ -d "/sys/module/$m" ] || grep -qs "/$m\.ko" "$modules/modules.builtin" "$modules/modules.dep"; then
    say module "$m"
  fi
  [ -d "/sys/module/$m" ] && say loaded "$m"
  # Built in, or listed for systemd-modules-load, which loads modules at boot
  if grep -qs "/$m\.ko" "$modules/modules.builtin" || grep -qx "[[:space:]]*$m[[:space:]]*" <<<"$boot_modules"; then
    say bootmodule "$m"
  fi
done
# Kernel parameters now, and at boot: the last value systemd-sysctl's files give, if any
boot_sysctl=$(systemd-analyze cat-config sysctl.d 2>/dev/null)
for p in net.ipv4.ip_forward net.bridge.bridge-nf-call-iptables net.bridge.bridge-nf-call-ip6tables; do
  say sysctl "$p $(cat "/proc/sys/${p//.//}" 2>/dev/null)"
  say sysctlboot "$p $(sed -nE "s/^[[:space:]]*-?${p//./[./]}[[:space:]]*=[[:space:]]*([^[:space:]]*).*/\1/p" <<<"$boot_sysctl" | tail -n 1)"
done
if [ -r "/boot/config-$(uname -r)" ]; then
  say kconfig.source "/boot/config-$(uname -r)"
  grep -E "^CONFIG_($kconfig_wanted)=" "/boot/config-$(uname -r)" | sed 's/^/kconfig=/'
elif [ -r /proc/config.gz ]; then
  say kconfig.source /proc/config.gz
  zcat /proc/config.gz | grep -E "^CONFIG_($kconfig_wanted)=" | sed 's/^/kconfig=/'
fi

for f in /etc/kubernetes/kubelet.conf /etc/kubernetes/bootstrap-kubelet.conf /etc/kubernetes/admin.conf \
  /etc/kubernetes/pki/ca.crt /etc/kubernetes/manifests/*.yaml; do
  [ -e "$f" ] && say k8sfile "$f"
done
[ -n "$(ls -A /var/lib/etcd 2>/dev/null)" ] && say k8sfile /var/lib/etcd
# Installed is ii, or hi when apt-mark holds it
dpkg-query -W -f='${db:Status-Abbrev} ${Package} ${Version}\n' kubelet kubeadm kubectl cri-tools containerd containerd.io \
  runc docker.io docker-ce cri-o podman-docker 2>/dev/null |
  awk '$1 == "ii" || $1 == "hi" { print "package=" $2 " " $3 } $1 == "hi" { print "held=" $2 }'
for s in /run/containerd/containerd.sock /var/run/crio/crio.sock /var/run/cri-dockerd.sock; do
  [ -S "$s" ] && say socket "$s"
done
[ -n "$(dpkg --audit 2>/dev/null)" ] && say dpkg interrupted

ufw status 2>/dev/null | grep -q '^Status: active' && say firewall ufw
systemctl is-active --quiet firewalld 2>/dev/null && say firewall firewalld
say ntp "$(timedatectl show -p NTPSynchronized --value 2>/dev/null)"
say ntpon "$(timedatectl show -p NTP --value 2>/dev/null)"
say canntp "$(timedatectl show -p CanNTP --value 2>/dev/null)"

# In parallel, so one unreachable host doesn't hold up the rest. Each is looked up once, timed in milliseconds, and
# connected to by address, so a slow lookup can't use up the connection's time limit
for host in "$@"; do
  (
    start=${EPOCHREALTIME/./}
    addrs=$(getent ahostsv4 "$host" 2>/dev/null | awk '$2 == "STREAM" { print $1 }')
    took=$(((${EPOCHREALTIME/./} - start) / 1000))
    [ -z "$addrs" ] && { say reach "$host dns $took"; exit; }
    for addr in $(head -n 2 <<<"$addrs"); do
      timeout 5 bash -c "exec 3<>/dev/tcp/$addr/443" 2>/dev/null && { say reach "$host ok $took"; exit; }
    done
    say reach "$host tcp $took"
  ) &
done
wait
