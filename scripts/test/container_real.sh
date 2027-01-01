#!/bin/bash
#
# container_real.sh [PART...]: checks the keys of a repository that is in a container with
# its own Docker engine ("Docker in Docker"), with real containers. The command groundcrew
# runs on this machine, outside of the container, in the folder that the container has at
# /gc. It needs only bash, git and Docker:
#
#   linux-run submit -C . --timeout 60m -- bash scripts/test/container_real.sh
#
#   move    the complete move with the command of the page, a container that does not run,
#           a restart with a run that waits, and a new container with a different name
#   stops1  the power goes off before the new key is in use
#   stops2  the power goes off, or the terminal closes, after it
#
# With no name, all parts run at the same time, each with its own container. A small
# program with a file takes the place of the keychain of macOS (keychain_real.sh checks the
# real one). All keys are random, and this script prints none of them.
set -euo pipefail

part="${1:-}"
if [ $# != 1 ]; then
  [ $# -gt 0 ] || set -- move stops1 stops2
  logs="${GC_ARTIFACTS:-$(mktemp -d)}/container"
  mkdir -p "$logs"
  jobs="" failed=""
  for part in "$@"; do
    bash "$0" "$part" > "$logs/$part.log" 2>&1 &
    jobs="$jobs $!:$part"
  done
  for job in $jobs; do
    wait "${job%%:*}" || failed="$failed ${job#*:}"
    sed "s/^/${job#*:}: /" "$logs/${job#*:}.log"
  done
  [ -z "$failed" ] || { echo "container_real: failed:$failed" >&2; exit 1; }
  echo "container_real: all parts passed"
  exit
fi
case "$part" in move | stops1 | stops2) ;; *) echo "container_real: no part $part" >&2; exit 2 ;; esac

export GC_JOB_ID="${GC_JOB_ID:-$$}-$part"
folder="$(mktemp -d)" # the folder of the repository on the computer of the person
pc_args=(-v "$folder:/gc")
# The last version that has its keys in secrets/.
set -- 10e3bdcbccfa8d1214d0ebe42e6feaf852f431c7
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib-real.sh
. "$(dirname "$0")/lib-real.sh"
watcher=""
trap '[ -z "$watcher" ] || kill "$watcher" 2>/dev/null || true
  docker rm -fv "$pc" "$pc-2" >/dev/null 2>&1 || true; docker rmi "$id-new" "$id-old" >/dev/null 2>&1 || true
  docker run --rm -v "$folder:/f" alpine:3 find /f -mindepth 1 -delete || true; rm -rf "$tmp" "$folder"' EXIT
more_logs() { echo "== the command on the computer"; sed 's/[0-9a-f]\{64\}/(a key)/g' "$tmp/out"; }
chain="$tmp/keychain"
: > "$tmp/out"

# In the container, a docker that can stop at a command (cut) comes before the real one.
on 'cp /w/bin/docker /usr/local/sbin/docker'

# mac COMMAND: runs a command in the folder on the computer, outside of the container. This
# machine can be a container too, so the mark of a container does not count.
mac() {
  (cd "$folder" && export GC_CONTAINER_MARK=/none GC_UNLOCK_OS=Darwin GC_SECURITY_BIN="$tmp/w/security" GC_FAKE_KEYCHAIN="$chain" \
    GC_SKIP_SERVICE_LOAD=1 GC_LAUNCH_AGENTS_DIR="$tmp/agents" && exec sh -c "$1") > "$tmp/out" 2>&1
}
# the_command prints the command that the page "Now" shows.
the_command() { on '/w/broker unlock-status' | sed -n 's/.*"setup_command":"\([^"]*\)".*/\1/p'; }
answers() { wait_for "the broker does not answer" "/w/broker unlock-status"; }
own_folder() { on "chown $(id -u):$(id -g) /gc"; }
# The service as macOS starts it: the words and the PATH of the LaunchAgent, and no more.
agent_service() {
  local plist words
  plist="$(ls "$tmp/agents/"*.plist)"
  words="$(sed -n '/<array>/,/<\/array>/s|.*<string>\(.*\)</string>.*|"\1"|p' "$plist" | tr '\n' ' ')"
  answers
  (cd / && env -i HOME="$HOME" PATH="$(sed -n '/<key>PATH/{n;s|.*<string>\(.*\)</string>.*|\1|p;}' "$plist")" GC_CONTAINER_MARK=/none GC_UNLOCK_OS=Darwin \
    GC_SECURITY_BIN="$tmp/w/security" GC_FAKE_KEYCHAIN="$chain" sh -c "exec $words") > "$tmp/out" 2>&1 || fail "the unlock service fails"
}
move_done() {
  state '"locked":false' '"on_disk":false' '"mode":"mac_keychain"'
  [ -z "$(on 'ls -A /gc/secrets')" ] || fail "secrets/ has a file still: $(on 'ls -A /gc/secrets')"
  row_ok
  on '/w/broker unlock-finalize | grep -qF "\"verified\":true"' || fail "a secret does not open"
  [ ! -e "$folder/.unlock-move" ] && [ ! -L "$folder/.unlock-move" ] || fail "a file of the move is there still"
  [ ! -e "$folder/images.env" ] && [ ! -e "$folder/release.env" ] || fail "the repository looks like a release"
}

