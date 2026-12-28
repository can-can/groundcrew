#!/bin/sh
#
# build-execd.sh: builds the execd image opensandbox-execd:stdin-close from
# the pinned upstream commit (opensandbox/UPSTREAM) plus opensandbox/patches.
# Needs only docker: git runs in a container, and the source goes to
# "docker build" as a tar stream. Run it from the repository root.
# The image has a label with a checksum of its inputs: opensandbox/UPSTREAM,
# the patches, licenses.sh and this script. With --checksum the script only prints that
# checksum, and onboard.sh compares it with the label. With --source it prints
# the patched source as tar (scripts/release.sh).
set -eu
inputs="$(for f in opensandbox/UPSTREAM opensandbox/patches/* scripts/licenses.sh scripts/build-execd.sh; do
	echo "$f"
	cat "$f"
done | cksum | tr ' ' '-')"
if [ "${1:-}" = --checksum ]; then
	echo "$inputs"
	exit 0
fi
. opensandbox/UPSTREAM
# alpine:3.22, the same as helper_image in scripts/lib.sh
git_image=alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
source_tar() {
	docker run --rm -e URL="$URL" -e COMMIT="$COMMIT" \
		-v "$PWD/opensandbox/patches":/patches:ro -v "$PWD/scripts/licenses.sh":/licenses.sh:ro "$git_image" sh -euc '
	{
		apk add -q --no-cache git
		git clone -q "$URL" /src
		cd /src
		git checkout -q "$COMMIT"
		git -c user.name=groundcrew -c user.email=noreply@localhost am -q /patches/*.patch
		cp /licenses.sh /src/
	} >&2
	tar -C /src -c .'
}
if [ "${1:-}" = --source ]; then
	source_tar
	exit 0
fi
source_tar | docker build -q -t opensandbox-execd:stdin-close --label "groundcrew.execd-inputs=$inputs" \
	-f components/execd/Dockerfile -
