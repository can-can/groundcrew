#!/bin/sh
#
# programs_test.sh: tests scripts/programs.sh with a fake curl. Run it in a
# container, from the repository root:
#
#   docker run --rm --network none -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/programs_test.sh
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

# new_case makes a copy of the script with a small table: one, two (packed), three (a
# program with no pack) and four (a program that needs a folder).
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  dir="$tmp/case$cases" out="$tmp/case$cases/out"
  mkdir -p "$dir/scripts"
  cp "$src/scripts/programs.sh" "$dir/scripts/" 2>/dev/null
  rm -f "${FAKE:?}"/*
  for n in one two; do
    mkdir -p "$tmp/pack/package"
    printf '#!/bin/sh\necho %s 1.0\n' "$n" > "$tmp/pack/package/$n"
    tar -czf "$FAKE/$n-1.0.tgz" -C "$tmp/pack" "package/$n"
  done
  mkdir -p "$tmp/pack/package/vendor/x/bin"
  printf '#!/bin/sh\ncat "$(dirname "$(readlink -f "$0")")/../words"\n' > "$tmp/pack/package/vendor/x/bin/four"
  echo "four 1.0" > "$tmp/pack/package/vendor/x/words"
  tar -czf "$FAKE/four-1.0.tgz" -C "$tmp/pack" package/vendor
  printf '#!/bin/sh\necho three 1.0\n' > "$FAKE/three-1.0"
  {
    echo "# name arch version bytes checksum member address"
    echo "one amd64 1.0 $(line "$FAKE/one-1.0.tgz" 512) package/one https://a.example/one-VERSION.tgz"
    echo "two amd64 1.0 $(line "$FAKE/two-1.0.tgz" 512) package/two https://a.example/two-VERSION.tgz"
    echo "three amd64 1.0 $(line "$FAKE/three-1.0" 256) - https://a.example/three-VERSION"
    echo "four amd64 1.0 $(line "$FAKE/four-1.0.tgz" 512) package/vendor/x//bin/four https://a.example/four-VERSION.tgz"
    echo "one arm64 1.0 5 $(printf %0128d 0) package/one https://a.example/other-VERSION.tgz"
  } > "$dir/scripts/programs.txt"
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
