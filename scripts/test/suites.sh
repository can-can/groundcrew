#!/bin/bash
#
# suites.sh [all | SUITE...]: runs the full tests of this repository in containers, and
# prints one line for each suite and the failures. The suites are:
#
#   lint     gofmt, staticcheck, govulncheck
#   scripts  the tests of the install, update and join scripts, the small programs of
#            the sandbox image, and shellcheck
#   broker   the Go tests of the broker, in parts at the same time
#   others   the other Go tests
#   portal   types, format, rules and unit tests of the portal
#   pages    the browser checks of the portal
#   race     all Go tests with the race detector
#   mesh     the module meshhost
#
# With no name, it skips a suite when the branch changed none of its files
# (suite-files.txt), and says so in the line of the suite. In doubt, it runs all. "all"
# and names skip nothing: CI and the release give names.
#
# It needs only bash and Docker. The logs and the pictures of the portal go to
# $GC_ARTIFACTS (a job of linux-run gives this folder), or to a new folder. The exit
# code is 1 when a suite failed. An agent runs it with:
#
#   linux-run submit -C . --timeout 90m -- bash scripts/test/suites.sh
set -u

repo="$(cd "$(dirname "$0")/../.." && pwd)"
out="${GC_ARTIFACTS:-$(mktemp -d)}/tests"
mkdir -p "$out"
# The versions are those of sandbox/Makefile.
value() { sed -n "s/^$1 := //p" "$repo/sandbox/Makefile"; }
go_image="$(value IMAGE)"; mesh_image="$(value MESH_IMAGE)"; playwright="$(value PLAYWRIGHT)"
node_image="$(value NODE_IMAGE)"; staticcheck="$(value STATICCHECK)"; govulncheck="$(value GOVULNCHECK)"; shellcheck="$(value SHELLCHECK)"
debian_image="$(sed -n 's/^FROM \(debian:[^ ]*\) AS programs$/\1/p' "$repo/sandbox.Dockerfile")"
page_image="mcr.microsoft.com/playwright:v$playwright-noble"
# The containers of a job have its ID in their name, so a different job on this
# machine can run the same script.
label="gc-tests-${GC_JOB_ID:-$$}"

# files SUITE: the files and folders that a suite uses, one on each line.
files() { awk -v suite="$1" '$1 == suite { print $2 }' "$repo/scripts/test/suite-files.txt"; }
# mounts SUITE: the options that give a container only these files.
mounts() {
  local path
  mounts=()
  while read -r path; do mounts+=(-v "$repo/$path":"/r/$path"); done < <(files "$1")
}

# find_base finds $base, the commit of origin/main on which the branch starts. $why is the
# reason to run all suites, or empty.
find_base() {
  local changes path
  base='' why=''
  if ! changes="$(git -C "$repo" status --porcelain --untracked-files=all 2>/dev/null)"; then
    why="git cannot read the repository"
  elif [ -n "$changes" ]; then
    why="there are changes with no commit"
  elif [ "$(git -C "$repo" rev-parse --is-shallow-repository)" != false ]; then
    why="the history is not complete"
  elif ! base="$(git -C "$repo" merge-base refs/remotes/origin/main HEAD 2>/dev/null)"; then
    why="git finds no common commit with origin/main"
  elif [ "$base" = "$(git -C "$repo" rev-parse HEAD)" ]; then
    why="this commit is on origin/main"
  else
    while read -r path; do
      [ -n "$why" ] || same "$path" || why="a commit changes $path"
    done < <(files all)
  fi
}
# same PATH...: true when no commit after $base touched these files. It looks at each
# commit, and not only at the two ends. An old origin/main gives an older base, so more
# commits: then more suites can run, but never fewer.
same() {
  local touched
  touched="$(
    set -o pipefail
    git -C "$repo" rev-list "$base..HEAD" |
      git -C "$repo" --literal-pathspecs diff-tree --stdin -m -r --root --no-commit-id --name-only -- "$@"
  )" && [ -z "$touched" ]
}
# skipped SUITE: true, with a line for the output, when the suite has nothing new to test.
skipped() {
  local path list=()
  [ -n "$base" ] && [ -z "$why" ] || return 1
  while read -r path; do list+=("$path"); done < <(files "$1")
  [ "${#list[@]}" -gt 0 ] && same "${list[@]}" || return 1
  echo "$1 skipped: no change in its files since $base"
}

# On Linux the files are not of root, the user in the container. Then git gives go no
# information about the commit, and "go list" fails without this flag.
in_go() { docker run --init --rm --name "$label-go" -e GOFLAGS=-buildvcs=false -v "$repo":/r -w /r/sandbox -v gc-gomod:/go/pkg/mod -v gc-gocache:/root/.cache/go-build "$go_image" "$@"; }
in_mesh() { mounts mesh; docker run --init --rm --name "$label-go" -e GOFLAGS=-buildvcs=false "${mounts[@]}" -w /r/sandbox/meshhost -v gc-gomod:/go/pkg/mod -v gc-gocache127:/root/.cache/go-build "$mesh_image" "$@"; }

