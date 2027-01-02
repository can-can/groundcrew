#!/bin/bash
#
# remote_try.sh [start | stop | check]: the remote entry with real containers, apart from
# each installation. It makes "the computer": one container with its own Docker engine, in
# which a new Groundcrew runs. No port of this computer opens, and nothing of an
# installation on this computer changes. It needs only bash, git and Docker.
#
#   start   for a person with a tunnel at Cloudflare: asks for the public address and the
#           key of the tunnel, opens the remote entry, and prints the address and the key
#           for the remote agent. The entry stays open until "stop"
#   stop    removes the computer with all that is in it
#   check   for a Linux job, with a tunnel key that is not real:
#           linux-run submit -C . --timeout 60m -- bash scripts/test/remote_try.sh check
set -euo pipefail

cd "$(dirname "$0")/../.."
what="${1:-start}"
case "$what $#" in "start "[01] | "stop 1" | "check 1") ;; *) echo "usage: bash scripts/test/remote_try.sh [start | stop | check]" >&2; exit 2 ;; esac

pc=groundcrew-remote-try
[ "$what" != check ] || pc="gc-remote-${GC_JOB_ID:-$$}"
image="$pc-image"
tmp="$(mktemp -d)"
begin="$(date +%s)"
passed=0

on() { docker exec -i "$pc" sh -c "$1"; }
remove() {
  docker rm -fv "$pc" >/dev/null 2>&1 || true
  docker rmi "$image-broker" "$image-relay" >/dev/null 2>&1 || true
}
if [ "$what" = stop ]; then
  rm -rf "$tmp"
  remove
  echo "The test installation is gone. Remove the tunnel at Cloudflare too, and the connector in Claude."
  exit 0
fi
ok() { passed=$((passed + 1)); echo "PASS $(($(date +%s) - begin)) s: $*"; }
fail() {
  echo "FAIL $(($(date +%s) - begin)) s: $*" >&2
  # No log and no view of the broker has a key.
  on 'cd /gc && docker compose ps -a; docker compose logs --tail 40 broker; cat .groundcrew/helper.log /w/helper /w/out' >&2 2>/dev/null || true
  exit 1
}
# at_end keeps the computer only for a person, when all is good.
at_end() {
  local code=$?
  rm -rf "$tmp"
  [ "$what" != check ] && [ "$code" = 0 ] || remove
}
trap at_end EXIT
trap 'exit 1' HUP INT TERM
wait_for() { # SECONDS WHAT COMMAND
  local end=$(($(date +%s) + $1))
  until on "$3" </dev/null >/dev/null 2>&1; do
    [ "$(date +%s)" -lt "$end" ] || fail "$2"
    sleep 1
  done
}

# ---- The computer ----

# compose on the computer uses the list of files in .env, as the scripts do.
compose="cd /gc && docker compose"
up="$compose up -d --no-build opensandbox-server work-init broker connector"
# api METHOD PATH: a request of the owner. The body comes from stdin, so it is in no list of
# processes.
api() { on "$compose exec -T broker /usr/local/bin/sandbox-broker api --data - $1 $2"; }
view() { api GET /api/remote </dev/null; }
# is FILTER: a fact of the view, for jq.
is() { view | on "jq -e '$1'" >/dev/null 2>&1; }
until_is() { # SECONDS WHAT FILTER
  local end=$(($(date +%s) + $1))
  until is "$3"; do
    [ "$(date +%s)" -lt "$end" ] || fail "$2: $(view)"
    sleep 1
  done
}
healthy() { wait_for 180 "the broker is not healthy" "$compose ps broker --format '{{.Health}}' | grep -qx healthy"; }
# The second line is for the setup, which asks two times.
unlock() { on "{ cat /w/passphrase; echo; [ -z '$1' ] || { cat /w/passphrase; echo; }; } | GC_TEST_UNLOCK=1 GC_UNLOCK_ID=test GC_SKIP_SERVICE_LOAD=1 GC_UNLOCK_OS=Linux sh /gc/scripts/groundcrew unlock $1 >/w/out 2>&1"; }
# The connector starts later than the broker. Hacker News needs no account, so an agent has
# something to tell.
service() { wait_for 180 "the connector does not list Hacker News" "$compose exec -T broker /usr/local/bin/sandbox-broker api GET '/api/connectors?q=hackernews' | jq -e '[.. | objects | .service?] | index(\"hackernews\")'"; }
# The setup helper of an installation is a container. Here it is a process of the computer,
# as in the one container of a release.
helper() {
  docker exec -d "$pc" sh -c 'cd /gc && exec sh scripts/onboard.sh helper >/w/helper 2>&1'
  wait_for 60 "the setup helper does not ask for work" "ps | grep -q '[h]elper-wait'"
  sleep 1
}

