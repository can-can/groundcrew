#!/bin/bash
#
# suites_test.sh: tests which suites scripts/test/suites.sh runs and which it skips. git is
# real, with a small repository that has the real script and the real list of files. docker
# is a fake that writes down its arguments. Run it from the repository root:
#
#   docker run --rm -v "$PWD":/gc:ro bash:3.2 bash -c 'apk add -q git && bash /gc/scripts/test/suites_test.sh'
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp:?}"' EXIT
list="$src/scripts/test/suite-files.txt"
repo="$tmp/repo"
export GIT_CONFIG_GLOBAL="$tmp/gitconfig" GIT_CONFIG_NOSYSTEM=1 FAKE="$tmp/fake" GC_ARTIFACTS="$tmp/out"
git config --global user.name test
git config --global user.email test@example.org
mkdir -p "$tmp/bin" "$FAKE" "$repo"
cat > "$tmp/bin/docker" <<'END2'
#!/bin/sh
echo "$*" >> "$FAKE/docker"
[ "$1" = build ] || exit 0
for context; do :; done
(cd "$context" && find . -type f | sed 's|^\./||' | sort) > "$FAKE/context"
END2
chmod +x "$tmp/bin/docker"
export PATH="$tmp/bin:$PATH"

bad=0
ok() { echo "ok   $1"; }
fail() { echo "FAIL $1"; sed 's/^/     /' "$tmp/log"; bad=1; }
is() { local name="$1"; shift; if "$@"; then ok "$name"; else fail "$name"; fi; }
g() { git -C "$repo" "$@"; }
# put FILE...: makes or changes the files and commits them.
put() {
  local f
  for f in "$@"; do mkdir -p "$repo/$(dirname "$f")"; echo "# change" >> "$repo/$f"; done
  g add -A && g commit -qm "change $*"
}
paths() { awk -v s="$1" '$1 == s { print $2 }' "$list"; }

# main has one commit, with a file in each folder of the list.
git init -q "$repo"
g checkout -q -b main
while read -r path; do
  mkdir -p "$repo/$(dirname "$path")"
  if [ -d "$src/$path" ]; then mkdir -p "$repo/$path"; echo one > "$repo/$path/file"; else cp "$src/$path" "$repo/$path"; fi
done <<< "$(grep -v '^#' "$list" | awk 'NF { print $2 }' | sort -u)"
mkdir -p "$repo/sandbox/internal/broker"
echo one > "$repo/sandbox/internal/broker/broker.go"
cp "$src/scripts/test/shellcheck.txt" "$repo/scripts/test/"
echo sandbox/internal/broker/page/dist/ > "$repo/.gitignore"
g add -A && g commit -qm one
first="$(g rev-parse HEAD)"

# branch [COMMIT]: a new branch. origin/main is COMMIT (the first one).
branch() {
  g checkout -q -f --detach "${1:-$first}" && g clean -fdq
  g update-ref refs/remotes/origin/main "${1:-$first}"
}
all="lint scripts broker others portal pages race mesh"
# suites [ARGUMENT...]: runs the script. "ran" and "skipped" are the names in its output.
suites() {
  : > "$FAKE/docker"
  bash "$repo/scripts/test/suites.sh" "$@" > "$tmp/log" 2>&1
  code=$?
  ran="$(sed -n 's/^\([a-z]*\) exit .*/\1/p' "$tmp/log" | tr '\n' ' ')"; ran="${ran% }"
  skipped="$(sed -n 's/^\([a-z/-]*\) skipped: .*/\1/p' "$tmp/log" | sort | tr '\n' ' ')"; skipped="${skipped% }"
}
# check NAME RAN SKIPPED [TEXT]
check() {
  if [ "$code" = 0 ] && [ "$ran" = "$2" ] && [ "$skipped" = "$3" ] && grep -qF -- "${4:-}" "$tmp/log"; then ok "$1"; return; fi
  fail "$1: exit $code; ran: $ran; skipped: $skipped; or no text: ${4:-}"
}

