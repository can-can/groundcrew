#!/bin/bash
# shellcheck disable=SC2034 # The checks use the variables.
#
# lib-real.sh [BASE]: the part that the checks with real containers share (unlock_real.sh,
# runs_real.sh). It builds the broker of the commit BASE and of this folder, and starts
# "the computer": a container with its own Docker engine. A kill of it is a power cut, and
# its memory files are empty after it. $pc_args has more words for "docker run". In the computer:
#
#   /old /new   the files of the two versions
#   /gc         the installation
#   /w          the programs of the check. Its files are not a part of the installation
set -euo pipefail

repo="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$repo"
base="${1:-$(git merge-base HEAD origin/main)}"
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$base"
id="gc-real-${GC_JOB_ID:-$$}"
pc="$id-pc"
connector_image="$(sed -n 's/^ *image: \(ghcr.io\/oomol-lab\/open-connector@[^ ]*\)$/\1/p' compose.yml)"
dind="$(sed -n 's/^FROM \(docker:29-dind@[^ ]*\) .*/\1/p' setup.Dockerfile)"
tmp="$(mktemp -d)"
passed=0
begin="$(date +%s)"
ok() { passed=$((passed + 1)); echo "PASS $(($(date +%s) - begin)) s: $*"; }
fail() {
  echo "FAIL $(($(date +%s) - begin)) s: $*" >&2
  # The logs of the broker have no key. The state has only names and flags.
  on 'cd /gc && docker compose ps -a; docker compose logs --tail 40 broker connector; cat /w/out' >&2 || true
  more_logs >&2 || true
  exit 1
}
more_logs() { :; }
trap 'docker rm -fv "$pc" >/dev/null 2>&1 || true; docker rmi "$id-new" "$id-old" >/dev/null 2>&1 || true; rm -rf "$tmp"' EXIT

# on runs a command on the computer.
on() { docker exec -i "$pc" sh -c "$1"; }
wait_for() { # WHAT COMMAND
  local end=$(($(date +%s) + 150))
  until on "$2" >/dev/null 2>&1; do
    [ "$(date +%s)" -lt "$end" ] || fail "$1"
    sleep 1
  done
}
engine_up() { wait_for "the Docker engine does not start" "docker info"; }
# state FLAG...: waits until the broker says all of these, for example '"locked":true'.
# The broker does not say "on_disk" when it is false.
state() {
  local want="" s
  for s in "$@"; do
    case "$s" in
      '"on_disk":false') want="$want && ! printf '%s' \"\$s\" | grep -qF '\"on_disk\":true'" ;;
      *) want="$want && printf '%s' \"\$s\" | grep -qF '$s'" ;;
    esac
  done
  wait_for "the state is not $*: $(on '/w/broker unlock-status' 2>&1 || true)" "s=\"\$(/w/broker unlock-status)\" $want"
}
restart_pc() { docker restart -t 20 "$pc" >/dev/null; engine_up; }
power_cut() { docker kill "$pc" >/dev/null; docker start "$pc" >/dev/null; engine_up; }
unlock() { on "/w/gc unlock $1 > /w/out 2>&1"; }
# service is one call of the unlock service, which comes each 30 seconds.
service() {
  wait_for "the broker does not answer" "/w/broker unlock-status"
  on "/w/gc unlock --service > /w/out 2>&1"
}
# row put|get: a fake OAuth client in the encrypted data of OpenConnector.
row() { on "cd /gc && docker compose exec -T connector sh -c 'K=\$(cat /run/gc-connector/encryption_key 2>/dev/null || printf %s \"\$OOMOL_CONNECT_ENCRYPTION_KEY\") exec node --no-warnings --input-type=module - \"\$@\"' _ $1 < /w/row.mjs"; }
row_ok() { wait_for "OpenConnector cannot read its data" "cd /gc && docker compose exec -T connector sh -c 'K=\$(cat /run/gc-connector/encryption_key) exec node --no-warnings --input-type=module - get' < /w/row.mjs | grep -qF \"\$(cat /w/secret)-row\""; }
# clean TEXT_FILE...: no file of the volumes, the containers and the folder has the text.
# -xdev leaves out the memory files, which are not on the disk.
clean() {
  local f
  for f in "$@"; do
    on "test -s $f" || fail "the check has no text: $f"
    [ -z "$(on "find /gc /var/lib/docker/volumes /var/lib/docker/containers -xdev -type f -exec grep -lF -f $f {} +" || true)" ] || fail "a file on the disk has the text of $f"
    ! on "docker ps -aq | xargs docker inspect | grep -qF -f $f" || fail "docker inspect shows the text of $f"
  done
}
# inner_texts puts all tokens between the containers into the file /w/inner. They are in
# the memory volumes. The JSON file of Open Artifacts is not one line with a token.
inner_texts() {
  on "umask 077; for f in /var/lib/docker/volumes/*_mem/_data/*; do [ ! -f \"\$f\" ] || { cat \"\$f\"; echo; }; done | grep -xE '[0-9A-Za-z_-]{20,}' | sort -u > /w/inner"
  [ "$(on "wc -l < /w/inner")" -ge "$1" ] || fail "fewer than $1 tokens are in memory"
}
portal() { on "/w/portal $1 '${2:-}'"; }

