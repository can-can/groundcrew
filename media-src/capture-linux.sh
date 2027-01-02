#!/usr/bin/env bash
# capture-linux.sh: captures real Groundcrew v0.3.1 terminal outputs inside
# isolated Docker-in-Docker containers (hostname: demo-host, user: dev).
#
# Run via linux-run from the repository root:
#   linux-run submit -C . --timeout 45m -- bash media-src/capture-linux.sh
#
# Outputs go to ${GC_ARTIFACTS:-./media-src/captures}/captures:
#   01-install-v0.3.1.log / .jsonl       Fresh one-command install of v0.3.1
#   02-sandbox-keys.log / .jsonl         Real v0.3.1 sandbox: GH_TOKEN proxy, no secrets, egress deny
#   03-update-0.3.0-to-0.3.1.log / .jsonl Real v0.3.0 -> v0.3.1 signed update while active run continues
#   programs-v0.3.1.log                  Real --version output of all 4 agent programs in v0.3.1 sandbox
#   info-v0.3.1.json                     Real groundcrew info --json on v0.3.1
#   summary.json                         Exact measured timings (no invented numbers)
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"

out="${GC_ARTIFACTS:-$repo/media-src/captures}/captures"
mkdir -p "$out"

dind="$(sed -n 's/^FROM \(docker:29-dind@[^ ]*\) .*/\1/p' setup.Dockerfile)"
[ -n "$dind" ] || { echo "capture-linux: missing docker:29-dind pin in setup.Dockerfile" >&2; exit 1; }

job_tag="gc-demo-${GC_JOB_ID:-$$}"
c1="${job_tag}-fresh"
c2="${job_tag}-upgrade"
start_all="$(date +%s)"

cleanup() {
  docker rm -fv "$c1" "$c2" >/dev/null 2>&1 || true
}
trap cleanup EXIT

elapsed() {
  echo "$(($(date +%s) - start_all))"
}

log() {
  echo "== [$(elapsed)s] $* =="
}

# start_dind NAME: starts an isolated Docker engine with hostname demo-host and user dev (uid 1000).
start_dind() {
  local name="$1"
  docker rm -fv "$name" >/dev/null 2>&1 || true
  docker run -d --privileged --hostname demo-host --name "$name" \
    -e DOCKER_TLS_CERTDIR= "$dind" >/dev/null
  local deadline=$(($(date +%s) + 120))
  until docker exec "$name" docker info >/dev/null 2>&1; do
    [ "$(date +%s)" -lt "$deadline" ] || {
      docker logs "$name" >&2 || true
      echo "capture-linux: dind $name did not start" >&2
      exit 1
    }
    sleep 1
  done
  docker exec "$name" sh -euc '
    apk add -q --no-cache curl jq bash git python3 coreutils
    if ! id dev >/dev/null 2>&1; then
      adduser -D -u 1000 -s /bin/sh dev
    fi
    chmod 666 /var/run/docker.sock
    mkdir -p /home/dev/.local/bin /w
    chown -R 1000:1000 /home/dev /w
  '
  docker cp -q "$repo/scripts/test/upgrade_run_client.mjs" "$name:/w/client.mjs"
  docker cp -q "$repo/scripts/programs.sh" "$name:/w/programs.sh"
  docker cp -q "$repo/scripts/programs.txt" "$name:/w/programs.txt"
  docker cp -q "$repo/scripts/test/programs_there.sh" "$name:/w/programs_there.sh"
  docker exec "$name" sh -euc 'chmod a+r /w/client.mjs /w/programs.txt && chmod a+rx /w/programs.sh /w/programs_there.sh'
}

