#!/bin/bash
#
# runs_real.sh [BASE]: checks with real sandboxes and a real host agent that no sign-in
# and no token of a machine is on a disk. It starts with the version of the commit BASE
# (default: where this branch left main) and updates it while two tasks run. It needs
# only bash, git, curl and Docker:
#
#   linux-run submit -C . --timeout 60m -- bash scripts/test/runs_real.sh
#
# The sandbox image is the public one of the newest release, with two small programs in
# the place of Claude Code and Antigravity. All sign-ins are random, and no provider gets
# a request. The Linux machine is a container with systemd: a restart of it empties its
# memory, as a restart of a computer does. It uses the Docker engine of the installation.
# With less than 15 GiB free, a job there would remove all images that no container uses,
# also the one of the sandbox (linuxPrune): GC_VM_MIN_FREE_KB turns this off.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib-real.sh
. "$(dirname "$0")/lib-real.sh"

release="${GC_REAL_RELEASE:-https://github.com/can-can/groundcrew/releases/latest/download/release.env}"
setup_image="$(curl -fsSL --retry 3 "$release" | sed -n 's/^GC_SETUP_IMAGE=//p')"
[ -n "$setup_image" ] || fail "no newest release"
on "docker run --rm --entrypoint cat $setup_image /opt/groundcrew/images.env > /w/images.env"
execd="$(on "sed -n 's/^GC_IMAGE_EXECD=//p' /w/images.env")"
public="$(on "sed -n 's/^GC_IMAGE_SANDBOX=//p' /w/images.env")"
debian="$(sed -n 's/^FROM \(debian:bookworm-slim@[^ ]*\) AS gh$/\1/p' sandbox.Dockerfile)"

mkdir -p "$tmp/box" "$tmp/machine"
# A fake Antigravity. It keeps a conversation, and it renews its sign-in as the real one
# does: a new file that takes the place of the old one. It says the number of the
# conversations that it finds.
cat > "$tmp/box/agy" <<'P'
#!/bin/bash
d="$HOME/.gemini/antigravity-cli"
grep -q refresh_token "$d/antigravity-oauth-token" || { echo "no sign-in" >&2; exit 3; }
mkdir -p "$d/conversations"
date +%s%N > "$d/conversations/$(date +%s%N).txt"
echo "conversations: $(ls "$d/conversations" | wc -l)"
r="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
printf '{"access_token":"fake-renewed-%s","refresh_token":"fake-refresh-%s"}\n' "$r" "$r" > "$d/antigravity-oauth-token.tmp"
mv "$d/antigravity-oauth-token.tmp" "$d/antigravity-oauth-token"
trap 'exit 0' TERM INT
while :; do sleep 1; done
P
# A fake Claude Code. Its command setup-token gives a new token, as in a sign-in.
cat > "$tmp/box/claude" <<'P'
#!/bin/bash
if [ "${1:-}" = setup-token ]; then
  echo "https://claude.ai/a-fake-sign-in"
  echo "sk-ant-oat01-$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  sleep 600
fi
[ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] || { echo "no sign-in" >&2; exit 3; }
echo ready
trap 'exit 0' TERM INT
while :; do sleep 1; done
P
cat > "$tmp/box/Dockerfile" <<P
FROM $public
USER root
COPY agy claude /usr/local/bin/
RUN chmod 0755 /usr/local/bin/agy /usr/local/bin/claude
USER sandbox
P
cat > "$tmp/machine/Dockerfile" <<P
FROM $debian
RUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus dbus-user-session libpam-systemd ca-certificates curl git procps
COPY docker /usr/local/bin/docker
RUN useradd -m -s /bin/bash runner && echo 'L+ /run/docker.sock - - - - /docker.sock' > /etc/tmpfiles.d/docker.conf && mkdir -p /var/log/journal /var/lib/systemd/linger && touch /var/lib/systemd/linger/runner \\
  && mkdir -p /etc/environment.d && echo GC_VM_MIN_FREE_KB=1 > /etc/environment.d/no-prune.conf
CMD ["/sbin/init"]
P
docker cp -q "$tmp/box" "$pc":/w/box
docker cp -q "$tmp/machine" "$pc":/w/machine
docker cp -q "$repo/scripts/test/upgrade_run_client.mjs" "$pc":/w/client.mjs
on "cp /usr/local/bin/docker /w/machine/docker; chmod 666 /var/run/docker.sock; chmod a+r /w/client.mjs
  (docker pull -q $execd && docker tag $execd opensandbox-execd:stdin-close) & a=\$!
  docker build -q -t groundcrew-sandbox:dev /w/box & b=\$!
  docker build -q -t machine /w/machine & c=\$!
  wait \$a && wait \$b && wait \$c" > "$tmp/images" 2>&1 || { tail -30 "$tmp/images"; fail "the images do not build"; }