# part NAME COMMAND...: runs one part of a suite, with its own log.
part() {
  local name="$1" code fails
  shift
  "$@" > "$out/$suite-$name.log" 2>&1
  code=$?
  echo "part $name exit $code: $(tail -n 1 "$out/$suite-$name.log" | cut -c 1-200)"
  if [ "$code" != 0 ]; then
    fails="$(grep -E '^FAIL|^--- FAIL|Error:|error:' "$out/$suite-$name.log" | head -n 40)"
    if [ -n "$fails" ]; then
      printf '%s\n' "$fails"
    else
      tail -n 30 "$out/$suite-$name.log"
    fi
  fi
  return "$code"
}
# parts waits for the parts that run in the background.
parts() {
  local bad=0 job
  for job in $(jobs -p); do wait "$job" || bad=1; done
  return "$bad"
}

# sandbox_image builds the public part of the sandbox image, and uses its programs with
# the rights of an agent: no root, no capabilities, no network. The build gets only the
# files of suite-files.txt.
sandbox_image() {
  local image="$label-sandbox" code=0 context
  context="$(mktemp -d)" || return 1
  (set -o pipefail; files scripts/sandbox-image | tar -C "$repo" -cf - -T - | tar -C "$context" -xpf -) &&
    docker build --target public -t "$image" -f "$context/sandbox.Dockerfile" "$context" || code=1
  rm -rf "${context:?}"
  [ "$code" = 0 ] || return 1
  local test=(-v "$repo/scripts/test/sandbox_test.sh":/sandbox_test.sh:ro --network none "$image" sh /sandbox_test.sh)
  docker run --rm --cap-drop ALL --security-opt no-new-privileges "${test[@]}" &&
    docker run --rm --user 0 "${test[@]}" --each-missing || code=1
  docker rmi "$image" >/dev/null
  return "$code"
}

scripts() {
  local shell_files
  # A Mac has bash 3.2, which has no mapfile.
  IFS=$'\n' read -r -d '' -a shell_files < "$repo/scripts/test/shellcheck.txt"
  local on=(docker run --rm -v "$repo":/gc:ro)
  part onboard "${on[@]}" alpine:3 sh /gc/scripts/test/onboard_test.sh &
  part helper "${on[@]}" --tmpfs /small:size=2m alpine:3 sh /gc/scripts/test/helper_test.sh &
  part helper-bash32 "${on[@]}" --tmpfs /small:size=2m bash:3.2 bash -c 'apk add -q git jq; ln -sf /usr/local/bin/bash /bin/sh; sh /gc/scripts/test/helper_test.sh' &
  # shellcheck disable=SC2016
  part onboard-bash32 "${on[@]}" bash:3.2 bash -c 'apk add -q git jq; ln -sf /usr/local/bin/bash /bin/sh; sh /gc/scripts/test/onboard_test.sh' &
  part setup "${on[@]}" alpine:3 sh /gc/scripts/test/setup_test.sh &
  part catalog "${on[@]}" --network none -w /gc "$node_image" node --test scripts/catalog.test.mjs &
  part gate "${on[@]}" alpine:3 sh -c 'apk add -q git nodejs && node --test /gc/scripts/test/gate_test.mjs' &
  # The tar of Alpine (the install) and the tar of Debian (sandbox.Dockerfile) are different.
  part programs "${on[@]}" --network none --tmpfs /small:size=2m alpine:3 sh /gc/scripts/test/programs_test.sh &
  part programs-debian "${on[@]}" --network none --tmpfs /small:size=2m "$debian_image" sh /gc/scripts/test/programs_test.sh &
  part release "${on[@]}" --network none alpine:3 sh /gc/scripts/test/release_test.sh &
  part release-sh "${on[@]}" alpine:3 sh -c 'apk add -q git && sh /gc/scripts/test/release_sh_test.sh' &
  part start "${on[@]}" --network none alpine:3 sh /gc/scripts/test/start_test.sh &
  part install "${on[@]}" --network none alpine:3 sh /gc/scripts/test/install_test.sh &
  # shellcheck disable=SC2016
  part install-bash32 "${on[@]}" --network none bash:3.2 bash -c 'ln -sf /usr/local/bin/bash /bin/sh; sh /gc/scripts/test/install_test.sh' &
  part groundcrew "${on[@]}" alpine:3 sh -c 'apk add -q git && sh /gc/scripts/test/groundcrew_test.sh' &
  part skill "${on[@]}" alpine:3 sh -c 'apk add -q git nodejs curl && node --test /gc/scripts/test/skill_test.mjs' &
  # shellcheck disable=SC2016
  part skill-bash32 "${on[@]}" bash:3.2 bash -c 'apk add -q git nodejs curl; ln -sf /usr/local/bin/bash /bin/sh; node --test /gc/scripts/test/skill_test.mjs' &
  part join "${on[@]}" --network none bash:3.2 bash /gc/scripts/test/join_test.sh &
  part join-linux "${on[@]}" --network none bash:3.2 bash /gc/scripts/test/join_linux_test.sh &
  [ -n "$no_image" ] || part sandbox-image sandbox_image &
  part unlock "${on[@]}" --network none alpine:3 sh /gc/scripts/test/unlock_test.sh &
  # shellcheck disable=SC2016
  part unlock-bash32 "${on[@]}" --network none bash:3.2 bash -c 'ln -sf /usr/local/bin/bash /bin/sh; sh /gc/scripts/test/unlock_test.sh' &
  part suites "${on[@]}" bash:3.2 bash -c 'apk add -q git && bash /gc/scripts/test/suites_test.sh' &
  part shard "${on[@]}" --network none -v gc-gocache:/root/.cache/go-build "$go_image" sh /gc/scripts/test/shard_test.sh &
  part check in_go sh -c 'apt-get -qq update && apt-get -qq install -y jq python3 && sh ../scripts/test/check_test.sh' &
  part shellcheck "${on[@]}" -w /gc "koalaman/shellcheck:v$shellcheck" -S warning "${shell_files[@]}" &
  parts
}

