#!/bin/sh
#
# release-machine.sh: makes a machine of GitHub Actions ready for scripts/release.sh. It
# makes disk space, and a builder with the name release that builds for amd64 and arm64.
# Do not run it on your computer: it deletes programs.
set -eu
[ "${GITHUB_ACTIONS:-}" = true ] || { echo "release-machine: only for a machine of GitHub Actions" >&2; exit 1; }

sudo rm -rf /usr/local/lib/android /usr/share/dotnet /opt/ghc /usr/local/.ghcup /opt/hostedtoolcache/CodeQL
df -h / | tail -n 1
# tonistiigi/binfmt: the programs of the other processor run in QEMU.
docker run --rm --privileged tonistiigi/binfmt@sha256:400a4873b838d1b89194d982c45e5fb3cda4593fbfd7e08a02e76b03b21166f0 --install arm64
docker buildx create --name release --driver-opt network=host --bootstrap