# An old version with a secret in each place, and then the files and the broker of this
# version, as an update in the container does. The install there writes GC_COMMAND.
on "cp -a /old/. /gc/ && cd /gc && $setup_sh >/dev/null && docker tag $id-old groundcrew-broker:dev"
on 'umask 077; echo "fake-$(head -c 16 /dev/urandom | od -An -tx1 | tr -d " \n")" > /w/secret; cp /w/secret /gc/secrets/gh_pat; chown 1000:1000 /gc/secrets/gh_pat'
on "cd /gc && $up >/w/out 2>&1" || fail "the old version does not start"
healthy
row "put \$(cat /w/secret)-row" || fail "no row in OpenConnector"
on 'cp /gc/secrets/store_key /w/old_store_key; cp /gc/secrets/connector_encryption_key /w/old_connector_key'
on "docker tag $id-new groundcrew-broker:dev && cp -a /new/. /gc/ && cd /gc && $setup_sh >/dev/null && echo \"GC_COMMAND=docker exec \$(uname -n) groundcrew\" >> .env && $up >/w/out 2>&1" || fail "the new version does not start"
own_folder
state '"locked":false' '"on_disk":true' '"mode":"disk"'
row_ok
ok "a repository in a container, with the key files of an older version"

if [ "$part" = move ]; then
  command="$(the_command)"
  [ "$command" = "sh scripts/groundcrew unlock --setup" ] || fail "the page shows: $command"
  files() { on 'cd /gc && find . -type f -exec sha256sum {} + | sort | sha256sum'; }
  before="$(files)"
  docker stop -t 20 "$pc" >/dev/null
  ! mac "$command" || fail "the command has no error with a container that does not run"
  [ "$(cat "$tmp/out")" = "groundcrew: Groundcrew does not run. Start its container: docker start $pc" ] || fail "the text is not the one line"
  cat "$tmp/out"
  docker start "$pc" >/dev/null
  engine_up
  answers
  [ "$(files)" = "$before" ] && [ ! -e "$chain" ] && [ ! -e "$tmp/agents" ] || fail "something changed"
  ok "the container does not run: one sentence, and nothing changed"

  # All "docker exec" of this time, with their arguments.
  docker events --filter "container=$pc" > "$tmp/events" &
  watcher=$!
  mac "$command" || fail "the command of the page fails"
  sed 's/^/  /' "$tmp/out"
  move_done
  sleep 1
  kill "$watcher"
  watcher=""
  on 'cat > /w/new_store_key' < "$chain"
  on '/w/broker connector-key --get > /w/new_connector_key'
  on '/w/broker unlock-key | cmp -s - /w/new_store_key' || fail "the keychain has a different key"
  grep -q 'in-broker-i .*unlock-rotate --begin' "$tmp/events" || fail "the check does not see the commands"
  docker logs "$pc" > "$tmp/logs" 2>&1
  grep -q 'API listen on' "$tmp/logs" || fail "the check does not see the log of the container"
  for key in new_store_key new_connector_key old_store_key old_connector_key; do
    on "cat /w/$key" > "$tmp/look"
    ! grep -qF -f "$tmp/look" "$tmp/events" "$tmp/out" "$tmp/agents/"*.plist || fail "the text of $key is in an argument, the output or the LaunchAgent"
    ! grep -qF -f "$tmp/look" "$tmp/logs" || fail "the log of the container has the text of $key"
  done
  rm "$tmp/look"
  clean /w/old_store_key /w/old_connector_key /w/new_store_key /w/new_connector_key /w/secret
  ok "the command of the page moves the keys: no key is in secrets/, on the disk, in a log or in an argument"

  docker restart -t 20 "$pc" >/dev/null
  engine_up
  state '"locked":true'
  docker exec "$pc" sh -c 'cd /gc && timeout 300 docker compose run --rm -T cli run --direct --task waits hello' > "$tmp/run" 2>&1 &
  run=$!
  until grep -q 'Waiting for it to unlock' "$tmp/run"; do kill -0 "$run" 2>/dev/null || { cat "$tmp/run"; fail "the run does not wait"; }; sleep 1; done
  state '"locked":true' '"program":"claude"'
  agent_service
  state '"locked":false' '"waits":[]'
  row_ok
  # This installation has no sign-in of Claude, so the broker takes the run and ends it.
  wait "$run" || true
  sed 's/^/  the run: /' "$tmp/run"
  case "$(tail -n 1 "$tmp/run")" in *"Waiting for it to unlock"*) false ;; esac || fail "the run did not go on after the unlock"
  ok "a restart of the container: the unlock service opens it with nobody, and the run that waits goes on"

  docker rename "$pc" "$pc-2"
  pc="$pc-2"
  docker restart -t 20 "$pc" >/dev/null
  engine_up
  state '"locked":true'
  agent_service
  state '"locked":false'
  mac "$command" || fail "a second call of the command fails"
  grep -q "already off the disk" "$tmp/out" || fail "the second call does not say that all is done"
  ok "a container with a new name: the unlock service finds it and the key; a second call of the command changes nothing"
  echo "container_real: $part: all $passed checks passed in $(($(date +%s) - begin)) s"
  exit
