# Agent runtime: Claude Code + Multica CLI/daemon in one container,
# so the daemon can start `claude` as a child process. multica-supervisor
# starts the daemon when the adapter has Multica settings.

# ---- Stage 1: fetch the pinned Multica CLI binary and verify its SHA-256 ----
# debian:bookworm-slim
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS multica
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
    chmod 0755 /usr/local/bin/multica

# ---- Stage 1b: fetch the pinned GitHub CLI and verify its SHA-256 ----
# debian:bookworm-slim
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS gh
ARG GH_VERSION=2.108.0
ARG TARGETARCH
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "${TARGETARCH}" in \
      arm64) SHA=46bb1b078dc84ce817b6a14dc1eeb3e1d7c7e6c16f61a84b73ed8a2f4466df02 ;; \
      amd64) SHA=09e70fd99387e52be0194131aafbac111d3404970ccc0a936f77654bba5f691e ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    F="gh_${GH_VERSION}_linux_${TARGETARCH}.tar.gz"; \
    curl -fsSL -o "/tmp/${F}" "https://github.com/cli/cli/releases/download/v${GH_VERSION}/${F}"; \
    echo "${SHA}  /tmp/${F}" | sha256sum -c -; \
    tar -xzf "/tmp/${F}" -C /tmp; \
    install -m 0755 "/tmp/gh_${GH_VERSION}_linux_${TARGETARCH}/bin/gh" /usr/local/bin/gh

# ---- Stage 1d: fetch the pinned Antigravity CLI (agy) and verify its SHA-512 ----
# Hashes from Google's release manifests
# (antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_<arch>.json).
# Multica runs it as `agy` (MULTICA_ANTIGRAVITY_PATH).
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS agy
ARG AGY_VERSION=1.6.1
ARG AGY_BUILD=5833254750781440
ARG TARGETARCH
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "${TARGETARCH}" in \
      arm64) D=linux-arm; F=cli_linux_arm64.tar.gz; SHA=285b61051acd1d6ff45caf837e7ec8c967fd19ebaae3f9f497f1e1518d90c7eed0cff59a5d210d59f52488655868e405f4fef4cd3d9c9908cd7288edf75cd474 ;; \
      amd64) D=linux-x64; F=cli_linux_x64.tar.gz; SHA=30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0 ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o "/tmp/${F}" "https://storage.googleapis.com/antigravity-public/antigravity-cli/${AGY_VERSION}-${AGY_BUILD}/${D}/${F}"; \
    echo "${SHA}  /tmp/${F}" | sha512sum -c -; \
    mkdir /tmp/agy && tar -xzf "/tmp/${F}" -C /tmp/agy; \
    install -m 0755 /tmp/agy/antigravity /usr/local/bin/agy

# ---- Stage 1e: fetch the pinned Grok CLI and verify its SHA-256 ----
# xAI publishes no hash. These are the SHA-256 of the x.ai/cli binaries,
# taken on 2026-12-19 when 1.0.116 was pinned. Not npm: its postinstall
# puts the binary in ~/.grok/bin of the build user.
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS grok
ARG GROK_VERSION=1.0.116
ARG TARGETARCH
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "${TARGETARCH}" in \
      arm64) P=linux-aarch64; SHA=a6ca2d0d93579b4f035037e791e0c2079929a4c905ce61a6fe037ce82636f07c ;; \
      amd64) P=linux-x86_64; SHA=96b7d436d7405eb8b4da5ad5fd9f97c900b8d63175682aa41db119a5ec1c29c0 ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/grok "https://x.ai/cli/grok-${GROK_VERSION}-${P}"; \
    echo "${SHA}  /tmp/grok" | sha256sum -c -; \
    install -m 0755 /tmp/grok /usr/local/bin/grok

