# The adapter for GitHub Issues. Build: docker compose build github-issues-adapter
# (context: repo root). The base images are those of broker.Dockerfile.

# golang:1.26.12. TARGETARCH is the type of the computer for the image.
FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS build
ARG TARGETARCH
WORKDIR /src
COPY sandbox/go.mod sandbox/go.sum ./
RUN go mod download
COPY sandbox/ ./
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/github-issues-adapter ./cmd/github-issues-adapter \
 && mkdir /out/data
COPY scripts/licenses.sh /
RUN sh /licenses.sh go /licenses/go.txt ./cmd/github-issues-adapter

# gcr.io/distroless/static-debian12:nonroot
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/github-issues-adapter /usr/local/bin/github-issues-adapter
COPY LICENSE NOTICE /usr/share/licenses/groundcrew/
COPY --from=build /licenses/ /usr/share/licenses/groundcrew/
# A new volume gets the owner of this folder.
COPY --from=build --chown=1000:1000 /out/data /data
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/github-issues-adapter"]