# The scenarios of the change.
branch; put sandbox/internal/broker/broker.go; suites
check "only broker code: portal, pages, mesh and the image are skipped" "lint scripts broker others race" "mesh pages portal scripts/sandbox-image"
for name in portal pages mesh scripts/sandbox-image; do
  is "the line of $name has the reason and the base" grep -qxF "$name skipped: no change in its files since $first" "$tmp/log"
done
is "a skipped suite starts no container" sh -c '! grep -qE "playwright|npm|meshhost|^build" "$1"' - "$FAKE/docker"

branch; put portal/file; suites
check "a file of the portal: portal and pages run" "lint scripts broker others portal pages race" "mesh scripts/sandbox-image"
branch; put sandbox/pagecheck/file; suites
check "only the page checks: pages runs" "lint scripts broker others pages race" "mesh portal scripts/sandbox-image"
branch; put sandbox/internal/ws/file; suites
check "a package that meshhost uses: mesh runs" "lint scripts broker others race mesh" "pages portal scripts/sandbox-image"
branch; put scripts/test/sandbox_test.sh; suites
check "the test of the image: the image is not skipped" "lint scripts broker others race" "mesh pages portal"
is "the test of the image: docker builds it" grep -q '^build' "$FAKE/docker"

for name in PLAYWRIGHT NODE_IMAGE; do
  branch
  sed "s/^$name := .*/&9/" "$repo/sandbox/Makefile" > "$tmp/Makefile" && cp "$tmp/Makefile" "$repo/sandbox/Makefile"
  g commit -qam "a new version"; suites
  check "a new version of $name: all run" "$all" "" "all suites run: a commit changes sandbox/Makefile"
done
branch; put scripts/test/suites.sh; suites
check "suites.sh changed: all run" "$all" "" "all suites run: a commit changes scripts/test/suites.sh"
branch; put scripts/test/suite-files.txt; suites
check "the list of the files changed: all run" "$all" "" "all suites run: a commit changes scripts/test/suite-files.txt"

# In doubt, all run.
branch; put sandbox/internal/broker/broker.go; g update-ref -d refs/remotes/origin/main; suites
check "no origin/main: all run" "$all" "" "all suites run: git finds no common commit with origin/main"
branch; g checkout -q --orphan other; g commit -qm other; suites
check "no common commit: all run" "$all" "" "all suites run: git finds no common commit with origin/main"
branch; put sandbox/internal/broker/broker.go; echo two >> "$repo/sandbox/internal/broker/broker.go"; suites
check "a change with no commit: all run" "$all" "" "all suites run: there are changes with no commit"
branch; put sandbox/internal/broker/broker.go; echo two > "$repo/new"; suites
check "a new file with no commit: all run" "$all" "" "all suites run: there are changes with no commit"
branch; suites
check "main itself: all run" "$all" "" "all suites run: this commit is on origin/main"
branch; put sandbox/internal/broker/broker.go; mv "$repo/.git" "$tmp/away"; suites
check "no git repository: all run" "$all" "" "all suites run: git cannot read the repository"
mv "$tmp/away" "$repo/.git"
branch; put sandbox/internal/broker/broker.go; put sandbox/internal/broker/broker.go
g branch -qf short HEAD
git clone -q --depth 2 --branch short "file://$repo" "$tmp/short"
git -C "$tmp/short" update-ref refs/remotes/origin/main HEAD~1
mv "$repo" "$tmp/full"; mv "$tmp/short" "$repo"; suites
check "a short history: all run" "$all" "" "all suites run: the history is not complete"
mv "$repo" "$tmp/short"; mv "$tmp/full" "$repo"

# A command that names the suites runs them.
branch; put sandbox/internal/broker/broker.go
suites all
check "the word all: all run" "$all" ""
is "the word all: docker builds the image" grep -q '^build' "$FAKE/docker"
# shellcheck disable=SC2086 # The names are words.
suites $all
check "all names: all run" "$all" ""
suites pages
check "one name: it runs" "pages" ""

