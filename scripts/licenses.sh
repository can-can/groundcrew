#!/bin/sh
#
# licenses.sh: writes the license texts of the parts that a build puts into its
# result. The people who get an image must get these texts too.
#
#   licenses.sh go FILE PROGRAM...   the Go modules of the programs, and Go
#   licenses.sh npm FILE [OPTION...] the npm packages that "npm ls" shows
#
# Each text is in FILE one time, below the names of its parts. A Go module with no
# license file stops the build. An npm package with none is in FILE with the license
# that it names itself.
set -eu

[ $# -ge 2 ] || { echo "usage: licenses.sh go FILE PROGRAM... | npm FILE [OPTION...]" >&2; exit 2; }
kind="$1" file="$2"
shift 2
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/names" "$tmp/texts"
: > "$tmp/none"

# add takes the license files of the part $1 from the folder $2. When there is none,
# its exit code is 1.
add() {
  found=1
  for f in "$2"/*; do
    [ -f "$f" ] || continue
    case "$(basename "$f" | tr '[:lower:]' '[:upper:]')" in
      *.GO | *.JS | *.TS) continue ;;
      LICENSE* | LICENCE* | COPYING* | NOTICE* | PATENTS* | OFL*) ;;
      *) continue ;;
    esac
    sum="$(cksum < "$f" | tr ' ' '-')"
    cp "$f" "$tmp/texts/$sum"
    printf '%s (%s)\n' "$1" "$(basename "$f")" >> "$tmp/names/$sum"
    found=0
  done
  return "$found"
}

case "$kind" in
  go)
    # A program for macOS or Windows can have other modules than for Linux. A module
    # that go.mod takes from a folder is a part of the same source: it has no version.
    for os in linux darwin windows; do
      GOOS="$os" go list -deps -f '{{with .Module}}{{if not (or .Main (and .Replace (not .Replace.Version)))}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' "$@"
    done > "$tmp/list"
    echo "go $(go env GOVERSION) $(go env GOROOT)" >> "$tmp/list"
    ;;
  npm)
    npm ls --all --parseable "$@" 2>/dev/null | tail -n +2 | while read -r dir; do
      [ -f "$dir/package.json" ] || continue
      node -e 'const p = require(process.argv[1] + "/package.json"); console.log(p.name, p.version, process.argv[1], typeof p.license === "string" ? p.license : "")' "$dir"
    done > "$tmp/list"
    ;;
  *) echo "licenses: $kind is not go or npm" >&2; exit 2 ;;
esac
[ -s "$tmp/list" ] || { echo "licenses: the list of the parts is empty" >&2; exit 1; }

sort -u "$tmp/list" | while read -r name version dir license; do
  add "$name $version" "$dir" && continue
  [ "$kind" = npm ] && [ -n "$license" ] || { echo "licenses: $name $version has no license file" >&2; exit 1; }
  echo "$name $version: $license" >> "$tmp/none"
done

mkdir -p "$(dirname "$file")"
{
  if [ -s "$tmp/none" ]; then
    echo "These packages have no license file. They name this license:"
    echo
    cat "$tmp/none"
    echo
  fi
  for names in "$tmp"/names/*; do
    echo "================================================================"
    cat "$names"
    echo "================================================================"
    echo
    cat "$tmp/texts/$(basename "$names")"
    echo
  done
} > "$file"
echo "licenses: $(sort -u "$tmp/list" | grep -c .) parts, $(find "$tmp/names" -type f | grep -c .) texts in $file"
