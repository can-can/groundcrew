# The setup image: all that an installation needs and that is not a service. It
# has the install and update code, the compose files, the addresses of the other
# images, Docker, and Sigstore cosign + gc-verify for checking release signatures.
# install/start.sh is its program (gc-setup).
#
#   On a host:         the command groundcrew starts it with the Docker socket.
#   As one container:  it starts a Docker engine of its own.
#
# Build: sh scripts/release.sh VERSION. The folder tree/ comes from that script.

# docker:29-dind
FROM docker:29-dind@sha256:ff6bd2b68a433ad63bb88db1db2087d0e6d1a5a913b3ca42dfe3cb3bd6475881 AS engine
ARG TARGETARCH
ARG COSIGN_VERSION=v3.1.7
RUN apk add --no-cache curl jq && rm -rf /certs \
 && set -eu; \
    arch="${TARGETARCH:-$(uname -m)}"; \
    case "$arch" in \
      x86_64|amd64) arch=amd64; SHA=51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe ;; \
      aarch64|arm64) arch=arm64; SHA=c84ae4e7cf6e53144927a255cc74f160d737d916332d2e78eec681ec33b90977 ;; \
      *) echo "unsupported arch: $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /usr/local/bin/cosign "https://github.com/sigstore/cosign/releases/download/${COSIGN_VERSION}/cosign-linux-${arch}"; \
    printf '%s  /usr/local/bin/cosign\n' "$SHA" | sha256sum -c -; \
    chmod 0755 /usr/local/bin/cosign

# golang:1.26.12. Builds the small static release verifier (gc-verify).
FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS verifier
ARG TARGETARCH
WORKDIR /src
COPY sandbox/go.mod sandbox/go.sum ./
COPY sandbox/internal/relverify ./internal/relverify
COPY sandbox/cmd/gc-verify ./cmd/gc-verify
RUN CGO_ENABLED=0 GOARCH="${TARGETARCH}" go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/gc-verify ./cmd/gc-verify

# The image docker:dind makes a volume with no name for its data at each start. With
# only its files, there is none. gc-setup tells it when /data is not a volume.
FROM scratch
LABEL groundcrew.image=setup
COPY --from=engine / /
COPY --from=verifier /out/gc-verify /usr/local/bin/gc-verify
COPY tree/ /opt/groundcrew/
COPY install/start.sh /usr/local/bin/gc-setup
RUN chmod 0755 /usr/local/bin/gc-setup /usr/local/bin/gc-verify \
 && printf '%s\n' '#!/bin/sh' 'exec gc-setup command "$@"' > /usr/local/bin/groundcrew \
 && chmod 0755 /usr/local/bin/groundcrew
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/bin:/usr/bin:/sbin
WORKDIR /
ENTRYPOINT ["docker-init", "--", "gc-setup"]
