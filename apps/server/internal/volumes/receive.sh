# Puts the tar archive on stdin, which send.sh made, in volume $id's folder on this node, with the owners, modes and times
# its files had, and returns once it's all on the disk.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
# Nobody on the node but root gets as far as a volume, whatever its service lets others read
umask 077

mkdir -p -- "$folders/$id"
cd -- "$folders/$id"
tar --extract --file=- --numeric-owner --same-owner --preserve-permissions --delay-directory-restore \
  --acls --xattrs --xattrs-include='user.*' --xattrs-include=security.capability
sync --file-system .