# run_as_dev CONTAINER OUT_PREFIX CMD_STRING: runs CMD_STRING as dev@demo-host
# and records both clean .log and millisecond-timestamped .jsonl.
run_as_dev() {
  local name="$1" prefix="$2" cmd="$3"
  docker exec -i -u dev -e HOME=/home/dev -e USER=dev -e PATH=/home/dev/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin "$name" \
    python3 - "$cmd" <<'PY' > "$out/${prefix}.jsonl"
import json, os, subprocess, sys, time

cmd = sys.argv[1]
env = dict(os.environ)
env.pop("DOCKER_HOST", None)
t0 = time.monotonic()
print(json.dumps({"t": 0.0, "kind": "cmd", "text": cmd}), flush=True)
proc = subprocess.Popen(
    ["/bin/sh", "-c", cmd],
    stdout=subprocess.PIPE,
    stderr=subprocess.STDOUT,
    env=env,
    text=True,
    errors="replace",
    bufsize=1,
)
for line in proc.stdout:
    dt = round(time.monotonic() - t0, 3)
    print(json.dumps({"t": dt, "kind": "out", "text": line.rstrip("\r\n")}), flush=True)
rc = proc.wait()
dt = round(time.monotonic() - t0, 3)
print(json.dumps({"t": dt, "kind": "exit", "code": rc}), flush=True)
sys.exit(rc)
PY
  python3 - "$out/${prefix}.jsonl" "$out/${prefix}.log" <<'PY'
import json, sys
src, dst = sys.argv[1], sys.argv[2]
with open(src) as f, open(dst, "w") as g:
    for raw in f:
        rec = json.loads(raw)
        if rec["kind"] == "cmd":
            g.write(f"$ {rec['text']}\n")
        elif rec["kind"] == "out":
            g.write(f"[{rec['t']:7.2f}s] {rec['text']}\n")
        elif rec["kind"] == "exit":
            g.write(f"[exit {rec['code']} in {rec['t']:.2f}s]\n")
PY
}

wait_ready_dev() {
  local name="$1"
  docker exec -u dev -e HOME=/home/dev -e PATH=/home/dev/.local/bin:/usr/local/bin:/usr/bin:/bin "$name" sh -euc '
    unset DOCKER_HOST
    end=$(($(date +%s) + 1200))
    until groundcrew info --json > /w/info.json 2>/dev/null &&
      jq -e "[.steps[] | select(.state == \"done\") | .id] | contains([\"engine\", \"settings\", \"images\", \"services\", \"sandbox_check\"])" /w/info.json >/dev/null; do
      if jq -e "any(.steps[]; .state == \"failed\")" /w/info.json >/dev/null 2>&1; then
        cat /w/info.json >&2
        exit 1
      fi
      [ "$(date +%s)" -lt "$end" ] || { cat /w/info.json >&2; exit 1; }
      sleep 3
    done
  '
}

# =============================================================================
# PHASE 1: Fresh one-command install of public release v0.3.1 + sandbox checks
# =============================================================================
log "Phase 1: starting clean DinD container ($c1) for fresh v0.3.1 install"
start_dind "$c1"

t_install_start="$(date +%s)"
run_as_dev "$c1" "01-install-v0.3.1" "curl -fsSL https://ez2.dev/groundcrew/install.sh | sh"
t_install_cmd_end="$(date +%s)"

log "Waiting for v0.3.1 sandbox download and sandbox_check"
wait_ready_dev "$c1"
t_ready_end="$(date +%s)"

run_as_dev "$c1" "01b-info-v0.3.1" "groundcrew info"
docker exec -u dev -e HOME=/home/dev -e PATH=/home/dev/.local/bin:/usr/local/bin:/usr/bin:/bin "$c1" sh -ec '
  unset DOCKER_HOST
  groundcrew info --json
' > "$out/info-v0.3.1.json"

log "Checking all 4 agent programs inside v0.3.1 sandbox image"
run_as_dev "$c1" "01c-programs-v0.3.1" '
  for name in claude codex agy grok; do
    out="$(docker run --rm --network none --entrypoint sh groundcrew-sandbox:dev -c "command -v \"\$1\" >/dev/null && timeout 60 \"\$1\" --version" _ "$name" 2>&1 || true)"
    printf "%-10s %s\n" "$name:" "$(printf "%s\n" "$out" | head -n 1)"
  done