echo "The sandbox and the machine are ready after $(($(date +%s) - begin)) s."

more_logs() {
  on 'for c in run-one run-two; do echo "== $c"; docker logs --tail 5 $c 2>&1; cat /w/state/${c#run-}/client.json; done; docker ps -a --format "{{.Names}} {{.Status}}"; docker exec tests-1 journalctl --no-pager -n 25 _SYSTEMD_USER_UNIT=gc-host.service' | sed 's/[0-9a-f]\{64\}/(a token)/g'
}
api() { on "/w/broker api $*"; }
# start_run TASK PROGRAM starts a run, and keeps its connection until end_run.
start_run() {
  local mount=groundcrew_cli_mem:/t:ro token=/t/broker_token
  if on 'test -s /gc/secrets/broker_token'; then mount=/gc/secrets/broker_token:/t:ro token=/t; fi
  on "mkdir -p /w/state/$1 && chmod 777 /w/state/$1 && docker rm -f run-$1 >/dev/null 2>&1; rm -f /w/state/$1/client.json
    docker run --rm --user 0 --network none -v groundcrew-work:/work --entrypoint sh $connector_image -c 'mkdir -p /work/ws/local/$1 && chown -R 1000:1000 /work/ws/local'
    docker run -d --name run-$1 --network groundcrew_default --user 1000:1000 -v /w/client.mjs:/client.mjs:ro -v $mount -e TOKEN_FILE=$token -v /w/state/$1:/state \
      -e RUN_TASK=$1 -e RUN_PROGRAM=$2 -e RUN_ARGV='[]' -e RUN_CWD=/work/ws/local/$1 --entrypoint node $connector_image /client.mjs" >/dev/null
  wait_for "the run $1 does not start: $(on "docker logs run-$1 2>&1" || true)" "grep -q '\"status\":\"streaming\"' /w/state/$1/client.json"
  [ -n "$(box "$1")" ] || fail "there is no sandbox of $1"
  wait_for "the program of $1 does not start" "docker exec $(box "$1") pgrep -x $2"
}
end_run() {
  on "docker kill -s TERM run-$1" >/dev/null
  wait_for "the run $1 does not end" "grep -q '\"exited\":true' /w/state/$1/client.json"
  ! on "grep -q '\"exit_code\":3' /w/state/$1/client.json" || fail "the program of $1 had no sign-in"
}
goes_on() { on "test \"\$(docker inspect -f '{{.State.Running}}' run-$1)\" = true && grep -q '\"exited\":false' /w/state/$1/client.json" || fail "the run $1 ended: $(on "cat /w/state/$1/client.json")"; }
# box TASK: the sandbox that has the work folder of the task open.
box() { on "for c in \$(docker ps -q); do docker inspect -f '{{.Id}} {{range .Mounts}}{{.Destination}} {{end}}' \$c; done | grep -F /work/ws/local/$1 | cut -c 1-12 | head -n 1"; }
in_box() { on "docker exec $(box "$1") sh -c '$2'"; }
# renewed TASK: the sign-in that the fake Antigravity made, to /w/renewed.
renewed() {
  wait_for "Antigravity of $1 did not renew its sign-in" "docker exec $(box "$1") grep -q fake-renewed /dev/shm/gc-agy/antigravity-oauth-token"
  on "umask 077; docker exec $(box "$1") cat /dev/shm/gc-agy/antigravity-oauth-token | grep -oE 'fake-(renewed|refresh)-[0-9a-f]+' > /w/renewed"
}
# box_clean TASK: no file that the sandbox made on its disk has a sign-in. (clean looks at
# the volumes, and so at the home folder.)
box_clean() {
  on "c=$(box "$1"); docker diff \$c | grep -v '^D' | cut -c 3- > /w/diff; docker cp /w/texts \$c:/tmp/texts >/dev/null; docker cp /w/diff \$c:/tmp/diff >/dev/null
    found=\$(docker exec -u 0 \$c sh -c 'while IFS= read -r f; do [ ! -f \"\$f\" ] || case \"\$f\" in /dev/*|/proc/*|/tmp/texts) ;; *) grep -lF -f /tmp/texts \"\$f\" ;; esac; done < /tmp/diff'); docker exec -u 0 \$c rm -f /tmp/texts /tmp/diff
    test -z \"\$found\"" || fail "a file of the sandbox of $1 has a sign-in"
}
no_memory() { wait_for "the memory of the sandbox of $1 has a file of a run still" "test -z \"\$(docker exec $(box "$1") sh -c 'ls -A /dev/shm' | grep '^gc-')\""; }
conversations() { wait_for "the home folder does not have $1 conversations" "test \"\$(find /var/lib/docker/volumes/groundcrew-key-homes/_data/*/.gemini/antigravity-cli/conversations/ -name '*.txt' | wc -l)\" = $1"; }
# own_agent FILE: connects a coding agent of the person, as skills/groundcrew/api.sh does,
# and puts its token into FILE. The broker keeps the SHA-256 of the token.
own_agent() {
  on "umask 077; ask() { curl -fsS -H 'Content-Type: application/json' -d @- http://localhost:3200/v1/access; }
    echo '{\"agent\":\"Test agent\"}' | ask > /w/access &&
    /w/broker api --data \"{\\\"code\\\":\\\"\$(jq -r .code /w/access)\\\",\\\"artifacts\\\":true}\" POST /api/own-agents/allow >/dev/null &&
    jq '{secret}' /w/access | ask | jq -er .token > $1; rm -f /w/access; test -s $1" || fail "the agent on the computer does not connect"
}
own_works() { # the token in the file $1 is good, and the disk has its SHA-256
  on "printf 'header = \"Authorization: Bearer %s\"\n' \"\$(cat $1)\" | curl -fsS -K - -H 'X-Groundcrew-Task: check' http://localhost:3200/v1/me | jq -e '.agent == \"Test agent\"'" >/dev/null || fail "the agent on the computer has no access"
  on "grep -qF \"\$(tr -d '\\n' < $1 | sha256sum | cut -c 1-64)\" /var/lib/docker/volumes/groundcrew-key-homes/_data/.settings/own-agents.json" || fail "the broker did not save the agent"
}
texts() { on "umask 077; cat $* | grep . | sort -u > /w/texts"; }

