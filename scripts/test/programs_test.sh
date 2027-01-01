#!/bin/sh
#
# programs_test.sh: tests scripts/programs.sh with a fake curl. Run it in a
# container, from the repository root. The tar of Alpine and the tar of Debian are
# different, so run it in both:
#
#   docker run --rm --network none --tmpfs /small:size=2m -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/programs_test.sh
#   docker run --rm --network none --tmpfs /small:size=2m -v "$PWD":/gc:ro debian:bookworm-slim sh /gc/scripts/test/programs_test.sh
set -u
src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/net"
export FAKE="$tmp/net" PATH="$tmp/bin:$PATH"

# The fake curl gives the files of $FAKE. The file NAME.cut: the first call gives
# only so many bytes. With -C it continues, as the real curl.
cat > "$tmp/bin/curl" <<'END'
#!/bin/sh
echo "$*" >> "$FAKE/log"
to="" more=0
while [ $# -gt 1 ]; do
  case "$1" in -o) to="$2"; shift ;; -C) more=1; shift ;; esac
  shift
done
name="${1##*/}"
[ -f "$FAKE/$name" ] || { echo "curl: (22) The requested URL returned error: 404" >&2; exit 22; }
have=0
[ "$more" = 0 ] || [ ! -f "$to" ] || have=$(wc -c < "$to")
[ "$have" != 0 ] || : > "$to"
if [ -f "$FAKE/$name.cut" ]; then
  head -c "$(cat "$FAKE/$name.cut")" "$FAKE/$name" > "$to"
  rm "$FAKE/$name.cut"
  echo "curl: (56) Connection reset by peer" >&2
  exit 56
fi
tail -c +$((have + 1)) "$FAKE/$name" >> "$to"
END
printf '#!/bin/sh\n' > "$tmp/bin/sleep"
chmod +x "$tmp/bin/curl" "$tmp/bin/sleep"

fails=0 cases=0
fail() { echo "FAIL: $case_name: $*"; fails=$((fails + 1)); }
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }

# line prints the bytes and the checksum of the file $1.
line() { echo "$(wc -c < "$1" | tr -d ' ') $("sha$2sum" "$1" | cut -d ' ' -f 1)"; }

# pack_four makes the download of four with the files $@, and writes its line in the table.
pack_four() {
  tar -czf "$FAKE/four-1.0.tgz" -C "$tmp/pack" "$@"
  four_line
}
four_line() {
  sed -i '/^four /d' "$dir/scripts/programs.txt"
  echo "four amd64 1.0 $(line "$FAKE/four-1.0.tgz" 512) package/vendor/x//bin/four https://a.example/four-VERSION.tgz" >> "$dir/scripts/programs.txt"
}

# nothing_of: no file of the program $1 is there, also not a part of it.
nothing_of() {
  left="$(find "$out/usr" -name "$1*")"
  [ -z "$left" ] || fail "files of $1 stay: $left"
}

