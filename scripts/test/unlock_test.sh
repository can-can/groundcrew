#!/bin/sh
#
# unlock_test.sh: tests host unlock custody (macOS Keychain mock, Linux TPM2
# mock, LaunchAgent/systemd service install, --service silent tick and error
# reporting, unlock-finish OpenConnector stdin rotation + verified cleanup,
# and add-mac.sh no-join-file behavior). Runs without network or real Docker.
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fails=0
cases=0
case_name=""

fail() {
  fails=$((fails + 1))
  echo "FAIL $case_name: $1"
}
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }
has() { printf '%s\n' "$1" | grep -qF -- "$2" || fail "$3: expected \"$2\" in \"$1\""; }
not_has() { ! printf '%s\n' "$1" | grep -qF -- "$2" || fail "$3: unexpected \"$2\" in \"$1\""; }

# Build a fake environment for each case.
new_case() {
  case_name="$1"
  cases=$((cases + 1))
  root="$tmp/c$cases"
  repo="$root/repo"
  bin="$root/bin"
  fake="$root/fake"
  mkdir -p "$repo/scripts" "$repo/secrets" "$repo/opensandbox" "$bin" "$fake" "$root/home/Library/LaunchAgents" "$root/etc/groundcrew" "$root/etc/systemd"
  for f in groundcrew onboard.sh lib.sh lib-host.sh lib-unlock.sh lib-update.sh lib-platform.sh lib-tunnel.sh lib-release.sh lib-programs.sh lib-helper.sh setup.sh add-mac.sh; do
    cp "$src/scripts/$f" "$repo/scripts/"
  done
  chmod 0755 "$repo/scripts/groundcrew"
  : > "$repo/compose.yml"
  : > "$repo/compose.macos.yml"
  : > "$fake/log"
  : > "$fake/stdin_log"
  echo '{"locked":true,"needs_setup":true,"mode":"needs_setup"}' > "$fake/unlock_status"
  echo "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" > "$fake/conn_key"
  echo '{"verified":true,"dropped_old":2,"hand_files":["claude_oauth_token","gh_pat","gh_pat_tim"]}' > "$fake/finalize_out"

  # Fake docker handling broker_container, exec sandbox-broker, compose stop/run/up.
  cat > "$bin/docker" <<'EOF'
#!/bin/sh
set -eu
echo "docker $*" >> "$FAKE_DIR/log"
# With the file big, Groundcrew is in the container "big", which has its own engine and this
# folder at /gc. The engine of the computer has no broker then.
if [ -f "$FAKE_DIR/big" ] && [ -z "${IN_BIG:-}" ]; then
  runs="$(cut -f 2 "$FAKE_DIR/big" | head -n 1)"
  case "$*" in
    "ps -a -q") echo b1 ;;
    "container inspect -f {{range .Mounts}}"*) cat "$FAKE_DIR/big" ;;
    "inspect -f {{.State.Running}} big") echo "$runs" ;;
    "exec big "* | "exec -i big "*)
      [ "$runs" = true ] || exit 1
      [ "$2" != -i ] || shift
      shift 2
      case "$*" in
        "sh -c "*) [ -f "$FAKE_DIR/no_broker" ] || echo broker123 ;;
        "sh /gc/scripts/groundcrew "*) shift 2; cd "$FAKE_REPO"; IN_BIG=1 GC_CONTAINER_MARK=/ exec sh scripts/groundcrew "$@" ;;
        *) echo "$1: not found" >&2; exit 127 ;;
      esac ;;
    "compose exec "* | "compose run "*) exit 1 ;;
  esac
  exit 0
