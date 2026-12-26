# Deletes the folder of volume $id on its node, with everything in it, unless something there still uses it.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# $id is a UUID, which Velrod made sure of; without one, this would be the folder of them all
[[ $id =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]]
if grep -qF "/$id " /proc/self/mountinfo; then
  echo "a container on the node still has it mounted" >&2
  exit 1
fi
rm -rf --one-file-system -- "${folders:?}/$id"
# With the last of them, the node is as it was
rmdir --ignore-fail-on-non-empty -p -- "$folders" 2>/dev/null || true