# new_case makes a copy of the script with a small table: one, two (packed), three (a
# program with no pack) and four (a program that needs a folder).
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  dir="$tmp/case$cases" out="$tmp/case$cases/out"
  mkdir -p "$dir/scripts"
  cp "$src/scripts/programs.sh" "$dir/scripts/" 2>/dev/null
  rm -rf "${FAKE:?}"/*
  for n in one two; do
    mkdir -p "$tmp/pack/package"
    printf '#!/bin/sh\necho %s 1.0\n' "$n" > "$tmp/pack/package/$n"
    tar -czf "$FAKE/$n-1.0.tgz" -C "$tmp/pack" "package/$n"
  done
  mkdir -p "$tmp/pack/package/vendor/x/bin"
  printf '#!/bin/sh\ncat "$(dirname "$(readlink -f "$0")")/../words"\n' > "$tmp/pack/package/vendor/x/bin/four"
  echo "four 1.0" > "$tmp/pack/package/vendor/x/words"
  echo '{}' > "$tmp/pack/package/package.json"
  printf '#!/bin/sh\necho three 1.0\n' > "$FAKE/three-1.0"
  {
    echo "# name arch version bytes checksum member address"
    echo "one amd64 1.0 $(line "$FAKE/one-1.0.tgz" 512) package/one https://a.example/one-VERSION.tgz"
    echo "two amd64 1.0 $(line "$FAKE/two-1.0.tgz" 512) package/two https://a.example/two-VERSION.tgz"
    echo "three amd64 1.0 $(line "$FAKE/three-1.0" 256) - https://a.example/three-VERSION"
    echo "one arm64 1.0 5 $(printf %0128d 0) package/one https://a.example/other-VERSION.tgz"
  } > "$dir/scripts/programs.txt"
  # A package of npm has entries only for its files, and none for a folder.
  pack_four package/vendor/x/bin/four package/package.json package/vendor/x/words
}
run() { said="$(sh "$dir/scripts/programs.sh" "$@" 2>"$dir/err")"; code=$?; }
works() { eq "$("$out/usr/local/bin/$1" 2>&1)" "$1 1.0" "the program $1"; }

new_case "all programs"
run "$out" amd64
eq "$code" 0 "exit code"
eq "$said" "one ok
two ok
three ok
four ok" "the output"
works one; works two; works three; works four
eq "$(stat -c %a "$out/usr/local/bin/three")" 755 "the mode"
[ ! -e "$out/.downloads" ] || fail "the downloads stay: $(ls "$out/.downloads")"

new_case "a program with a folder: the archive has no entry for the folder"
[ -z "$(tar -tzf "$FAKE/four-1.0.tgz" | grep '/$')" ] || fail "the archive of the test has a folder"
run "$out" amd64 four
eq "$code $said" "0 four ok" "the output"
works four
eq "$(cat "$out/usr/local/lib/four/words")" "four 1.0" "the other file of the program"
eq "$(ls "$out/usr/local/lib")" four "the folders"

new_case "a program with a folder: the archive has an entry for the folder"
pack_four package
tar -tzf "$FAKE/four-1.0.tgz" | grep -qx 'package/vendor/x/' || fail "the archive of the test has no folder"
run "$out" amd64 four
eq "$code $said" "0 four ok" "the output"
works four

new_case "a program with a folder: the download does not have the program"
pack_four package/package.json package/vendor/x/words
run "$out" amd64 four
eq "$code $said" "1 four failed: the download has no file package/vendor/x//bin/four" "the output"
nothing_of four

new_case "an archive that is broken does not stop the others"
head -c 1000000 /dev/urandom > "$tmp/pack/package/vendor/x/big"
pack_four package/vendor/x/bin/four package/vendor/x/big
head -c 500000 "$FAKE/four-1.0.tgz" > "$FAKE/cut"
mv "$FAKE/cut" "$FAKE/four-1.0.tgz"
four_line
run "$out" amd64 four three
eq "$code" 1 "exit code"
case "$said" in "four failed: the download cannot be unpacked: "?*"
three ok") ;; *) fail "the output: $said" ;; esac
nothing_of four
works three
rm "$tmp/pack/package/vendor/x/big"

# The download fits on the disk, and its files do not. The tar of Debian says then that it
# "Wrote only" a part.
new_case "a full disk leaves no half program"
[ -d /small ] || { echo "programs_test: there is no small disk. Use docker run --tmpfs /small:size=2m" >&2; exit 1; }
out=/small/out
head -c 4000000 /dev/zero > "$tmp/pack/package/vendor/x/big"
pack_four package/vendor/x/bin/four package/vendor/x/big
{ cat "$tmp/pack/package/one"; cat "$tmp/pack/package/vendor/x/big"; } > "$tmp/pack/package/one.big"
mv "$tmp/pack/package/one.big" "$tmp/pack/package/one"
tar -czf "$FAKE/one-1.0.tgz" -C "$tmp/pack" package/one
sed -i "s|^one amd64 .*|one amd64 1.0 $(line "$FAKE/one-1.0.tgz" 512) package/one https://a.example/one-VERSION.tgz|" "$dir/scripts/programs.txt"
run "$out" amd64
eq "$code" 1 "exit code"
for n in one four; do
  printf '%s\n' "$said" | grep -q "^$n failed: the download cannot be unpacked: .*\([Nn]o space left\|Wrote only\)" || fail "the cause of $n: $said"
  nothing_of "$n"
done
# Docker lets no program start on this disk.
for n in two three; do eq "$(sh "$out/usr/local/bin/$n" 2>&1)" "$n 1.0" "the program $n"; done
rm "$tmp/pack/package/vendor/x/big" "$tmp/pack/package/one"

new_case "a second run downloads nothing"
run "$out" amd64
: > "$FAKE/log"
run "$out" amd64
eq "$code" 0 "exit code"
eq "$(cat "$FAKE/log")" "" "the calls"

new_case "only some programs"
run "$out" amd64 three
eq "$said" "three ok" "the output"
[ ! -e "$out/usr/local/bin/one" ] || fail "one is there"

new_case "a wrong checksum"
echo x >> "$FAKE/two-1.0.tgz"
run "$out" amd64
eq "$code" 1 "exit code"
eq "$said" "one ok
two failed: the checksum of the download is wrong
three ok
four ok" "the output"
[ ! -e "$out/usr/local/bin/two" ] || fail "a program with a wrong checksum is there"
[ ! -e "$out/.downloads/two-1.0" ] || fail "the bad download stays"

new_case "an address that is gone does not stop the others"
rm "$FAKE/one-1.0.tgz"
run "$out" amd64
eq "$code" 1 "exit code"
eq "$said" "one failed: curl: (22) The requested URL returned error: 404
two ok
three ok
four ok" "the output"
eq "$(grep -c one-1.0.tgz "$FAKE/log")" 1 "the number of calls"

new_case "a download that stops continues"
echo 20 > "$FAKE/one-1.0.tgz.cut"
run "$out" amd64 one
eq "$said" "one ok" "the output"
works one
eq "$(grep -c one-1.0.tgz "$FAKE/log")" 2 "the number of calls"

new_case "a download of an earlier run continues"
mkdir -p "$out/.downloads"
head -c 30 "$FAKE/one-1.0.tgz" > "$out/.downloads/one-1.0"
run "$out" amd64 one
eq "$said" "one ok" "the output"
works one

new_case "a complete download of an earlier run"
mkdir -p "$out/.downloads"
cp "$FAKE/one-1.0.tgz" "$out/.downloads/one-1.0"
run "$out" amd64 one
eq "$said" "one ok" "the output"
eq "$(cat "$FAKE/log" 2>/dev/null)" "" "the calls"

new_case "the sizes and the names"
run --sizes amd64
eq "$said" "$(($(wc -c < "$FAKE/one-1.0.tgz") + $(wc -c < "$FAKE/two-1.0.tgz") + $(wc -c < "$FAKE/three-1.0") + $(wc -c < "$FAKE/four-1.0.tgz")))" "the sizes"
run --list
eq "$said" "one
two
three
four" "the names"

new_case "a processor that is not in the table"
run "$out" riscv64
eq "$code" 2 "exit code"
eq "$(cat "$dir/err")" "programs: no programs for the processor riscv64" "the text"

# ---- The list of newer versions ----

new_list() { { echo "groundcrew-programs 1"; cat; } > "$dir/list"; }
sum="$(printf %0128d 7)"

new_case "the list: a higher version, and only for this processor"
new_list <<END
note one 2027-01-01 A new thing.
program one amd64 1.10 77 $sum
program two arm64 2.0 77 $sum
END
run --newer "$dir/list" amd64
eq "$said" "one 1.10 77 $sum" "the rows"

new_case "the list: a version that is lower or the same is refused"
printf 'one 1.10 77 %s\n' "$sum" > "$dir/chosen"
new_list <<END
program one amd64 1.9 77 $sum
program two amd64 1.0 77 $sum
END
said="$(GC_PROGRAMS="$dir/chosen" sh "$dir/scripts/programs.sh" --newer "$dir/list" amd64)"
eq "$said" "" "the rows"

new_case "the list: a version that changes the address is refused"
new_list <<END
program one amd64 2.0/../../evil 77 $sum
program two amd64 2.0@evil.example 77 $sum
program three amd64 2.0 77 short
program three amd64 2.0 77 $sum https://evil.example/three
program five amd64 2.0 77 $sum
END
run --newer "$dir/list" amd64
eq "$said" "" "the rows"

new_case "the list: a format that is not known"
printf 'groundcrew-programs 2\nprogram one amd64 2.0 77 %s\n' "$sum" > "$dir/list"
run --newer "$dir/list" amd64
eq "$code" 3 "exit code"
eq "$said" "" "the rows"

new_case "a chosen version comes from the official address"
printf '#!/bin/sh\necho three 1.0\n#\n' > "$FAKE/three-2.0"
echo "three 2.0 $(line "$FAKE/three-2.0" 256)" > "$dir/chosen"
said="$(GC_PROGRAMS="$dir/chosen" sh "$dir/scripts/programs.sh" "$out" amd64 three)"
eq "$said" "three ok" "the output"
eq "$(grep -c 'https://a.example/three-2.0$' "$FAKE/log")" 1 "the address"
eq "$(GC_PROGRAMS="$dir/chosen" sh "$dir/scripts/programs.sh" --rows amd64 | sed -n 's/^three \([^ ]*\) .*/\1/p')" 2.0 "the version"

