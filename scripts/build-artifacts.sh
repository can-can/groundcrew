#!/bin/sh
#
# build-artifacts.sh: builds the image groundcrew-artifacts:dev with Open
# Artifacts. The build takes some minutes, so the image has a label with a
# checksum of its inputs, and onboard.sh builds it only when they change. With
# --checksum the script only prints that checksum. Run it from the repository
# root.
set -eu
# bash 3.2 (macOS): see build-relay.sh.
inputs="$(for f in artifacts.Dockerfile LICENSE scripts/licenses.sh sandbox/cmd/gc-relay/*.go sandbox/internal/relay/*.go scripts/artifacts-start.sh scripts/build-artifacts.sh; do
	case "$f" in (*_test.go) continue ;; esac
	echo "$f"
	cat "$f"
done | cksum | tr ' ' '-')"
if [ "${1:-}" = --checksum ]; then
	echo "$inputs"
	exit 0
fi
docker build -q -t groundcrew-artifacts:dev --label "groundcrew.artifacts-inputs=$inputs" -f artifacts.Dockerfile .
