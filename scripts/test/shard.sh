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
# With -test.v, the reason of a failure comes before its line "--- FAIL".
grep -hE -B 25 -A 25 -- '^--- FAIL|^panic' "$dir"/log* | grep -vE '^=== |^--- PASS|webfetch:' | head -n 200
result() { cat "$dir"/log* | grep -c "^--- $1"; }
echo "tests $(wc -l < "$dir/all"), passed $(result PASS), failed $(result FAIL), skipped $(result SKIP)"
[ ! -f "$dir/failed" ] && [ "$(result PASS)" -gt 0 ]
