#!/bin/bash
#
# check.sh: a quick check in the Linux sandbox of an agent, before it sends a Linux job.
# It runs gofmt, go vet (this compiles the programs and their tests) and ShellCheck, with
# the versions of sandbox/Makefile and the script list of the full tests. It runs no test.
#
#   bash scripts/check.sh
#
# The first time, it gets the tools into $GC_CHECK_CACHE (default ~/.cache/groundcrew-check).
# The exit code is 1 for a problem in the code, and 2 when it could not check.
set -u

repo="$(cd "$(dirname "$0")/.." && pwd)"
cache="${GC_CHECK_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/groundcrew-check}"
started=$(date +%s)
stop() { echo "check: $*. This is not a pass." >&2; exit 2; }

[ "$(uname -s)" = Linux ] || stop "it runs only in a Linux sandbox; on your computer use make -C sandbox check"
case "$(uname -m)" in
  x86_64) go_arch=x64 sc_arch=x86_64 ;;
  aarch64 | arm64) go_arch=arm64 sc_arch=aarch64 ;;
  *) stop "there are no tools for the processor $(uname -m)" ;;
esac
value() { sed -n "s/^$1 := //p" "$repo/sandbox/Makefile"; }
go_version="$(value IMAGE)"; go_version="${go_version#golang:}"
sc_version="$(value SHELLCHECK)"
[ -n "$go_version" ] && [ -n "$sc_version" ] || stop "sandbox/Makefile has no version of Go or ShellCheck"
go="$cache/go-$go_version"
shellcheck="$cache/shellcheck-$sc_version"
mkdir -p "$cache" || stop "it cannot write to $cache"
tmp="$(mktemp -d "$cache/new.XXXXXX")" || stop "it cannot write to $cache"
trap 'chmod -R u+w "$tmp"; rm -rf "$tmp"' EXIT

get() { curl -fsSL --retry 2 --connect-timeout 15 --max-time 300 "$@"; }

# tool NAME FOLDER REPOSITORY TAG FILE STRIP: puts a release file of GitHub into FOLDER.
# GitHub gives the SHA-256 of each file in its API, apart from the file. FOLDER gets its
# name last, so it is always complete.
tool() {
  local name="$1" folder="$2" from="$3" tag="$4" file="$5" strip="$6" sum
  [ ! -d "$folder" ] || return 0
  echo "check: gets $name"
  sum="$(get "https://api.github.com/repos/$from/releases/tags/$tag" 2> "$tmp/err" |
    jq -r --arg f "$file" '.assets[] | select(.name == $f) | .digest // ""' 2>> "$tmp/err")"
  case "$sum" in
    sha256:*) ;;
    *) stop "could not read the checksum of $name from GitHub ($(head -n 1 "$tmp/err"))" ;;
  esac
  get -o "$tmp/$file" "https://github.com/$from/releases/download/$tag/$file" 2> "$tmp/err" ||
    stop "could not download $name from GitHub ($(head -n 1 "$tmp/err"))"
  echo "${sum#sha256:}  $tmp/$file" | sha256sum -c --status ||
    stop "the download of $name has a wrong checksum"
  mkdir "$tmp/tool" && tar -xzf "$tmp/$file" -C "$tmp/tool" --strip-components="$strip" ||
    stop "could not unpack $name"
  mv -T "$tmp/tool" "$folder" 2>/dev/null || [ -d "$folder" ] || stop "it cannot write to $cache"
  rm -rf "${tmp:?}/tool" "${tmp:?}/$file"
}

# The Go project has its archives at go.dev, and a sandbox cannot reach that. GitHub has
# the same Go in actions/go-versions; its tag has a build number after the version.
if [ ! -d "$go" ]; then
  tag="$(git ls-remote --tags --refs https://github.com/actions/go-versions "$go_version-*" 2> "$tmp/err" |
    sed 's|.*refs/tags/||' | sort -V | tail -n 1)"
  [ -n "$tag" ] || stop "could not find Go $go_version on GitHub ($(head -n 1 "$tmp/err"))"
  tool "Go $go_version" "$go" actions/go-versions "$tag" "go-$go_version-linux-$go_arch.tar.gz" 0
fi
tool "ShellCheck $sc_version" "$shellcheck" koalaman/shellcheck "v$sc_version" "shellcheck-v$sc_version.linux.$sc_arch.tar.gz" 1

# No setting of the computer changes the result. GOSUMDB is off because a sandbox cannot
# reach it: go.sum has the checksum of each module, and go checks it.
unset GOROOT GOWORK GOOS GOARCH
export PATH="$go/bin:$PATH" GOPATH="$cache/gopath" GOMODCACHE="$cache/modules" GOCACHE="$cache/build"
export GOENV=off GOTOOLCHAIN=local GOFLAGS=-buildvcs=false GOVCS='*:git' GOSUMDB=off CGO_ENABLED=0
export GOPROXY="file://$cache/proxy,direct"

