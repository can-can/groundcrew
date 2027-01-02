#!/bin/sh
#
# check_test.sh: tests scripts/check.sh with a small Go program. curl is a fake: it gives
# archives in which go is the go of this computer and shellcheck is a fake. git and the Go
# modules are real, so this needs the network: a Go version or a module that check.sh does
# not find on GitHub fails here. Run it from the repository root:
#
#   docker run --rm -v "$PWD":/gc:ro golang:1.26 sh -c 'apt-get -qq update && apt-get -qq install -y jq python3 && sh /gc/scripts/test/check_test.sh'
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'chmod -R u+w "$tmp"; rm -rf "$tmp"' EXIT
export FAKE="$tmp/fake" GC_CHECK_CACHE="$tmp/cache"
repo="$tmp/repo"
real_go="$(go env GOROOT)/bin"
real_git="$(command -v git)"
mkdir -p "$FAKE" "$tmp/bin" "$tmp/go/bin" "$tmp/sc/shellcheck" "$repo/scripts/test" "$repo/sandbox"

# The archives.
for name in go gofmt; do
  printf '#!/bin/sh\nexec "%s/%s" "$@"\n' "$real_go" "$name" > "$tmp/go/bin/$name"
done
cat > "$tmp/sc/shellcheck/shellcheck" <<'END2'
#!/bin/sh
echo "$*" > "$FAKE/shellcheck.args"
[ ! -f "$FAKE/warning" ] || { echo "In install/start.sh line 3: SC2034 (warning): x appears unused."; exit 1; }
END2
chmod +x "$tmp/go/bin/"* "$tmp/sc/shellcheck/shellcheck"
tar -czf "$FAKE/go.tar.gz" -C "$tmp/go" bin
tar -czf "$FAKE/shellcheck.tar.gz" -C "$tmp/sc" shellcheck

cat > "$tmp/bin/curl" <<'END2'
#!/bin/sh
out=/dev/stdout
while [ $# -gt 0 ]; do
  case "$1" in -o) out="$2"; shift ;; https://*) url="$1" ;; esac
  shift
done
echo "$url" >> "$FAKE/net"
[ ! -f "$FAKE/no_net" ] || { echo "curl: (6) Could not resolve host: github.com" >&2; exit 6; }
case "$url" in */go-versions/*) file=go ;; *) file=shellcheck ;; esac
case "$url" in
  https://api.github.com/*/releases/tags/*)
    sum="$(sha256sum "$FAKE/$file.tar.gz" | cut -d ' ' -f 1)"
    tag="${url##*/}"
    for name in "go-${tag%-*}-linux-x64" "go-${tag%-*}-linux-arm64" "shellcheck-$tag.linux.x86_64" "shellcheck-$tag.linux.aarch64"; do
      printf '{"name":"%s.tar.gz","digest":"sha256:%s"}\n' "$name" "$sum"
    done | jq -s '{assets: .}' > "$out" ;;
  *) cat "$FAKE/$file.tar.gz" > "$out"; [ ! -f "$FAKE/damaged" ] || echo x >> "$out" ;;
esac
END2
printf '#!/bin/sh\necho "git $*" >> "$FAKE/net"\nexec "%s" "$@"\n' "$real_git" > "$tmp/bin/git"
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH"

# The versions, the modules and the list are those of this repository.
cp "$src/scripts/check.sh" "$repo/scripts/"
cp "$src/scripts/test/shellcheck.txt" "$repo/scripts/test/"
cp "$src/sandbox/Makefile" "$src/sandbox/go.mod" "$src/sandbox/go.sum" "$repo/sandbox/"
good() {
  printf 'package main\n\nimport _ "filippo.io/age"\n\nfunc main() {\n\thello()\n}\n\nfunc hello() {}\n' > "$repo/sandbox/main.go"
  printf 'package main\n\nimport "testing"\n\nfunc TestHello(t *testing.T) {\n\thello()\n}\n' > "$repo/sandbox/main_test.go"
  rm -f "$FAKE/warning" "$FAKE/no_net" "$FAKE/damaged" "$FAKE/net"
}

