# Prints how many bytes each volume's folder holds on the node, from their IDs on stdin, as "ID bytes". It reads them at the
# lowest priority, and leaves out what it can't read in time.
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

while read -r id; do
  if held=$(timeout 60 nice -n 19 ionice -c 3 du -sxB1 -- "$folders/$id" 2>/dev/null); then
    echo "$id ${held%%[[:space:]]*}"
  fi
done
true
