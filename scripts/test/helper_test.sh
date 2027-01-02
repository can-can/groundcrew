#!/bin/sh
#
# helper_test.sh: tests the setup helper (scripts/lib-helper.sh) with a fake docker. It
# starts no container. Run it in a container, from the repository root:
#
#   docker run --rm --network bridge --tmpfs /small:size=2m -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/helper_test.sh
# shellcheck disable=SC2154 # onboard_case.sh sets the names.
set -u

. "$(dirname "$0")/onboard_case.sh"

# This sleep waits a moment when a job runs at the same time ("sleep 2").
cat > "$tmp/bin/sleep" <<'END'
#!/bin/sh
[ "$1" != 2 ] || /bin/sleep 0.05
echo $(($(date +%s) + $1)) > "$FAKE_DOCKER/now.$$" && mv -f "$FAKE_DOCKER/now.$$" "$FAKE_DOCKER/now"
[ ! -f "$FAKE_DOCKER/on_sleep" ] || . "$FAKE_DOCKER/on_sleep"
END

# The long steps wait until the page knows the step (4 seconds), so a test sees each one.
# build_prints: the build fails with this output. on_build, on_up, on_rm: a script for this
# step.
cat > "$tmp/bin/docker" <<END
#!/bin/sh
case "\$*" in
  "pull -q "* | "compose build"* | "compose up"* | "compose rm"*)
    n=0
    while [ -n "\${GC_HELPER:-}" ] && [ "\$n" -lt 40 ]; do
      phase="\$(cat .groundcrew/helper.phase 2>/dev/null || true)"
      [ -n "\$phase" ] && tail -n 1 "\$FAKE_DOCKER/notes" 2>/dev/null | grep -qF "\"\$phase\"" && break
      n=\$((n + 1))
      /bin/sleep 0.1
    done
    [ ! -f "\$FAKE_DOCKER/on_\$2" ] || . "\$FAKE_DOCKER/on_\$2"
    case "\$2" in build) [ ! -f "\$FAKE_DOCKER/build_prints" ] || { cat "\$FAKE_DOCKER/build_prints"; exit 1; } ;; esac ;;
esac
exec sh "$src/scripts/test/fake-docker" "\$@"
END

# with_helper makes an installation with the adapter acme, which can be added.
# $1... are the answers to the helper: "-" is no work.
with_helper() {
  with_settings
  with_images
  with_broker
  with_adapter acme "Acme Issues"
  echo "$repo/compose.yml" > "$FAKE_DOCKER/config_files"
  echo connected > "$FAKE_DOCKER/state_acme"
  printf '%s\n' "$@" > "$FAKE_DOCKER/jobs"
}
# notes checks a value of all notes, with "," between them. The same value two times in
# a row counts as one.
notes() { eq "$(jq -r "$1" "$FAKE_DOCKER/notes" 2>/dev/null | uniq | paste -s -d , -)" "$2" "$1"; }

new_case "a job adds the adapter"
with_helper - "add acme"
onboard helper
eq "$code" 0 "exit code"
notes '[.action, .platform] | join(" ")' "add acme"
notes .state "running,done"
eq "$(env_files)" "compose.yml:adapters/acme/compose.yml" "COMPOSE_FILE"
called "compose up -d --no-deps acme-adapter"
not_called "portal-link"
no_lock
# There is no broker container after the jobs: the helper removes itself.
called "rm -f groundcrew-helper"

new_case "a job removes the adapter"
with_helper "add acme" "remove acme"
onboard helper
notes '[.action, .state] | join(" ")' "add running,add done,remove running,remove done"
eq "$(env_files)" "" "COMPOSE_FILE"

new_case "a job tells its steps"
with_helper "add acme"
onboard helper
eq "$(jq -r 'select(.state == "running") | .text' "$FAKE_DOCKER/notes" | uniq | head -n 2 | paste -s -d , -)" "Getting the adapter,Starting the adapter" "the steps"

for job in "add nobody" "add acme;id" "add ../acme" "add acme other" "add" "update acme" "auto-update 0.2.1" "programs 2.1.300" "return claude other" "retry unknown" "works ../agy" "sh acme" 'add $(id)' "add -h" "platform add acme" 'add acme\nid' 'add acme\n../acme'; do
  new_case "no such job: $job"
  with_helper "$job"
  onboard helper
  eq "$code" 0 "exit code"
  notes .state failed
  jq -e . "$FAKE_DOCKER/notes" >/dev/null 2>&1 || fail "the note is not correct JSON: $(cat "$FAKE_DOCKER/notes")"
  not_called "compose build"
  not_called "compose up"
  [ ! -e "$repo/.groundcrew/helper.log" ] || fail "a command ran"
done