on "cp -a /old /gc && cd /gc && $setup_sh >/dev/null && docker tag $id-old groundcrew-broker:dev && GC_NO_HINT=1 sh scripts/build-sandbox.sh --no-build >/dev/null"
on 'umask 077; r() { head -c 16 /dev/urandom | od -An -tx1 | tr -d " \n"; }
  echo "fake-claude-$(r)" > /w/claude; echo "fake-access-$(r)" > /w/agy; echo "fake-refresh-$(r)" >> /w/agy
  cp /w/claude /gc/secrets/claude_oauth_token
  printf "{\"access_token\":\"%s\",\"refresh_token\":\"%s\"}\n" "$(sed -n 1p /w/agy)" "$(sed -n 2p /w/agy)" > /gc/secrets/agy_auth.json
  chown 1000:1000 /gc/secrets/claude_oauth_token /gc/secrets/agy_auth.json'
# A sandbox with no run pauses after 20 seconds, not after 30 minutes.
quick() { on "sed -i 's/^      - serve\$/      - serve\\n      - --gc-interval=3s\\n      - --idle-stop=20s/' /gc/compose.yml && grep -q idle-stop /gc/compose.yml"; }
quick
on "cd /gc && $up >/w/out 2>&1" || fail "the old version does not start"
healthy

# ---- A Linux machine that joins the old version ----
gate="$(on "docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'")"
on "docker run -d --name tests-1 --privileged --cgroupns private --tmpfs /run --tmpfs /run/lock -v /var/run/docker.sock:/docker.sock machine" >/dev/null
m() { on "docker exec tests-1 $*"; }
as_runner() { on "docker exec -i -u runner -e XDG_RUNTIME_DIR=/run/user/1000 tests-1 bash -c '$1'"; }
wait_for "the machine does not start" "docker exec -u runner -e XDG_RUNTIME_DIR=/run/user/1000 tests-1 systemctl --user show-environment"
join() { # runs the join command that the portal gave
  on "jq -r .command < /w/code > /w/join_command && docker exec -i -u runner tests-1 bash < /w/join_command > /w/out 2>&1; rm -f /w/code /w/join_command; grep -q 'connected. tests-1 is in Groundcrew' /w/out" || fail "the machine does not join"
}
connected() { on "docker exec tests-1 journalctl _SYSTEMD_USER_UNIT=gc-host.service --no-pager | grep -c 'connected to the broker'" || true; }
api "--data '{\"os\":\"linux\",\"name\":\"tests-1\",\"agents\":[\"all\"],\"address\":\"$gate\"}' POST /api/macs > /w/code" || fail "the portal does not add the machine"
join
on "docker exec tests-1 sh -c 'tr \"\\000\" \"\\n\" < /proc/\$(pgrep -x gc-host)/environ' | grep -qx GC_VM_MIN_FREE_KB=1" || fail "a job of the machine can remove the images of the installation"
wait_for "the check job of the machine does not end" "cd /gc && docker compose logs broker | grep -q 'tests-1: the check job: done'"
on "docker image inspect groundcrew-sandbox:dev >/dev/null" || fail "the check job of the machine removed the image of the sandbox"
m test -s /home/runner/.config/gc-host/token || fail "the old host agent has no token file"
on "umask 077; docker exec tests-1 cat /home/runner/.config/gc-host/token > /w/old_machine"

