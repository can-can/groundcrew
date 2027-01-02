# shellcheck shell=sh
# shellcheck disable=SC2034 # The tests use the variables.
#
# onboard_case.sh: the cases of onboard_test.sh and helper_test.sh: a copy of the
# repository, a fake docker, and the checks. A test reads it with ".".
#
# It installs jq with apk to read the JSON (this needs the network).
src="$(cd "$(dirname "$0")/../.." && pwd)"
command -v jq >/dev/null 2>&1 || apk add --no-cache --quiet jq >/dev/null || { echo "cannot install jq" >&2; exit 1; }

tmp="$(mktemp -d)"
# The folder of the case with a space in the path.
spaced="/tmp/gc test"
trap 'rm -rf "$tmp" "$spaced"' EXIT
mkdir "$tmp/bin"
cp "$src/scripts/test/fake-docker" "$tmp/bin/docker"
# The fake sleep does not wait: it moves the fake clock. A case can give it a
# script to run.
cat > "$tmp/bin/sleep" <<'END'
#!/bin/sh
echo "sleep $*" >> "$FAKE_DOCKER/log"
echo $(($(date +%s) + $1)) > "$FAKE_DOCKER/now.$$" && mv -f "$FAKE_DOCKER/now.$$" "$FAKE_DOCKER/now"
[ ! -f "$FAKE_DOCKER/on_sleep" ] || . "$FAKE_DOCKER/on_sleep"
END
# The fake date gives the fake clock for "date +%s".
cat > "$tmp/bin/date" <<'END'
#!/bin/sh
[ "$*" = +%s ] || exec /bin/date "$@"
v="$(cat "$FAKE_DOCKER/now" 2>/dev/null || true)"
echo "${v:-1000}"
END
chmod +x "$tmp/bin/docker" "$tmp/bin/sleep" "$tmp/bin/date"
PATH="$tmp/bin:$PATH"
export PATH

admin_key=ADMINKEY-do-not-print-4f1c
run_token=RUNTOKEN-do-not-print-9a2e
env_line=ENVLINE-do-not-print-77b0

fails=0
cases=0
case_name=""

# new_case starts a case with a new copy of the repository and a Docker that
# answers, with no settings, no images and no broker. $2 is the folder of the
# copy, when the case needs a special path.
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  repo="${2:-$tmp/repo$cases}"
  FAKE_DOCKER="$tmp/fake$cases"
  export FAKE_DOCKER
  mkdir -p "$repo/scripts" "$repo/opensandbox" "$repo/sandbox/cmd" "$repo/sandbox/internal" "$FAKE_DOCKER"
  for f in onboard.sh lib.sh tested-engines.txt build-execd.sh build-relay.sh build-artifacts.sh artifacts-start.sh build-sandbox.sh licenses.sh lib-update.sh lib-unlock.sh lib-platform.sh lib-tunnel.sh lib-release.sh lib-programs.sh lib-helper.sh; do
    cp "$src/scripts/$f" "$repo/scripts/" 2>/dev/null
  done
  cp "$src/opensandbox/UPSTREAM" "$repo/opensandbox/"
  cp -R "$src/opensandbox/patches" "$repo/opensandbox/"
  cp "$src/relay.Dockerfile" "$src/artifacts.Dockerfile" "$src/LICENSE" "$src/compose.tunnel.yml" "$repo/"
  cp -R "$src/sandbox/cmd/gc-relay" "$src/sandbox/cmd/multica-supervisor" "$repo/sandbox/cmd/"
  mkdir -p "$repo/adapters"
  cp -R "$src/adapters/multica" "$repo/adapters/"
  cp -R "$src/sandbox/internal/relay" "$repo/sandbox/internal/"
  : > "$FAKE_DOCKER/log"
  echo "Alpine Linux v3.25 (containerized) 29.1.0" > "$FAKE_DOCKER/engine_name"
  unset SSH_CONNECTION COMPOSE_FILE FAKE_SETUP GC_NO_HINT
  # The test is in a container, but the case is not.
  export GC_CONTAINER_MARK="$tmp/no-file"
}

with_settings() {
  mkdir -p "$repo/secrets"
  echo "$run_token" > "$repo/secrets/broker_token"
  echo "OPENSANDBOX_SERVER_API_KEY=$run_token" > "$repo/secrets/opensandbox.env"
  echo "host_ip = \"10.0.0.1\"" > "$repo/opensandbox/sandbox.toml.local"
  printf 'GC_GATEWAY=10.0.0.1\nGC_OTHER=%s\nGC_SANDBOX_REV=0123456789ab-eeee00000000\n' "$env_line" > "$repo/.env"
}