new_case "the build fails: the cause, the last lines, and nothing is changed"
with_helper "add acme" "add acme"
before="$(cat "$repo/.env")"
touch "$FAKE_DOCKER/adapter_build_fails"
onboard helper
notes .state "running,failed,running,failed"
eq "$(jq -r 'select(.state == "failed") | .text' "$FAKE_DOCKER/notes" | uniq)" "The disk of the Docker host is full. The build failed." "the cause"
jq -r .output "$FAKE_DOCKER/notes" | grep -q "failed to solve: no space left on device" || fail "the last lines are not in the note"
eq "$(cat "$repo/.env")" "$before" ".env"
not_called "compose up"
not_called "scripts/setup.sh"
no_lock

new_case "the adapter does not connect"
with_helper "add acme"
echo away > "$FAKE_DOCKER/state_acme"
onboard helper
notes .state "running,failed"
eq "$(jq -r .text "$FAKE_DOCKER/notes" | tail -n 1)" "The adapter acme runs, but it did not connect to the broker. Look at its log: docker compose logs acme-adapter" "the cause"

new_case "the broker is away for some time: the end of the job reaches it"
with_helper "add acme"
echo 8 > "$FAKE_DOCKER/note_fails"
onboard helper
eq "$(jq -r .state "$FAKE_DOCKER/notes" | tail -n 1)" "done" "the last note"

new_case "the output of a command is correct JSON"
with_helper "add acme"
printf 'a "b" \\ \033[31mred\ttab\n' > "$FAKE_DOCKER/build_prints"
onboard helper
jq -r .output "$FAKE_DOCKER/notes" | grep -qF "$(cat "$FAKE_DOCKER/build_prints")" || fail "the output: $(cat "$FAKE_DOCKER/notes")"

new_case "a build gets the base images from the engine first"
with_helper "add acme"
cat > "$repo/adapters/acme/Dockerfile" <<'END'
# FROM comment@sha256:00
FROM --platform=$BUILDPLATFORM golang@sha256:aaaa AS build
FROM debian:bookworm-slim@sha256:bbbb AS tool
FROM golang@sha256:aaaa
FROM build
END
echo "sha256:1" > "$FAKE_DOCKER/image_debian_bookworm-slim@sha256_bbbb"
onboard helper
eq "$(grep '^pull' "$FAKE_DOCKER/log" | tr '\n' ,)" "pull -q golang@sha256:aaaa," "the pulls"
eq "$(grep -n '^pull\|^compose build\|^rmi' "$FAKE_DOCKER/log" | cut -d : -f 2 | cut -d ' ' -f 1 | tr '\n' ,)" "pull,compose,rmi," "the order"
called "rmi golang@sha256:aaaa"
# A person at a terminal has a network.
: > "$FAKE_DOCKER/log"
echo "$repo/compose.yml" > "$FAKE_DOCKER/config_files"
onboard platform add acme
eq "$code" 0 "exit code of a person"
not_called "pull -q"

new_case "the engine does not get a base image"
with_helper "add acme"
echo "FROM golang@sha256:aaaa" > "$repo/adapters/acme/Dockerfile"
touch "$FAKE_DOCKER/pull_base_fails"
onboard helper
notes .state "running,failed"
eq "$(jq -r .text "$FAKE_DOCKER/notes" | tail -n 1)" "The download of a base image failed: connection refused." "the cause"
jq -r .output "$FAKE_DOCKER/notes" | grep -q "manifests/x.*connect: connection refused$" || fail "the line of the registry is not complete in the note"

new_case "a build that fails keeps no base image"
with_helper "add acme"
echo "FROM golang@sha256:aaaa" > "$repo/adapters/acme/Dockerfile"
touch "$FAKE_DOCKER/adapter_build_fails"
onboard helper
notes .state "running,failed"
called "rmi golang@sha256:aaaa"

new_case "an install runs at the time of the click: the job waits, and it comes again after the end"
with_helper "add acme" "add acme"
mkdir -p "$repo/.groundcrew/lock"
echo "1 other-computer" > "$repo/.groundcrew/lock/pid"
echo '! grep -q "Waiting for" "$FAKE_DOCKER/notes" 2>/dev/null || rm -rf .groundcrew/lock "$FAKE_DOCKER/on_sleep"' > "$FAKE_DOCKER/on_sleep"
onboard helper
notes .state "waiting,running,done"
eq "$(jq -r 'select(.state != "done") | .text' "$FAKE_DOCKER/notes" | uniq | head -n 2 | paste -s -d , -)" "Waiting for the end of the install or update,Getting the adapter" "the steps"
no_lock