bad=0
# check NAME CODE TEXT: runs check.sh. Its output must have TEXT.
check() {
  code=0
  bash "$repo/scripts/check.sh" > "$tmp/out" 2>&1 || code=$?
  if [ "$code" = "$2" ] && grep -qF -- "$3" "$tmp/out"; then echo "ok   $1"; return; fi
  echo "FAIL $1: exit $code, not $2, or no text: $3"
  sed 's/^/     /' "$tmp/out"
  bad=1
}
# is NAME COMMAND...
is() {
  name="$1"; shift
  if "$@"; then echo "ok   $name"; else echo "FAIL $name"; sed 's/^/     /' "$tmp/out"; bad=1; fi
}
no_pass() { ! grep -qE 'passed|: ok' "$tmp/out"; }
one_line() { [ "$(grep -vc '^check: gets ' "$tmp/out")" = 1 ]; }
no_tool() { [ -z "$(find "$GC_CHECK_CACHE" -mindepth 1 -maxdepth 1)" ]; }

good; : > "$FAKE/no_net"
check "no network: it says so" 2 "Could not resolve host"
is "no network: one sentence" one_line
is "no network: not a pass" no_pass
good; : > "$FAKE/damaged"
check "a wrong checksum: it says so" 2 "has a wrong checksum"
is "a wrong checksum: one sentence" one_line
is "a wrong checksum: not a pass" no_pass
is "a wrong checksum: the tool is not kept" no_tool

good
check "no problem: it passes" 0 "check: passed in"
is "no problem: it says that this is not the full test" grep -qF "This is not the full test" "$tmp/out"
is "the first run gets the tools" test -s "$FAKE/net"
is "ShellCheck gets the list of the full tests" \
  test "$(cat "$FAKE/shellcheck.args")" = "-S warning $(tr '\n' ' ' < "$src/scripts/test/shellcheck.txt" | sed 's/ $//')"

good; : > "$FAKE/no_net"
check "the second run passes with no network" 0 "check: passed in"
is "the second run gets nothing" test ! -e "$FAKE/net"

good; sed -i 's/^\thello()/\thelo()/' "$repo/sandbox/main.go"
check "a name that does not exist: file and line" 1 "main.go:6:2: undefined: helo"
is "a name that does not exist: no pass" sh -c '! grep -q passed "$1"' - "$tmp/out"
good; sed -i 's/^\thello()/\thelo()/' "$repo/sandbox/main_test.go"
check "a name that does not exist in a test" 1 "main_test.go:6:2: undefined: helo"
good; sed -i 's/^\thello()/  hello()/' "$repo/sandbox/main.go"
check "a file with a wrong format" 1 "gofmt: these files need a format: main.go"
good; : > "$FAKE/warning"
check "a warning of ShellCheck" 1 "SC2034 (warning)"

good; sed -i 's|^\(filippo.io/age v[^ ]* h1:\)....|\1AAAA|' "$repo/sandbox/go.sum"
rm -rf "$GC_CHECK_CACHE/gopath" "$GC_CHECK_CACHE"/modules-*
chmod -R u+w "$GC_CHECK_CACHE/modules"; rm -rf "$GC_CHECK_CACHE/modules"
check "a module that is not that of go.sum" 2 "checksum mismatch"
is "a module that is not that of go.sum: not a pass" no_pass
cp "$src/sandbox/go.sum" "$repo/sandbox/"
good; echo 'require example.org/new v1.0.0' >> "$repo/sandbox/go.mod"
check "a module with no known place on GitHub" 2 "add it to on_github"

[ "$bad" = 0 ] && echo "all tests passed" || { echo "some tests failed"; exit 1; }
