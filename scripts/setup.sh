#!/bin/sh
#
# setup.sh: makes the local settings of Groundcrew for this Docker engine.
# Run it in a container on the default bridge, from the repository root:
#
#   docker run --rm --network bridge -v "$PWD":/gc -w /gc alpine:3 sh scripts/setup.sh
#
# It writes .env (the bridge gateway), the folder secrets/ and
# opensandbox/sandbox.toml.local. It makes no key: the tokens between the containers
# are only in memory (compose.yml, service key-holder), and the secret store has the
# rest. The files that are in secrets/ stay.
#
# The container runs as root. The person who installs is the owner of the
# repository folder, and that user runs "docker compose". So .env, the config and the
# two env files of an older version in secrets/ belong to the owner of the folder. All
# other files in secrets/ belong to the broker (user 1000).
set -eu

owner="$(stat -c %u:%g .)"

gw="$(ip route | awk '/^default/ {print $3; exit}')"
[ -n "$gw" ] || { echo "setup: no default route; run this on the default bridge" >&2; exit 1; }

mkdir -p secrets
chmod 0700 secrets
# The secret store master key lives in system secure storage (or a passphrase
# file), never in secrets/store_key on new installations. An existing
# secrets/store_key from an earlier version is kept untouched until the upgrade
# moves it off the disk. The same is true for the files with the tokens of an earlier
# version (broker_token, opensandbox.env, connector_*, adapter_*_token): that version
# reads them when it comes back. scripts/lib-unlock.sh deletes them.
# The adapters of the installation: scripts/lib-platform.sh writes their compose files
# to .env.
for name in $(sed -n 's/^COMPOSE_FILE=//p' .env 2>/dev/null | tr ':' '\n' | sed -n 's|^adapters/\([a-z0-9-]*\)/compose.yml$|\1|p'); do
  # The files of secrets/ that the adapter can have: an empty file is the same
  # as none. With no file, Docker makes a folder at the place of the mount.
  # shellcheck disable=SC2013 # The names have no space.
  for f in $(sed -n 's|^ *- "*\./secrets/\([A-Za-z0-9_.-]*\):.*|\1|p' "adapters/$name/compose.yml"); do
    [ -e "secrets/$f" ] || : > "secrets/$f"
  done
done
# The broker runs as uid 1000 and reads this folder read-only.
chown -R 1000:1000 secrets
for f in secrets/*; do
  [ ! -f "$f" ] || chmod 0600 "$f"
done
# "docker compose" of an older version reads the two env files as the owner of the
# repository folder. That user can open them, but cannot list the folder.
chgrp "${owner#*:}" secrets
chmod 0710 secrets
for f in secrets/opensandbox.env secrets/connector.env; do
  [ ! -f "$f" ] || chown "$owner" "$f"
done

sed "s/^host_ip = .*/host_ip = \"$gw\"/; s/^publish_host = .*/publish_host = \"$gw\"/" \
  opensandbox/sandbox.toml > opensandbox/sandbox.toml.local
chown "$owner" opensandbox/sandbox.toml.local

if [ -f .env ] && grep -q '^GC_GATEWAY=' .env; then
  sed -i "s/^GC_GATEWAY=.*/GC_GATEWAY=$gw/" .env
else
  echo "GC_GATEWAY=$gw" >> .env
fi
# The memory for the keys (compose.yml): a kernel before 6.4 does not know noswap, and
# refuses the mount. The value stays, because Docker does not change a volume.
k="$(uname -r)"; major="${k%%.*}"; minor="${k#*.}"; minor="${minor%%[!0-9]*}"
if [ "$major" -lt 6 ] || { [ "$major" = 6 ] && [ "${minor:-0}" -lt 4 ]; }; then
  grep -q '^GC_KEYS_NOSWAP=' .env || echo "GC_KEYS_NOSWAP=" >> .env
fi
chown "$owner" .env
echo "setup: gateway $gw; settings are in .env, secrets/ and opensandbox/sandbox.toml.local"
