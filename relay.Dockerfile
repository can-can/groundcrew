# gc-relay, a static Go binary with no other modules.
# Build: sh scripts/build-relay.sh   (context: repo root, see .dockerignore)

# golang:1.26.12
FROM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS build
WORKDIR /src
COPY sandbox/go.mod ./
COPY sandbox/cmd/gc-relay ./cmd/gc-relay
COPY sandbox/internal/relay ./internal/relay
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/gc-relay ./cmd/gc-relay

# gcr.io/distroless/static-debian12:nonroot (no shell, no package manager)
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/gc-relay /usr/local/bin/gc-relay
# With no NOTICE: a change of that file must not start the relays again.
COPY LICENSE /usr/share/licenses/groundcrew/
COPY --from=build /usr/local/go/LICENSE /usr/local/go/PATENTS /usr/share/licenses/go/
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/gc-relay"]
