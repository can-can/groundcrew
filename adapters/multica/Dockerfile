# The adapter for Multica, with the program claude-shim for the container
# multica-agent and the program multica for Multica sandboxes.
#
# The folder /opt/agent has all files of ours for the container multica-agent. A release
# cannot have an image with the agent programs in it: their licenses do not let us give
# copies to others. So an installation puts this folder into its own sandbox image, which
# has the programs (scripts/lib-release.sh, release_agent). This also applies to an
# installation from a repository.
# Build: docker compose build multica-adapter (context: repo root).
# The base images are those of broker.Dockerfile and sandbox.Dockerfile.

# ---- Stage 1: fetch the pinned Multica CLI binary and verify its SHA-256 ----
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS multica
# renovate: datasource=github-releases depName=multica-ai/multica
ARG MULTICA_CLI_VERSION=0.17.1
ARG TARGETARCH
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "${TARGETARCH}" in \
      arm64) SHA=3aeec4a99f6ab6f894641e494c86fd77e101ba3d09fde6d94b7a59d4a326028b ;; \
      amd64) SHA=13aafe7a919acb345e6c03a81b3103b1c5b797a476aaa87b47b6561d0d54efdb ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    F="multica-cli-${MULTICA_CLI_VERSION}-linux-${TARGETARCH}.tar.gz"; \
    curl -fsSL -o "/tmp/${F}" "https://github.com/multica-ai/multica/releases/download/v${MULTICA_CLI_VERSION}/${F}"; \
    echo "${SHA}  /tmp/${F}" | sha256sum -c -; \
    tar -xzf "/tmp/${F}" -C /usr/local/bin multica; \
    mkdir -p /licenses/multica; \
    tar -xzf "/tmp/${F}" -C /licenses/multica LICENSE NOTICE; \
    chmod 0755 /usr/local/bin/multica

# golang:1.26.12
FROM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS build
WORKDIR /src
COPY sandbox/go.mod sandbox/go.sum ./
RUN go mod download
COPY sandbox/ ./
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/ ./cmd/multica-adapter ./cmd/claude-shim ./cmd/multica-supervisor \
 && mkdir /out/data /out/tools
COPY scripts/licenses.sh /
RUN sh /licenses.sh go /licenses/groundcrew/go.txt ./cmd/multica-adapter ./cmd/claude-shim ./cmd/multica-supervisor

# ---- The files of the container multica-agent ----
# Only /agent and /links go into the image. /links has the names that the adapter uses.
FROM multica AS agent
RUN apt-get update && apt-get install -y --no-install-recommends tini
RUN mkdir /licenses/tini && cp /usr/share/doc/tini/copyright /licenses/tini/
RUN mkdir -p /agent/usr/bin /agent/usr/local/bin /agent/opt/multica-codex /agent/home/node /links/usr/local/bin /links/opt/multica/bin \
 && cp /usr/bin/tini /agent/usr/bin/tini \
 && install -o root -g root -m 0755 /usr/local/bin/multica /agent/usr/local/bin/multica \
 && chown 1000:1000 /agent/opt/multica-codex /agent/home/node \
 && for p in codex agy grok; do ln -s claude-shim "/agent/usr/local/bin/$p-shim"; done \
 && ln -s /opt/agent/usr/local/bin/claude-shim /links/usr/local/bin/claude-shim \
 && ln -s /opt/agent/usr/local/bin/multica /links/opt/multica/bin/multica
COPY --from=build /out/claude-shim /out/multica-supervisor /agent/usr/local/bin/
COPY adapters/multica/codex.toml /agent/opt/multica-codex/config.toml

# gcr.io/distroless/static-debian12:nonroot
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/multica-adapter /usr/local/bin/
COPY LICENSE NOTICE /usr/share/licenses/groundcrew/
COPY --from=build /licenses/ /usr/share/licenses/
COPY --from=agent /licenses/ /usr/share/licenses/
COPY --from=agent /agent/ /opt/agent/
COPY --from=agent /links/ /
# A new volume gets the owner of these folders.
COPY --from=build --chown=1000:1000 /out/data /data
COPY --from=build --chown=1000:1000 /out/tools /tools
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/multica-adapter"]