'

log "Phase 1b: starting a real v0.3.1 sandbox run with dummy tokens to verify keys stay out of sandbox"
docker exec -u dev -e HOME=/home/dev "$c1" sh -euc '
  unset DOCKER_HOST
  alpine_img="$(sed -n "s/.*image:[[:space:]]*\(alpine@sha256:[0-9a-f]*\).*/\1/p" "$HOME/.groundcrew/compose.yml" | head -n 1)"
  artifacts_img="$(sed -n "s/^GC_IMAGE_ARTIFACTS=//p" "$HOME/.groundcrew/images.env" | head -n 1)"
  docker run --rm --network none \
    -e "CLAUDE_TOK=sk-ant-oat01-demo-dummy-token-not-real-0000" \
    -e "GH_PAT=ghp_demo_dummy_token_never_in_sandbox_0000" \
    -v "$HOME/.groundcrew/secrets:/s" \
    -v groundcrew-work:/work \
    "$alpine_img" sh -euc "
      printf \"%s\n\" \"\$CLAUDE_TOK\" > /s/claude_oauth_token
      printf \"%s\n\" \"\$GH_PAT\" > /s/gh_pat
      chown 1000:1000 /s/claude_oauth_token /s/gh_pat
      chmod 0600 /s/claude_oauth_token /s/gh_pat
      mkdir -p /work/ws/local/demo-keys
      chown -R 1000:1000 /work/ws/local
    "
  mkdir -p /w/keys-state && chmod 0777 /w/keys-state
  token_mount="$HOME/.groundcrew/secrets/broker_token:/tok:ro"
  token_file=/tok
  if ! docker run --rm --network none -v "$HOME/.groundcrew/secrets:/s:ro" "$alpine_img" test -s /s/broker_token; then
    token_mount="groundcrew_cli_mem:/gc-cli:ro"
    token_file=/gc-cli/broker_token
  fi
  docker run -d --name demo-keys-client --network groundcrew_default --user 1000:1000 \
    -v /w/client.mjs:/client.mjs:ro \
    -v "$token_mount" -e "TOKEN_FILE=$token_file" \
    -v /w/keys-state:/state -e STATE_FILE=/state/client.json \
    -e RUN_TASK=demo-keys -e RUN_PROGRAM=claude -e '\''RUN_ARGV=["mcp","serve"]'\'' \
    -e RUN_CWD=/work/ws/local/demo-keys \
    --entrypoint node "$artifacts_img" /client.mjs >/dev/null
  tries=0
  until [ -f /w/keys-state/client.json ] && [ "$(jq -r .status /w/keys-state/client.json 2>/dev/null)" = streaming ]; do
    [ "$(docker inspect -f "{{.State.Running}}" demo-keys-client 2>/dev/null)" = true ] || {
      docker logs demo-keys-client >&2 || true
      cat /w/keys-state/client.json >&2 2>/dev/null || true
      exit 1
    }
    tries=$((tries + 1))
    [ "$tries" -lt 90 ] || exit 1
    sleep 2
  done
'

