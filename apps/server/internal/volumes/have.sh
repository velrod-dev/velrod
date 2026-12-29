# Prints each file of volume $id's folder on this node that a try at copying it here finished, as its size, when it was last
# changed and its name, NUL after each, for send.sh. One it was cut off in is shorter, or was changed as it came. It prints
# nothing when none is here yet.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

[ -d "$folders/$id" ] || exit 0
cd -- "$folders/$id"
find . -xdev -type f -links 1 -printf '%s %T@ %p\0'
