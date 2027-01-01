#!/bin/bash
#
# mac_real.sh: checks the token of a Mac with the real macOS: the real join command, the
# real host agent as a service of launchd, and the real keychain. A test of the broker
# (TestRealMachine) is the other side. It needs a Mac with nothing of Groundcrew on it, a user
# who is signed in on the screen, and sudo with no password: a build VM.
#
#   macos-run submit -C . -- bash scripts/test/mac_real.sh [PASSWORD]
#
# PASSWORD opens the login keychain of the VM (default: admin). A lock of the keychain
# and a new start of the service take the place of a restart of the Mac. The script
# removes what it made, and it prints no token.
set -euo pipefail

[ "$(uname -s)" = Darwin ] || { echo "mac_real: this check needs macOS" >&2; exit 2; }
[ ! -e "$HOME/.config/gc-host" ] || { echo "mac_real: this Mac has a host agent. Use a build VM" >&2; exit 2; }
cd "$(dirname "$0")/../.."
password="${1:-admin}"
login="$(security login-keychain | sed -n 's/^[[:space:]]*"\(.*\)"[[:space:]]*$/\1/p')"
system=/Library/Keychains/System.keychain
service=dev.groundcrew.host-token label=dev.groundcrew.gc-host uid="$(id -u)"
log="$HOME/Library/Logs/groundcrew/gc-host.log"
t="$(mktemp -d)"
pid=""
rm -f "$log" # of an earlier check on this VM
end() {
  code=$?
  [ -z "$pid" ] || { touch "$t/d/stop"; wait "$pid" || { echo "TestRealMachine failed:"; tail -n 20 "$t/broker.log"; code=1; }; }
  bash macos/install-host-agent.sh --uninstall >/dev/null 2>&1 || true
  security unlock-keychain -p "$password" "$login" || true
  rm -rf "$t"
  exit "$code"
}
trap end EXIT
begin="$(date +%s)"
ok() { echo "PASS $(($(date +%s) - begin)) s: $*"; }
fail() {
  echo "FAIL: $*" >&2
  { cat "$t/d/state"; tail -n 15 "$log" "$t/out"; } 2>/dev/null | sed 's/[0-9a-f]\{64\}/(a token)/g' >&2 || true
  exit 1
}
wait_for() { # WHAT COMMAND...
  local what="$1"
  shift
  for _ in $(seq 90); do ! "$@" >/dev/null 2>&1 || return 0; sleep 1; done
  fail "$what"
}
is() { grep -qx "$1 asks=0" "$t/d/state"; }
wants() { rm -f "$t/d/$2"; touch "$t/d/$1"; wait_for "the broker side does not answer" test -s "$t/d/$2"; }
item() { security find-generic-password -s "$service" -a test-1 -w "$1" 2>/dev/null </dev/null; }
# on_disk: a file of the host agent has the token $1.
on_disk() { sudo grep -rqF -- "$1" "$HOME/.config" "$HOME/Library/LaunchAgents" "$HOME/Library/Logs" "$HOME/Applications" "$HOME/.local" /Library/LaunchDaemons 2>/dev/null; }

sw_vers -productVersion
go="$(command -v go || true)"
if [ -z "$go" ]; then
  version="$(sed -n 's/^FROM .*golang:\([0-9.]*\)@.*/\1/p' setup.Dockerfile | head -n 1)"
  curl -fsSL --retry 3 "https://go.dev/dl/go$version.darwin-arm64.tar.gz" | tar -xz -C "$t"
  go="$t/go/bin/go"
fi
mkdir -p "$t/d/files" "$t/bin"
export GOPATH="$t/gopath" GOCACHE="$t/gocache" GOFLAGS="-buildvcs=false -modcacherw"
(cd sandbox && "$go" build -o "$t/d/files/gc-host" ./cmd/gc-host && "$go" test -c -o "$t/broker.test" ./internal/broker)
cp macos/join.sh macos/install-host-agent.sh "$t/d/files/"
# Tart has the image of the build VM already, so the join asks for no disk space.
printf '#!/bin/sh\n[ "$1" != list ] || echo groundcrew-macos-base\n' > "$t/bin/tart"
chmod +x "$t/bin/tart"
export PATH="$t/bin:$PATH"
(cd sandbox/internal/broker && GC_REAL_DIR="$t/d" GC_REAL_ADDRESS=127.0.0.1 exec "$t/broker.test" -test.run '^TestRealMachine$' -test.timeout 40m) > "$t/broker.log" 2>&1 &
pid=$!
echo "The programs are ready after $(($(date +%s) - begin)) s."
security unlock-keychain -p "$password" "$login"