run_as_dev "$c1" "02-sandbox-keys" '
  sbx="$(for c in $(docker ps -q); do docker inspect -f "{{.Id}} {{range .Mounts}}{{.Destination}} {{end}}" "$c"; done | grep -F /work/ws/local/demo-keys | cut -c 1-12 | head -n 1)"
  echo "sandbox_container=$sbx"
  docker exec -u 1000 "$sbx" sh -c '\''
    pid="$(pgrep -x claude | head -n 1)"
    echo "$ env | grep -E \"^(GH_TOKEN|GC_GH_PROXY)=\""
    tr "\0" "\n" < "/proc/$pid/environ" | grep -E "^(GH_TOKEN|GC_GH_PROXY)=" | sed -E "s|http://x:[^@]+@|http://x:<run-token>@|g"
    echo "$ git config --get http.https://github.com/.proxy"
    tr "\0" "\n" < "/proc/$pid/environ" | grep -E "^GIT_CONFIG_VALUE_0=" | sed -E "s|^GIT_CONFIG_VALUE_0=||; s|http://x:[^@]+@|http://x:<run-token>@|g"
    echo "$ grep -r ghp_demo_dummy_token /home/sandbox /work /tmp /proc/$pid/environ"
    if tr "\0" "\n" < "/proc/$pid/environ" | grep -qF ghp_demo_dummy_token || grep -rqF ghp_demo_dummy_token /home/sandbox /work /tmp 2>/dev/null; then
      echo "LEAK FOUND"
      exit 1
    else
      echo "0 matches — real GitHub token is not in the sandbox"
    fi
    echo "$ ls /var/run/docker.sock /run/secrets"
    ls /var/run/docker.sock 2>&1 || true
    ls /run/secrets 2>&1 || true
    echo "$ curl -sS --max-time 3 https://example.com"
    curl -sS --max-time 3 https://example.com 2>&1 || echo "blocked by deny-by-default egress policy"
  '\''
'

log "Cleaning up Phase 1 DinD container ($c1) to reclaim disk"
docker rm -fv "$c1" >/dev/null 2>&1 || true

# =============================================================================
# PHASE 2: Real v0.3.0 -> v0.3.1 signed update while an active run continues
# =============================================================================
log "Phase 2: starting clean DinD container ($c2) for v0.3.0 -> v0.3.1 zero-downtime update"
start_dind "$c2"

t_v030_start="$(date +%s)"
run_as_dev "$c2" "03a-install-v0.3.0" \
  "curl -fsSL https://github.com/can-can/groundcrew/releases/download/v0.3.0/install.sh | GC_RELEASE_URL=https://github.com/can-can/groundcrew/releases/download/v0.3.0/release.env sh"
wait_ready_dev "$c2"
t_v030_end="$(date +%s)"

log "Starting active run on v0.3.0 (no model API call)"
docker exec -u dev -e HOME=/home/dev "$c2" sh -euc '
  unset DOCKER_HOST
  alpine_img="$(sed -n "s/.*image:[[:space:]]*\(alpine@sha256:[0-9a-f]*\).*/\1/p" "$HOME/.groundcrew/compose.yml" | head -n 1)"
  artifacts_img="$(sed -n "s/^GC_IMAGE_ARTIFACTS=//p" "$HOME/.groundcrew/images.env" | head -n 1)"
  docker run --rm --network none \
    -e "CLAUDE_TOK=sk-ant-oat01-demo-upgrade-dummy-0000" \
    -v "$HOME/.groundcrew/secrets:/s" \
    -v groundcrew-work:/work \
    "$alpine_img" sh -euc "
      printf \"%s\n\" \"\$CLAUDE_TOK\" > /s/claude_oauth_token
      chown 1000:1000 /s/claude_oauth_token
      chmod 0600 /s/claude_oauth_token
      mkdir -p /work/ws/local/demo-upgrade
      chown -R 1000:1000 /work/ws/local
    "
  mkdir -p /w/up-state && chmod 0777 /w/up-state
  token_mount="$HOME/.groundcrew/secrets/broker_token:/tok:ro"
  token_file=/tok
  if ! docker run --rm --network none -v "$HOME/.groundcrew/secrets:/s:ro" "$alpine_img" test -s /s/broker_token; then
    token_mount="groundcrew_cli_mem:/gc-cli:ro"
    token_file=/gc-cli/broker_token
  fi
  docker run -d --name demo-upgrade-client --network groundcrew_default --user 1000:1000 \
    -v /w/client.mjs:/client.mjs:ro \
    -v "$token_mount" -e "TOKEN_FILE=$token_file" \
    -v /w/up-state:/state -e STATE_FILE=/state/client.json \
    -e RUN_TASK=demo-upgrade -e RUN_PROGRAM=claude -e '\''RUN_ARGV=["mcp","serve"]'\'' \
    -e RUN_CWD=/work/ws/local/demo-upgrade \
    --entrypoint node "$artifacts_img" /client.mjs >/dev/null
  tries=0
  until [ -f /w/up-state/client.json ] && [ "$(jq -r .status /w/up-state/client.json 2>/dev/null)" = streaming ]; do
    [ "$(docker inspect -f "{{.State.Running}}" demo-upgrade-client 2>/dev/null)" = true ] || {
      docker logs demo-upgrade-client >&2 || true
      cat /w/up-state/client.json >&2 2>/dev/null || true
      exit 1
    }
    tries=$((tries + 1))
    [ "$tries" -lt 90 ] || exit 1
    sleep 2
  done
