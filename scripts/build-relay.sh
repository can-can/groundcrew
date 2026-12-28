#!/bin/sh
#
# build-relay.sh: builds the relay image groundcrew-relay:dev. The two relays
# must stay while the broker gets a new version: they hold the requests of the
# agents in that time. So the image has a label with a checksum of its inputs,
# and onboard.sh builds it only when they change. With --checksum the script
# only prints that checksum. Run it from the repository root.
set -eu
# bash 3.2 (macOS) reads the text in "$(...)" in a simple way. So the pattern of
# "case" has its "(", and there is no comment in it.
inputs="$(for f in relay.Dockerfile LICENSE sandbox/cmd/gc-relay/*.go sandbox/internal/relay/*.go scripts/build-relay.sh; do
	case "$f" in (*_test.go) continue ;; esac
	echo "$f"
	cat "$f"
done | cksum | tr ' ' '-')"
if [ "${1:-}" = --checksum ]; then
	echo "$inputs"
	exit 0
fi
docker build -q -t groundcrew-relay:dev --label "groundcrew.relay-inputs=$inputs" -f relay.Dockerfile .