fi
case "$*" in
  "version"*) echo "29.10.2"; exit 0 ;;
  "compose version"*) echo "v2.40.0"; exit 0 ;;
  "compose ps -q broker"*) echo "broker123"; exit 0 ;;
  "ps -a -q --filter label=com.docker.compose.service=broker"*) echo ""; exit 0 ;;
  "ps -a -q --filter label=com.docker.compose.project.working_dir="*) cat "$FAKE_DIR/containers" 2>/dev/null || true; exit 0 ;;
  "inspect -f {{range .Mounts}}"*) cat "$FAKE_DIR/mounts" 2>/dev/null || true; exit 0 ;;
  "compose stop connector"*) exit 0 ;;
  "compose up -d --force-recreate --no-deps connector"*) exit 0 ;;
  "compose run --rm -T --no-deps --entrypoint /bin/sh connector -c "*)
    # Capture stdin lines (old_conn and new_conn) and verify neither appeared in argv.
    IFS= read -r l1 || l1=""
    IFS= read -r l2 || l2=""
    printf 'rotate-stdin: %s -> %s\n' "$l1" "$l2" >> "$FAKE_DIR/stdin_log"
    [ ! -f "$FAKE_DIR/fail_rotate" ] || exit 1
    # The data has this key: a different old key does not open it.
    [ ! -f "$FAKE_DIR/data_key" ] || [ "$(cat "$FAKE_DIR/data_key")" = "$l1" ] || exit 1
    printf '%s\n' "$l2" > "$FAKE_DIR/data_key"
    exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker unlock-status"*)
    cat "$FAKE_DIR/unlock_status"; exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker unlock-host-status"*)
    echo "host-status $*" >> "$FAKE_DIR/host_status_log"; exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker unlock-rotate --begin"*)
    IFS= read -r k || k=""
    printf '%s\n' "$k" > "$FAKE_DIR/rotated_key"
    [ ! -f "$FAKE_DIR/fail_rotate_begin" ] || exit 1
    exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker unlock-rotate --commit"*)
    echo "$*" > "$FAKE_DIR/rotated_commit"; exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker unlock "*)
    IFS= read -r k || k=""
    printf '%s\n' "$k" > "$FAKE_DIR/unlocked_with"
    if [ -f "$FAKE_DIR/return_recovered" ]; then
      cat "$FAKE_DIR/return_recovered"
    fi
    exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker connector-key --get"*)
    cat "$FAKE_DIR/conn_key"; exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker connector-key --next"*)
    [ -f "$FAKE_DIR/conn_next" ] || echo "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc" > "$FAKE_DIR/conn_next"
    cat "$FAKE_DIR/conn_next"; exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker unlock-key"*)
    cat "$FAKE_DIR/store_key_now"; exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker connector-key --set"*)
    IFS= read -r k || k=""
    printf '%s\n' "$k" > "$FAKE_DIR/conn_key_new"; exit 0 ;;
  "compose exec -T broker /usr/local/bin/sandbox-broker unlock-finalize"*)
    [ ! -f "$FAKE_DIR/fail_finalize" ] || exit 1
    cat "$FAKE_DIR/finalize_out"; exit 0 ;;
esac
exit 0
EOF
  chmod 0755 "$bin/docker"

  # Fake macOS /usr/bin/security: accepts `-i` on stdin and `find-generic-password`.
  cat > "$bin/fake-security" <<'EOF'
