# sandbox-broker (serve and relay) and groundcrew (the command line tool), static
# Go binaries.
# Build: docker compose build broker   (context: repo root, see .dockerignore)

# ---- Stage 1: the portal ----
# node:22.23.5-bookworm-slim. The build result is the same for each type of
# computer, so this stage runs on the type of the computer that builds.
FROM --platform=$BUILDPLATFORM node:22.23.5-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb AS portal
WORKDIR /src/portal
COPY portal/package.json portal/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY portal/ ./
RUN npm run build
COPY scripts/licenses.sh /
RUN sh /licenses.sh npm /licenses/portal.txt --omit=dev

# ---- Stage 2: the programs ----
# golang:1.26.12. TARGETARCH is the type of the computer for the image.
FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS build
ARG TARGETARCH
WORKDIR /src
COPY sandbox/go.mod sandbox/go.sum ./
RUN go mod download
COPY sandbox/ ./
COPY --from=portal /src/sandbox/internal/broker/page/dist ./internal/broker/page/dist
# The git commit of the build; scripts/onboard.sh install sets it.
ARG BROKER_VERSION=dev
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags "-s -w -buildid= -X main.version=${BROKER_VERSION}" -o /out/sandbox-broker ./cmd/sandbox-broker \
 && CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/groundcrew ./cmd/groundcrew \
 && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/gc-test ./cmd/gc-test \
 && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid= -X main.version=${BROKER_VERSION}" -o /out/gc-host ./cmd/gc-host \
 && for arch in amd64 arm64; do CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -buildvcs=false -ldflags "-s -w -buildid= -X main.version=${BROKER_VERSION}" -o /out/gc-host-linux-$arch ./cmd/gc-host || exit 1; done
COPY scripts/licenses.sh /
RUN sh /licenses.sh go /licenses/go.txt ./cmd/sandbox-broker ./cmd/groundcrew ./cmd/gc-test ./cmd/gc-host

# ---- Stage 3: runtime ----
# gcr.io/distroless/static-debian12:nonroot (no shell, no package manager)
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG BROKER_VERSION=dev
LABEL org.opencontainers.image.revision=$BROKER_VERSION
COPY --from=build /out/sandbox-broker /usr/local/bin/sandbox-broker
COPY --from=build /out/groundcrew /usr/local/bin/groundcrew
COPY LICENSE NOTICE /usr/share/licenses/groundcrew/
COPY --from=portal /licenses/ /usr/share/licenses/groundcrew/
COPY --from=build /licenses/ /usr/share/licenses/groundcrew/
# For macOS: the broker copies it to the build VMs, where it runs the test plans.
COPY --from=build /out/gc-test /usr/local/lib/groundcrew/gc-test
# For macOS: a Mac gets these files from the broker when it joins.
COPY --from=build /out/gc-host /usr/local/lib/groundcrew/gc-host
COPY macos/join.sh macos/install-host-agent.sh /usr/local/lib/groundcrew/
# The same for a Linux machine.
COPY --from=build /out/gc-host-linux-amd64 /out/gc-host-linux-arm64 /usr/local/lib/groundcrew/
COPY linux/join.sh /usr/local/lib/groundcrew/join-linux.sh
# The sample app of the check of a Mac. It goes to the Mac with the job.
COPY macos/sample /usr/local/lib/groundcrew/sample
# Same uid/gid as the sandbox user and the agent user (node), so the key
# home dirs the broker makes are owned by the sandbox user.
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/sandbox-broker"]
CMD ["serve"]
