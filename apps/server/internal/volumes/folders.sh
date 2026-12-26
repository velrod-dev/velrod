# Makes the folders of a service's volumes on the node whose disk they're on, from lines on stdin of a volume's ID and
# "made" or "new". One Velrod made before isn't made again: its data was there, and an empty folder in its place would
# start the service without it. It prints "=== missing" with the ID of the first such, or "=== ready".
set -eo pipefail
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
# Nobody on the node but root gets as far as a volume, whatever its service lets others read
umask 077

while read -r id was; do
  [ ! -d "$folders/$id" ] || continue
  if [ "$was" = made ]; then
    echo '=== missing'
    echo "$id"
    exit 0
  fi
  mkdir -p -m 0755 "$folders/$id"
done
echo '=== ready'