echo "The base version: $(git log -1 --format='%h %s' "$base")"
mkdir "$tmp/old" "$tmp/new" "$tmp/w"
git archive "$base" | tar -x -C "$tmp/old"
git ls-files -z | tar --null -T - -c | tar -x -C "$tmp/new"
docker build -q -f "$tmp/old/broker.Dockerfile" -t "$id-old" "$tmp/old" > "$tmp/build-old" 2>&1 & b1=$!
docker build -q -f "$tmp/new/broker.Dockerfile" -t "$id-new" "$tmp/new" > "$tmp/build-new" 2>&1 & b2=$!
wait "$b1" || { tail -20 "$tmp/build-old"; exit 1; }
wait "$b2" || { tail -20 "$tmp/build-new"; exit 1; }
server_image="$(sed -n 's/^ *image: \(opensandbox\/server@.*\)$/\1/p' compose.yml)"
echo "The images are ready after $(($(date +%s) - begin)) s."

cat > "$tmp/w/security" <<'X'
#!/bin/sh
# The keychain is a file.
k="${GC_FAKE_KEYCHAIN:-/w/keychain}"
case "$1" in
  -i) IFS= read -r line; printf '%s\n' "$line" | sed -n 's/.*-w "\([^"]*\)".*/\1/p' > "$k" ;;
  find-generic-password) [ -s "$k" ] || { echo "security: The specified item could not be found in the keychain." >&2; exit 44; }; cat "$k" ;;
  *) exit 1 ;;
esac
X
# This docker stops at a command, so that the power cut comes there.
cat > "$tmp/w/bin-docker" <<'X'
#!/bin/sh
if [ -s /w/cut_at ]; then
  case "$*" in *"$(cat /w/cut_at)"*)
    [ "$(cat /w/cut_when)" = before ] || /usr/local/bin/docker "$@"
    touch /w/cut; sleep 600 ;;
  esac
fi
exec /usr/local/bin/docker "$@"
X
cat > "$tmp/w/gc" <<'X'
#!/bin/sh
export PATH="/w/bin:$PATH" GC_TEST_UNLOCK=1 GC_UNLOCK_ID=test GC_SKIP_SERVICE_LOAD=1 GC_LAUNCH_AGENTS_DIR=/w/agents
export GC_UNLOCK_OS="${GC_UNLOCK_OS:-Darwin}" GC_SECURITY_BIN=/w/security
cd /gc && exec sh scripts/groundcrew "$@"
X
cat > "$tmp/w/broker" <<'X'
#!/bin/sh
cd /gc && exec docker compose exec -T broker /usr/local/bin/sandbox-broker "$@" </dev/null
X
cat > "$tmp/w/portal" <<'X'
#!/bin/sh
# portal PATH BODY: one request to the portal, as the browser of the owner.
set -e
: > /w/jar
link="$(/w/broker portal-link | head -n 1)"
page="${link%%/#link=*}"
post() { curl -fsS -b /w/jar -c /w/jar -H 'X-Broker-Page: 1' -H 'Content-Type: application/json' -H "Origin: $page" -d "$2" "$page$1"; }
post /api/sign-in/link "{\"code\":\"${link##*#link=}\"}" >/dev/null
post "$1" "$2"
rm -f /w/jar
X
cat > "$tmp/w/row.mjs" <<'X'
import { createNodeRuntimeDatabase } from "/app/src/server/storage/node-runtime-database.ts";
import { createSecretCodec } from "/app/src/server/secrets/secret-codec.ts";
const db = await createNodeRuntimeDatabase({ backend: "sqlite", path: "/app/data/connect.sqlite", secretCodec: createSecretCodec(process.env.K) });
const [, , what, secret] = process.argv;
if (what === "put") await db.oauthClientConfigStore.set({ service: "github", clientId: "fake", clientSecret: secret });
else console.log((await db.oauthClientConfigStore.get("github"))?.clientSecret ?? "no row");
await db.close();
X
mkdir "$tmp/w/bin"
mv "$tmp/w/bin-docker" "$tmp/w/bin/docker"
chmod -R a+rX "$tmp"; chmod a+x "$tmp/w/bin/docker" "$tmp/w/gc" "$tmp/w/broker" "$tmp/w/portal" "$tmp/w/security"

# shellcheck disable=SC2154 # A check can set pc_args.
docker run -d --privileged --name "$pc" ${pc_args[@]+"${pc_args[@]}"} -e DOCKER_TLS_CERTDIR= "$dind" >/dev/null
engine_up
docker cp -q "$tmp/w" "$pc":/w
docker cp -q "$tmp/old" "$pc":/old
docker cp -q "$tmp/new" "$pc":/new
on 'apk add -q curl jq && chown -R 0:0 /old /new /w'
docker save "$id-old" "$id-new" | on 'docker load -q' >/dev/null
on "for i in $connector_image $server_image; do docker pull -q \$i >/dev/null & done; wait"
up="docker compose up -d --no-build opensandbox-server work-init broker connector"
setup_sh="docker run --rm --network bridge -v /gc:/gc -w /gc alpine:3 sh scripts/setup.sh"

healthy() { wait_for "the broker is not healthy" 'cd /gc && test "$(docker inspect -f "{{.State.Health.Status}}" "$(docker compose ps -q broker)")" = healthy'; }
delete_all() { on 'cd /gc && docker compose down -v >/dev/null 2>&1; cd / && rm -rf /gc /w/keychain /w/agents'; }

