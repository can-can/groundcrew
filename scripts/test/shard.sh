#!/bin/sh
# shard.sh PACKAGE: runs the Go tests of a package in some parts at the same time
# (SHARDS, default 3). suites.sh starts it in a Go container.
set -u
package=$1; parts=${SHARDS:-3}; dir=$(mktemp -d)
# These tests look at the processes of the container, so they run alone.
alone='^(TestAJobThatDiedIsLost|TestAJobWithNoBrokerIsRemoved|TestCancelStopsTheCommandInTheVM)$'

go test -c -o "$dir/bin" "$package" || exit 1
cd "$package" || exit 1
"$dir/bin" -test.list . | grep '^\(Test\|Example\)' > "$dir/all"
grep -vE "$alone" "$dir/all" > "$dir/together"
part() { "$dir/bin" -test.v -test.timeout 600s -test.run "$2" > "$dir/log$1" 2>&1 || touch "$dir/failed"; }
i=0
while [ "$i" -lt "$parts" ]; do
  names=$(awk -v n="$parts" -v i="$i" 'NR % n == i { printf "%s%s", s, $0; s = "|" }' "$dir/together")
  [ -z "$names" ] || part "$i" "^($names)\$" &
  i=$((i + 1))
done
wait
! grep -qE "$alone" "$dir/all" || part alone "$alone"
# With -test.v, go writes the reason of a failure before its line "--- FAIL", with the output
# of other tests between them. suites.sh shows the lines after "--- FAIL", and CI keeps
# only these. So failures writes each failed test again: its name, what the test said, and
# then the last lines of its other output.
failures() {
  awk '
    function add(list, line, most) { # the last lines of a test, at most this number
      size[list]++; text[list, size[list]] = line; first[list] = size[list] > most ? size[list] - most + 1 : 1
    }
    function show(list, i) { for (i = first[list]; i && i <= size[list]; i++) print text[list, i] }
    function fail(name) { print; show(name " said"); show(name " other"); shown = 1 }
    function finish() {
      if (shown || last == "PASS" || last == "") return
      print "FAIL: the program of the tests ended during " test ", with no result. Its last lines:"; show("end " file)
    }
    FNR == 1 { finish(); file = FILENAME; test = ""; shown = rest = said = parts = 0 }
    { last = $0; add("end " file, $0, 8) }
    rest > 0 { print; rest--; next }
    /^(panic|fatal error): / { print; rest = 25; shown = 1; next }
    /^=== / { test = $3; said = parts = 0; next }
    # The lines of the parts come directly after the line of their test. At a different
    # place, such a line is the text of a test.
    /^--- FAIL: / { fail($3); test = $3; said = 0; parts = 1; next }
    /^--- (PASS|SKIP): / { test = $3; said = parts = 0; next }
    parts && /^ +--- FAIL: / { fail($3); next }
    parts && /^ +--- (PASS|SKIP): / { next }
    { parts = 0 }
    /^    [^ ]+\.go:[0-9]+: / { said = 1; add(test " said", $0, 40); next }
    said && /^        / { add(test " said", $0, 40); next }
    { said = 0; add(test " other", $0, 15) }
    END { finish() }
  ' "$@"
}
failures "$dir"/log* | head -n 200
result() { cat "$dir"/log* | grep -c "^--- $1"; }
echo "tests $(wc -l < "$dir/all"), passed $(result PASS), failed $(result FAIL), skipped $(result SKIP)"
[ ! -f "$dir/failed" ] && [ "$(result PASS)" -gt 0 ]