#!/bin/sh
set -eu
echo "security $*" >> "$FAKE_DIR/sec_argv"
if [ "${1:-}" = "-i" ]; then
  IFS= read -r line || line=""
  printf '%s\n' "$line" >> "$FAKE_DIR/sec_stdin"
  # Parse -w "<val>" from stdin command.
  val="$(printf '%s\n' "$line" | sed -n 's/.*-w "\([^"]*\)".*/\1/p')"
  printf '%s\n' "$val" > "$FAKE_DIR/keychain_val"
  exit 0
fi
if [ "${1:-}" = "find-generic-password" ]; then
  if [ -f "$FAKE_DIR/sec_locked" ]; then
    echo "security: SecKeychainSearchCopyNext: User interaction is not allowed." >&2
    exit 36
  fi
  if [ -f "$FAKE_DIR/sec_missing" ] || [ ! -f "$FAKE_DIR/keychain_val" ]; then
    echo "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain." >&2
    exit 44
  fi
  if [ -f "$FAKE_DIR/sec_corrupt" ]; then
    echo "0000000000000000000000000000000000000000000000000000000000000000"
    exit 0
  fi
  cat "$FAKE_DIR/keychain_val"
  exit 0
fi
if [ "${1:-}" = "delete-generic-password" ]; then
  rm -f "$FAKE_DIR/keychain_val"
  exit 0
fi
exit 1
EOF
  chmod 0755 "$bin/fake-security"

  # Fake Linux systemd-creds supporting has-tpm2, encrypt --with-key=tpm2, decrypt.
  cat > "$bin/fake-systemd-creds" <<'EOF'
#!/bin/sh
set -eu
echo "systemd-creds $*" >> "$FAKE_DIR/tpm_argv"
case "${1:-}" in
  has-tpm2)
    [ -f "$FAKE_DIR/tpm_present" ] || exit 1
    exit 0 ;;
  encrypt)
    case "$*" in *--with-key=tpm2*) ;; *) echo "must use --with-key=tpm2" >&2; exit 2 ;; esac
    # Last arg is destination file.
    dst=""
    for a in "$@"; do dst="$a"; done
    IFS= read -r val || val=""
    printf 'TPM2BLOB:%s\n' "$val" > "$dst"
    exit 0 ;;
  decrypt)
    if [ -f "$FAKE_DIR/tpm_fail" ]; then exit 1; fi
    # Second-to-last arg is cred file.
    prev=""
    for a in "$@"; do
      if [ "$a" = "-" ]; then break; fi
      prev="$a"
    done
    sed 's/^TPM2BLOB://' "$prev"
    exit 0 ;;
esac
exit 1
EOF
  chmod 0755 "$bin/fake-systemd-creds"
}

run_gc() {
  (
    cd "$repo"
    PATH="$bin:$PATH" \
    HOME="$root/home" \
    FAKE_DIR="$fake" \
    FAKE_REPO="$repo" \
    GC_UNLOCK_ID="testinst" \
    GC_TEST_UNLOCK=1 \
    GC_SKIP_SERVICE_LOAD=1 \
    GC_LAUNCH_AGENTS_DIR="$root/home/Library/LaunchAgents" \
    GC_TPM_CRED_DIR="$root/etc/groundcrew" \
    GC_SYSTEMD_DIR="$root/etc/systemd" \
    GC_TPM_NO_SUDO=1 \
    GC_SECURITY_BIN="$bin/fake-security" \
    GC_SYSTEMD_CREDS_BIN="$bin/fake-systemd-creds" \
    "$@"
  ) >"$root/out" 2>"$root/err"
}

# Case 1: Fresh macOS install -> security -i on stdin with -T /usr/bin/security,
# read-back verified, LaunchAgent installed, key never appears in argv.
new_case "macOS fresh setup stores key via security -i stdin and installs LaunchAgent"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --setup || fail "unlock --setup failed: $(cat "$root/err")"
stored="$(cat "$fake/keychain_val" 2>/dev/null || true)"
eq "${#stored}" 64 "stored key length"
eq "$(cat "$fake/unlocked_with" 2>/dev/null || true)" "$stored" "broker initialized with exact stored key"
has "$(cat "$fake/sec_stdin")" "-T /usr/bin/security" "security -i ACL restricted to /usr/bin/security"
not_has "$(cat "$fake/sec_argv")" "$stored" "key must never appear in security argv"
not_has "$(cat "$fake/log")" "$stored" "key must never appear in docker argv"
plist="$root/home/Library/LaunchAgents/dev.groundcrew.unlock.testinst.plist"
[ -f "$plist" ] || fail "LaunchAgent plist was not created"
has "$(cat "$plist")" "<integer>30</integer>" "LaunchAgent retries every 30s"

# Case 2: Read-back verification failure aborts safely without touching broker.
new_case "macOS read-back mismatch aborts before touching broker"
: > "$fake/sec_corrupt"
if run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --setup; then
  fail "expected read-back mismatch to fail"