# An old origin/main. main gets a commit that changes the portal, and the branch starts
# there. With the old base, a comparison of only the two ends finds no change, because the
# branch changes the portal back.
branch; echo two > "$repo/portal/file"; g commit -qam "main: portal"; second="$(g rev-parse HEAD)"
branch "$second"; echo one > "$repo/portal/file"; g commit -qam "back"
is "the two ends are the same" g diff --quiet "$first" HEAD -- portal
suites
check "the portal changed back, new origin/main: pages runs" "lint scripts broker others portal pages race" "mesh scripts/sandbox-image"
g update-ref refs/remotes/origin/main "$first"; suites
check "the portal changed back, old origin/main: pages runs" "lint scripts broker others portal pages race" "mesh scripts/sandbox-image"
branch "$second"; put sandbox/internal/broker/broker.go; suites
check "only broker code, new origin/main: pages is skipped" "lint scripts broker others race" "mesh pages portal scripts/sandbox-image"
g update-ref refs/remotes/origin/main "$first"; suites
check "only broker code, old origin/main: more suites run, not fewer" "lint scripts broker others portal pages race" "mesh scripts/sandbox-image"

# Changes that are easy to miss.
branch; g mv portal/file sandbox/internal/broker/moved; g commit -qm move; suites
check "a file that moved out of the portal: pages runs" "lint scripts broker others portal pages race" "mesh scripts/sandbox-image"
branch; put "portal/ä \"x\""; suites
check "a file with a strange name: pages runs" "lint scripts broker others portal pages race" "mesh scripts/sandbox-image"
branch; put portal-other/file; suites
check "a folder whose name only starts the same: pages is skipped" "lint scripts broker others race" "mesh pages portal scripts/sandbox-image"
branch; put sandbox/internal/broker/broker.go; side="$(g rev-parse HEAD)"
g checkout -q --detach "$first"; put sandbox/internal/broker/other.go
g merge -q --no-commit "$side" > /dev/null 2>&1; echo three > "$repo/portal/file"; g add -A; g commit -qm merge; suites
check "a change that is only in a merge: pages runs" "lint scripts broker others portal pages race" "mesh scripts/sandbox-image"

# A suite that can be skipped sees only its files, so a file that is missing in the list
# breaks it. In CI and in a release it always runs.
branch; suites all
for name in portal pages mesh; do
  paths "$name" | while read -r path; do
    case "$name:$path" in pages:sandbox/pagecheck) at=/check ;; *) at="/r/$path" ;; esac
    grep -qF -- "-v $repo/$path:$at" "$FAKE/docker" || echo "$name $path"
  done > "$tmp/missing"
  is "the containers of $name get its files" test ! -s "$tmp/missing"
done
is "no container of them gets the whole repository" \
  sh -c '! grep -E "npm|meshhost|playwright" "$1" | grep -qF -- "-v $2:"' - "$FAKE/docker" "$repo"
paths scripts/sandbox-image | while read -r path; do (cd "$repo" && find "$path" -type f); done | sort > "$tmp/want"
is "the build of the image gets its files, and no others" cmp -s "$tmp/want" "$FAKE/context"

# The list and the workflows of this repository.
grep -v '^#' "$list" | awk 'NF { print $1, $2, NF }' | while read -r name path fields; do
  [ "$fields" = 2 ] && [ -e "$src/$path" ] || echo "$path"
  case " $all all scripts/sandbox-image " in *" $name "*) ;; *) echo "$name" ;; esac
done > "$tmp/log"
is "each line has a suite and a path that is there" test ! -s "$tmp/log"
for name in ci release deps-update; do
  file="$src/.github/workflows/$name.yml"
  grep -n 'suite' "$file" > "$tmp/log"
  is "$name.yml has all eight suites" grep -qF "suite: [${all// /, }]" "$file"
  # shellcheck disable=SC2016 # These are the words of the workflow.
  grep -F 'bash scripts/test/suites.sh' "$file" | grep -vF -e 'suites.sh ${{ matrix.suite }}' -e 'suites.sh "$SUITE"' > "$tmp/no-name"
  is "$name.yml gives the name of the suite, so it skips nothing" test ! -s "$tmp/no-name"
done

[ "$bad" = 0 ] && echo "all tests passed" || { echo "some tests failed"; exit 1; }