# ---- The check of a release: each program starts in the sandbox of an installation ----

# The fake docker runs the command in this container. The programs are in $FAKE/sandbox.
cat > "$tmp/bin/docker" <<'END'
#!/bin/sh
echo "docker $*" >> "$FAKE/log"
if [ "$1" = exec ]; then shift 2; exec "$@"; fi
while [ "$1" != sh ]; do shift; done
[ "$2" = groundcrew-sandbox:dev ] || { echo "no image $2" >&2; exit 125; }
shift 2
PATH="$FAKE/sandbox:$PATH" exec sh "$@"
END
chmod +x "$tmp/bin/docker"
new_sandbox() {
  new_case "$1"
  cp "$src/scripts/test/programs_there.sh" "$dir/scripts/" 2>/dev/null
  mkdir -p "$dir/scripts/test" "$FAKE/sandbox"
  mv "$dir/scripts/programs_there.sh" "$dir/scripts/test/"
  for n in one two three four; do printf '#!/bin/sh\n[ "$*" = --version ] && echo "%s 1.0"\n' "$n" > "$FAKE/sandbox/$n"; done
  chmod +x "$FAKE/sandbox/"*
}
there() { said="$(sh "$dir/scripts/test/programs_there.sh" "$@" 2>&1)"; code=$?; }