fi
[ ! -f "$fake/unlocked_with" ] || fail "broker should not be called after read-back failure"

# Case 3: --service tick: unlocked exits fast without touching keychain;
# locked unlocks cleanly; locked keychain reports keychain_refused without prompting.
new_case "macOS --service tick handles unlocked, locked, keychain_refused, and keychain_missing"
echo "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" > "$fake/keychain_val"
echo '{"locked":false,"mode":"mac_keychain"}' > "$fake/unlock_status"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service unlocked tick failed"
[ ! -f "$fake/sec_argv" ] || fail "service tick should not read keychain when already unlocked"

echo '{"locked":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
: > "$fake/sec_locked"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service locked keychain tick failed"
has "$(cat "$fake/host_status_log")" "--error keychain_refused" "locked keychain reported keychain_refused"

rm -f "$fake/sec_locked"
: > "$fake/sec_missing"
: > "$fake/host_status_log"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service missing item tick failed"
has "$(cat "$fake/host_status_log")" "--error keychain_missing" "deleted item reported keychain_missing"

rm -f "$fake/sec_missing"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service unlock tick failed"
eq "$(cat "$fake/unlocked_with")" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" "service unlocked broker"

# Case 4: Linux without TPM refuses TPM custody; Linux with TPM uses --with-key=tpm2.
new_case "Linux TPM custody requires real TPM2 and never falls back to host key"
run_gc env GC_UNLOCK_OS=Linux GC_FAKE_TPM=1 sh scripts/groundcrew unlock --setup --auto || fail "no-TPM auto failed"
has "$(cat "$root/out")" "no secure storage" "no-TPM Linux falls back to passphrase note"
[ ! -f "$root/etc/groundcrew/store-key-testinst.cred" ] || fail "cred file must not exist without TPM2"

: > "$fake/tpm_present"
run_gc env GC_UNLOCK_OS=Linux GC_FAKE_TPM=1 sh scripts/groundcrew unlock --setup --auto || fail "TPM setup failed: $(cat "$root/err")"
[ -f "$root/etc/groundcrew/store-key-testinst.cred" ] || fail "TPM cred file not created"
[ -f "$root/etc/systemd/groundcrew-unlock-testinst.timer" ] || fail "systemd timer not created"
has "$(cat "$fake/tpm_argv")" "--with-key=tpm2" "must encrypt with --with-key=tpm2"
eq "$(tr -d '\r\n' < "$fake/unlocked_with" | wc -c | tr -d ' \n')" 64 "broker unlocked with 64-hex key from TPM"

# Case 5: Upgrade from on_disk -> rotates master key, rotates OpenConnector key via stdin,
# strips OOMOL_CONNECT_ENCRYPTION_KEY from connector.env, deletes verified plain files + mac_*.join.
new_case "Upgrade from on_disk rotates both keys and deletes verified plain files"
echo '{"locked":false,"on_disk":true,"mode":"disk"}' > "$fake/unlock_status"
echo "1111111111111111111111111111111111111111111111111111111111111111" > "$repo/secrets/store_key"
echo "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" > "$repo/secrets/connector_encryption_key"
cat > "$repo/secrets/connector.env" <<'EOF'
OOMOL_CONNECT_ENCRYPTION_KEY=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
OOMOL_CONNECT_ADMIN_TOKEN=admintok
OOMOL_CONNECT_RUNTIME_TOKEN=runtimetok
EOF
for f in broker_token connector_admin_token connector_runtime_token opensandbox.env adapter_multica_token adapter_github-issues_token; do
  echo "tok" > "$repo/secrets/$f"
