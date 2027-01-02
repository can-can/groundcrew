#!/bin/sh
#
# shard_test.sh: tests what suites.sh prints when a Go test fails. CI keeps only this
# output, so it must have the reason that the test wrote. The scripts and go are real, with
# a small module. docker is a fake that runs the command here. Run it from the repository
# root:
#
#   docker run --rm -v "$PWD":/gc:ro golang:1.26.12 sh /gc/scripts/test/shard_test.sh
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp:?}"' EXIT
export REPO="$tmp/repo" GC_ARTIFACTS="$tmp/out"
mkdir -p "$tmp/bin" "$REPO/scripts/test" "$REPO/sandbox/internal/broker" "$REPO/sandbox/other"
cp "$src/scripts/test/suites.sh" "$src/scripts/test/shard.sh" "$src/scripts/test/suite-files.txt" "$REPO/scripts/test/"
cp "$src/sandbox/Makefile" "$REPO/sandbox/"
cp "$src/sandbox.Dockerfile" "$REPO/"
cat > "$tmp/bin/docker" <<'END2'
#!/bin/sh
while case "$1" in golang:*) false ;; *) true ;; esac; do shift; done
shift
cd "$REPO/sandbox" && exec "$@"
END2
chmod +x "$tmp/bin/docker"
export PATH="$tmp/bin:$PATH"

bad=0
# has NAME TEXT, hasnot NAME TEXT: look at the output of the last suite.
has() { if grep -qF -- "$2" "$tmp/log"; then echo "ok   $1"; else echo "FAIL $1: no text: $2"; sed 's/^/     /' "$tmp/log"; bad=1; fi; }
hasnot() { if grep -qF -- "$2" "$tmp/log"; then echo "FAIL $1: the text is there: $2"; sed 's/^/     /' "$tmp/log"; bad=1; else echo "ok   $1"; fi; }
suite() { bash "$REPO/scripts/test/suites.sh" "$1" > "$tmp/log" 2>&1; code=$?; }
ends() { if [ "$code" = "$2" ]; then echo "ok   $1"; else echo "FAIL $1: exit $code"; sed 's/^/     /' "$tmp/log"; bad=1; fi; }

printf 'module example.org/m\n\ngo 1.26\n' > "$REPO/sandbox/go.mod"
cat > "$REPO/sandbox/other/other_test.go" <<'END2'
package other

import "testing"

func TestOther(t *testing.T) { t.Fatal("the reason of the other suite") }
END2
cat > "$REPO/sandbox/internal/broker/good_test.go" <<'END2'
package broker

import (
	"log"
	"testing"
)

func TestGood(t *testing.T) { log.Print("error: a noise of a good test"); t.Log("a note of a good test:\n--- FAIL: TestReal") }
END2

suite broker
ends "all tests pass: exit 0" 0
hasnot "all tests pass: no failure" "--- FAIL"

# The reason comes first, then much noise, as in the tests of the jobs.
cat > "$REPO/sandbox/internal/broker/bad_test.go" <<'END2'
package broker

import (
	"log"
	"testing"
)

func TestBad(t *testing.T) {
	t.Errorf("exit 7, log:\nthe last words of the job")
	for range 40 {
		log.Print("a noise of a bad test")
	}
}

func TestParts(t *testing.T) {
	t.Run("good", func(t *testing.T) { t.Log("a note of a good part") })
	t.Run("bad", func(t *testing.T) { t.Error("the reason of the part") })
}

func TestSameTime(t *testing.T) {
	for _, name := range []string{"one", "two"} {
		t.Run(name, func(t *testing.T) { t.Parallel(); t.Error("the reason of " + name) })
	}
}
END2
suite broker
ends "a test fails: exit 1" 1
has "the name of the test" "--- FAIL: TestBad"
has "the reason of the test" "bad_test.go:9: exit 7, log:"
has "the next line of the reason" "the last words of the job"
has "the name of the part" "--- FAIL: TestParts/bad"
has "the reason of the part" "the reason of the part"
has "two parts at the same time: one" "the reason of one"
has "two parts at the same time: two" "the reason of two"
has "the numbers" "tests 4, passed 1, failed 3, skipped 0"
hasnot "no test that passed" "good test"
hasnot "no text that only looks like a failure" "TestReal"
if [ "$(wc -l < "$tmp/log")" -le 62 ]; then echo "ok   the output is short"; else echo "FAIL the output has $(wc -l < "$tmp/log") lines"; bad=1; fi

# The program of the tests ends with no line "--- FAIL".
cat > "$REPO/sandbox/internal/broker/bad_test.go" <<'END2'
package broker

import "testing"

func TestPanic(t *testing.T) {
	done := make(chan bool)
	go func() { panic("the words of the panic") }()
	<-done
}
END2
suite broker
ends "a panic: exit 1" 1
has "the words of the panic" "panic: the words of the panic"
cat > "$REPO/sandbox/internal/broker/bad_test.go" <<'END2'
package broker

import (
	"fmt"
	"os"
	"testing"
)

func TestExit(t *testing.T) { fmt.Println("the last words of the program"); os.Exit(3) }
END2
suite broker
ends "an exit: exit 1" 1
has "the last words of the program" "the last words of the program"
rm "$REPO/sandbox/internal/broker/bad_test.go"

# A suite that runs "go test" with no -v: go writes the reason after the name.
suite others
ends "a different suite: exit 1" 1
has "a different suite: the name" "--- FAIL: TestOther"
has "a different suite: the reason" "other_test.go:5: the reason of the other suite"

[ "$bad" = 0 ] && echo "all tests passed" || { echo "some tests failed"; exit 1; }
