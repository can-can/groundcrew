#!/bin/sh
#
# install_real.sh FROM WAY: installs Groundcrew on this computer as a person does it,
# checks it, and deletes it with its data. It is for a clean machine: the workflow
# Release uses it. It needs Docker, curl, jq, and python3 for a folder.
#
#   FROM  the folder of scripts/release.sh, or https://ez2.dev/groundcrew
#   WAY   direct     curl ... | sh
#         container  docker run ..., and then curl ... | sh for the command groundcrew
set -eu

from="${1:-}" way="${2:-}"
case "$way:$from" in
  direct:?* | container:?*) ;;
  *) echo "usage: sh scripts/test/install_real.sh FOLDER|URL direct|container" >&2; exit 2 ;;
esac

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

[ ! -e "$HOME/.groundcrew" ] || fail "this computer has a folder ~/.groundcrew"
tmp="$(mktemp -d)"
server=""
trap '[ -z "$server" ] || kill "$server" 2>/dev/null; rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
there | sort > "$tmp/before"
! grep -E '^(container|volume) groundcrew' "$tmp/before" || fail "this computer has a Groundcrew"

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

step "the sandbox downloads, and Groundcrew checks it"
end=$(($(date +%s) + 1200))
until groundcrew info --json > "$tmp/info.json" &&
  jq -e '[.steps[] | select(.state == "done") | .id] | contains(["engine", "settings", "images", "services", "sandbox_check"])' "$tmp/info.json" >/dev/null; do
  ! jq -e 'any(.steps[]; .state == "failed")' "$tmp/info.json" >/dev/null || { jq . "$tmp/info.json"; fail "a step failed"; }
  [ "$(date +%s)" -lt "$end" ] || { jq . "$tmp/info.json"; fail "the steps are not done after 20 minutes"; }
  sleep 5
done
jq -r '.steps[] | "\(.state)\t\(.id)\t\(.detail // "")"' "$tmp/info.json"
jq -e '(.missing // []) == []' "$tmp/info.json" >/dev/null || bad "a program did not come: $(jq -c .missing "$tmp/info.json")"
[ "$(jq -r .next "$tmp/info.json")" = sign_in ] || bad "the next step is not the sign-in"

step "the one-time link opens the portal"
link="$(groundcrew open)"
page="${link%%/#link=*}"
curl -fsS "$page/" | grep -q '<div id="root"' || bad "the portal does not open"
[ "$(curl -s -o /dev/null -w '%{http_code}' "$page/api/state")" = 401 ] || bad "the portal is open with no sign-in"
curl -fsS -o /dev/null -c "$tmp/cookies" -H 'X-Broker-Page: 1' -H 'Content-Type: application/json' -H "Origin: $page" \
  -d "{\"code\":\"${link##*#link=}\"}" "$page/api/sign-in/link" || bad "the link does not sign in"
curl -fsS -b "$tmp/cookies" "$page/api/state" | jq -e type >/dev/null || bad "the portal gives no state after the sign-in"
docker system df

step "the uninstall leaves nothing"
echo groundcrew | groundcrew uninstall --delete-data
[ ! -e "$HOME/.groundcrew" ] || { ls -la "$HOME/.groundcrew"; bad "the folder ~/.groundcrew is there still"; }
there | sort > "$tmp/after"
diff "$tmp/before" "$tmp/after" || bad "Docker has something that was not there before (or the opposite)"
[ "$faults" = 0 ] || fail "$faults fault(s)"
step "good"