# in_node runs a command in the folder of the portal. The build writes into dist.
in_node() {
  local dist="sandbox/internal/broker/page/dist"
  mounts "$suite"
  mkdir -p "$repo/$dist"
  docker run --init --rm "${mounts[@]}" -v "$repo/$dist":"/r/$dist" -v gc-npm:/root/.npm -w /r/portal "$node_image" sh -c "npm ci --ignore-scripts --no-audit --no-fund --silent && $1"
}
# run.js divides the checks into parts and runs them at the same time.
pages() {
  in_node "npm run build" || return 1
  docker run --rm -v "gc-playwright-$playwright":/w -w /w "$page_image" sh -c "[ -d node_modules/playwright ] || npm i -s playwright@$playwright" || return 1
  mkdir -p "$out/pages"
  docker run --init --rm -v "$repo/sandbox/internal/broker/page/dist":/page:ro -v "$repo/sandbox/pagecheck":/check:ro -v "$out/pages":/out \
    -v "gc-playwright-$playwright":/w:ro -w /tmp "$page_image" sh -c 'ln -s /w/node_modules node_modules && cp /check/run.js . && node run.js'
}

# shellcheck disable=SC2016 # sh in the container opens the variables.
run() {
  case "$1" in
    lint) in_go sh -c 'l=$(gofmt -l .); [ -z "$l" ] || { gofmt -d .; echo "gofmt: these files need a format: $l"; exit 1; }; go vet ./... && go run ./cmd/workflow-lint ../.github/workflows && go run "$1" ./... && go run "$2" ./...' lint "$staticcheck" "$govulncheck" ;;
    scripts) scripts ;;
    broker) in_go sh ../scripts/test/shard.sh ./internal/broker ;;
    others) in_go sh -c 'go test $(go list ./... | grep -v "internal/broker$")' ;;
    portal) in_node "npm run check" ;;
    pages) pages ;;
    # The limit is for each package. The default of go (10 minutes) is too near to the
    # time of the broker package on a slow computer.
    race) in_go go test -race -timeout 20m ./... ;;
    mesh) in_mesh sh -c 'l=$(gofmt -l .); [ -z "$l" ] || { gofmt -d .; echo "gofmt: these files need a format: $l"; exit 1; }; go vet ./... && go run "$1" ./... && go test -race ./...' mesh "$govulncheck" ;;
  esac
}

base='' why=''
if [ $# = 0 ]; then
  find_base
  [ -z "$why" ] || echo "all suites run: $why"
fi
[ $# -gt 0 ] && [ "$*" != all ] || set -- lint scripts broker others portal pages race mesh
for suite in "$@"; do
  case "$suite" in lint | scripts | broker | others | portal | pages | race | mesh) ;; *) echo "suites: no suite $suite" >&2; exit 2 ;; esac
done
failed=0
for suite in "$@"; do
  skipped "$suite" && continue
  no_image=''
  [ "$suite" != scripts ] || ! skipped scripts/sandbox-image || no_image=yes
  start=$(date +%s)
  run "$suite" > "$out/$suite.log" 2>&1
  code=$?
  echo "$suite exit $code in $(($(date +%s) - start)) s"
  [ "$code" != 0 ] || continue
  failed=1
  grep -hE -A 8 -- '^ *--- FAIL|^FAIL|DATA RACE|^panic|exit [1-9]|rror:' "$out/$suite.log" | cut -c 1-300 | head -n 60
done
echo "the logs: $out"
exit "$failed"