done
echo '{"verified":true,"dropped_old":2,"hand_files":["adapter_github-issues_token","adapter_multica_token","broker_token","claude_oauth_token","connector.env","connector_admin_token","connector_runtime_token","gh_pat","gh_pat_tim","opensandbox.env"]}' > "$fake/finalize_out"
# The old container of the Multica daemon has a task, so it keeps its token.
printf 'a1\nb2\n' > "$fake/containers"
printf '%s\n' /var/lib/docker/volumes/x/_data "$repo/secrets" "$repo/secrets/adapter_multica_token" > "$fake/mounts"
echo "tok" > "$repo/secrets/claude_oauth_token"
echo "tok" > "$repo/secrets/gh_pat"
echo "tok" > "$repo/secrets/gh_pat_tim"
echo "join" > "$repo/secrets/mac_studio.join"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --setup || fail "on_disk upgrade failed: $(cat "$root/err")"
new_master="$(cat "$fake/rotated_key")"
eq "$(cat "$fake/keychain_val")" "$new_master" "rotated key matches keychain"
has "$(cat "$fake/rotated_commit")" "--source mac_keychain" "rotation committed as mac_keychain"
new_conn="$(cat "$fake/conn_key_new")"
eq "${#new_conn}" 64 "new connector key length"
has "$(cat "$fake/stdin_log")" "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa -> $new_conn" "connector rotate-key received old+new over stdin"
not_has "$(cat "$fake/log")" "$new_conn" "new connector key must never appear in docker argv"
eq "$(ls -A "$repo/secrets")" adapter_multica_token "the files that are left in secrets/"

# The new container of the daemon is there: update.sh deletes its token.
new_case "the token of the Multica daemon goes with its old container"
mkdir -p "$repo/.groundcrew/running"
: > "$repo/.groundcrew/running/1.yml"
echo "tok" > "$repo/secrets/adapter_multica_token"
echo "1111" > "$repo/secrets/store_key"
run_gc sh "$src/adapters/multica/update.sh" HASH || fail "update.sh failed: $(cat "$root/err")"
[ -e "$repo/secrets/adapter_multica_token" ] || fail "the token is gone, but the old version can come back"
rm "$repo/secrets/store_key"
run_gc sh "$src/adapters/multica/update.sh" HASH || fail "update.sh failed: $(cat "$root/err")"
[ ! -e "$repo/secrets/adapter_multica_token" ] || fail "the token is there still"

new_case "homes_back gives Antigravity its folder again, and follows no link of an agent"
homes="$root/homes"
mkdir -p "$homes/aaa/.gemini/antigravity-cli.disk" "$homes/bbb/.gemini/antigravity-cli" "$homes/ccc" "$root/other/antigravity-cli.disk" "$homes/ddd/.gemini"
echo talk > "$homes/aaa/.gemini/antigravity-cli.disk/talk"
ln -s /dev/shm/gc-agy "$homes/aaa/.gemini/antigravity-cli"
ln -s "$root/other" "$homes/ccc/.gemini"
ln -s /dev/shm/gc-agy "$root/other/antigravity-cli"
ln -s /dev/shm/gc-agy "$homes/ddd/.gemini/antigravity-cli"
sed -n '/^homes_back()/,/^}/p' "$src/scripts/lib-update.sh" > "$root/homes_back.sh"
# The container has the homes at /h.
cat > "$root/run_homes" <<EOF
docker() { for s do :; done; sh -c "\$(printf '%s' "\$s" | sed 's|/h/|$homes/|')"; }
helper_image=x
. "$root/homes_back.sh"
homes_back
EOF
run_gc sh "$root/run_homes" || fail "homes_back failed: $(cat "$root/err")"
eq "$(cat "$homes/aaa/.gemini/antigravity-cli/talk")" talk "the files of Antigravity"
[ ! -L "$homes/aaa/.gemini/antigravity-cli" ] || fail "the link is there still"
[ -d "$homes/bbb/.gemini/antigravity-cli" ] || fail "a good folder changed"
[ -L "$root/other/antigravity-cli" ] || fail "homes_back followed a link"
[ -L "$homes/ddd/.gemini/antigravity-cli" ] || fail "homes_back deleted a link with no files next to it"

