#!/bin/sh
#
# setup.sh: makes the local settings of Groundcrew for this Docker engine.
# Run it in a container on the default bridge, from the repository root:
#
#   docker run --rm --network bridge -v "$PWD":/gc -w /gc alpine:3 sh scripts/setup.sh
#
# It writes .env (the bridge gateway), secrets/ (new random keys; it keeps the
# files that are there) and opensandbox/sandbox.toml.local. It prints no key.
#
# The container runs as root. The person who installs is the owner of the
# repository folder, and that user runs "docker compose". So .env, the config
# and the two env files of secrets/ belong to the owner of the folder. All other
# files in secrets/ belong to the broker (user 1000).
set -eu

owner="$(stat -c %u:%g .)"

gw="$(ip route | awk '/^default/ {print $3; exit}')"
[ -n "$gw" ] || { echo "setup: no default route; run this on the default bridge" >&2; exit 1; }

rand() { head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }

mkdir -p secrets
chmod 0700 secrets
# store_key is the key of the secret store of the broker (64 hex). The store
# is in a volume of the broker: a copy of the volume alone, or of secrets/
# alone, has no secret of the owner that works.
for f in broker_token broker_admin_key store_key; do
  [ -s "secrets/$f" ] || rand > "secrets/$f"
done
[ -s secrets/opensandbox.env ] || echo "OPENSANDBOX_SERVER_API_KEY=$(rand)" > secrets/opensandbox.env
# OpenConnector: an encryption key (64 hex) and two tokens (48 hex). The
# broker reads the token files; the connector reads connector.env.
rand24() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
for f in connector_runtime_token connector_admin_token; do
  [ -s "secrets/$f" ] || rand24 > "secrets/$f"
done
[ -s secrets/connector_encryption_key ] || rand > secrets/connector_encryption_key
{
  echo "OOMOL_CONNECT_ENCRYPTION_KEY=$(cat secrets/connector_encryption_key)"
  echo "OOMOL_CONNECT_ADMIN_TOKEN=$(cat secrets/connector_admin_token)"
  echo "OOMOL_CONNECT_RUNTIME_TOKEN=$(cat secrets/connector_runtime_token)"
} > secrets/connector.env
# The adapters of the installation: scripts/lib-platform.sh writes their compose files
# to .env.
for name in $(sed -n 's/^COMPOSE_FILE=//p' .env 2>/dev/null | tr ':' '\n' | sed -n 's|^adapters/\([a-z0-9-]*\)/compose.yml$|\1|p'); do
  [ -s "secrets/adapter_${name}_token" ] || rand > "secrets/adapter_${name}_token"
  # The other files of secrets/ that the adapter can have: an empty file is the same
  # as none. With no file, Docker makes a folder at the place of the mount.
  # shellcheck disable=SC2013 # The names have no space.
  for f in $(sed -n 's|^ *- "*\./secrets/\([A-Za-z0-9_.-]*\):.*|\1|p' "adapters/$name/compose.yml"); do
    [ -e "secrets/$f" ] || : > "secrets/$f"
  done
done
# The broker runs as uid 1000 and reads this folder read-only.
chown -R 1000:1000 secrets
chmod 0600 secrets/*
# "docker compose" reads the two env_file files of compose.yml as the owner of
# the repository folder. That user can open them, but cannot list the folder.
# The broker does not read these two files: compose gives it their values.
chgrp "${owner#*:}" secrets
chmod 0710 secrets
chown "$owner" secrets/opensandbox.env secrets/connector.env

sed "s/^host_ip = .*/host_ip = \"$gw\"/; s/^publish_host = .*/publish_host = \"$gw\"/" \
  opensandbox/sandbox.toml > opensandbox/sandbox.toml.local
chown "$owner" opensandbox/sandbox.toml.local

if [ -f .env ] && grep -q '^GC_GATEWAY=' .env; then
  sed -i "s/^GC_GATEWAY=.*/GC_GATEWAY=$gw/" .env
else
  echo "GC_GATEWAY=$gw" >> .env
fi
chown "$owner" .env
echo "setup: gateway $gw; settings are in .env, secrets/ and opensandbox/sandbox.toml.local"
