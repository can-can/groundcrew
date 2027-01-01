# shellcheck shell=sh
# shellcheck disable=SC2154 # onboard.sh sets helper_image and broker_cmd.
#
# lib-unlock.sh: container/compose-side half of moving master keys off disk
# (Steps 4 and 5 of GC-8). Runs inside the Groundcrew folder (directly in a
# repo install, or via gc-setup do unlock-finish in a release / one-container
# install). Rotates OpenConnector's encryption key via stdin (never CLI args or
# docker inspect), finalizes secret store verification, drops legacy plain files
# in the login volume immediately, and deletes verified plain files from secrets/,
# with the tokens between the containers that an older version kept there.
: "${script_name:?}"

# secrets_has returns 0 if secrets/$1 exists (uses alpine helper if secrets/ is
# owned by uid 1000 and unreadable to the current host user).
secrets_has() {
  if [ -d secrets ] && { [ ! -x secrets ] || [ ! -r secrets ]; }; then
    docker run --rm --network none -v "$PWD/secrets":/s:ro "$helper_image" test -e "/s/$1" >/dev/null 2>&1
  else
    [ -e "secrets/$1" ]
  fi
}

# connector_env_has_key returns 0 if secrets/connector.env still contains
# OOMOL_CONNECT_ENCRYPTION_KEY=.
connector_env_has_key() {
  [ -f secrets/connector.env ] && grep -q '^OOMOL_CONNECT_ENCRYPTION_KEY=' secrets/connector.env 2>/dev/null
}

# strip_connector_env_key rewrites secrets/connector.env without
# OOMOL_CONNECT_ENCRYPTION_KEY=, preserving mode 0600 and file owner.
# secrets/ is 0710 owned by uid 1000, so non-uid-1000 host users cannot create
# temp files inside secrets/; use the helper container when secrets/ is not
# directly writable.
strip_connector_env_key() {
  [ -f secrets/connector.env ] || return 0
  if [ -w secrets ]; then
    tmp="secrets/.connector.env.new.$$"
    umask 077
    grep -v '^OOMOL_CONNECT_ENCRYPTION_KEY=' secrets/connector.env > "$tmp" || true
    chmod 0600 "$tmp"
    # The unlock service of Linux is root, but "docker compose" of the owner reads the file.
    # shellcheck disable=SC2012 # The name has no special character.
    [ "$(id -u)" != 0 ] || chown "$(ls -n secrets/connector.env | awk '{print $3 ":" $4}')" "$tmp"
    mv "$tmp" secrets/connector.env
  else
    # shellcheck disable=SC2016 # Variables expand inside the alpine container.
    docker run --rm --network none -v "$PWD/secrets":/s "$helper_image" sh -c '
      [ -f /s/connector.env ] || exit 0
      owner="$(stat -c %u:%g /s/connector.env)"
      umask 077
      grep -v "^OOMOL_CONNECT_ENCRYPTION_KEY=" /s/connector.env > /s/.connector.env.new || true
      chown "$owner" /s/.connector.env.new
      chmod 0600 /s/.connector.env.new
      mv /s/.connector.env.new /s/connector.env
    '
  fi
}

# remove_secret_files deletes each named basename inside secrets/ plus any
# legacy mac_*.join files. Rejects names with "/" or "..".
remove_secret_files() {
  clean=""
  for name in "$@"; do
    case "$name" in
      ""|"."|".."|*/*) continue ;;
      *[!A-Za-z0-9._-]*) continue ;;
    esac
    clean="$clean $name"
  done
  if [ -d secrets ] && { [ ! -w secrets ] || [ ! -x secrets ]; }; then
    # shellcheck disable=SC2016 # $f expands inside the alpine container.
    docker run --rm --network none -v "$PWD/secrets":/s "$helper_image" sh -c '
      for f in "$@"; do rm -f "/s/$f"; done
      rm -f /s/mac_*.join
    ' _ $clean >/dev/null 2>&1 || true
  else
    for f in $clean; do
      rm -f "secrets/$f"
    done
    rm -f secrets/mac_*.join
  fi
}

# parse_hand_files extracts the string entries of "hand_files":[...] from JSON $1.
parse_hand_files() {
  printf '%s' "$1" | sed -n 's/.*"hand_files"[[:space:]]*:[[:space:]]*\[\([^]]*\)\].*/\1/p' |
    tr ',' '\n' | sed -n 's/^[[:space:]]*"\([^"]*\)"[[:space:]]*$/\1/p'
}