# Case 6: Finalize failure deletes NO plain files in secrets/.
new_case "unlock-finalize failure preserves all files in secrets/"
echo '{"locked":false,"on_disk":true,"mode":"disk"}' > "$fake/unlock_status"
echo "1111111111111111111111111111111111111111111111111111111111111111" > "$repo/secrets/store_key"
echo "tok" > "$repo/secrets/gh_pat"
: > "$fake/fail_finalize"
if run_gc sh scripts/onboard.sh unlock-finish; then
  fail "expected unlock-finish to fail when finalize fails"
fi
[ -f "$repo/secrets/store_key" ] || fail "store_key deleted despite finalize failure"
[ -f "$repo/secrets/gh_pat" ] || fail "gh_pat deleted despite finalize failure"

# Case 7: add-mac.sh prints join block once, never writes secrets/mac_<name>.join,
# and removes any legacy mac_<name>.join.
new_case "add-mac.sh shows join block once and never writes secrets/mac_<name>.join"
if command -v openssl >/dev/null 2>&1; then
  echo "old join" > "$repo/secrets/mac_studio.join"
  # Fake chown/stat so non-root alpine/bash container runs add-mac.sh cleanly.
  cat > "$bin/chown" <<'EOF'
#!/bin/sh
exit 0
EOF
  chmod 0755 "$bin/chown"
  run_gc sh scripts/add-mac.sh studio --broker 10.0.0.5:8093 || fail "add-mac.sh failed: $(cat "$root/err")"
  [ ! -e "$repo/secrets/mac_studio.join" ] || fail "add-mac.sh created secrets/mac_studio.join"
  has "$(cat "$root/out")" "Join block (shown once; not saved in secrets/):" "join block printed once"
  has "$(cat "$root/out")" "token=" "join block contains token"
  [ -s "$repo/secrets/hosts_tokens" ] || fail "hosts_tokens not written"
  # Second run without --new-token does not print a new token.
  run_gc sh scripts/add-mac.sh studio --broker 10.0.0.5:8093 || fail "second add-mac.sh failed: $(cat "$root/err")"
  not_has "$(cat "$root/out")" "token=" "second run must not print token"
fi

# Case 8: a stop after the data of the connector got its new key, before the broker heard it.
new_case "connector rotation goes on after a stop in the middle"
echo '{"locked":false,"on_disk":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
echo "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" > "$repo/secrets/connector_encryption_key"
echo "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc" | tee "$fake/conn_next" > "$fake/data_key"
echo "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" > "$fake/keychain_val"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --setup || fail "setup failed: $(cat "$root/err")"
eq "$(cat "$fake/conn_key_new")" "$(cat "$fake/data_key")" "the broker has the key of the data"
[ ! -e "$repo/secrets/connector_encryption_key" ] || fail "the old key file is there still"
[ ! -e "$fake/rotated_key" ] || fail "a new master key replaced the one in the keychain"
eq "$(cat "$fake/keychain_val")" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" "the keychain keeps its key"

# Case 9: a locked store in the middle of a move must keep the key in the keychain.
new_case "setup does not replace the key while the store is locked"
echo '{"locked":true,"on_disk":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
echo "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" > "$fake/keychain_val"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --setup --auto || fail "auto failed: $(cat "$root/err")"
eq "$(cat "$fake/keychain_val")" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" "the keychain keeps its key"

# Case 10: the unlock service saves the key after a recovery code or an empty store.
new_case "the service saves the key that only the memory has"
echo '{"locked":false,"host_save":true,"mode":"ephemeral"}' > "$fake/unlock_status"
echo "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd" > "$fake/store_key_now"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service failed"
eq "$(cat "$fake/keychain_val")" "$(cat "$fake/store_key_now")" "the key is in the keychain"
eq "$(cat "$fake/unlocked_with")" "$(cat "$fake/store_key_now")" "the broker knows that the key is saved"
not_has "$(cat "$fake/log" "$fake/sec_argv")" "$(cat "$fake/store_key_now")" "the key must never appear in argv"

