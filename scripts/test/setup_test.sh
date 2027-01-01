#!/bin/sh
#
# setup_test.sh: tests the owners and the modes that scripts/setup.sh gives,
# with real users, and the scripts that write .env for such a user. Run it in a
# container, from the repository root:
#
#   docker run --rm --network bridge -v "$PWD":/gc:ro alpine:3 sh /gc/scripts/test/setup_test.sh
#
# It adds users to the container. It copies the files that it needs to the file
# system of the container, because a folder of the host (on macOS) does not
# show the real owners.
set -u

src="$(cd "$(dirname "$0")/../.." && pwd)"
[ -f /.dockerenv ] && [ "$(id -u)" = 0 ] || {
  echo "setup_test: run this script only in a container. The first lines of the file have the command." >&2
  exit 1
}

# uid 1000 is the broker. 1001 is a person who is not uid 1000. 1002 is a
# different user. 1003 is a different user in the group of 1001.
for g in 1000 2001 1002; do addgroup -g "$g" "g$g" || exit 1; done
for u in 1000:1000 1001:2001 1002:1002 1003:2001; do
  adduser -D -H -u "${u%:*}" -G "g${u#*:}" "u${u%:*}" || exit 1
done

tmp="$(mktemp -d)"
chmod 0755 "$tmp"
mkdir "$tmp/bin" "$tmp/fake"
cp "$src/scripts/test/fake-docker" "$tmp/bin/docker"
chmod 0755 "$tmp/bin" "$tmp/bin/docker"
chmod 0777 "$tmp/fake"
: > "$tmp/fake/log"
chmod 0666 "$tmp/fake/log"
echo "sha256:0123456789abcdef" > "$tmp/fake/image_groundcrew-sandbox_dev"

fails=0
cases=0
case_name=""

fail() {
  fails=$((fails + 1))
  echo "FAIL $case_name: $1"
}
eq() { [ "$1" = "$2" ] || fail "$3: got \"$1\", want \"$2\""; }

# as runs the command $2 as the user with the uid $1, in the repository. The
# user 0 is root.
as() {
  u="u$1"
  [ "$1" != 0 ] || u=root
  su -s /bin/sh "$u" -c "cd '$repo' && PATH='$tmp/bin':\$PATH FAKE_DOCKER='$tmp/fake' && export PATH FAKE_DOCKER && $2" \
    >"$tmp/out" 2>"$tmp/err"
}
can() { as "$1" "$2" || fail "user $1 cannot: $2 ($(head -n 1 "$tmp/err"))"; }
cannot() { ! as "$1" "$2" || fail "user $1 can: $2"; }

owner_of() { stat -c '%u:%g' "$repo/$1"; }
mode_of() { stat -c '%a' "$repo/$1"; }

# The files of an older version. setup.sh keeps them, but it makes none of them.
env_files="secrets/opensandbox.env secrets/connector.env"
key_files="secrets/broker_token secrets/connector_runtime_token secrets/connector_admin_token"

# old_files puts the files of an older version into secrets/.
old_files() {
  for f in $env_files $key_files; do
    echo "a value of the old version in $f" > "$repo/$f"
    chown 1000:1000 "$repo/$f"
  done
}

# new_repo starts a case with a repository folder that belongs to $1 (uid:gid).
new_repo() {
  case_name="$2"
  cases=$((cases + 1))
  repo="$tmp/repo$cases"
  mkdir -p "$repo/scripts" "$repo/opensandbox"
  for f in setup.sh build-sandbox.sh add-mac.sh; do cp "$src/scripts/$f" "$repo/scripts/"; done
  cp "$src/opensandbox/sandbox.toml" "$repo/opensandbox/"
  : > "$repo/compose.yml"
  : > "$repo/compose.macos.yml"
  chown -R "$1" "$repo"
}

setup() {
  (cd "$repo" && sh scripts/setup.sh) >"$tmp/out" 2>"$tmp/err" ||
    fail "setup.sh failed: $(head -n 1 "$tmp/err")"
}

# keys_sum gives one sum of all key files and env files. The lists have names
# with no space.
# shellcheck disable=SC2086
keys_sum() { (cd "$repo" && cat $key_files $env_files | sha256sum); }