'

run_as_dev "$c2" "03b-before-update" '
  groundcrew info
  b="$(docker ps -q --filter label=com.docker.compose.service=broker --filter label=com.docker.compose.oneoff=False | head -n 1)"
  sbx="$(for c in $(docker ps -q); do docker inspect -f "{{.Id}} {{range .Mounts}}{{.Destination}} {{end}}" "$c"; done | grep -F /work/ws/local/demo-upgrade | cut -c 1-12 | head -n 1)"
  echo "update-state: $(docker exec "$b" /usr/local/bin/sandbox-broker update-state </dev/null)"
  echo "broker_id=$b broker_started=$(docker inspect -f "{{.State.StartedAt}}" "$b")"
  echo "sandbox_id=$sbx sandbox_started=$(docker inspect -f "{{.State.StartedAt}}" "$sbx")"
  echo "client=$(cat /w/up-state/client.json)"
'

log "Running real signed groundcrew update (0.3.0 -> 0.3.1) while run continues"
t_upd_start="$(date +%s)"
run_as_dev "$c2" "03c-update-0.3.0-to-0.3.1" "groundcrew update"
t_upd_end="$(date +%s)"

run_as_dev "$c2" "03d-after-update" '
  groundcrew info
  b="$(docker ps -q --filter label=com.docker.compose.service=broker --filter label=com.docker.compose.oneoff=False | head -n 1)"
  sbx="$(for c in $(docker ps -q); do docker inspect -f "{{.Id}} {{range .Mounts}}{{.Destination}} {{end}}" "$c"; done | grep -F /work/ws/local/demo-upgrade | cut -c 1-12 | head -n 1)"
  echo "update-state: $(docker exec "$b" /usr/local/bin/sandbox-broker update-state </dev/null)"
  echo "broker_id=$b broker_started=$(docker inspect -f "{{.State.StartedAt}}" "$b")"
  echo "sandbox_id=$sbx sandbox_started=$(docker inspect -f "{{.State.StartedAt}}" "$sbx")"
  echo "client=$(cat /w/up-state/client.json)"
'

log "Stopping active run cleanly"
docker exec "$c2" docker kill -s TERM demo-upgrade-client >/dev/null 2>&1 || true

# Write summary.json with exact measured timings
python3 - "$out/summary.json" \
  "$((t_install_cmd_end - t_install_start))" \
  "$((t_ready_end - t_install_start))" \
  "$((t_v030_end - t_v030_start))" \
  "$((t_upd_end - t_upd_start))" \
  "$(elapsed)" <<'PY'
import json, sys
dst, t_cmd, t_ready, t_v030, t_upd, t_total = sys.argv[1:]
data = {
    "install_v0_3_1_command_s": int(t_cmd),
    "install_v0_3_1_ready_s": int(t_ready),
    "install_v0_3_0_ready_s": int(t_v030),
    "update_0_3_0_to_0_3_1_s": int(t_upd),
    "total_job_s": int(t_total),
}
with open(dst, "w") as f:
    json.dump(data, f, indent=2)
print(json.dumps(data, indent=2))
PY

log "Done! Captures written to $out"
ls -la "$out"
