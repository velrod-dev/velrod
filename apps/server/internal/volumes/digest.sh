# Prints a digest of what's in volume $id's folder on this node: each file's name, size, owner, mode and how many names it
# has, and each folder's and link's. Two folders that are copies have the same one.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

cd -- "$folders/$id"
{
  find . -xdev -type f -printf 'f %m %U:%G %n %s %p\0'
  find . -xdev ! -type f ! -type s -printf '%y %m %U:%G %l %p\0'
} | sort -z | sha256sum