# Case 11: a file that cannot be deleted is an error, not a success.
new_case "a key file that stays on the disk is an error"
echo '{"locked":false,"on_disk":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
mkdir "$repo/secrets/store_key"
if run_gc sh scripts/onboard.sh unlock-finish; then fail "it said that the file is deleted"; fi

# Case 12: after a power loss in the middle of the move, the service does the last steps.
new_case "the service finishes a move that stopped"
echo '{"locked":false,"on_disk":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
echo "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" > "$repo/secrets/store_key"
ln -s "$$" "$repo/.unlock-move"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service failed"
[ -e "$repo/secrets/store_key" ] || fail "two commands do the last steps at the same time"
rm "$repo/.unlock-move"
: > "$fake/fail_finalize"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service failed"
[ -e "$repo/secrets/store_key" ] || fail "the file is gone before the check of the secrets"
rm "$fake/fail_finalize"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service failed"
[ -e "$repo/secrets/store_key" ] || fail "a new try came less than one hour after a failure"
touch -t 202001010000 "$repo/.unlock-failed"
sleep 60 & other=$! # A process that is not of Groundcrew has the number.
ln -s "$other" "$repo/.unlock-move"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --service || fail "service failed: $(cat "$root/err")"
kill "$other"
[ ! -e "$repo/secrets/store_key" ] || fail "the service did not finish the move"
[ ! -e "$repo/.unlock-failed" ] && [ ! -L "$repo/.unlock-move" ] || fail "a file of the move is there still"

# ---- A repository in a container with its own Docker engine ("Docker in Docker") ----
# in_big puts Groundcrew into the container "big". $1 tells if it runs.
in_big() { printf '/big\t%s\ttrue\t/gc\t%s\n' "$1" "${2:-$repo}" > "$fake/big"; }
# on_mac runs a command on the computer: the test itself is in a container.
on_mac() { run_gc env GC_CONTAINER_MARK="$tmp/no-file" GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock "$@"; }
old_files() {
  echo "1111111111111111111111111111111111111111111111111111111111111111" > "$repo/secrets/store_key"
  echo "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" > "$repo/secrets/connector_encryption_key"
}

new_case "a repository in a container: the command on the Mac moves the keys"
in_big true
old_files
echo '{"locked":false,"on_disk":true,"mode":"disk"}' > "$fake/unlock_status"
on_mac --setup || fail "the move failed: $(cat "$root/err")"
key="$(cat "$fake/keychain_val" 2>/dev/null)"
eq "${#key}" 64 "the key in the keychain"
eq "$(cat "$fake/rotated_key" 2>/dev/null)" "$key" "the key of the broker"
eq "$(ls -A "$repo/secrets")" "" "the files that are left in secrets/"
not_has "$(cat "$fake/log" "$fake/sec_argv" "$root/out" "$root/err")" "$key" "the key must not be in an argument or in the output"
not_has "$(cat "$fake/log")" "$(cat "$fake/conn_key_new" 2>/dev/null || echo none)" "the key of OpenConnector must not be in an argument"
has "$(cat "$root/home/Library/LaunchAgents/"*.plist 2>/dev/null)" "<string>$repo/scripts/groundcrew</string>" "the unlock service"
[ ! -e "$repo/images.env" ] && [ ! -e "$repo/release.env" ] || fail "the repository looks like a release"

new_case "a repository in a container: the unlock service opens it after a restart"
in_big true "/host_mnt$repo"
echo "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" > "$fake/keychain_val"
echo '{"locked":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
on_mac --service || fail "the service failed: $(cat "$root/err")"
eq "$(cat "$fake/unlocked_with" 2>/dev/null)" "$(cat "$fake/keychain_val")" "the key that the broker got"
not_has "$(cat "$fake/log")" "$(cat "$fake/keychain_val")" "the key must not be in an argument"
old_files
echo '{"locked":false,"on_disk":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
on_mac --service || fail "the service failed: $(cat "$root/err")"
eq "$(ls -A "$repo/secrets")" "" "the service finishes a move that stopped"

