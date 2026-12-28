#!/bin/sh
#
# programs.sh: gets the agent programs of scripts/programs.txt, each one from its
# official address and with a fixed checksum. It needs curl and tar.
#
#   programs.sh FOLDER ARCH [NAME...]   writes FOLDER/usr/local/bin/NAME
#   programs.sh --sizes ARCH            prints the bytes of all downloads
#   programs.sh --list                  prints the names
#
# ARCH is amd64 or arm64. It prints one line for each program: "NAME ok" or "NAME
# failed: CAUSE". A program that fails does not stop the others; then the exit
# code is 1. A download that stopped continues at the next run: its part is in
# FOLDER/.downloads.
set -eu

table="$(dirname "$0")/programs.txt"

case "${1:-}" in
  --list) awk '!/^#/ && NF && !seen[$1]++ { print $1 }' "$table"; exit 0 ;;
  --sizes) awk -v a="$2" '!/^#/ && $2 == a { n += $3 } END { print n + 0 }' "$table"; exit 0 ;;
esac
[ $# -ge 2 ] || { echo "usage: programs.sh FOLDER ARCH [NAME...] | --sizes ARCH | --list" >&2; exit 2; }
folder="$1" arch="$2"
shift 2
awk -v a="$arch" '!/^#/ && $2 == a { ok = 1 } END { exit !ok }' "$table" ||
  { echo "programs: no programs for the processor $arch" >&2; exit 2; }
# shellcheck disable=SC2046 # One word for each name.
[ $# -gt 0 ] || set -- $(sh "$0" --list)

size() { if [ -f "$1" ]; then wc -c < "$1" | tr -d ' '; else echo 0; fi; }

# download gets the file $1 from $4 and looks at its size $2 and its checksum $3. It
# prints the cause when it cannot.
download() {
  tries=1
  while [ "$(size "$1")" -lt "$2" ]; do
    if said="$(curl -fsSL -C - --connect-timeout 20 --speed-limit 1000 --speed-time 60 -o "$1" "$4" 2>&1)"; then break; fi
    case "$said" in *"error: 404"* | *"error: 403"* | *"error: 410"*) tries=4 ;; esac
    if [ "$tries" -ge 4 ]; then
      printf '%s\n' "$said" | tail -n 1
      return 1
    fi
    tries=$((tries + 1))
    sleep $((tries * 3))
  done
  if [ "${#3}" = 64 ]; then has="$(sha256sum "$1")"; else has="$(sha512sum "$1")"; fi
  [ "${has%% *}" != "$3" ] || return 0
  rm -f "$1"
  echo "the checksum of the download is wrong"
  return 1
}

# get puts the program $1 into the folder. The other values are its line in the table.
get() {
  name="$1" bytes="$2" sum="$3" member="$4" address="$5"
  part="$folder/.downloads/$name" program="$folder/usr/local/bin/$name"
  [ ! -x "$program" ] || return 0
  mkdir -p "$folder/.downloads" "$folder/usr/local/bin"
  download "$part" "$bytes" "$sum" "$address" || return 1
  if [ "$member" = - ]; then
    mv "$part" "$program.new"
  else
    tar -xzOf "$part" "$member" > "$program.new" || { echo "the download has no file $member"; return 1; }
    rm -f "$part"
  fi
  chmod 0755 "$program.new"
  mv "$program.new" "$program"
}

result=0
for name in "$@"; do
  # shellcheck disable=SC2046 # The values have no space.
  if cause="$(get "$name" $(awk -v n="$name" -v a="$arch" '!/^#/ && $1 == n && $2 == a { print $3, $4, $5, $6 }' "$table"))"; then
    echo "$name ok"
  else
    echo "$name failed: $cause"
    result=1
  fi
done
rmdir "$folder/.downloads" 2>/dev/null || true
exit "$result"
