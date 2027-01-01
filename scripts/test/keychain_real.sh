#!/bin/bash
#
# keychain_real.sh: checks scripts/lib-host.sh and skills/groundcrew/api.sh with the real /usr/bin/security of macOS
# and a keychain that it makes for the test and deletes at its end. It never opens the
# keychain of the person. A small program takes the place of Docker with the broker.
#
#   macos-run submit -C . -- bash scripts/test/keychain_real.sh
#
# It prints no key: all keys are random.
set -euo pipefail

[ "$(uname -s)" = Darwin ] || { echo "keychain_real: this check needs macOS" >&2; exit 2; }
src="$(cd "$(dirname "$0")/../.." && pwd)"
t="$(mktemp -d)"
export GC_KEYCHAIN_FILE="$t/test.keychain-db" FAKE="$t/fake"
export GC_UNLOCK_ID="gctest$$" GC_KEYCHAIN_SERVICE="dev.groundcrew.test.$$"
export GC_TEST_UNLOCK=1 GC_LAUNCH_AGENTS_DIR="$t/agents" GC_SKIP_SERVICE_LOAD=1
trap 'security delete-keychain "$GC_KEYCHAIN_FILE" >/dev/null 2>&1 || true; rm -rf "$t"' EXIT
fail() { echo "FAIL: $*" >&2; sed 's/[0-9a-f]\{64\}/(a key)/g' "$t/out" >&2 || true; exit 1; }
ok() { echo "PASS: $*"; }

mkdir -p "$t/bin" "$FAKE" "$t/repo"
cp -R "$src/scripts" "$t/repo/scripts"
: > "$t/repo/compose.yml"
cat > "$t/bin/docker" <<'X'
#!/bin/sh
echo "$*" >> "$FAKE/argv"
case "$*" in
  "version"*) echo 29.0.0 ;;
  "compose version"*) echo v2.40.0 ;;
  "compose ps -q broker"*) echo broker ;;
  *"sandbox-broker unlock-status"*) cat "$FAKE/status" ;;
  *"sandbox-broker unlock-host-status"*) echo "$*" > "$FAKE/host_status" ;;
  *"sandbox-broker unlock-key"*) cat "$FAKE/store_key" ;;
  *"sandbox-broker unlock "*) cat > "$FAKE/given" ;;
esac
exit 0
X
chmod +x "$t/bin/docker"
gc() { (cd "$t/repo" && PATH="$t/bin:$PATH" sh scripts/groundcrew unlock "$@") > "$t/out" 2>&1; }
in_chain() { security find-generic-password -s "$GC_KEYCHAIN_SERVICE" -a "groundcrew-$GC_UNLOCK_ID" -w "$GC_KEYCHAIN_FILE"; }

security create-keychain -p test "$GC_KEYCHAIN_FILE"
security unlock-keychain -p test "$GC_KEYCHAIN_FILE"
security set-keychain-settings "$GC_KEYCHAIN_FILE"

echo '{"locked":true,"needs_setup":true,"mode":"needs_setup"}' > "$FAKE/status"
gc --setup || fail "the setup does not end"
[ "$(in_chain | tr -d '\n' | wc -c | tr -d ' ')" = 64 ] || fail "no key in the keychain"
[ "$(in_chain)" = "$(cat "$FAKE/given")" ] || fail "the broker got a different key"
! grep -qF "$(in_chain)" "$FAKE/argv" "$t/out" || fail "the key is in the arguments or in the output"
ok "a new installation puts the key in the keychain, and the broker gets the same key"

plutil -lint "$t/agents/dev.groundcrew.unlock.$GC_UNLOCK_ID.plist" >/dev/null || fail "macOS cannot read the LaunchAgent"
! grep -qF "$(in_chain)" "$t/agents/"* || fail "the LaunchAgent has the key"
ok "macOS can read the LaunchAgent, and it has no key"