# A sandbox cannot reach proxy.golang.org or the addresses behind names such as
# golang.org/x. on_github gives the repository of the same module on GitHub.
on_github() {
  case "$1" in
    golang.org/x/*) echo "github.com/golang/${1#golang.org/x/}" ;;
    filippo.io/*) echo "github.com/FiloSottile/${1#filippo.io/}" ;;
    go.yaml.in/yaml/*) echo "github.com/yaml/go-yaml/${1#go.yaml.in/yaml/}" ;;
  esac
}

# module PATH VERSION: gets a module from GitHub and writes it with its own name to the
# folder that GOPROXY has first. Only the name changes, so go.sum is true for the result.
module() {
  local path="$1" version="$2" to from
  to="$cache/proxy/$path/@v"
  [ ! -f "$to/$version.zip" ] || return 0
  from="$(on_github "$path")"
  [ -n "$from" ] || { echo "scripts/check.sh does not know where $path is on GitHub: add it to on_github"; return 1; }
  (cd "$tmp" && GOFLAGS='' GOPROXY=direct go mod download "$from@$version") || return 1
  mkdir -p "$to" && python3 - "$GOMODCACHE/cache/download/$(echo "$from" | sed 's/[A-Z]/!\L&/g')/@v/$version" "$to/$version" "$from@$version/" "$path@$version/" <<'PY'
import os, shutil, sys, zipfile
source, target, old, new = sys.argv[1:]
for end in (".info", ".mod"):
    shutil.copyfile(source + end, target + end)
part = "%s.%d" % (target, os.getpid())
with zipfile.ZipFile(source + ".zip") as a, zipfile.ZipFile(part, "w") as b:
    for name in a.namelist():
        if not name.startswith(old):
            sys.exit("unexpected file in the module: " + name)
        b.writestr(new + name[len(old):], a.read(name))
os.replace(part, target + ".zip")
PY
}

# go.mod and go.sum with no change need no second look.
mark="$cache/modules-$(cat "$repo/sandbox/go.mod" "$repo/sandbox/go.sum" | sha256sum | cut -c 1-16)"
if [ ! -f "$mark" ]; then
  echo "check: gets the Go modules"
  jobs=()
  while read -r path version; do
    module "$path" "$version" > "$tmp/module-${#jobs[@]}" 2>&1 &
    jobs+=("$!")
  done < <(cd "$repo/sandbox" && go mod edit -json | jq -r '.Require[]? | select(.Path | startswith("github.com/") | not) | "\(.Path) \(.Version)"')
  for i in "${!jobs[@]}"; do
    wait "${jobs[$i]}" || stop "could not get a Go module ($(tail -n 1 "$tmp/module-$i"))"
  done
  (cd "$repo/sandbox" && go mod download) > "$tmp/err" 2>&1 ||
    stop "could not get the Go modules ($(grep -m 1 -i 'mismatch' "$tmp/err" || head -n 1 "$tmp/err"))"
  : > "$mark"
fi

# The three checks run at the same time.
format() {
  local files
  files="$(gofmt -l .)" || return 1
  [ -z "$files" ] || { gofmt -d .; echo "gofmt: these files need a format: $files"; return 1; }
}
scripts() {
  local list
  mapfile -t list < "$repo/scripts/test/shellcheck.txt"
  cd "$repo" && "$shellcheck/shellcheck" -S warning "${list[@]}"
}
cd "$repo/sandbox" || stop "there is no folder sandbox"
format > "$tmp/gofmt" 2>&1 & gofmt=$!
go vet ./... > "$tmp/vet" 2>&1 & vet=$!
scripts > "$tmp/shellcheck" 2>&1 & scripts=$!
failed=0
# result NAME PROCESS FILE
result() {
  if wait "$2"; then echo "$1: ok"; return; fi
  failed=1
  cat "$3"
  echo "$1: FAILED"
}
result gofmt "$gofmt" "$tmp/gofmt"
result "go vet" "$vet" "$tmp/vet"
result shellcheck "$scripts" "$tmp/shellcheck"
time="$(($(date +%s) - started)) s"
[ "$failed" = 0 ] || { echo "check: FAILED in $time"; exit 1; }
echo "check: passed in $time. This is not the full test: no test ran, and the module meshhost was not compiled."
echo "Before the evidence: linux-run submit -C . --timeout 90m -- bash scripts/test/suites.sh"
