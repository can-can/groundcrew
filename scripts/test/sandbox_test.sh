#!/bin/sh
#
# sandbox_test.sh: uses each small program that an agent expects in its sandbox, and
# names each one that is missing or does not work. It runs in the sandbox image:
#
#   sandbox_test.sh                 sandbox.Dockerfile runs this at the end of the build,
#                                   so no image comes out without one of the programs
#   sandbox_test.sh --each-missing  as root: hides one program after the other, and looks
#                                   that the test fails with its name, and only with this
#                                   and the programs that need it
#
# The test files are here as text. Only the checks in "needs" use another program of the list.
set -u

programs="python3 pillow file zip unzip xxd ss gh"
# needs PROGRAM: the other program of the list that its check uses.
needs() {
  case "$1" in
    pillow) echo python3 ;;
    zip) echo unzip ;;
  esac
}
# place PROGRAM: its file. Pillow is a library: the folder that python3 imports as PIL.
place() {
  case "$1" in
    pillow) python3 -c 'import os, PIL; print(os.path.dirname(PIL.__file__))' ;;
    *) command -v "$1" ;;
  esac
}
png="iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR42mP4z8AAAAMBAQD3A0FDAAAAAElFTkSuQmCC"
zip="UEsDBBQAAAAIAAAAIQBFs53uCgAAABkAAAAFAAAAYS50eHRLLkotV0jGJLgAUEsBAhQAFAAAAAgAAAAhAEWzne4KAAAAGQAAAAUAAAAAAAAAAAAAAAAAAAAAAGEudHh0UEsFBgAAAAABAAEAMwAAAC0AAAAAAA=="

# An agent reads JSON and changes a file. The standard library is complete, and there is
# no pip: Debian has it in a package of its own.
check_python3() {
  echo '{"name": "new"}' > in.json
  echo "the old text" > text
  python3 -c '
import json, lzma, sqlite3, ssl, urllib.request, zipfile
name = json.load(open("in.json"))["name"]
text = open("text").read()
open("text", "w").write(text.replace("old", name))' || return 1
  [ "$(cat text)" = "the new text" ] || { echo "the file did not change"; return 1; }
  ! python3 -m pip --version >/dev/null 2>&1 || { echo "pip is there"; return 1; }
}
# An agent changes the size of a screenshot and saves it in a smaller format.
check_pillow() {
  echo "$png" | base64 -d > in.png
  python3 -c '
from PIL import Image
picture = Image.open("in.png").convert("RGB").resize((40, 30))
for name, kind in ("out.jpg", "JPEG"), ("out.webp", "WEBP"):
    picture.save(name)
    saved = Image.open(name)
    saved.load()
    assert (saved.format, saved.size) == (kind, (40, 30)), (name, saved.format, saved.size)'
}
check_file() {
  echo "$png" | base64 -d > picture
  file picture | tee out
  grep -q "PNG image data, 1 x 1" out
}
check_zip() {
  mkdir from to && echo "first" > from/a.txt && echo "second" > from/b.txt || return 1
  (cd from && zip -q ../two.zip a.txt b.txt) && unzip -q two.zip -d to || return 1
  [ "$(cat to/a.txt)" = first ] && [ "$(cat to/b.txt)" = second ]
}
check_unzip() {
  echo "$zip" | base64 -d > a.zip
  unzip -q a.zip && [ "$(cat a.txt)" = "crew crew crew crew crew" ]
}
check_xxd() {
  printf 'crew' > four
  xxd four | tee out
  grep -q "^00000000: 6372 6577 .*crew$" out && [ "$(xxd -p four | xxd -r -p)" = crew ]
}
# ss finds a port that is open.
check_ss() {
  node -e '
const server = require("net").createServer().listen(0, "127.0.0.1", () => {
  const port = "127.0.0.1:" + server.address().port;
  let out;
  try { out = require("child_process").execFileSync("ss", ["-Htln"]) + ""; } catch (e) { out = e.message; }
  if (!out.includes(port)) { console.log(out || "no open port"); process.exitCode = 1; }
  server.close();
});'
}

# The wrapper of gh gives the commands that read checks to gh-checks, which runs the real gh.
check_gh() {
  printf '#!/bin/sh\necho "the real gh: $*"\nexit 8\n' > real && chmod +x real
  GC_GH_REAL="$PWD/real" gh pr checks 7 > out 2>&1
  code=$?
  cat out
  [ "$code" = 8 ] && grep -q "^the real gh: pr checks 7$" out && gh --version | grep -q "^gh version"
}

# one PROGRAM: runs its check in an empty folder, and prints one line.
one() {
  dir="$(mktemp -d)"
  if said="$(cd "$dir" && "check_$1" 2>&1)"; then
    echo "ok $1"
  else
    echo "FAIL $1: $(printf '%s\n' "$said" | tail -n 1)"
    failed=1
  fi
  rm -rf "$dir"
}

case "${1:-}" in
  "")
    failed=0
    for p in $programs; do one "$p"; done
    exit "$failed" ;;
  --each-missing)
    bad=0
    for p in $programs; do
      path="$(place "$p")" || { echo "FAIL: $p is not in the image"; exit 1; }
      mv "$path" "$path.hidden"
      if out="$(sh "$0")"; then code=0; else code=$?; fi
      mv "$path.hidden" "$path"
      want="$(for q in $programs; do [ "$q" != "$p" ] && [ "$(needs "$q")" != "$p" ] || echo "$q"; done)"
      names="$(printf '%s\n' "$out" | sed -n 's/^FAIL \([^:]*\):.*/\1/p')"
      if [ "$code" = 1 ] && [ "$names" = "$want" ]; then
        echo "ok: without $p the test ends with 1 and says: $(printf '%s\n' "$out" | grep ^FAIL)"
      else
        echo "FAIL: without $p the test ended with $code and said: $out"
        bad=1
      fi
    done
    exit "$bad" ;;
  *) echo "usage: sandbox_test.sh [--each-missing]" >&2; exit 2 ;;
esac