new_case "the lock of an install does not end"
with_helper "add acme"
mkdir -p "$repo/.groundcrew/lock"
echo "1 other-computer" > "$repo/.groundcrew/lock/pid"
echo 'echo $(($(date +%s) + 300)) > "$FAKE_DOCKER/now"' > "$FAKE_DOCKER/on_sleep"
onboard helper
notes .state "waiting,failed"
jq -r .text "$FAKE_DOCKER/notes" | tail -n 1 | grep -q "^A different install or update runs (process 1 of other-computer)" || fail "the text: $(cat "$FAKE_DOCKER/notes")"
[ -d "$repo/.groundcrew/lock" ] || fail "the lock of the install is gone"

new_case "a helper that stopped in the middle leaves no lock"
with_helper "add acme"
mkdir -p "$repo/.groundcrew/lock"
echo "1 groundcrew-helper" > "$repo/.groundcrew/lock/pid"
onboard helper
notes .state "running,done"

# full_disk $1 fills the small disk in the step $1, and it takes each free part until the
# end of the case. The repository of such a case is on this disk.
[ -d /small ] || { echo "helper_test: there is no small disk. Use docker run --tmpfs /small:size=2m" >&2; exit 1; }
full_disk() {
  touch /small/filling
  echo '(while [ -e /small/filling ]; do dd if=/dev/zero bs=1k >> /small/fill 2>/dev/null; /bin/sleep 0.05; done) >/dev/null 2>&1 &
echo $! > "$FAKE_DOCKER/filler.pid"
while [ "$(df -Pk /small | awk "END { print \$4 }")" -gt 0 ]; do /bin/sleep 0.02; done' > "$FAKE_DOCKER/on_$1"
  # Without an end of the job, the test stops the helper.
  echo 'echo x >> "$FAKE_DOCKER/sleeps"; [ "$(wc -l < "$FAKE_DOCKER/sleeps")" -lt 300 ] || kill -9 "$PPID"' > "$FAKE_DOCKER/on_sleep"
}
empty_disk() {
  rm -f /small/filling
  if [ -f "$FAKE_DOCKER/filler.pid" ]; then
    pid="$(cat "$FAKE_DOCKER/filler.pid")"
    kill "$pid" 2>/dev/null || true
    while kill -0 "$pid" 2>/dev/null; do /bin/sleep 0.05; done
    rm -f "$FAKE_DOCKER/filler.pid"
  fi
  rm -rf /small/*
}

new_case "a full disk: the job ends, and the page has the cause" /small/one
with_helper "add acme"
full_disk build
echo "write /var/lib/docker/tmp: no space left on device" > "$FAKE_DOCKER/build_prints"
onboard helper
notes .state "running,failed"
eq "$(jq -r .text "$FAKE_DOCKER/notes" | tail -n 1)" "The disk of the Docker host is full. The build failed." "the cause"
no_lock
empty_disk

new_case "the disk is full when the settings change: .env stays" /small/two
with_helper "remove acme"
echo COMPOSE_FILE=compose.yml:adapters/acme/compose.yml >> "$repo/.env"
before="$(cat "$repo/.env")"
full_disk rm
onboard helper
notes .state "running,failed"
jq -r .text "$FAKE_DOCKER/notes" | tail -n 1 | grep -q "^The disk of the Docker host is full. " || fail "the cause: $(tail -n 1 "$FAKE_DOCKER/notes")"
eq "$(cat "$repo/.env")" "$before" ".env"
[ ! -e "$repo/.env.new" ] || fail ".env.new is there"
no_lock
empty_disk

new_case "a helper with the user root: its files belong to the person"
with_helper - "add acme"
mkdir -p "$repo/.groundcrew/lock"
echo "1 groundcrew-helper" > "$repo/.groundcrew/lock/pid"
echo old > "$repo/.groundcrew/helper.log"
chown 1000:1000 "$repo" "$repo/.groundcrew"
echo 'stat -c "%u:%g" .groundcrew/lock .groundcrew/lock/pid > "$FAKE_DOCKER/lock_owner"' > "$FAKE_DOCKER/on_build"
echo '[ -f "$FAKE_DOCKER/first_owner" ] || stat -c "%u:%g" .groundcrew/helper.log > "$FAKE_DOCKER/first_owner"' > "$FAKE_DOCKER/on_wait"
onboard helper
notes .state "running,done"
eq "$(tr '\n' ' ' < "$FAKE_DOCKER/first_owner")" "1000:1000 " "the owner of the old files at the start"
eq "$(tr '\n' ' ' < "$FAKE_DOCKER/lock_owner")" "1000:1000 1000:1000 " "the owner of the lock"
eq "$(find "$repo/.groundcrew" ! -user 1000)" "" "the files of root"

new_case "an adapter does not touch the daemon of a different one"
with_helper "add acme"
with_agent
echo old > "$FAKE_DOCKER/agent_label"
onboard helper
notes .state "running,done"
not_called "build -q -t groundcrew-multica-agent:dev"
onboard platform remove acme
eq "$code" 0 "exit code of the remove"
onboard platform add acme
eq "$code" 0 "exit code of a person"
not_called "build -q -t groundcrew-multica-agent:dev"

new_case "a job opens and closes the home network"
with_helper "network open" "network close"
onboard helper
eq "$code" 0 "exit code"
notes '[.action, .platform, .state] | join(" ")' "network open running,network open done,network close running,network close done"
grep -qxF 'GC_BIND_ADDR=127.0.0.1' "$repo/.env" || fail "GC_BIND_ADDR after open+close: $(cat "$repo/.env")"
called "compose up -d --no-deps broker"

for job in "network 0.0.0.0" "network open;id" "network ../open" "network" "network open extra"; do
  new_case "bad network job: $job"
  with_helper "$job"
  before="$(cat "$repo/.env")"
  onboard helper
  eq "$code" 0 "exit code"
  notes .state failed
  eq "$(cat "$repo/.env")" "$before" ".env unchanged"
  not_called "compose up"
  [ ! -e "$repo/.groundcrew/helper.log" ] || fail "a command ran"
done

new_case "a job opens and closes the tunnel, and the broker stays"
with_helper "tunnel open" "tunnel close"
before="$(cat "$repo/.env")"
mkdir -p "$repo/.groundcrew/running"
echo "$repo/compose.yml" > "$repo/.groundcrew/running/files"
echo one > "$repo/.groundcrew/running/1.yml"
echo 'cp .env "$FAKE_DOCKER/env_open"; ls .groundcrew/running > "$FAKE_DOCKER/running_open"' > "$FAKE_DOCKER/on_rm"
onboard helper
eq "$code" 0 "exit code"
notes '[.action, .platform, .state] | join(" ")' "tunnel open running,tunnel open done,tunnel close running,tunnel close done"
called "compose up -d --no-deps --force-recreate door tunnel"
called "compose rm -s -f door tunnel"
called "network rm groundcrew-tunnel"
eq "$(grep '^pull' "$FAKE_DOCKER/log")" "pull -q $(sed -n 's/^ *image: \(cloudflare.*\)/\1/p' "$src/compose.tunnel.yml")" "the pulls"
grep -qxF "COMPOSE_FILE=compose.yml:compose.tunnel.yml" "$FAKE_DOCKER/env_open" || fail "COMPOSE_FILE while it is open: $(cat "$FAKE_DOCKER/env_open")"
grep -qxF tunnel.yml "$FAKE_DOCKER/running_open" || fail "the version that runs has no tunnel: $(cat "$FAKE_DOCKER/running_open")"
eq "$(cat "$repo/.env")" "$before" ".env after the close"
eq "$(ls "$repo/.groundcrew/running" | paste -s -d , -)" "1.yml,files" "the version that runs after the close"
! grep '^compose up\|^compose rm' "$FAKE_DOCKER/log" | grep -q broker || fail "the broker started again"
no_lock

new_case "a close with no tunnel"
with_helper "tunnel close"
touch "$FAKE_DOCKER/no_tunnel"
before="$(cat "$repo/.env")"
onboard helper
notes .state "running,done"
eq "$(cat "$repo/.env")" "$before" ".env"

new_case "an old engine cannot keep the tunnel apart from this computer"
with_helper "tunnel open"
echo 27.5.1 > "$FAKE_DOCKER/server_version"
before="$(cat "$repo/.env")"
onboard helper
eq "$(jq -r .state "$FAKE_DOCKER/notes" | tail -n 1)" failed "the last state"
eq "$(jq -r .text "$FAKE_DOCKER/notes" | tail -n 1)" "The remote entry needs Docker Engine 28 or newer. Update Docker and try again." "the cause"
eq "$(cat "$repo/.env")" "$before" ".env"
not_called "compose up"

new_case "the image of the tunnel does not come"
with_helper "tunnel open"
touch "$FAKE_DOCKER/pull_base_fails"
before="$(cat "$repo/.env")"
onboard helper
eq "$(jq -r .text "$FAKE_DOCKER/notes" | tail -n 1)" "The download of the tunnel failed: connection refused." "the cause"
eq "$(cat "$repo/.env")" "$before" ".env"
not_called "compose up"

for job in "tunnel" "tunnel list" "tunnel open;id" "tunnel open extra" "tunnel ../open"; do
  new_case "bad tunnel job: $job"
  with_helper "$job"
  onboard helper
  notes .state failed
  not_called "compose up"
  [ ! -e "$repo/.groundcrew/helper.log" ] || fail "a command ran"
done

new_case "a wrong use"
onboard helper now
eq "$code" 2 "exit code"

if [ "$fails" -gt 0 ]; then
  echo "helper_test: $fails check(s) failed in $cases cases"
  exit 1
fi
echo "helper_test: all $cases cases passed"