new_case "a repository in a container: it does not run"
old_files
in_big false
if on_mac --setup; then fail "no error with a container that does not run"; fi
eq "$(cat "$root/err")" "groundcrew: Groundcrew does not run. Start its container: docker start big" "the text"
in_big true
: > "$fake/no_broker"
if on_mac --setup; then fail "no error with no broker"; fi
eq "$(cat "$root/err")" "groundcrew: Groundcrew does not run in its container big. Start it: docker exec big sh \"/gc/scripts/onboard.sh\" install" "the text with no broker"
on_mac --service || fail "the service must be silent"
eq "$(cat "$root/out" "$root/err")" "" "the output of the service"
[ ! -e "$fake/keychain_val" ] && [ -z "$(ls "$root/home/Library/LaunchAgents")" ] || fail "something changed"
eq "$(ls "$repo/secrets" | tr '\n' ' ')" "connector_encryption_key store_key " "the key files"

new_case "a repository in a container: two containers have this folder"
in_big true
sed 's/big/two/' "$fake/big" > "$fake/two" && cat "$fake/two" >> "$fake/big"
sed -i 's/"exec big "\* | "exec -i big "\*)/"exec big "* | "exec -i big "* | "exec two "*)/' "$bin/docker"
if on_mac --setup; then fail "it selected one of two containers"; fi
has "$(cat "$root/err")" "More than one container has this folder and a broker: big two" "the text"
[ ! -e "$fake/keychain_val" ] || fail "something changed"

new_case "a container with a different folder does not count"
in_big true "$repo-other"
if on_mac --setup; then fail "it used the container of a different folder"; fi
has "$(cat "$root/err")" "Groundcrew does not run. Start it: sh" "the text"

# The same command again, after the store locked in the middle of the move.
new_case "setup opens a locked store and finishes the move"
old_files
echo '{"locked":true,"on_disk":true,"mode":"mac_keychain"}' > "$fake/unlock_status"
echo "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" > "$fake/keychain_val"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --setup || fail "setup failed: $(cat "$root/err")"
eq "$(cat "$fake/unlocked_with" 2>/dev/null)" "$(cat "$fake/keychain_val")" "the key that the broker got"
eq "$(cat "$fake/keychain_val")" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" "the keychain keeps its key"
eq "$(ls -A "$repo/secrets")" "" "the files that are left in secrets/"

# macOS starts the service with its own PATH. OrbStack and Docker Desktop can have docker
# only in the home folder.
new_case "the LaunchAgent finds the docker of the person"
run_gc env GC_UNLOCK_OS=Darwin sh scripts/groundcrew unlock --setup || fail "setup failed: $(cat "$root/err")"
has "$(cat "$root/home/Library/LaunchAgents/"*.plist)" "<string>/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin:$bin</string>" "the PATH"

# Case 13: noswap needs Linux 6.4. An older kernel refuses the mount of the keys.
new_case "setup.sh leaves noswap out for an old kernel"
for f in ip chown chgrp stat; do printf '#!/bin/sh\necho "default via 172.17.0.1"\n' > "$bin/$f"; chmod 0755 "$bin/$f"; done
printf '#!/bin/sh\necho "${FAKE_KERNEL}"\n' > "$bin/uname"; chmod 0755 "$bin/uname"
: > "$repo/opensandbox/sandbox.toml"
for k in "5.15.0-91-generic 1" "6.1.0-18-amd64 1" "6.3.13 1" "6.4.0 0" "6.8.0-45-generic 0" "6.12.5-linuxkit 0" "7.2.12-x 0"; do
  rm -f "$repo/.env"
  run_gc env FAKE_KERNEL="${k% *}" sh scripts/setup.sh || fail "setup.sh failed: $(cat "$root/err")"
  eq "$(grep -c '^GC_KEYS_NOSWAP=$' "$repo/.env")" "${k#* }" "no noswap for ${k% *}"
done

if [ "$fails" -gt 0 ]; then
  echo "unlock_test: $fails check(s) failed in $cases cases"
  exit 1
fi
echo "unlock_test: all $cases cases passed"
