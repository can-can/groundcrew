#!/bin/sh
#
# programs.sh: gets the agent programs of scripts/programs.txt, each one from its
# official address and with a fixed checksum. It needs curl and tar.
#
#   programs.sh FOLDER ARCH [NAME...]   writes FOLDER/usr/local/bin/NAME
#                                       (and FOLDER/usr/local/lib/NAME)
#   programs.sh --sizes ARCH            prints the bytes of all downloads
#   programs.sh --list                  prints the names
#   programs.sh --rows ARCH             prints "NAME VERSION BYTES CHECKSUM" of each one
#   programs.sh --newer LIST ARCH       prints the rows of the file LIST that this
#                                       installation can take: "NAME VERSION BYTES CHECKSUM"
#
# $GC_PROGRAMS can name a file with such rows for one processor. They replace the versions
# of programs.txt. An address always comes from programs.txt.
#
# ARCH is amd64 or arm64. It prints one line for each program: "NAME ok" or "NAME
# failed: CAUSE". A program that fails does not stop the others; then the exit
# code is 1. A download that stopped continues at the next run: its part is in
# FOLDER/.downloads.
set -eu

table="$(dirname "$0")/programs.txt"
chosen="${GC_PROGRAMS:-}"
[ -f "$chosen" ] || chosen=/dev/null

# A row that is not exactly in this form is not used. So a version cannot change the
# address to a different place.
row_check='function good(v, b, s) {
  return v ~ /^[0-9]+([.][0-9]+)+(-[0-9]+)?$/ && length(v) <= 40 && b ~ /^[1-9][0-9]*$/ && length(b) <= 10 &&
    s ~ /^[0-9a-f]+$/ && (length(s) == 64 || length(s) == 128)
}'

# rows prints the table for the processor $1, with the versions of $chosen.
rows() {
  awk -v a="$1" "$row_check"'
    FILENAME != ARGV[2] { if (NF == 4 && good($2, $3, $4)) { v[$1] = $2; b[$1] = $3; s[$1] = $4 } next }
    !/^#/ && $2 == a {
      if ($1 in v) { $3 = v[$1]; $4 = b[$1]; $5 = s[$1] }
      gsub(/VERSION/, $3, $7)
      print $1, $3, $4, $5, $6, $7
    }' "$chosen" "$table"
}

# newer prints the rows of the list $1 for the processor $2 that are higher than the
# version that this installation has. A lower version is never taken.
newer() {
  rows "$2" | awk -v a="$2" "$row_check"'
    function higher(x, y,  i, n, p, q) {
      n = split(x, p, /[.-]/); if (split(y, q, /[.-]/) > n) n = split(y, q, /[.-]/)
      for (i = 1; i <= n; i++) if (p[i] + 0 != q[i] + 0) return p[i] + 0 > q[i] + 0
      return 0
    }
    FILENAME == "-" { has[$1] = $2; next }
    $1 == "program" && $3 == a && NF == 6 && ($2 in has) && !done[$2] && good($4, $5, $6) && higher($4, has[$2]) {
      done[$2] = 1
      print $2, $4, $5, $6
    }' - "$1"
}

case "${1:-}" in
  --list) awk '!/^#/ && NF && !seen[$1]++ { print $1 }' "$table"; exit 0 ;;
  --sizes) rows "$2" | awk '{ n += $3 } END { print n + 0 }'; exit 0 ;;
  --rows) rows "$2" | cut -d ' ' -f 1-4; exit 0 ;;
  --newer)
    # A format that this version does not know: nothing is newer.
    [ "$(head -n 1 "$2")" = "groundcrew-programs 1" ] || { echo "programs: the list has a format that this version does not know" >&2; exit 3; }
    newer "$2" "$3"
    exit 0 ;;
esac
[ $# -ge 2 ] || { echo "usage: programs.sh FOLDER ARCH [NAME...] | --sizes ARCH | --rows ARCH | --newer LIST ARCH | --list" >&2; exit 2; }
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
  name="$1" version="$2" bytes="$3" sum="$4" member="$5" address="$6"
  part="$folder/.downloads/$name" program="$folder/usr/local/bin/$name"
  [ ! -x "$program" ] || return 0
  # A part of a different version is of no use.
  part="$part-$version"
  for other in "$folder/.downloads/$name"-*; do [ "$other" = "$part" ] || rm -f "$other"; done
  mkdir -p "$folder/.downloads" "$folder/usr/local/bin"
  download "$part" "$bytes" "$sum" "$address" || return 1
  case "$member" in
  -) mv "$part" "$program.new" ;;
  *//*)
    # The program finds its other files from its own place, so its name is a link.
    from="${member%%//*}" lib="$folder/usr/local/lib/$name"
    rm -rf "$lib" "$lib.new"
    mkdir -p "$lib.new"
    tar -xzf "$part" -C "$lib.new" "$from" && [ -f "$lib.new/$from/${member#*//}" ] || { rm -rf "$lib.new"; echo "the download has no file $member"; return 1; }
    mv "$lib.new/$from" "$lib"
    rm -rf "$lib.new" "$part"
    chmod 0755 "$lib/${member#*//}"
    ln -s "../lib/$name/${member#*//}" "$program.new"
    mv "$program.new" "$program"
    return 0 ;;
  *)
    tar -xzOf "$part" "$member" > "$program.new" || { echo "the download has no file $member"; return 1; }
    rm -f "$part" ;;
  esac
  chmod 0755 "$program.new"
  mv "$program.new" "$program"
}

result=0
for name in "$@"; do
  # shellcheck disable=SC2046 # The values have no space.
  if cause="$(get $(rows "$arch" | awk -v n="$name" '$1 == n'))"; then
    echo "$name ok"
  else
    echo "$name failed: $cause"
    result=1
  fi
done
rmdir "$folder/.downloads" 2>/dev/null || true
exit "$result"
