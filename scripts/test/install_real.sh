#!/bin/sh
#
# install_real.sh FROM WAY [PREV]: installs Groundcrew on this computer as a person does
# it, checks it, and deletes it with its data. It is for a clean machine: the workflow
# Release uses it. It needs Docker, curl, jq, and python3 for a folder.
#
#   FROM  the folder of scripts/release.sh, or https://ez2.dev/groundcrew
#   WAY   direct     curl ... | sh
#         container  docker run ..., and then curl ... | sh for the command groundcrew
#         upgrade    install PREV (URL or folder), start an active run, test automatic
#                    rollback on a deliberately broken update, upgrade to FROM while the
#                    run continues, and verify rollback compatibility unless FROM sets
#                    GC_MANUAL_BELOW for PREV
set -eu

from="${1:-}" way="${2:-}" prev="${3:-}"
case "$way:$from:${prev:-x}" in
  direct:?*:x | container:?*:x) ;;
  upgrade:?*:?*) [ -n "$prev" ] || { echo "usage: sh scripts/test/install_real.sh FOLDER upgrade PREV_URL|PREV_FOLDER" >&2; exit 2; } ;;
  *) echo "usage: sh scripts/test/install_real.sh FOLDER|URL direct|container | sh scripts/test/install_real.sh FOLDER upgrade PREV" >&2; exit 2 ;;
esac

repo="$(cd "$(dirname "$0")/../.." && pwd)"
start="$(date +%s)"
step() { echo "== $(($(date +%s) - start)) s: $* =="; }
fail() { echo "install_real: $*" >&2; exit 1; }
# bad tells a fault, and the next checks run too.
faults=0
bad() { faults=$((faults + 1)); echo "install_real: FAULT: $*" >&2; }

# there prints all that Docker has. An uninstall gives the same list as before the install.
there() {
  docker ps -a --format 'container {{.Names}}'
  docker volume ls --format 'volume {{.Name}}'
  docker network ls --format 'network {{.Name}}'
  docker images -a --digests --format 'image {{.Repository}}:{{.Tag}} {{.Digest}} {{.ID}}'
}

# ver_lt is true when semver $1 < $2.
ver_lt() { echo "$1.$2" | awk -F. '{ for (i = 1; i <= 3; i++) if ($i != $(i + 3)) exit !($i + 0 < $(i + 3) + 0); exit 1 }'; }

wait_ready() {
  end=$(($(date +%s) + 1200))
  until groundcrew info --json > "$tmp/info.json" &&
    jq -e '[.steps[] | select(.state == "done") | .id] | contains(["engine", "settings", "images", "services", "sandbox_check"])' "$tmp/info.json" >/dev/null; do
    ! jq -e 'any(.steps[]; .state == "failed")' "$tmp/info.json" >/dev/null || { jq . "$tmp/info.json"; fail "a step failed"; }
    [ "$(date +%s)" -lt "$end" ] || { jq . "$tmp/info.json"; fail "the steps are not done after 20 minutes"; }
    sleep 5
  done
  jq -r '.steps[] | "\(.state)\t\(.id)\t\(.detail // "")"' "$tmp/info.json"
}

# programs_there [CONTAINER] is a fault for each agent program that does not start. The
# status of the broker does not name a program that did not come.
programs_there() {
  sh "$repo/scripts/test/programs_there.sh" "$@" > "$tmp/programs" || bad "an agent program is not good: $(sed -n 's/^FAULT: //p' "$tmp/programs" | paste -sd ';' -)"
  cat "$tmp/programs"
}

# set_passphrase does what a person does on a computer with no secure storage. In an
# installation that is not new, all keys leave the disk then.
set_passphrase() {
  pass="fake passphrase $(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  printf '%s\n%s\n' "$pass" "$pass" | groundcrew unlock --setup --passphrase || bad "groundcrew does not take the passphrase"
}