make_computer() {
  local dind
  dind="$(sed -n 's/^FROM \(docker:29-dind@[^ ]*\) .*/\1/p' setup.Dockerfile)"
  ! docker inspect "$pc" >/dev/null 2>&1 || { echo "There is a test installation already. Remove it first: bash scripts/test/remote_try.sh stop" >&2; trap - EXIT; exit 1; }
  echo "Building Groundcrew (the first time takes some minutes) ..."
  docker build -q -f broker.Dockerfile -t "$image-broker" . > "$tmp/build-broker" 2>&1 || { tail -n 30 "$tmp/build-broker" >&2; exit 1; }
  docker build -q -f relay.Dockerfile -t "$image-relay" . > "$tmp/build-relay" 2>&1 || { tail -n 30 "$tmp/build-relay" >&2; exit 1; }
  echo "Starting the test installation ..."
  docker run -d --privileged --name "$pc" -e DOCKER_TLS_CERTDIR= "$dind" >/dev/null
  wait_for 120 "the Docker engine does not start" "docker info"
  on 'apk add -q jq && mkdir /gc /w'
  # In a job, a new file that is not on GitHub is not in the index of git.
  # COPYFILE_DISABLE: the tar of macOS adds no files "._NAME".
  git ls-files -z --cached --others --exclude-standard | COPYFILE_DISABLE=1 tar --null -T - -c | docker exec -i "$pc" tar -x -C /gc
  on 'chown -R 0:0 /gc'
  docker save "$image-broker" "$image-relay" | on 'docker load -q' >/dev/null
  on "docker tag $image-broker groundcrew-broker:dev && docker tag $image-relay groundcrew-relay:dev"
  on 'cd /gc && docker run --rm --network bridge -v /gc:/gc -w /gc alpine:3 sh scripts/setup.sh >/w/out 2>&1' || fail "no settings"
  on "$up >/w/out 2>&1" || fail "Groundcrew does not start"
  healthy
  on 'umask 077; head -c 16 /dev/urandom | od -An -tx1 | tr -d " \n" > /w/passphrase'
  unlock "--setup --passphrase" || fail "the secret store has no key"
  helper
  service
}

# open ADDRESS TUNNEL_KEY: false when the broker refuses it. Its text is in /w/out.
open() { printf '%s\n%s\n' "$1" "$2" | on 'jq -Rn "{address: input, tunnel_key: input}"' | api POST /api/remote/open 2>"$tmp/refused"; }

# add_agent NAME SERVICES: prints the answer with the key.
add_agent() { printf '{"name":"%s","services":%s}' "$1" "$2" | api POST /api/remote/agents; }

field() { on "jq -r '$1'"; }

# ---- For a person ----

# ask_open reads the address and the key of the tunnel until the entry is open.
ask_open() {
  local address key
  while :; do
    printf 'The public address (for example https://agents.example.com): '
    IFS= read -r address || return 1
    printf 'The key of the tunnel (it stays invisible): '
    IFS= read -rs key || return 1
    echo
    if ! open "$address" "$key"; then
      echo "Not correct: $(sed 's/^.*HTTP [0-9]*: //' "$tmp/refused")"
      continue
    fi
    key=""
    echo "Opening. This takes at most 2 minutes ..."
    while is .opening; do sleep 2; done
    ! is .connected || return 0
    echo "It did not open: $(view | field .fault)"
  done
}

# hand_over makes the remote agent, and tells what to fill in at Claude.
hand_over() {
  add_agent "Claude Duet" '["hackernews"]' > "$tmp/agent" || fail "no agent"
  cat <<X

The remote entry is open. In Claude, add a custom connector:

    URL:             $(field .address < "$tmp/agent")
    Sign-in method:  API key
    Send as:         Authorization: Bearer
    Key:             $(field .key < "$tmp/agent")

Groundcrew shows this key only now. Then ask Duet: "What can you use in Groundcrew?"
The correct answer: Hacker News, read only, and no pages.

The entry stays open until you run: bash scripts/test/remote_try.sh stop
X
}

start() {
  make_computer </dev/null
  cat <<'X'

The test installation runs. In Cloudflare, the service URL of your public address must be:

    http://door:8094

X
  ask_open
  hand_over
}

# ---- For a Linux job ----