echo '{"locked":true,"mode":"mac_keychain"}' > "$FAKE/status"
rm "$FAKE/given"
gc --service || fail "the service fails"
[ "$(in_chain)" = "$(cat "$FAKE/given")" ] || fail "the service gave no key"
ok "the unlock service gives the key with no question"

security lock-keychain "$GC_KEYCHAIN_FILE"
rm "$FAKE/given"
start="$(date +%s)"
gc --service || fail "the service fails"
[ $(($(date +%s) - start)) -lt 20 ] || fail "a locked keychain stops the service"
[ ! -e "$FAKE/given" ] || fail "a key came from a locked keychain"
grep -q keychain_refused "$FAKE/host_status" || fail "the broker does not know that macOS refused"
security unlock-keychain -p test "$GC_KEYCHAIN_FILE"
ok "a locked keychain: no window, no wait, and the portal can say it"

security delete-generic-password -s "$GC_KEYCHAIN_SERVICE" -a "groundcrew-$GC_UNLOCK_ID" "$GC_KEYCHAIN_FILE" >/dev/null 2>&1
gc --service || fail "the service fails"
grep -q keychain_missing "$FAKE/host_status" || fail "the broker does not know that the key is not there"
ok "a deleted key: the portal can say it"

echo '{"locked":false,"host_save":true,"mode":"mac_keychain"}' > "$FAKE/status"
head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$FAKE/store_key"
gc --service || fail "the service fails"
[ "$(in_chain)" = "$(cat "$FAKE/store_key")" ] || fail "the key of the store is not in the keychain"
ok "after a recovery code, the service saves the key in the keychain"

# An agent on this computer connects. This curl is the broker, and it gives the token.
cat > "$t/bin/curl" <<'X'
#!/bin/sh
echo "$*" >> "$FAKE/argv"
out="" config="" last=""
for a in "$@"; do
  case "$last" in -o) out="$a" ;; -K) config="$a" ;; esac
  last="$a"
done
in="$(cat)"
case "$last" in
  */v1/access)
    case "$in" in
      *secret*) printf '{"state":"allowed","token":"gco_%s"}\n200' "$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" ;;
      *) printf '{"code":"ABC-DEF","secret":"s","page":"http://localhost:3200/#connect"}\n200' ;;
    esac ;;
  *)
    [ "$config" = - ] || exit 1
    printf '%s' "$in" | tr -d '\n' | shasum -a 256 > "$FAKE/header"
    echo '{"agent":"Test agent"}' > "$out"
    printf 200 ;;
esac
X
chmod +x "$t/bin/curl"
touch "$t/begin"
own() { PATH="$t/bin:$PATH" GC_KEYCHAIN="$GC_KEYCHAIN_FILE" GC_TASK=check GC_POLL=0 sh "$src/skills/groundcrew/api.sh" "$@" > "$t/out" 2>&1; }
own connect "Test agent" || fail "the agent does not connect"
token="$(security find-generic-password -a http://localhost:3200 -s groundcrew-own-agent -w "$GC_KEYCHAIN_FILE")" || fail "the keychain has no token of the agent"
case "$token" in gco_????????????????????????????????????????????????????????????????) ;; *) fail "the token in the keychain is not the one of the broker" ;; esac
own GET /v1/me || fail "the agent cannot call Groundcrew"
[ "$(cat "$FAKE/header")" = "$(printf 'header = "Authorization: Bearer %s"' "$token" | shasum -a 256)" ] || fail "the broker got a different token"
! grep -qF "$token" "$FAKE/argv" "$t/out" || fail "the token is in the arguments or in the output"
found="$(find "$t" "$HOME" "${TMPDIR:-/tmp}" -type f -newer "$t/begin" -exec grep -lF -- "$token" {} + 2>/dev/null || true)"
[ -z "$found" ] || fail "a file has the token of the agent"
ok "an agent on this computer: its token is in the keychain, and in no file, argument or output"

echo "keychain_real: all checks passed on macOS $(sw_vers -productVersion)"