# check_owners checks what each user can do. $1 is the uid:gid of the owner of
# the repository folder. $2 is "old" for an installation with the files of an older version.
check_owners() {
  uid="${1%:*}"
  eq "$(owner_of .env)" "$1" "the owner of .env"
  eq "$(owner_of opensandbox/sandbox.toml.local)" "$1" "the owner of sandbox.toml.local"
  eq "$(owner_of secrets)" "1000:${1#*:}" "the owner of secrets/"
  eq "$(mode_of secrets)" 710 "the mode of secrets/"
  if [ "${2:-}" != old ]; then
    eq "$(ls -A "$repo/secrets")" "" "the files in secrets/ of a new installation"
  fi
  for f in $env_files; do
    [ "${2:-}" = old ] || break
    eq "$(owner_of "$f")" "$1" "the owner of $f"
    eq "$(mode_of "$f")" 600 "the mode of $f"
    can "$uid" "cat $f >/dev/null"
  done
  for f in $key_files; do
    [ "${2:-}" = old ] || break
    eq "$(owner_of "$f")" "1000:1000" "the owner of $f"
    eq "$(mode_of "$f")" 600 "the mode of $f"
    can 1000 "cat $f >/dev/null"
    [ "$uid" = 1000 ] || [ "$uid" = 0 ] || cannot "$uid" "cat $f >/dev/null"
  done
  [ ! -e "$repo/secrets/broker_admin_key" ] || fail "setup.sh created secrets/broker_admin_key"
  [ ! -e "$repo/secrets/store_key" ] || fail "setup.sh created secrets/store_key on fresh install"
  [ ! -e "$repo/secrets/connector_encryption_key" ] || fail "setup.sh created secrets/connector_encryption_key on fresh install"
  for other in 1002 1003; do
    # The user 1003 is in the group of the user 1001.
    for f in $env_files $key_files; do cannot "$other" "cat $f >/dev/null"; done
  done
  can "$uid" "echo GC_PAGE_PORT=3200 >> .env"
  can "$uid" "sh scripts/build-sandbox.sh"
  grep -q '^GC_SANDBOX_REV=0123456789ab$' "$repo/.env" || fail "build-sandbox.sh did not write GC_SANDBOX_REV"
  [ ! -e "$repo/.env.new" ] || fail ".env.new stays"
  eq "$(owner_of .env)" "$1" "the owner of .env after build-sandbox.sh"
}

for owner in 1001:2001 1000:1000 0:0; do
  new_repo "$owner" "setup.sh: the repository belongs to $owner"
  setup
  check_owners "$owner"

  # An installation from before this rule: root has .env and the config, and
  # user 1000 has all of secrets/.
  case_name="setup.sh: a second run on an old installation of $owner"
  cases=$((cases + 1))
  chown 0:0 "$repo/.env" "$repo/opensandbox/sandbox.toml.local"
  old_files
  chown -R 1000:1000 "$repo/secrets"
  chmod 0700 "$repo/secrets"
  # The sums let a failure print no key.
  before="$(keys_sum)"
  setup
  eq "$(keys_sum)" "$before" "the key files after a second run"
  check_owners "$owner" old
done

new_repo 1001:2001 "setup.sh: the files of an adapter"
echo "COMPOSE_FILE=compose.yml:adapters/acme/compose.yml:/x/compose.macos.yml" > "$repo/.env"
mkdir -p "$repo/adapters/acme" "$repo/secrets"
cat > "$repo/adapters/acme/compose.yml" <<'END'
services:
  acme-adapter:
    volumes:
      - adapter_acme_mem:/run/gc-adapter
      - ./secrets/acme_key:/run/secrets/acme_key:ro
      - ./secrets/acme_none:/run/secrets/acme_none:ro
      - acme_data:/data
END
echo "a key of the person" > "$repo/secrets/acme_key"
setup
eq "$(cat "$repo/secrets/acme_key")" "a key of the person" "a file of the person"
[ -f "$repo/secrets/acme_none" ] && [ ! -s "$repo/secrets/acme_none" ] || fail "no empty file for a mount"
eq "$(owner_of secrets/acme_none) $(mode_of secrets/acme_none)" "1000:1000 600" "the owner and the mode of the empty file"
eq "$(find "$repo/secrets" -name 'adapter_*' | wc -l | tr -d ' ')" 0 "the number of tokens on the disk"
echo "the token of an older version" > "$repo/secrets/adapter_acme_token"
setup
eq "$(cat "$repo/secrets/adapter_acme_token")" "the token of an older version" "the token of an older version"

new_repo 1001:2001 "setup.sh: preserves existing legacy store_key and connector_encryption_key until upgrade finishes"
mkdir -p "$repo/secrets"
echo "1111111111111111111111111111111111111111111111111111111111111111" > "$repo/secrets/store_key"
echo "2222222222222222222222222222222222222222222222222222222222222222" > "$repo/secrets/connector_encryption_key"
setup
eq "$(cat "$repo/secrets/store_key")" "1111111111111111111111111111111111111111111111111111111111111111" "legacy store_key kept"
eq "$(cat "$repo/secrets/connector_encryption_key")" "2222222222222222222222222222222222222222222222222222222222222222" "legacy connector_encryption_key kept"

new_repo 1001:2001 "add-mac.sh: .env stays with the owner of the repository"
setup
(cd "$repo" && sh scripts/add-mac.sh --remove mac1) >"$tmp/out" 2>"$tmp/err" || fail "add-mac.sh failed"
eq "$(owner_of .env)" 1001:2001 "the owner of .env"
can 1001 "echo GC_PAGE_PORT=3200 >> .env"

new_repo 1001:2001 "build-sandbox.sh: .env.new does not stay after a failure"
# No file can be written to a folder.
mkdir "$repo/.env"
chown 1001:2001 "$repo/.env"
cannot 1001 "sh scripts/build-sandbox.sh"
[ ! -e "$repo/.env.new" ] || fail ".env.new stays"

rm -rf "$tmp"
if [ "$fails" -gt 0 ]; then
  echo "setup_test: $fails check(s) failed in $cases cases"
  exit 1
fi
echo "setup_test: all $cases cases passed"
