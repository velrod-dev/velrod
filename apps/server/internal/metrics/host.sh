#!/bin/bash
# Prints what Velrod reads of the node itself, beyond its kubelet, each under a line "=== name": how long since it
# booted, its load, CPU time, its disks' and physical network interfaces' running totals, and its local filesystems.
# Only reads, as the login's own user, never through sudo.
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

echo '=== uptime'
cat /proc/uptime
echo '=== loadavg'
cat /proc/loadavg
echo '=== stat'
grep -E '^(cpu|btime)' /proc/stat
# Only x86 calls them flags
echo '=== cpuflags'
grep -m1 '^flags' /proc/cpuinfo
# Whole disks and network interfaces a device backs, rather than partitions and virtual ones
echo '=== disks'
for b in /sys/block/*; do [ -e "$b/device" ] && echo "${b##*/}"; done
echo '=== diskstats'
cat /proc/diskstats
echo '=== interfaces'
for i in /sys/class/net/*; do [ -e "$i/device" ] && echo "${i##*/}"; done
echo '=== netdev'
cat /proc/net/dev
# Local filesystems only, giving up rather than hang; mounts the user can't read are left out
echo '=== filesystems'
timeout 5 df -l -B1 --output=source,fstype,size,used,itotal,iused,target \
  -x tmpfs -x devtmpfs -x overlay -x squashfs -x efivarfs -x ramfs -x iso9660 2>/dev/null
true