with_images() {
  echo "sha256:eeee000000000000" > "$FAKE_DOCKER/image_opensandbox-execd_stdin-close"
  echo "sha256:0123456789abcdef" > "$FAKE_DOCKER/image_groundcrew-sandbox_dev"
  echo "sha256:bbbb000000000000" > "$FAKE_DOCKER/image_groundcrew-broker_dev"
  echo "sha256:ffff000000000000" > "$FAKE_DOCKER/image_groundcrew-relay_dev"
  # The labels of these images: the checksum of the inputs.
  inputs_sum execd > "$FAKE_DOCKER/execd_label"
  inputs_sum relay > "$FAKE_DOCKER/relay_label"
  echo "sha256:cccc000000000000" > "$FAKE_DOCKER/image_groundcrew-artifacts_dev"
  inputs_sum artifacts > "$FAKE_DOCKER/artifacts_label"
  echo "sha256:dddd000000000000" > "$FAKE_DOCKER/image_groundcrew-multica-agent_dev"
  inputs_sum agent > "$FAKE_DOCKER/agent_label"
}

# inputs_sum prints the checksum of the inputs of the image $1.
inputs_sum() {
  build="scripts/build-$1.sh"
  [ "$1" != agent ] || build=adapters/multica/build.sh
  (cd "$repo" && sh "$build" --checksum)
}

# with_agent adds the adapter for Multica, with the container multica-agent.
with_agent() {
  echo COMPOSE_FILE=compose.yml:adapters/multica/compose.yml >> "$repo/.env"
  printf 'broker\nmultica-agent\n' > "$FAKE_DOCKER/services"
  echo a1 > "$FAKE_DOCKER/agent_container"
  echo "sha256:dddd000000000000" > "$FAKE_DOCKER/agent_container_image"
  echo "sha256:dddd000000000000" > "$FAKE_DOCKER/image_groundcrew-multica-agent_dev"
  echo h-agent > "$FAKE_DOCKER/hash_multica-agent"
  echo h-agent > "$FAKE_DOCKER/agent_container_hash"
}

# with_git makes git tell the commit $1.
with_git() {
  printf '#!/bin/sh\necho %s\n' "$1" > "$tmp/bin/git"
  chmod +x "$tmp/bin/git"
}

with_broker() {
  echo h-broker > "$FAKE_DOCKER/hash_broker"
  echo h-broker > "$FAKE_DOCKER/container_hash"
  echo c1 > "$FAKE_DOCKER/container"
  echo healthy > "$FAKE_DOCKER/health"
  echo "sha256:bbbb000000000000" > "$FAKE_DOCKER/container_image"
  echo "0123456789ab-eeee00000000" > "$FAKE_DOCKER/container_rev"
  echo '{"sandboxes":[]}' > "$FAKE_DOCKER/state"
  echo "http://localhost:3200/#link=abc" > "$FAKE_DOCKER/link"
}

# onboard runs the script from a different folder. It sets $out (stdout),
# $code (exit code) and the file $tmp/err (stderr).
onboard() {
  out="$(cd "$tmp" && sh "$repo/scripts/onboard.sh" "$@" 2>"$tmp/err")"
  code=$?
  for secret in "$admin_key" "$run_token" "$env_line"; do
    if printf '%s\n' "$out" | grep -qF "$secret" || grep -qF "$secret" "$tmp/err"; then
      fail "the output of \"onboard.sh $*\" has a secret"
    fi
  done
}

fail() {
  fails=$((fails + 1))
  echo "FAIL $case_name: $1"
}

eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
# json checks one value of $out.
json() { eq "$(printf '%s' "$out" | jq -r "$1" 2>/dev/null)" "$2" "$1"; }
has() { printf '%s\n' "$out" | cat - "$tmp/err" | grep -qF -- "$1" || fail "no text \"$1\" in the output"; }
called() { grep -qF -- "$1" "$FAKE_DOCKER/log" || fail "no call \"$1\""; }
not_called() { ! grep -qF -- "$1" "$FAKE_DOCKER/log" || fail "a call \"$1\""; }

# with_adapter puts the adapter $1 with the title $2 into the repository.
with_adapter() {
  mkdir -p "$repo/adapters/$1"
  printf 'services:\n  %s-adapter:\n    image: groundcrew-%s-adapter:dev\n' "$1" "$1" > "$repo/adapters/$1/compose.yml"
  printf '{\n  "protocol": "gc-adapter.v1",\n  "platform": "%s",\n  "title": "%s"\n}\n' "$1" "$2" > "$repo/adapters/$1/manifest.json"
}
env_files() { sed -n 's/^COMPOSE_FILE=//p' "$repo/.env"; }
no_lock() { [ ! -e "$repo/.groundcrew/lock" ] || fail "the lock is there"; }