own_agent /w/own

# ---- The update with two tasks that run ----
start_run one claude
start_run two agy
on "docker tag $id-new groundcrew-broker:dev && cp -a /new/. /gc/ && cd /gc && $setup_sh >/dev/null"
quick
on "cd /gc && $up >/w/out 2>&1" || fail "the new version does not start"
state '"locked":false' '"on_disk":true'
wait_for "the two runs are not back: $(on '/w/broker update-state' || true)" '/w/broker update-state | grep -qE "^2 0 2 2 0\$"'
sleep 5
goes_on one
goes_on two
end_run one
end_run two
ok "the update from the old version with two tasks: the two go on, and end normally"

wait_for "the old host agent does not connect to the new version" "/w/broker api GET /api/macs | jq -e '.macs[] | select(.name == \"tests-1\") | .token_on_disk == true'"
api "--data '{}' POST /api/macs/tests-1/code > /w/code"
join
! m test -e /home/runner/.config/gc-host/token || fail "the token file of the old host agent is there still"
wait_for "the portal says that the token is on the disk still" "/w/broker api GET /api/macs | jq -e '.macs[] | select(.name == \"tests-1\") | .token_on_disk != true'"
ok "a machine with a token file works with the new version, and a new join command takes the token off its disk"

unlock "--setup --auto" || fail "the move does not end"
state '"locked":false' '"on_disk":false'
[ -z "$(on 'ls -A /gc/secrets')" ] || fail "secrets/ has a file still"
wait_for "the home folder has a sign-in of the old version still" "! grep -rqF -f /w/agy /var/lib/docker/volumes/groundcrew-key-homes/_data"
inner_texts 5
clean /w/claude /w/agy /w/inner
own_works /w/own
clean /w/own
ok "an agent on the computer that connected to the old version still has access, and its token is in no file, log or container setting of Groundcrew"
ok "after the move, the sign-ins of the old version and the tokens between the containers are in no file, log or container setting"

# ---- A run with a renewal ----
start_run two agy
renewed two
texts /w/agy /w/claude /w/renewed /w/inner
clean /w/agy /w/renewed
box_clean two
ok "Antigravity runs and renews its sign-in: the old and the new sign-in are only in the memory of the sandbox"
end_run two
no_memory two
clean /w/agy /w/renewed
conversations 2
ok "after the run, the memory has no sign-in, the home folder never had one, and the conversations are there"

# ---- The broker stops in the middle of a run ----
start_run two agy
renewed two
broker_box="$(on 'cd /gc && docker compose ps -q broker')"
on "docker kill $broker_box >/dev/null; sleep 2; docker start $broker_box >/dev/null"
state '"locked":false'
wait_for "the run is not back" '/w/broker update-state | grep -qE "^1 0 1 1 0\$"'
goes_on two
end_run two
no_memory two
clean /w/renewed
ok "the broker is killed in a run: it opens with no new unlock, the run goes on, and its sign-in goes away at the end"
start_run two agy
renewed two
on "docker kill $broker_box >/dev/null"
in_box two "pkill -TERM -x agy"
sleep 2
on "docker start $broker_box >/dev/null"
state '"locked":false'
no_memory two
clean /w/renewed
ok "the run ends while the broker is off: the broker removes the sign-in after its start"

# ---- A sandbox with no run ----
start_run one claude
start_run two agy
renewed two
end_run one
end_run two
wait_for "the sandbox does not pause" "test \"\$(docker inspect -f '{{.State.Paused}}' $(box two))\" = true"
clean /w/agy /w/claude /w/renewed
conversations 5
on "docker unpause $(box two)" >/dev/null
[ -z "$(in_box two 'ls -A /dev/shm' | grep '^gc-' || true)" ] || fail "the memory of the paused sandbox had a file of a run"
ok "a sandbox with no run is paused: its home folder and its memory have no sign-in, and all conversations are there"

