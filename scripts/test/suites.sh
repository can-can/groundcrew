#!/bin/bash
#
# suites.sh [SUITE...]: runs the full tests of this repository in containers, and
# prints one line for each suite and the failures. With no name, it runs all:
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
node_image="$(value NODE_IMAGE)"; staticcheck="$(value STATICCHECK)"; govulncheck="$(value GOVULNCHECK)"
debian_image="$(sed -n 's/^FROM \(debian:[^ ]*\) AS programs$/\1/p' "$repo/sandbox.Dockerfile")"
page_image="mcr.microsoft.com/playwright:v$playwright-noble"
# The containers of a job have its ID in their name, so a different job on this
# machine can run the same script.
label="gc-tests-${GC_JOB_ID:-$$}"

# On Linux the files are not of root, the user in the container. Then git gives go no
# information about the commit, and "go list" fails without this flag.
in_go() { docker run --init --rm --name "$label-go" -e GOFLAGS=-buildvcs=false -v "$repo":/r -w /r/sandbox -v gc-gomod:/go/pkg/mod -v gc-gocache:/root/.cache/go-build "$go_image" "$@"; }
in_mesh() { docker run --init --rm --name "$label-go" -e GOFLAGS=-buildvcs=false -v "$repo":/r -w /r/sandbox/meshhost -v gc-gomod:/go/pkg/mod -v gc-gocache127:/root/.cache/go-build "$mesh_image" "$@"; }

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
# the rights of an agent: no root, no capabilities, no network.
sandbox_image() {
  local image="$label-sandbox" code=0
  docker build --target public -t "$image" -f "$repo/sandbox.Dockerfile" "$repo" || return 1
  local test=(-v "$repo/scripts/test/sandbox_test.sh":/sandbox_test.sh:ro --network none "$image" sh /sandbox_test.sh)
  docker run --rm --cap-drop ALL --security-opt no-new-privileges "${test[@]}" &&
    docker run --rm --user 0 "${test[@]}" --each-missing || code=1
  docker rmi "$image" >/dev/null
  return "$code"
}

scripts() {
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
  part sandbox-image sandbox_image &
  part unlock "${on[@]}" --network none alpine:3 sh /gc/scripts/test/unlock_test.sh &
  # shellcheck disable=SC2016
  part unlock-bash32 "${on[@]}" --network none bash:3.2 bash -c 'ln -sf /usr/local/bin/bash /bin/sh; sh /gc/scripts/test/unlock_test.sh' &
  part shellcheck "${on[@]}" -w /gc koalaman/shellcheck:stable -S warning linux/join.sh adapters/multica/check-instructions.sh scripts/programs.sh scripts/lib-programs.sh scripts/lib-release.sh scripts/lib-helper.sh scripts/lib-unlock.sh scripts/release.sh scripts/release-list.sh scripts/test/release_test.sh scripts/test/release_sh_test.sh scripts/test/install_real.sh scripts/test/programs_there.sh scripts/test/helper_test.sh scripts/lib-host.sh skills/groundcrew/api.sh skills/groundcrew/send.sh install/start.sh install/install.sh scripts/test/start_test.sh scripts/test/install_test.sh scripts/test/unlock_test.sh scripts/test/unlock_real.sh scripts/test/container_real.sh scripts/test/lib-real.sh scripts/test/runs_real.sh scripts/test/release_real.sh scripts/test/mac_real.sh scripts/test/tpm_real.sh scripts/test/keychain_real.sh scripts/test/suites.sh scripts/test/join_linux_test.sh scripts/test/sandbox_test.sh &
  parts
}

# in_node runs a command in the folder of the portal.
in_node() {
  docker run --init --rm -v "$repo":/r -v gc-npm:/root/.npm -w /r/portal "$node_image" sh -c "npm ci --ignore-scripts --no-audit --no-fund --silent && $1"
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
    race) in_go go test -race ./... ;;
    mesh) in_mesh sh -c 'l=$(gofmt -l .); [ -z "$l" ] || { gofmt -d .; echo "gofmt: these files need a format: $l"; exit 1; }; go vet ./... && go run "$1" ./... && go test -race ./...' mesh "$govulncheck" ;;
  esac
}

[ $# -gt 0 ] || set -- lint scripts broker others portal pages race mesh
for suite in "$@"; do
  case "$suite" in lint | scripts | broker | others | portal | pages | race | mesh) ;; *) echo "suites: no suite $suite" >&2; exit 2 ;; esac
done
failed=0
for suite in "$@"; do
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