fi

# ---- A move that stops ----
data="groundcrew-login-store groundcrew_connector_data"
# The state before the move, so that each stop has the same begin.
on "cd /gc && docker compose stop >/dev/null 2>&1; mkdir /w/save && cp -a /gc /w/save/gc; for v in $data; do cp -a /var/lib/docker/volumes/\$v/_data /w/save/\$v; done"
again() {
  on "cd /gc && docker compose stop >/dev/null 2>&1; find /gc -mindepth 1 -delete; cp -a /w/save/gc/. /gc/
    for v in $data; do d=/var/lib/docker/volumes/\$v/_data; find \$d -mindepth 1 -delete; cp -a /w/save/\$v/. \$d/; done; cd /gc && $up >/w/out 2>&1" || fail "the state before the move does not come back"
  own_folder
  rm -rf "$chain" "$tmp/agents"
  state '"locked":false' '"on_disk":true' '"mode":"disk"'
}
# stop power|terminal before|after WORDS: stops the move at the command with these words,
# and runs the same command again.
stop() {
  local what="$1" when="$2" words="$3" command client
  again
  command="$(the_command)"
  on "rm -f /w/cut; printf '%s' '$words' > /w/cut_at; printf '%s' '$when' > /w/cut_when"
  set -m # The command gets its own process group, as in a terminal.
  mac "$command" &
  client=$!
  set +m
  wait_for "the move did not come to: $words" "test -f /w/cut"
  if [ "$what" = power ]; then
    power_cut
    ! wait "$client" || fail "the command has no error after the power cut"
  else
    kill -KILL -- "-$client"
    wait "$client" 2>/dev/null || true
  fi
  on "rm -f /w/cut_at"
  answers
  mac "$command" || fail "the same command does not finish the move"
  move_done
  on 'cat > /w/key' < "$chain"
  on '/w/broker unlock-key | cmp -s - /w/key' || fail "the keychain has a different key"
  ok "$what, $when \"$words\": the same command finishes the move, and all secrets open"
}
if [ "$part" = stops1 ]; then
  stop power before "unlock-rotate --begin"
  stop power before "unlock-rotate --commit"
  stop power after "unlock-rotate --commit"
else
  stop power before "connector-key --set"
  stop power before "unlock-finalize"
  stop terminal before "connector-key --set"
fi
echo "container_real: $part: all $passed checks passed in $(($(date +%s) - begin)) s"
