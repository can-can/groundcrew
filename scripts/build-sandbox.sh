#!/bin/sh
#
# build-sandbox.sh: builds the sandbox image groundcrew-sandbox:dev and writes
# the ID of its content, and of the execd image, to .env (GC_SANDBOX_REV). The
# broker reads it at the next "docker compose up -d". With a new ID, the broker
# replaces each old sandbox at the next run of its task. Run it from the
# repository root.
# With --no-build the script only writes the ID of the image that is there.
set -eu
[ "${1:-}" = --no-build ] || docker compose --profile build build sandbox-image
id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null | sed 's/^sha256://' | cut -c1-12; }
rev="$(id groundcrew-sandbox:dev)"
[ -n "$rev" ] || { echo "build-sandbox.sh: no image ID" >&2; exit 1; }
# OpenSandbox puts execd into each new sandbox. So a new execd replaces the old
# sandboxes too.
execd="$(id opensandbox-execd:stdin-close)"
rev="$rev${execd:+-$execd}"
touch .env
# .env.new does not stay, also after a failure.
trap 'rm -f .env.new' EXIT
trap 'exit 1' HUP INT TERM
rm -f .env.new
{ grep -v '^GC_SANDBOX_REV=' .env || true; echo "GC_SANDBOX_REV=$rev"; } > .env.new
cat .env.new > .env
# GC_NO_HINT=1 leaves out the hint. onboard.sh sets it: it starts the services.
hint=" Run: docker compose up -d"
[ "${GC_NO_HINT:-}" != 1 ] || hint=""
echo "groundcrew-sandbox:dev is $rev.$hint"