# ---- The Linux machine starts again ----
machine_clean() {
  on "docker diff tests-1 | grep -v '^D' | cut -c 3- > /w/diff; docker cp /w/machine_texts tests-1:/tmp/texts; docker cp /w/diff tests-1:/tmp/diff
    found=\$(docker exec tests-1 sh -c 'while IFS= read -r f; do [ ! -f \"\$f\" ] || case \"\$f\" in /run/*|/proc/*|/sys/*|/dev/*|/tmp/texts) ;; *) grep -lF -f /tmp/texts \"\$f\" ;; esac; done < /tmp/diff'); docker exec tests-1 rm -f /tmp/texts /tmp/diff
    test -z \"\$found\"" >/dev/null || fail "the disk of the machine has its token"
}
machine_token() { on "umask 077; docker exec tests-1 cat /run/user/1000/gc-host/token > /w/machine_token; cat /w/old_machine /w/machine_token | grep . > /w/machine_texts"; }
machine_token
machine_clean
clean /w/machine_token
before="$(connected)"
on "docker restart -t 20 tests-1" >/dev/null
wait_for "the machine does not ask" "/w/broker api GET /api/state | jq -e '.macs[] | select(.name == \"tests-1\") | .asks | length == 1'"
! m test -s /run/user/1000/gc-host/token || fail "the machine has a token before the permission"
[ "$(connected)" = "$before" ] || fail "the machine connects with no permission"
ask="$(on "/w/broker api GET /api/state | jq -r '.macs[] | select(.name == \"tests-1\") | .asks[0].id'")"
api "--data '{}' POST /api/macs/tests-1/allow/$ask" >/dev/null || fail "Allow does not work"
wait_for "the machine does not connect after Allow" "docker exec tests-1 test -s /run/user/1000/gc-host/token && /w/broker api GET /api/state | jq -e '.macs[] | select(.name == \"tests-1\") | .asks == null'"
[ "$(connected)" -gt "$before" ] || { sleep 10; [ "$(connected)" -gt "$before" ]; } || fail "the machine did not connect again"
on 'cp /w/machine_token /w/machine_before'
machine_token
! on 'cmp -s /w/machine_token /w/machine_before' || fail "the token of the machine is the same after the restart"
machine_clean
clean /w/machine_token
ok "a Linux machine with no TPM starts again: it asks, one Allow in the portal connects it, and its token is never on its disk"

# ---- A new installation ----
on 'docker ps -aq | xargs docker rm -fv' >/dev/null
delete_all
on 'docker volume ls -q | xargs docker volume rm' >/dev/null
on "cp -a /new /gc && cd /gc && $setup_sh >/dev/null"
quick
on "cd /gc && $up >/w/out 2>&1" || fail "the new installation does not start"
state '"needs_setup":true'
unlock "--setup --auto" || fail "the setup does not end"
state '"locked":false' '"mode":"mac_keychain"'
wait_for "the portal does not start the sign-in" "/w/broker api --data '{}' POST /api/logins/claude/connect"
wait_for "the sign-in in the portal does not end" "cd /gc && docker compose logs broker | grep -q 'sign-in claude: the owner signed in'"
start_run one claude
on "umask 077; docker exec $(box one) sh -c 'cat /proc/\$(pgrep -x claude | head -n 1)/environ' | tr '\\000' '\\n' | sed -n 's/^CLAUDE_CODE_OAUTH_TOKEN=//p' > /w/new_sign_in; cp /w/keychain /w/new_store_key; /w/broker connector-key --get > /w/new_connector_key"
own_agent /w/new_own
own_works /w/new_own
inner_texts 5
new_texts="/w/new_sign_in /w/new_store_key /w/new_connector_key /w/new_own /w/inner"
texts "$new_texts"
# shellcheck disable=SC2086 # Five files.
clean $new_texts
box_clean one
end_run one
no_memory one
# shellcheck disable=SC2086 # Five files.
clean $new_texts
[ -z "$(on 'ls -A /gc/secrets')" ] || fail "secrets/ has a file"
ok "a new installation, a sign-in in the portal and a run: no key, token or sign-in is in a file, a log or a container setting"

echo "runs_real: all $passed checks passed in $(($(date +%s) - begin)) s"
