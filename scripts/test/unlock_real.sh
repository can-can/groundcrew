#!/bin/bash
#
# unlock_real.sh [BASE]: checks the keys of the secret store with real containers: the
# upgrade from the version of the commit BASE (default: the last version that has its keys
# in secrets/), power cuts in the middle of the move, restarts, a recovery code, an empty
# store and a passphrase. It needs only bash, git and Docker:
#
#   linux-run submit -C . --timeout 60m -- bash scripts/test/unlock_real.sh
#
# A container with its own Docker engine is "the computer" (lib-real.sh). A small program
# with a file takes the place of the keychain of macOS (keychain_real.sh checks the real
# one). All keys are random, and this script prints none of them.
set -euo pipefail
[ $# -gt 0 ] || set -- 10e3bdcbccfa8d1214d0ebe42e6feaf852f431c7
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib-real.sh
. "$(dirname "$0")/lib-real.sh"

# cut_power before|after WORDS: starts the move, and cuts the power before or after the
# command with these words.
cut_power() {
  on "rm -f /w/cut; printf '%s' '$2' > /w/cut_at; printf '%s' '$1' > /w/cut_when"
  docker exec -d "$pc" sh -c '/w/gc unlock --setup --auto > /w/out 2>&1'
  wait_for "the move did not come to: $2" "test -f /w/cut"
  power_cut
  on "rm -f /w/cut_at"
}
# move_done checks the state after the move.
move_done() {
  state '"locked":false' '"on_disk":false' '"mode":"mac_keychain"'
  [ -z "$(on 'ls -A /gc/secrets')" ] || fail "secrets/ has a file still: $(on 'ls -A /gc/secrets')"
  row_ok
  on '/w/broker unlock-finalize | grep -qF "\"verified\":true"' || fail "a secret does not open"
}
# install_old installs the version BASE with a secret in each place, and then the files
# and the broker of this version, as "groundcrew update" does.
install_old() {
  on "cp -a /old /gc && cd /gc && $setup_sh >/dev/null && docker tag $id-old groundcrew-broker:dev"
  on 'umask 077; echo "fake-$(head -c 16 /dev/urandom | od -An -tx1 | tr -d " \n")" > /w/secret; cp /w/secret /gc/secrets/gh_pat; chown 1000:1000 /gc/secrets/gh_pat'
  on "cd /gc && $up >/w/out 2>&1" || fail "the old version does not start"
  healthy
  row "put \$(cat /w/secret)-row" || fail "no row in OpenConnector"
  on 'cp /gc/secrets/store_key /w/old_store_key; cp /gc/secrets/connector_encryption_key /w/old_connector_key; cd /gc/secrets
    { for f in broker_token connector_admin_token connector_runtime_token; do cat $f; echo; done; sed "s/^[A-Z_]*=//" opensandbox.env; } | grep . > /w/old_inner'
  on "docker tag $id-new groundcrew-broker:dev && cp -a /new/. /gc/ && cd /gc && $setup_sh >/dev/null && $up >/w/out 2>&1" || fail "the new version does not start"
  state '"locked":false' '"on_disk":true' '"mode":"disk"'
  row_ok
}
install_old
ok "the update keeps the old keys, and all sign-ins open"

# The return to the old version of scripts/lib-update.sh: its images and compose files, with
# the volumes and the folder secrets/ as the new version left them.
on "docker tag $id-old groundcrew-broker:dev && cd /gc && docker compose -f /old/compose.yml --project-directory /gc up -d --no-build opensandbox-server work-init broker connector >/w/out 2>&1" || fail "the old version does not start again"
healthy
on 'cd /gc && docker compose logs broker | grep -q "secret store: built-in"' || fail "the old version does not open the store"
row get | on 'read -r got; test "$got" = "$(cat /w/secret)-row"' || fail "the old version cannot read the data of OpenConnector"
on "cmp -s /w/old_store_key /gc/secrets/store_key && cmp -s /w/old_connector_key /gc/secrets/connector_encryption_key" || fail "an old key file changed"
on "docker tag $id-new groundcrew-broker:dev && cd /gc && $up >/w/out 2>&1" || fail "the new version does not start again"
state '"locked":false' '"on_disk":true' '"mode":"disk"'
row_ok
ok "a return to the old version before the move: it opens all, and the new version can come again"

cut_power before "unlock-rotate --commit"
state '"locked":false'
row_ok
ok "power cut before the first secret changes: Groundcrew opens with the old key"

cut_power after "unlock-rotate --commit"
state '"locked":true' '"mode":"mac_keychain"'
service
state '"locked":false' '"on_disk":true'
row_ok
ok "power cut after the new key is in use: the unlock service opens it, and the old files are still a task"

cut_power before "connector-key --set"
service
state '"locked":false' '"on_disk":true'
ok "power cut after OpenConnector changed its data, before the broker knew it"

cut_power before "unlock-finalize"
service
state '"locked":false' '"on_disk":true'
row_ok
service
move_done
ok "after the last power cut, the unlock service finishes the move by itself: no sign-in is lost"

on 'cp /w/keychain /w/new_store_key; /w/broker connector-key --get > /w/new_connector_key'
inner_texts 5
clean /w/old_store_key /w/old_connector_key /w/old_inner /w/new_store_key /w/new_connector_key /w/inner /w/secret
ok "no old or new key, token between the containers or secret is in a file of the disk, a log or docker inspect"

on 'cd /gc && docker compose restart broker connector >/dev/null 2>&1'
state '"locked":false'
row_ok
on "cd /gc && docker compose up -d --no-build --no-deps --force-recreate broker >/dev/null 2>&1"
state '"locked":false'
ok "a restart and an update of the broker need no unlock"

on 'cp /w/inner /w/inner_before'
restart_pc
state '"locked":true'
! on 'cd /gc && docker compose exec -T connector test -s /run/gc-connector/encryption_key' || fail "OpenConnector has a key while the store is locked"
service
state '"locked":false' '"mode":"mac_keychain"'
row_ok
inner_texts 5
! on 'grep -v -xF -f /w/new_store_key /w/inner | grep -v -xF -f /w/new_connector_key | grep -qxF -f /w/inner_before' || fail "a token between the containers is the same after the restart"
ok "a restart of the computer locks it, and the unlock service opens it; all tokens between the containers are new"

docker network disconnect bridge "$pc"
restart_pc
! on 'wget -q -T 5 -O /dev/null https://github.com' 2>/dev/null || fail "the computer has the internet still"
service
state '"locked":false'
row_ok
docker network connect bridge "$pc"
ok "with no internet, the unlock service opens it too"

portal /api/unlock/recovery/make '{}' > "$tmp/code"
code="$(sed -n 's/.*"code":"\([^"]*\)".*/\1/p' "$tmp/code")"
[ -n "$code" ] || fail "no recovery code"
printf '%s' "$code" | on 'cat > /w/code'
on 'rm /w/keychain'
restart_pc
state '"locked":true'
service
state '"host_error":"keychain_missing"'
on '/w/portal /api/unlock/recovery "{\"code\":\"$(cat /w/code)\"}"' >/dev/null || fail "the recovery code does not open the store"
state '"locked":false' '"host_save":true'
row_ok
service
on 'cmp -s /w/keychain /w/new_store_key' || fail "the key of the recovery code is not in the keychain"
clean /w/code
restart_pc
service
state '"locked":false' '"has_recovery":true'
ok "the recovery code opens it on a computer with no key, and the service saves the key there"

on 'rm /w/keychain'
restart_pc
state '"locked":true'
portal /api/unlock/empty '{"confirm":true}' >/dev/null || fail "the store cannot be emptied"
state '"locked":false' '"host_save":true'
wait_for "OpenConnector does not start with empty data" "cd /gc && docker compose exec -T connector sh -c 'K=\$(cat /run/gc-connector/encryption_key) exec node --no-warnings --input-type=module - get' < /w/row.mjs | grep -qx 'no row'"
row "put \$(cat /w/secret)-row" || fail "OpenConnector takes no new row"
service
restart_pc
service
state '"locked":false' '"mode":"mac_keychain"'
row_ok
ok "an empty store: OpenConnector starts empty one time, and new sign-ins stay after a restart"

delete_all
install_old
on 'printf "fake passphrase %s" "$(head -c 8 /dev/urandom | od -An -tx1 | tr -d " \n")" > /w/passphrase'
on '(cat /w/passphrase; echo; cat /w/passphrase; echo) | GC_UNLOCK_OS=Linux /w/gc unlock --setup --passphrase > /w/out 2>&1' || fail "the move to a passphrase does not end"
state '"locked":false' '"on_disk":false' '"mode":"passphrase"'
row_ok
inner_texts 5
clean /w/old_store_key /w/old_connector_key /w/old_inner /w/inner /w/secret /w/passphrase
restart_pc
state '"locked":true' '"mode":"passphrase"'
! on 'echo a wrong passphrase | GC_UNLOCK_OS=Linux /w/gc unlock > /w/out 2>&1' || fail "a wrong passphrase opens it"
state '"locked":true' '"attempts_left":2'
on '(cat /w/passphrase; echo) | GC_UNLOCK_OS=Linux /w/gc unlock > /w/out 2>&1' || fail "the passphrase does not open it"
state '"locked":false'
row_ok
ok "no secure storage: the upgrade to a passphrase, a restart, a wrong and a correct passphrase"

delete_all
on "cp -a /new /gc && cd /gc && $setup_sh >/dev/null && $up >/w/out 2>&1" || fail "the new installation does not start"
state '"needs_setup":true'
[ -z "$(on 'ls -A /gc/secrets')" ] || fail "a new installation writes a file with a key or a token"
unlock "--setup --auto" || fail "the setup does not end"
state '"locked":false' '"mode":"mac_keychain"'
row "put \$(cat /w/secret)-row" || fail "OpenConnector takes no row"
on 'cp /w/keychain /w/new_store_key; /w/broker connector-key --get > /w/new_connector_key'
inner_texts 5
clean /w/new_store_key /w/new_connector_key /w/inner /w/secret
restart_pc
service
state '"locked":false'
row_ok
ok "a new installation never writes a key or a token between the containers to the disk"

echo "unlock_real: all $passed checks passed in $(($(date +%s) - begin)) s"