# no_keys_on_disk: no key, token or sign-in is in a file of Groundcrew, in a log or in the
# settings of a container. $more_text is one more text to look for.
no_keys_on_disk() {
  helper="$(sed -n 's/.*image:[[:space:]]*\(alpine@sha256:[0-9a-f]*\).*/\1/p' "$HOME/.groundcrew/compose.yml" | head -n 1)"
  docker run --rm --network none -v "$HOME/.groundcrew/secrets:/s:ro" "$helper" ls -A /s > "$tmp/left"
  [ ! -s "$tmp/left" ] || bad "secrets/ has a file still: $(tr '\n' ' ' < "$tmp/left")"
  # The volumes in memory have the keys and the tokens. A new container gets them, and
  # its own memory has the list, so this check writes no key to the disk either.
  set --
  for v in $(docker volume ls -q | grep '^groundcrew_.*_mem$'); do set -- "$@" -v "$v:/mem/$v:ro"; done
  { docker ps -aq | xargs docker inspect; for c in $(docker ps -aq); do docker logs "$c" 2>&1; done; } | tr '\000' ' ' |
    docker run --rm -i --network none --tmpfs /list "$@" -v "$HOME/.groundcrew:/disk/folder:ro" \
      -v /var/lib/docker/volumes:/disk/volumes:ro -e "TEXT=${more_text:-}" -e "PASS=$pass" "$helper" sh -c '
        umask 077
        { for f in /mem/*/*; do [ ! -f "$f" ] || { cat "$f"; echo; }; done | tr "\",:{} " "\n" | grep -xE "[0-9A-Za-z_-]{20,}"; echo "$PASS"; echo "$TEXT"; } | grep . | sort -u > /list/texts
        n="$(wc -l < /list/texts)"
        [ "$n" -ge 7 ] || { echo "only $n texts to look for"; exit 1; }
        ! grep -qF -f /list/texts || { echo "a log or a container setting"; exit 1; }
        found="$(for d in /disk/folder /disk/volumes; do find "$d" -xdev -type f -exec grep -lF -f /list/texts {} +; done)"
        [ -z "$found" ] || { echo "$found"; exit 1; }
        echo "$n keys, tokens and sign-ins: none is in a file, a log or a container setting"' > "$tmp/scan" ||
    bad "a key, a token or a sign-in is on the disk: $(head -n 5 "$tmp/scan" | tr '\n' ' ')"
  cat "$tmp/scan"
}

sign_in_portal() {
  link="$(groundcrew open)"
  page="${link%%/#link=*}"
  curl -fsS "$page/" | grep -q '<div id="root"' || bad "the portal does not open"
  [ "$(curl -s -o /dev/null -w '%{http_code}' "$page/api/state")" = 401 ] || bad "the portal is open with no sign-in"
  curl -fsS -o /dev/null -c "$tmp/cookies" -H 'X-Broker-Page: 1' -H 'Content-Type: application/json' -H "Origin: $page" \
    -d "{\"code\":\"${link##*#link=}\"}" "$page/api/sign-in/link" || bad "the link does not sign in"
  curl -fsS -b "$tmp/cookies" "$page/api/state" | jq -e type >/dev/null || bad "the portal gives no state after the sign-in"
}

broker_id() {
  docker ps -q --filter label=com.docker.compose.service=broker --filter label=com.docker.compose.oneoff=False | head -n 1
}

update_state() {
  c="$(broker_id)"
  [ -n "$c" ] && docker exec "$c" /usr/local/bin/sandbox-broker update-state </dev/null
}

[ ! -e "$HOME/.groundcrew" ] || fail "this computer has a folder ~/.groundcrew"
tmp="$(mktemp -d)"
server="" server_prev="" server_broken="" client_cid="" broken_reg=""
cleanup() {
  [ -z "$client_cid" ] || docker rm -f "$client_cid" >/dev/null 2>&1 || true
  [ -z "$broken_reg" ] || docker rm -f "$broken_reg" >/dev/null 2>&1 || true
  [ -z "$server" ] || kill "$server" 2>/dev/null || true
  [ -z "$server_prev" ] || kill "$server_prev" 2>/dev/null || true
  [ -z "$server_broken" ] || kill "$server_broken" 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
there | sort > "$tmp/before"
! grep -E '^(container|volume) groundcrew' "$tmp/before" || fail "this computer has a Groundcrew"

# ---- Upgrade, rollback and downgrade-safety test ----
if [ "$way" = upgrade ]; then
  [ -f "$from/release.env" ] || fail "missing $from/release.env"
  new_version="$(sed -n 's/^GC_VERSION=//p' "$from/release.env")"
  manual_below="$(sed -n 's/^GC_MANUAL_BELOW=//p' "$from/release.env")"

  case "$prev" in
    https://*) prev_site="$prev" ;;
    *)
      python3 -m http.server 8001 --bind 127.0.0.1 --directory "$prev" > "$tmp/server-prev.log" 2>&1 &
      server_prev=$!
      prev_site=http://127.0.0.1:8001 ;;
  esac
  curl -fsSL --retry 10 --retry-connrefused --retry-delay 1 -o "$tmp/prev.env" "$prev_site/release.env"
  prev_version="$(sed -n 's/^GC_VERSION=//p' "$tmp/prev.env")"
  [ -n "$prev_version" ] || fail "cannot read GC_VERSION from $prev_site/release.env"

  step "install previous release ($prev_version, $(uname -m))"
  curl -fsSL "$prev_site/install.sh" | GC_RELEASE_URL="$prev_site/release.env" sh
  PATH="$HOME/.local/bin:$HOME/bin:$PATH"
  wait_ready
  sign_in_portal
  prev_broker_image="$(docker inspect -f '{{.Image}}' "$(broker_id)")"
  prev_setup_image="$(sed -n 's/^GC_SETUP_IMAGE=//p' "$HOME/.groundcrew/release.env")"
  bridge_gw="$(sed -n 's/^GC_GATEWAY=//p' "$HOME/.groundcrew/.env" | head -n 1)"
  [ -n "$bridge_gw" ] || fail "cannot read GC_GATEWAY from $HOME/.groundcrew/.env"

  # Serve the new release on the Docker bridge gateway so "groundcrew update"
  # (which fetches GC_RELEASE_URL from inside the setup container) can reach it.
  python3 -m http.server 8000 --bind "$bridge_gw" --directory "$from" > "$tmp/server-new.log" 2>&1 &
  server=$!
  new_site="http://$bridge_gw:8000"
  curl -fsSL --retry 10 --retry-connrefused --retry-delay 1 -o "$tmp/new.env" "$new_site/release.env"

  step "start an active run without contacting a model provider"
  # Write a dummy claude token and task work dir via a short-lived helper container
  # using the already-pulled alpine image (secrets/ is owned by uid 1000).
  alpine_img="$(sed -n 's/.*image:[[:space:]]*\(alpine@sha256:[0-9a-f]*\).*/\1/p' "$HOME/.groundcrew/compose.yml" | head -n 1)"
  artifacts_img="$(sed -n 's/^GC_IMAGE_ARTIFACTS=//p' "$HOME/.groundcrew/images.env" | head -n 1)"
  [ -n "$alpine_img" ] && [ -n "$artifacts_img" ] || fail "missing alpine or artifacts image in installed files"
  claude_text="test-upgrade-dummy-token-$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  docker run --rm --network none -e "TEXT=$claude_text" -v "$HOME/.groundcrew/secrets:/s" -v groundcrew-work:/work "$alpine_img" sh -euc '
    printf "%s\n" "$TEXT" > /s/claude_oauth_token
    chown 1000:1000 /s/claude_oauth_token
    chmod 0600 /s/claude_oauth_token
    mkdir -p /work/ws/local/upgrade-test
    chown -R 1000:1000 /work/ws/local
  '
  mkdir -p "$tmp/client"
  chmod 0777 "$tmp/client"
  # An older release has the token of the broker in a file, a newer one only in memory.
  token_mount=groundcrew_cli_mem:/gc-cli:ro token_file=/gc-cli/broker_token
  if docker run --rm --network none -v "$HOME/.groundcrew/secrets:/s:ro" "$alpine_img" test -s /s/broker_token; then
    token_mount="$HOME/.groundcrew/secrets/broker_token:/tok:ro" token_file=/tok
  fi
  client_cid="$(docker run -d --name groundcrew-upgrade-test-client --network groundcrew_default \
    --user 1000:1000 \
    -v "$repo/scripts/test/upgrade_run_client.mjs:/client.mjs:ro" \
    -v "$token_mount" -e "TOKEN_FILE=$token_file" \
    -v "$tmp/client:/state" \
    -e STATE_FILE=/state/client.json \
    -e RUN_PROGRAM=claude \
    -e 'RUN_ARGV=["mcp","serve"]' \
    -e RUN_CWD=/work/ws/local/upgrade-test \
    --entrypoint node "$artifacts_img" /client.mjs)"
  tries=0
  until [ -f "$tmp/client/client.json" ] && [ "$(jq -r .status "$tmp/client/client.json" 2>/dev/null)" = streaming ]; do
    [ "$(docker inspect -f '{{.State.Running}}' "$client_cid" 2>/dev/null)" = true ] || {
      docker logs "$client_cid" >&2 || true
      cat "$tmp/client/client.json" >&2 2>/dev/null || true
      fail "test run client exited before streaming"
    }
    tries=$((tries + 1))
    [ "$tries" -lt 90 ] || { docker logs "$client_cid" >&2 || true; fail "test run did not reach streaming"; }
    sleep 2
  done
  nums="$(update_state)"
  echo "before updates: update-state=$nums"
  # shellcheck disable=SC2086
  set -- $nums
  [ "$1" -ge 1 ] && [ "$2" = 0 ] || fail "expected >=1 active resumable run, got: $nums"

  # Helper to run a pre-signing candidate setup image update on this test machine
  # (before Sigstore signing runs). When the previous release already verifies
  # signatures, first assert that "groundcrew update" refuses the unsigned candidate.
  prev_verifies=0
  if docker run --rm --entrypoint sh "$prev_setup_image" -c 'test -x /usr/local/bin/gc-verify' >/dev/null 2>&1; then
    prev_verifies=1
  fi
  run_candidate_update() {
    cand_img="$1"
    cand_url="$2"
    if [ "$prev_verifies" = 0 ]; then
      GC_RELEASE_URL="$cand_url" groundcrew update
      return $?
    fi
    docker pull -q "$cand_img" >/dev/null
    docker run --rm --label groundcrew.setup=1 \
      -v /var/run/docker.sock:/var/run/docker.sock \
      -v "$HOME/.groundcrew:$HOME/.groundcrew" \
      -e "GC_FOLDER=$HOME/.groundcrew" \
      -e "GC_HOST_USER=$(id -un)" \
      "$cand_img" update
  }

  if [ "$prev_verifies" = 1 ]; then
    step "verify unsigned candidate is refused by groundcrew update"
    unsigned_code=0
    GC_RELEASE_URL="$new_site/release.env" groundcrew update || unsigned_code=$?
    [ "$unsigned_code" != 0 ] || bad "unsigned candidate was not refused by groundcrew update"
    groundcrew info | grep -qF "Groundcrew $prev_version" || bad "unsigned candidate changed installed version"
  fi

  step "deliberately broken version triggers automatic rollback"
  broken_reg="$(docker run -d --name groundcrew-broken-reg -p 127.0.0.1:5009:5000 registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373)"
  mkdir -p "$tmp/broken/ctx" "$tmp/broken/site"
  # Wrap the real broker binary so pre-flight check-state passes and serve exits 1,
  # exercising real service-start rollback (go_back) while the active run continues.
  cat > "$tmp/broken/ctx/fake-broker.sh" <<'END'
#!/bin/sh
if [ "${1:-}" = serve ]; then
  echo "broken-test-broker: failing serve on purpose" >&2
  exit 1
fi
exec /usr/local/bin/sandbox-broker.real "$@"
END
  chmod 0755 "$tmp/broken/ctx/fake-broker.sh"
  new_broker_img="$(sed -n 's/^GC_IMAGE_BROKER=//p' "$from/tree/images.env" | head -n 1)"
  cat > "$tmp/broken/ctx/Dockerfile.broker" <<END
FROM $new_broker_img AS real
FROM $alpine_img
COPY --from=real /usr/local/bin/sandbox-broker /usr/local/bin/sandbox-broker.real
COPY fake-broker.sh /usr/local/bin/sandbox-broker
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/sandbox-broker"]
END
  docker build -q -t 127.0.0.1:5009/gc/groundcrew-broker:99.0.0 -f "$tmp/broken/ctx/Dockerfile.broker" "$tmp/broken/ctx" >/dev/null
  docker push -q 127.0.0.1:5009/gc/groundcrew-broker:99.0.0 >/dev/null
  broken_broker_dig="$(docker inspect -f '{{index .RepoDigests 0}}' 127.0.0.1:5009/gc/groundcrew-broker:99.0.0)"
  broken_broker_dig="${broken_broker_dig##*@}"
  cp -R "$from/tree" "$tmp/broken/ctx/tree"
  sed -e 's/^GC_VERSION=.*/GC_VERSION=99.0.0/' \
    -e "s|^GC_IMAGE_BROKER=.*|GC_IMAGE_BROKER=127.0.0.1:5009/gc/groundcrew-broker@$broken_broker_dig|" \
    "$tmp/broken/ctx/tree/images.env" > "$tmp/broken/ctx/tree/images.env.tmp"
  mv "$tmp/broken/ctx/tree/images.env.tmp" "$tmp/broken/ctx/tree/images.env"
  cat > "$tmp/broken/ctx/Dockerfile.setup" <<END
FROM $(sed -n 's/^GC_SETUP_IMAGE=//p' "$from/release.env")
COPY tree/images.env /opt/groundcrew/images.env
END
  docker build -q -t 127.0.0.1:5009/gc/groundcrew:99.0.0 -f "$tmp/broken/ctx/Dockerfile.setup" "$tmp/broken/ctx" >/dev/null
  docker push -q 127.0.0.1:5009/gc/groundcrew:99.0.0 >/dev/null
  broken_setup_dig="$(docker inspect -f '{{index .RepoDigests 0}}' 127.0.0.1:5009/gc/groundcrew:99.0.0)"
  broken_setup_dig="${broken_setup_dig##*@}"
  printf 'GC_VERSION=99.0.0\nGC_SETUP_IMAGE=127.0.0.1:5009/gc/groundcrew@%s\n' "$broken_setup_dig" > "$tmp/broken/site/release.env"
  python3 -m http.server 8002 --bind "$bridge_gw" --directory "$tmp/broken/site" > "$tmp/server-broken.log" 2>&1 &
  server_broken=$!
  curl -fsSL --retry 10 --retry-connrefused --retry-delay 1 "http://$bridge_gw:8002/release.env" >/dev/null
  broken_code=0
  run_candidate_update "127.0.0.1:5009/gc/groundcrew@$broken_setup_dig" "http://$bridge_gw:8002/release.env" || broken_code=$?
  [ "$broken_code" = 1 ] || bad "broken update exited $broken_code, expected 1"
  [ -f "$HOME/.groundcrew/.groundcrew/update-failed.log" ] || bad "expected update-failed.log after rollback"
  groundcrew info | grep -qF "Groundcrew $prev_version" || bad "after broken rollback, expected version $prev_version"
  curl -fsS -b "$tmp/cookies" "$page/api/state" | jq -e type >/dev/null || bad "portal sign-in lost after rollback"
  [ "$(docker inspect -f '{{.State.Running}}' "$client_cid" 2>/dev/null)" = true ] || bad "active run client died during broken rollback"
  nums_rb="$(update_state)"
  echo "after rollback: update-state=$nums_rb"
  # shellcheck disable=SC2086
  set -- $nums_rb
  [ "$1" -ge 1 ] && [ "$5" = 0 ] || bad "active run lost during broken rollback: $nums_rb"
  docker rm -f "$broken_reg" >/dev/null 2>&1 || true
  broken_reg=""
  docker rmi -f 127.0.0.1:5009/gc/groundcrew-broker:99.0.0 127.0.0.1:5009/gc/groundcrew:99.0.0 >/dev/null 2>&1 || true

  step "upgrade $prev_version -> $new_version while active run continues"
  new_setup_img="$(sed -n 's/^GC_SETUP_IMAGE=//p' "$from/release.env")"
  run_candidate_update "$new_setup_img" "$new_site/release.env" || fail "upgrade to $new_version failed"
  groundcrew info | grep -qF "Groundcrew $new_version" || bad "after upgrade, expected version $new_version"
  curl -fsS -b "$tmp/cookies" "$page/api/state" | jq -e type >/dev/null || bad "portal sign-in lost after upgrade"
  [ "$(docker inspect -f '{{.State.Running}}' "$client_cid" 2>/dev/null)" = true ] || bad "active run client died during upgrade"
  nums_after="$(update_state)"
  echo "after upgrade: update-state=$nums_after"
  # shellcheck disable=SC2086
  set -- $nums_after
  [ "$1" -ge 1 ] && [ "$4" -ge 1 ] && [ "$5" = 0 ] || bad "active run did not survive upgrade: $nums_after"
  # Also a program that the previous release did not get.
  programs_there

  step "check rollback compatibility to $prev_version"
  if [ -n "$manual_below" ] && ver_lt "$prev_version" "$manual_below"; then
    echo "GC_MANUAL_BELOW=$manual_below covers $prev_version; rollback to $prev_version is declared non-automatic."
  else
    # Verify previous release's broker can still read the upgraded state files,
    # secret files, and active run without error.
    check_out="$(docker run --rm --network none --user 1000:1000 \
      -v groundcrew-key-homes:/work/home \
      -v groundcrew-login-store:/var/lib/gc-logins \
      --entrypoint /usr/local/bin/sandbox-broker "$prev_broker_image" check-state --home /work/home 2>&1)" || {
      echo "$check_out" >&2
      bad "previous version $prev_version cannot read upgraded state and GC_MANUAL_BELOW is not set"
    }
    echo "previous check-state: $check_out"
    printf '%s\n' "$check_out" | grep -qE 'Runs in the list: [1-9]' ||
      bad "previous version $prev_version did not see the active run in upgraded state"
    docker run --rm --network none --user 1000:1000 \
      -v "$HOME/.groundcrew/secrets:/run/secrets:ro" \
      --entrypoint /usr/local/bin/sandbox-broker "$prev_broker_image" check-secrets --secrets-dir /run/secrets >/dev/null ||
      bad "previous version $prev_version cannot read upgraded secrets and GC_MANUAL_BELOW is not set"
  fi

  step "the keys leave the disk, and the run continues"
  more_text="$claude_text"
  set_passphrase
  no_keys_on_disk
  [ "$(docker inspect -f '{{.State.Running}}' "$client_cid" 2>/dev/null)" = true ] || bad "the run ended when the keys moved"

  step "stop active run and uninstall cleanly"
  docker kill -s TERM "$client_cid" >/dev/null 2>&1 || true
  tries=0
  while [ "$(docker inspect -f '{{.State.Running}}' "$client_cid" 2>/dev/null)" = true ] && [ "$tries" -lt 30 ]; do
    tries=$((tries + 1))
    sleep 1
  done
  docker rm -f "$client_cid" >/dev/null 2>&1 || true
  client_cid=""
  tries=0
  while [ "$(update_state | cut -d ' ' -f 1)" != 0 ] && [ "$tries" -lt 30 ]; do
    tries=$((tries + 1))
    sleep 1
  done
  echo groundcrew | groundcrew uninstall --delete-data
  docker rmi -f "$prev_setup_image" "$prev_broker_image" >/dev/null 2>&1 || true
  [ ! -e "$HOME/.groundcrew" ] || { ls -la "$HOME/.groundcrew"; bad "the folder ~/.groundcrew is there still"; }
  [ "$faults" = 0 ] || fail "$faults fault(s)"
  step "good"
  exit 0
fi

# ---- Fresh install test (direct or container) ----
case "$from" in
  https://*)
    site="$from"
    image=ghcr.io/can-can/groundcrew ;;
  *)
    site=http://127.0.0.1:8000
    image="$(sed -n 's/^GC_SETUP_IMAGE=//p' "$from/release.env")"
    export GC_RELEASE_URL="$site/release.env"
    python3 -m http.server 8000 --bind 127.0.0.1 --directory "$from" > "$tmp/server.log" 2>&1 &
    server=$! ;;
esac
curl -fsSL --retry 10 --retry-connrefused --retry-delay 1 -o "$tmp/release.env" "$site/release.env"
cat "$tmp/release.env"

step "install ($way, $(uname -m))"
if [ "$way" = container ]; then
  docker run -d --name groundcrew --privileged --restart unless-stopped \
    -p 127.0.0.1:3200:3200 -v groundcrew:/data "$image"
fi
curl -fsSL "$site/install.sh" | sh
PATH="$HOME/.local/bin:$HOME/bin:$PATH"

pass=""
if systemd-creds has-tpm2 -q >/dev/null 2>&1; then
  step "this computer has a TPM, which has the key already"
else
  step "a new installation waits for the passphrase"
  groundcrew info --json > "$tmp/info.json"
  jq -e '.next == "sandbox_check" and (.steps[] | select(.id == "sandbox_check") | .state == "todo" and (.say | contains("passphrase")))' "$tmp/info.json" >/dev/null ||
    bad "the next step is not the passphrase: $(jq -c '[.next, (.steps[] | select(.id == "sandbox_check"))]' "$tmp/info.json")"
  set_passphrase
fi

step "the sandbox downloads, and Groundcrew checks it"
wait_ready
if [ "$way" = container ]; then programs_there groundcrew; else programs_there; fi
[ "$(jq -r .next "$tmp/info.json")" = sign_in ] || bad "the next step is not the sign-in"

step "the one-time link opens the portal"
sign_in_portal
docker system df

if [ "$way" = direct ]; then
  step "no key is on the disk"
  no_keys_on_disk
fi

step "the uninstall leaves nothing"
echo groundcrew | groundcrew uninstall --delete-data
[ ! -e "$HOME/.groundcrew" ] || { ls -la "$HOME/.groundcrew"; bad "the folder ~/.groundcrew is there still"; }
there | sort > "$tmp/after"
diff "$tmp/before" "$tmp/after" || bad "Docker has something that was not there before (or the opposite)"
[ "$faults" = 0 ] || fail "$faults fault(s)"
step "good"