# from NETWORK COMMAND: a small container on this network of the computer.
from() { docker exec -i "$pc" docker run --rm -i --network "$1" alpine:3 sh -c "$2"; }
# answer NETWORK URL KEY [HOST]: the status of a request to the entry, or "none".
answer() {
  local auth="" out
  [ -z "$3" ] || auth="--header 'Authorization: Bearer $3'"
  out="$(from "$1" "wget -T 8 -S -O - --header 'Host: ${4:-gc-check.invalid}' $auth --header 'Content-Type: application/json' --header 'Accept: application/json, text/event-stream' --post-data '{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"what_can_i_use\",\"arguments\":{}}}' $2 2>&1" || true)"
  printf '%s\n' "$out" > "$tmp/answer"
  printf '%s\n' "$out" | sed -n 's/.*HTTP\/1\.[01] \([0-9][0-9]*\).*/\1/p' | tail -n 1 | grep . || echo none
}
want() { # WHAT STATUS NETWORK URL KEY [HOST]
  local got
  got="$(answer "$3" "$4" "$5" "${6:-}")"
  [ "$got" = "$2" ] || fail "$1: $got, want $2: $(cat "$tmp/answer")"
}
# reach NETWORK HOST PORT: true when the port opens.
reach() { from "$1" "nc -z -w 4 $2 $3" >/dev/null 2>&1; }
no_way() { ! reach groundcrew-tunnel "$1" "$2" || fail "the tunnel reaches $3"; }
way() { reach "$1" "$2" "$3" || fail "the control does not reach $4, so this check proves nothing"; }
tunnel_gone() { on "test -f /gc/compose.tunnel.yml || exit 1; $compose -f compose.yml -f compose.tunnel.yml ps -aq door tunnel | grep -q . && exit 1; docker network inspect groundcrew-tunnel >/dev/null 2>&1 && exit 1; ! grep -q tunnel .env"; }
broker_id() { on "$compose ps -q broker"; }