# A join that waits for a person ends after 5 minutes.
run_join() { perl -e 'alarm shift; exec @ARGV' 300 bash "$t/d/command" > "$t/out" 2>&1; }
join() { wants want-command command; run_join; }

security lock-keychain "$login"
! join || fail "the join works with a locked keychain"
grep -q "The code is not used" "$t/out" || fail "the join does not say that the keychain is locked"
security unlock-keychain -p "$password" "$login"
run_join || fail "the same join command does not work after the unlock"
wait_for "the Mac does not connect" is "connected=true disk=false"
token="$(item "$login")" || fail "the login keychain has no token"
! on_disk "$token" || fail "a file has the token"
ok "the join command: a locked keychain stops it before the code is used; then the token is in the login keychain and in no file"

security lock-keychain "$login"
launchctl kickstart -k "gui/$uid/$label"
wait_for "the host agent does not say that it waits" grep -q "the keychain is locked" "$log"
sleep 12
is "connected=false disk=false" || fail "the Mac connects with a locked keychain"
[ "$(grep -c "the keychain is locked" "$log")" = 1 ] || fail "the log repeats the line"
security unlock-keychain -p "$password" "$login"
wait_for "the Mac does not connect after the unlock" is "connected=true disk=false"
ok "a start with a locked keychain waits with no question; when the keychain opens, as at a sign-in, the Mac connects by itself"

# The state of a Mac that joined with an older version.
config="$HOME/.config/gc-host/config.json"
(umask 077; item "$login" > "$HOME/.config/gc-host/token")
sed -i '' -e "s|\"token_store\": \"keychain\"|\"token_file\": \"$HOME/.config/gc-host/token\"|" -e '/"keychain"/d' "$config"
security delete-generic-password -s "$service" "$login" >/dev/null 2>&1
launchctl kickstart -k "gui/$uid/$label"
wait_for "a Mac with a token file does not connect" is "connected=true disk=true"
join || fail "the new join does not work"
wait_for "the Mac does not connect after the new join" is "connected=true disk=false"
[ ! -e "$HOME/.config/gc-host/token" ] || fail "the token file is there still"
new="$(item "$login")" || fail "the login keychain has no new token"
[ "$new" != "$token" ] || fail "the token is the same"
! on_disk "$new" && ! on_disk "$token" || fail "a file has a token"
ok "a Mac with a token file works as before; a new join command moves the token to the keychain and deletes the file"

bash macos/install-host-agent.sh --uninstall > "$t/out" 2>&1 || fail "the uninstall"
! item "$login" >/dev/null || fail "the token is in the keychain after the uninstall"
wait_for "the Mac is connected still" is "connected=false disk=false"
ok "the uninstall removes the token from the keychain"

wants want-file mac.join
chmod 600 "$t/d/mac.join"
bash macos/install-host-agent.sh "$t/d/mac.join" --binary "$t/d/files/gc-host" > "$t/out" 2>&1 || fail "the install of the system service"
wait_for "the system service does not connect" is "connected=true disk=false"
token="$(item "$system")" || fail "the system keychain has no token"
! item "$login" >/dev/null || fail "the login keychain has a token too"
! on_disk "$token" || fail "a file has the token"
security lock-keychain "$login"
sudo launchctl kickstart -k "system/$label"
sleep 3
wait_for "the system service needs the login keychain" is "connected=true disk=false"
security unlock-keychain -p "$password" "$login"
bash macos/install-host-agent.sh --uninstall > "$t/out" 2>&1 || fail "the uninstall of the system service"
! item "$system" >/dev/null || fail "the token is in the system keychain after the uninstall"
ok "a system service uses the system keychain, and starts with no sign-in; its uninstall removes the token"
echo "mac_real: all checks passed in $(($(date +%s) - begin)) s"
