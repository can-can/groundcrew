# Open Artifacts (github.com/openartifactsai/open-artifacts, Apache-2.0): the
# pages, documents, slides and boards that agents make. It is built from the
# source of one commit. gc-relay is in the image because the daemon of Open
# Artifacts listens only on 127.0.0.1.
# Build: sh scripts/build-artifacts.sh   (context: repo root, see .dockerignore)

# golang:1.26.12. TARGETARCH is the type of the computer for the image.
FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS source
ARG TARGETARCH
WORKDIR /src
COPY sandbox/go.mod ./
COPY sandbox/cmd/gc-relay ./cmd/gc-relay
COPY sandbox/internal/relay ./internal/relay
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/gc-relay ./cmd/gc-relay
# v0.36.0. The ID of the commit is also the checksum of the source.
ARG OPEN_ARTIFACTS_COMMIT=5d41f248ac48bcb09a9d220c74a2f69afc22ca08
RUN git init -q /oa && cd /oa \
 && git fetch -q --depth 1 https://github.com/openartifactsai/open-artifacts.git "$OPEN_ARTIFACTS_COMMIT" \
 && git checkout -q FETCH_HEAD && rm -rf .git
# The file with the token of the daemon goes to a different folder, one that is only in
# memory. The program has no setting for it, so this adds one.
RUN f=/oa/packages/daemon/src/paths.ts \
 && sed -i "s#daemon: (): string => join(openArtifactsHome(), 'daemon.json')#daemon: (): string => process.env.OPEN_ARTIFACTS_DAEMON_FILE || join(openArtifactsHome(), 'daemon.json')#" "$f" \
 && grep -q OPEN_ARTIFACTS_DAEMON_FILE "$f"

# node:22.23.5-bookworm-slim. The build result has only JavaScript: it is the same
# for each type of computer.
FROM --platform=$BUILDPLATFORM node:22.23.5-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb AS build
WORKDIR /src
COPY --from=source /oa .
RUN npm ci --no-audit --no-fund
# The build puts packages into the pages and the editors. It also has packages that are
# only tools: their texts do no harm.
COPY scripts/licenses.sh /
RUN sh /licenses.sh npm /licenses/open-artifacts.txt
RUN for part in support cli editors shell frame; do node scripts/build.mjs --only "$part" || exit 1; done \
 && node scripts/build-skill.mjs

FROM node:22.23.5-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb
COPY --from=build /src/skills/open-artifacts /opt/open-artifacts
COPY --from=build /src/LICENSE /src/NOTICE /opt/open-artifacts/
COPY LICENSE /usr/share/licenses/groundcrew/
COPY --from=build /licenses/ /usr/share/licenses/groundcrew/
COPY --from=source /usr/local/go/LICENSE /usr/local/go/PATENTS /usr/share/licenses/go/
COPY --from=source /out/gc-relay /usr/local/bin/gc-relay
COPY scripts/artifacts-start.sh /usr/local/bin/artifacts-start
USER 1000:1000
# WORKSPACE_FOLDERS_ONLY: an agent sees only the artifacts of its own folder.
# No statistics, no official site, no end when idle.
ENV OPEN_ARTIFACTS_HOME=/data OPEN_ARTIFACTS_WORKSPACE_FOLDERS_ONLY=1 OPEN_ARTIFACTS_IDLE_MS=0 \
    OPEN_ARTIFACTS_STATISTICS=off DO_NOT_TRACK=1 OPEN_ARTIFACTS_OFFICIAL_SITE=0
CMD ["sh", "/usr/local/bin/artifacts-start"]
