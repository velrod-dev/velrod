# Says whether the volumes whose IDs are on stdin, one a line, could be copied to or from this node: "=== missing" with a
# program that takes and isn't here, "=== disk" with the size of the disk their folders are on and what's free of it, in
# bytes, and "=== held" with a line for each that's here, its ID and how many bytes it holds.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

for program in tar find comm awk sha256sum; do
  command -v "$program" >/dev/null || { echo '=== missing'; echo "$program"; exit 0; }
done
at=$folders
while [ ! -d "$at" ]; do at=$(dirname -- "$at"); done
echo '=== disk'
df -B1 --output=size,avail -- "$at" | tail -n 1
echo '=== held'
while read -r id; do
  [ -d "$folders/$id" ] || continue
  # What its service deletes meanwhile is an error to du, which counts the rest all the same
  held=$(du -sxB1 -- "$folders/$id" 2>/dev/null || true)
  echo "$id ${held%%[[:space:]]*}"
done