# change_connector_key changes the data of OpenConnector from the key $1 to the key $2.
# The keys go only through stdin, never in env or argv.
change_connector_key() {
  # shellcheck disable=SC2016 # Variables expand inside the connector container.
  printf '%s\n%s\n' "$1" "$2" | docker compose run --rm -T --no-deps --entrypoint /bin/sh connector -c '
    IFS= read -r OOMOL_CONNECT_ENCRYPTION_KEY
    IFS= read -r OOMOL_CONNECT_NEW_ENCRYPTION_KEY
    export OOMOL_CONNECT_ENCRYPTION_KEY OOMOL_CONNECT_NEW_ENCRYPTION_KEY
    exec node scripts/runtime-data.ts rotate-key
  ' >/dev/null
}

# rotate_connector_key rotates OpenConnector's encryption key through stdin
# (neither old nor new key ever enters argv, docker inspect, or disk), updates
# the broker's secret store + RAM tmpfs file, strips OOMOL_CONNECT_ENCRYPTION_KEY
# from secrets/connector.env, and recreates the connector container.
rotate_connector_key() {
  if ! secrets_has connector_encryption_key && ! connector_env_has_key; then
    return 0
  fi
  old_conn="$(broker_cmd connector-key --get </dev/null 2>/dev/null)" || die "Cannot read the OpenConnector encryption key from the broker."
  case "$old_conn" in
    *[!0-9a-fA-F]*) die "The broker returned an invalid OpenConnector encryption key." ;;
  esac
  [ "${#old_conn}" -ge 32 ] || die "The broker returned a short OpenConnector encryption key."

  # The broker keeps the new key before the data gets it, and gives the same one again
  # after a stop in the middle.
  new_conn="$(broker_cmd connector-key --next </dev/null)" || die "The broker gave no new key for OpenConnector."
  [ "${#new_conn}" -eq 64 ] || die "The broker returned an invalid new key for OpenConnector."

  # Stop connector briefly so SQLite data is quiescent while rotating.
  docker compose stop connector >/dev/null 2>&1 || true

  # The rotation is one transaction: the data has the old key or the new one. When an
  # earlier rotation was done but the broker did not hear of it, only the second call works.
  if ! change_connector_key "$old_conn" "$new_conn" 2>/dev/null && ! change_connector_key "$new_conn" "$new_conn"; then
    # Restart connector with the unchanged key so nothing breaks.
    docker compose up -d --no-deps connector >/dev/null 2>&1 || true
    die "OpenConnector key rotation failed. Kept the existing encryption key."
  fi

  if ! printf '%s\n' "$new_conn" | broker_cmd connector-key --set; then
    die "OpenConnector rotated its key, but saving the new key to the broker failed."
  fi

  strip_connector_env_key
  docker compose up -d --force-recreate --no-deps connector >/dev/null ||
    die "OpenConnector did not start after key rotation."
}

# mounted_secrets gives the names of the files of secrets/ that a container of this
# installation has as a mount. The service with tasks inside gets its new container only
# when no task is active, and the old one needs its token until then.
mounted_secrets() {
  # shellcheck disable=SC2046 # One word for each container.
  set -- $(docker ps -a -q --filter "label=com.docker.compose.project.working_dir=$PWD" 2>/dev/null)
  [ $# -gt 0 ] || return 0
  docker inspect -f '{{range .Mounts}}{{println .Source}}{{end}}' "$@" 2>/dev/null | sed -n 's|.*/secrets/\([A-Za-z0-9._-]*\)$|\1|p' | sort -u
}

# unlock_finish runs Steps 4 (OpenConnector rotation) and 5 (verify all secrets,
# import remaining hand files, drop legacy 24h plain files, delete verified disk
# files in secrets/).
unlock_finish() {
  compose_files
  check_engine
  [ -z "$engine_error" ] || die "$engine_error"
  [ -n "$(broker_container)" ] || die "The broker does not run. Run: $(tell install)"
  rotate_connector_key
  fin="$(broker_cmd unlock-finalize </dev/null)" || die "Secret store verification failed; disk files were not deleted."
  case "$fin" in
    *'"verified":true'*) ;;
    *) die "Secret store verification did not succeed; disk files were not deleted." ;;
  esac
  # The files that the store has or that nothing reads any more, but not the token that a
  # container still uses: adapters/multica/update.sh deletes that one.
  in_use=" $(mounted_secrets | tr '\n' ' ')"
  hand=""
  for f in $(parse_hand_files "$fin"); do
    case "$f" in adapter_*_token) case "$in_use" in *" $f "*) continue ;; esac ;; esac
    hand="$hand $f"
  done
  # The two keys are the last ones: while one of them is there, the broker says that the
  # move is not finished, and the next try of the unlock service does the rest.
  # shellcheck disable=SC2086 # Basenames contain no whitespace.
  remove_secret_files $hand connector_encryption_key store_key
  # shellcheck disable=SC2086 # The same names.
  for f in $hand connector_encryption_key store_key; do
    ! secrets_has "$f" || die "secrets/$f is still on the disk: it could not be deleted. Run the command again."
  done
  echo "Verified all secrets in the store and removed plain files from secrets/."
}