# ---- Stage 1f: build claude-shim (replaces `claude` for the daemon) and
# multica-supervisor ----
# golang:1.26.12
FROM golang@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS shim
WORKDIR /src
COPY sandbox/go.mod sandbox/go.sum ./
RUN go mod download
COPY sandbox/ ./
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/ ./cmd/claude-shim ./cmd/multica-supervisor

# ---- Stage 2: runtime ----
# node:22-bookworm-slim
FROM node@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e
ARG CLAUDE_CODE_VERSION=2.1.354
# Same version as sandbox.Dockerfile. Here only for the daemon probes
# (`codex --version`, `codex debug models`); codex-shim runs tasks in the sandbox.
ARG CODEX_VERSION=0.179.0

# Telemetry / phone-home off at build time too (npm and Claude Code).
ENV DO_NOT_TRACK=1 \
    DISABLE_TELEMETRY=1 \
    DISABLE_ERROR_REPORTING=1 \
    DISABLE_AUTOUPDATER=1 \
    DISABLE_UPDATES=1 \
    DISABLE_FEEDBACK_COMMAND=1 \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 \
    CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY=1 \
    CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1 \
    GROK_TELEMETRY_ENABLED=0 \
    GROK_TELEMETRY_MIXPANEL_ENABLED=0 \
    GROK_TELEMETRY_TRACE_UPLOAD=0 \
    GROK_ERROR_REPORTING=0 \
    GROK_FEEDBACK_ENABLED=0 \
    GROK_DISABLE_AUTOUPDATER=1 \
    GROK_AUTO_UPDATE=0 \
    GROK_DISABLE_EXPERIMENTS=1 \
    AGY_CLI_DISABLE_AUTO_UPDATE=1 \
    GH_TELEMETRY=false \
    GH_NO_UPDATE_NOTIFIER=1 \
    GH_NO_EXTENSION_UPDATE_NOTIFIER=1 \
    NPM_CONFIG_UPDATE_NOTIFIER=false \
    NPM_CONFIG_FUND=false \
    NPM_CONFIG_AUDIT=false

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git openssh-client ripgrep procps jq less tini \
 && rm -rf /var/lib/apt/lists/*

RUN npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" "@openai/codex@${CODEX_VERSION}" \
 && npm cache clean --force

COPY --from=multica /usr/local/bin/multica /usr/local/bin/multica
COPY --from=gh /usr/local/bin/gh /usr/local/bin/gh
COPY --from=agy /usr/local/bin/agy /usr/local/bin/agy
COPY --from=grok /usr/local/bin/grok /usr/local/bin/grok
# The supervisor puts the current one in the home folder (MULTICA_CLAUDE_PATH in
# compose.yml); this one is for the time before that. The real claude
# stays installed for logins and for rollback (MULTICA_CLAUDE_PATH=/usr/local/bin/claude).
COPY --from=shim /out/claude-shim /usr/local/bin/claude-shim
# Started as codex-shim, the same program runs codex in the sandbox
# (MULTICA_CODEX_PATH in compose.yml).
RUN ln -s claude-shim /usr/local/bin/codex-shim \
 && ln -s claude-shim /usr/local/bin/agy-shim \
 && ln -s claude-shim /usr/local/bin/grok-shim

# Shared CODEX_HOME of the daemon (CODEX_HOME in compose.yml). The
# daemon copies config.toml into each task codex-home. No auth.json here: the
# Codex login stays in the secret store of the broker.
RUN mkdir -p /opt/multica-codex && chown 1000:1000 /opt/multica-codex
COPY adapters/multica/codex.toml /opt/multica-codex/config.toml

COPY --from=shim /out/multica-supervisor /usr/local/bin/multica-supervisor

# Non-root user `node` (uid 1000) from the base image.
USER node
WORKDIR /home/node
# tini is process 1: it takes the ended processes that the daemon leaves, and
# it gives SIGTERM to the supervisor.
CMD ["/usr/bin/tini", "--", "/usr/local/bin/multica-supervisor"]
