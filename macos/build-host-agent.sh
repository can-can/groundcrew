#!/bin/sh
#
# build-host-agent.sh: builds the host agent gc-host for a Mac with Apple
# silicon (darwin/arm64). Run it in a Go container, from the repository root.
# The image is the one of broker.Dockerfile (golang:1.26.12):
#
#   docker run --rm -v "$PWD":/gc -w /gc golang:1.26.12 sh macos/build-host-agent.sh
#
# The result is sandbox/bin/gc-host (not in git). Go signs a darwin/arm64
# program ad hoc, so macOS runs it. macos/install-host-agent.sh runs this
# script by itself when the program is not there.
#
# GC_VERSION: the version text of the program (default: dev).
set -eu

[ -f sandbox/go.mod ] || { echo "build-host-agent: run this from the repository root" >&2; exit 1; }
command -v go >/dev/null 2>&1 || { echo "build-host-agent: no go program; run this in a Go container (see the top of this file)" >&2; exit 1; }

version="${GC_VERSION:-dev}"
cd sandbox
mkdir -p bin
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -buildvcs=false -trimpath \
  -ldflags "-s -w -X main.version=$version" -o bin/gc-host ./cmd/gc-host
echo "build-host-agent: made sandbox/bin/gc-host ($version, darwin/arm64)"