check() {
  local first key asked portal gateway own pid f
  make_computer
  tunnel_gone || fail "a new installation has a part of the tunnel"
  is '.on == false and .open == false and .has_key == false and .fault == null' || fail "the view of a new installation: $(view)"
  on 'docker pull -q alpine:3' >/dev/null
  ! reach groundcrew_default broker 8094 || fail "the port of the remote entry is open in a new installation"
  way groundcrew_default broker 8092 "the portal"
  ok "an installation that never used it has no container, no network and no port of the remote entry"

  first="$(broker_id)"
  add_agent "Claude Duet" '[]' > "$tmp/agent"
  key="$(field .key < "$tmp/agent")"
  on 'umask 077; cat > /w/agent_key' <<<"$key"
  # It has the form of a key of Cloudflare, and no tunnel.
  on 'umask 077; a=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d " \n"); s=$(head -c 32 /dev/urandom | base64 | tr -d "\n")
    printf "{\"a\":\"%s\",\"t\":\"%s\",\"s\":\"%s\"}" "$a" "$(cat /proc/sys/kernel/random/uuid)" "$s" | base64 | tr -d "\n" > /w/tunnel_key'
  on 'docker run -d --name listener --network host alpine:3 nc -lk -p 47831 -e true' >/dev/null
  # The name does not exist, so the entry closes again after 90 seconds. The checks of the
  # open entry are in this time. The person first gives something that is not correct.
  { printf 'not an address\nnot a key\nhttps://gc-check.invalid\n'; on 'cat /w/tunnel_key'; echo; } > "$tmp/typed"
  ask_open < "$tmp/typed" > "$tmp/told" 2>&1 &
  asked=$!
  wait_for 60 "the tunnel does not start" "$compose ps tunnel --status running -q | grep ."
  ! tunnel_gone || fail "the check for the parts of the tunnel does not see them, so it proves nothing"
  want "no key" 401 groundcrew-tunnel http://door:8094/mcp ""
  ! grep -qi "groundcrew\|server:" "$tmp/answer" || fail "the answer tells what this is: $(cat "$tmp/answer")"
  want "a wrong key" 401 groundcrew-tunnel http://door:8094/mcp gcr_wrong
  want "a different page" 404 groundcrew-tunnel http://door:8094/api/state "$key"
  want "the name of the relay" 404 groundcrew-tunnel http://door:8094/mcp "$key" door:8094
  want "the key" 200 groundcrew-tunnel http://door:8094/mcp "$key"
  grep -q "page Tools" "$tmp/answer" || fail "the agent does not hear what the owner must do: $(cat "$tmp/answer")"
  ok "the network of the tunnel reaches the remote entry, and only the key opens it"

  portal="$(on "docker inspect -f '{{(index .NetworkSettings.Networks \"groundcrew_default\").IPAddress}}' $first")"
  gateway="$(on "docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' bridge")"
  way groundcrew_default "$portal" 8092 "the portal"
  way groundcrew_default "$gateway" 47831 "a port of the computer"
  way groundcrew_default 1.1.1.1 443 "the internet"
  # The address that Docker would give the computer in this network.
  own="$(on "docker network inspect -f '{{(index .IPAM.Config 0).Subnet}}' groundcrew-tunnel" | sed 's/0\/[0-9]*$/1/')"
  local pids=""
  no_way broker 8092 "the portal by its name" & pids="$pids $!"
  no_way "$portal" 8092 "the portal by its address" & pids="$pids $!"
  no_way "$portal" 8094 "the broker without the relay" & pids="$pids $!"
  no_way door 8092 "the portal through the relay" & pids="$pids $!"
  no_way "$gateway" 47831 "a port of the computer" & pids="$pids $!"
  no_way "$own" 47831 "a port of the computer at the address of its own network" & pids="$pids $!"
  no_way 1.1.1.1 443 "the internet" & pids="$pids $!"
  for pid in $pids; do wait "$pid" || exit 1; done
  # Without the network, all of these would be green too.
  want "the key, after the other checks" 200 groundcrew-tunnel http://door:8094/mcp "$key"
  ok "the network of the tunnel does not reach the portal, a port of the computer or the internet"

  wait_for 60 "cloudflared does not reach Cloudflare" "$compose logs tunnel 2>&1 | grep -qi 'unauthorized\|failed to get tunnel\|invalid tunnel'"
  for f in /w/tunnel_key /w/agent_key; do
    [ -z "$(on "find /gc /var/lib/docker/volumes /var/lib/docker/containers -xdev -type f -exec grep -lF -f $f {} +" || true)" ] || fail "a file on the disk has the text of $f"
    ! on "docker ps -aq | xargs docker inspect | grep -qF -f $f" || fail "docker inspect shows the text of $f"
  done
  ok "cloudflared reaches Cloudflare through the relay, and no key is on the disk or in the settings of a container"

  until_is 150 "the entry does not close again" '.opening == false'
  ! wait "$asked" || fail "the person hears that it is open: $(cat "$tmp/told")"
  grep -q "Not correct: The address is not correct" "$tmp/told" && grep -q "^It did not open: .*gc-check.invalid" "$tmp/told" || fail "the person does not hear what is not correct: $(cat "$tmp/told")"
  is '.on == false and .open == false and .host == "gc-check.invalid" and .has_key and (.fault | contains("gc-check.invalid"))' || fail "the view after a wrong address: $(view)"
  for _ in $(seq 60); do ! tunnel_gone || break; sleep 1; done
  tunnel_gone || fail "a part of the tunnel stays"
  ! reach groundcrew_default broker 8094 || fail "the port is open after a wrong address"
  [ "$(broker_id)" = "$first" ] || fail "the broker started again"
  ok "with a wrong address the entry closes, the tunnel goes, the address stays, and the broker did not stop"

  # An open entry, as after a good address. Only a real tunnel can make this state by itself.
  f=/var/lib/docker/volumes/groundcrew-key-homes/_data/.settings/remote-entry.json
  on "$compose stop broker >/dev/null 2>&1; jq -c '.on = true' $f > /w/state && cat /w/state > $f && $compose up -d --no-deps --force-recreate broker >/w/out 2>&1" || fail "the broker does not start again"
  healthy
  want "the key after a new broker" 200 groundcrew_default http://broker:8094/mcp "$key"
  ok "a new broker opens the entry by itself, and the agent has the same key"

  docker restart -t 20 "$pc" >/dev/null
  wait_for 120 "the Docker engine does not start" "docker info"
  until_is 120 "the store is not locked after a restart of the computer" '.locked and .on and .open == false'
  ! reach groundcrew_default broker 8094 || fail "the entry is open while the store is locked"
  unlock "" || fail "the passphrase does not open the store"
  until_is 30 "the entry does not open after the unlock" '.open and .locked == false'
  want "the key after the unlock" 200 groundcrew_default http://broker:8094/mcp "$key"
  ok "after a restart of the computer the entry opens only when the store is unlocked"

  service
  # What a person copies to Claude.
  hand_over > "$tmp/told"
  grep -q "^ *URL: *https://gc-check.invalid/mcp$" "$tmp/told" || fail "the text for the person has no address"
  want "the second agent" 200 groundcrew_default http://broker:8094/mcp "$(sed -n 's/^ *Key: *//p' "$tmp/told")"
  grep -q '"hackernews"' "$tmp/answer" && grep -q '"read"' "$tmp/answer" || fail "the second agent does not see its service: $(cat "$tmp/answer")"
  ok "an agent sees the service that the owner selected for it, read only"

  api POST /api/remote/close </dev/null || fail "the entry does not close"
  ! reach groundcrew_default broker 8094 || fail "the port is open after the switch off"
  way groundcrew_default broker 8092 "the portal"
  ok "the switch closes the port at once, and the broker continues"
}

"$what"
[ "$what" != check ] || echo "remote_try: all $passed checks passed in $(($(date +%s) - begin)) s"