new_sandbox "the release check: all programs start"
there
eq "$code" 0 "exit code"
eq "$said" "one starts: one 1.0
two starts: two 1.0
three starts: three 1.0
four starts: four 1.0" "the output"
there groundcrew
eq "$code" 0 "exit code of one container"
grep -q '^docker exec groundcrew docker run ' "$FAKE/log" || fail "the image of one container: $(cat "$FAKE/log")"

new_sandbox "the release check: a program that is not there, and one that does not start"
rm "$FAKE/sandbox/four"
printf '#!/bin/sh\necho "no library x" >&2\nexit 127\n' > "$FAKE/sandbox/two"
there
eq "$code" 1 "exit code"
eq "$said" "one starts: one 1.0
FAULT: two does not start: no library x
three starts: three 1.0
FAULT: four is not in the sandbox" "the output"
rm "$tmp/bin/docker"; rm -rf "$FAKE/sandbox"

# The real table: each program for the two processors, with a full checksum.
case_name="the table of the repository"
cases=$((cases + 1))
for arch in amd64 arm64; do
  for n in claude codex agy grok; do
    awk -v n="$n" -v a="$arch" '$1 == n && $2 == a && $4 ~ /^[0-9]+$/ && $4 > 1000000 && ($5 ~ /^[0-9a-f]+$/) && (length($5) == 64 || length($5) == 128) && $7 ~ /^https:.*VERSION/ { ok = 1 } END { exit !ok }' \
      "$src/scripts/programs.txt" || fail "no good line for $n $arch"
  done
done

echo "$cases cases, $fails failures"
[ "$fails" = 0 ]
