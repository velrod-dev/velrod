# Prints what of volume $id's folder on this node the other lacks, as a tar archive, given what have.sh says that has on
# stdin. A line before it says how many bytes are in the files it sends. Nothing may write to the folder meanwhile.
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
sort -z >"$work/have"
cd -- "$folders/$id"
find . -xdev -type f -links 1 -printf '%s %T@ %p\0' | sort -z >"$work/all"
comm -z -23 "$work/all" "$work/have" >"$work/files"
{
  # Folders come first and always, links too, as a file with several names is one only when they come together. A socket is
  # of the process that listens on it, which is gone
  find . -xdev ! -type s ! \( -type f -links 1 \) -print0
  sed -z 's/^[0-9]* [0-9.]* //' "$work/files"
} >"$work/names"
tr '\0\n' '\n ' <"$work/files" | awk '{ sum += $1 } END { printf "%.0f\n", sum }'
tar --create --file=- --format=posix --null --no-recursion --verbatim-files-from --files-from="$work/names" \
  --numeric-owner --sparse --acls --xattrs --xattrs-include='user.*' --xattrs-include=security.capability
