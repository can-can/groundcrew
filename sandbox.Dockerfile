# Sandbox image for OpenSandbox task sandboxes: Claude Code + Codex + Antigravity (agy) + Grok + gh + SwiftLint.
# The stage "public" has all that we can give to others. The last stage adds the
# programs of other companies: scripts/programs.sh gets them from their official
# addresses. scripts/release.sh publishes only the stage "public", and an
# installation from it adds the programs on the computer of the person.
# No daemon. OpenSandbox injects execd and starts it as init. The image user is
# non-root (uid 1000), so execd and every pipe-session process run as `sandbox`
# and Claude Code accepts bypassPermissions without IS_SANDBOX.

# ---- Stage 1b: fetch the pinned GitHub CLI and verify its SHA-256 ----
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS gh
# renovate: datasource=github-releases depName=cli/cli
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
    install -m 0755 "/tmp/gh_${GH_VERSION}_linux_${TARGETARCH}/bin/gh" /usr/local/bin/gh; \
    install -D -m 0644 "/tmp/gh_${GH_VERSION}_linux_${TARGETARCH}/LICENSE" /licenses/gh/LICENSE

# ---- Stage 1c: Claude Code, Codex, Antigravity (agy) and Grok ----
# Versions, addresses and checksums: scripts/programs.txt.
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS programs
ARG TARGETARCH
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*
COPY scripts/programs.sh scripts/programs.txt /
RUN sh /programs.sh /out "${TARGETARCH}"

# ---- Stage 1d: fetch the pinned SwiftLint and verify its SHA-256 ----
# An agent checks Swift code here, before it asks for a Mac. Use the version
# that the build VMs have (Homebrew, the VM image of macos/vm-image). This is the
# static binary: the other one needs a newer glibc and SourceKit. It skips the
# rules that need SourceKit and names them; the build on the Mac checks them.
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS swiftlint
# renovate: datasource=github-releases depName=realm/SwiftLint
ARG SWIFTLINT_VERSION=0.65.1
ARG TARGETARCH
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl unzip \
 && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "${TARGETARCH}" in \
      arm64) SHA=9ffa52f478e6d8eb485d37d14715ffac90abc81c58f3370d598bf75be05605f8 ;; \
      amd64) SHA=caeed6f4a679c35539ffaf124f6c4ab4a8416917f7d8796279dc52b74026059d ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    F="swiftlint_linux_${TARGETARCH}.zip"; \
    curl -fsSL -o "/tmp/${F}" "https://github.com/realm/SwiftLint/releases/download/${SWIFTLINT_VERSION}/${F}"; \
    echo "${SHA}  /tmp/${F}" | sha256sum -c -; \
    unzip -q "/tmp/${F}" swiftlint-static -d /tmp; \
    mkdir /licenses; \
    unzip -q "/tmp/${F}" LICENSE LICENSE.mimalloc -d /licenses/swiftlint; \
    install -m 0755 /tmp/swiftlint-static /usr/local/bin/swiftlint; \
    swiftlint version

# ---- Stage 2: runtime ----
# node:22-bookworm-slim
# ---- macos-run (CLI for macOS jobs and, as linux-run, for Linux jobs), web-fetch (CLI for public web pages), usage (CLI for the usage limits), gc-task (CLI for the task platform), gh-checks (for the wrapper of gh), audio-mcp and mobbin-mcp (MCP servers), static Go binaries ----
# golang:1.26.12. TARGETARCH is the type of the computer for the image.
FROM --platform=$BUILDPLATFORM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS macosrun
ARG TARGETARCH
WORKDIR /src
COPY sandbox/go.mod sandbox/go.sum ./
RUN go mod download
COPY sandbox/ ./
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o /out/ ./cmd/macos-run ./cmd/web-fetch ./cmd/usage ./cmd/gc-task ./cmd/gh-checks ./cmd/audio-mcp ./cmd/mobbin-mcp
COPY scripts/licenses.sh /
RUN sh /licenses.sh go /licenses/groundcrew/go.txt ./cmd/macos-run ./cmd/web-fetch ./cmd/usage ./cmd/gc-task ./cmd/gh-checks ./cmd/audio-mcp ./cmd/mobbin-mcp

FROM node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e AS public
# renovate: datasource=npm depName=playwright-core
ARG PLAYWRIGHT_VERSION=1.66.1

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
    AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1 \
    GH_TELEMETRY=false \
    GH_NO_UPDATE_NOTIFIER=1 \
    GH_NO_EXTENSION_UPDATE_NOTIFIER=1 \
    NPM_CONFIG_UPDATE_NOTIFIER=false \
    NPM_CONFIG_FUND=false \
    NPM_CONFIG_AUDIT=false

# Agents use python3, Pillow (python3-pil), file, zip, unzip, xxd and ss (iproute2) with no look if they
# are there. A missing one costs more than a second try: the next commands of the same line run with
# the old file, or with none.
# No pip: the network rules of a sandbox do not permit PyPI by default.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git openssh-client ripgrep procps jq less bash \
    ffmpeg webp bc python3 python3-pil file zip unzip xxd iproute2 \
    chromium fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji \
 && rm -rf /var/lib/apt/lists/*

# Browser for web pages and web projects: Debian Chromium, driven by
# playwright-core (require() finds it through NODE_PATH). The link makes
# `channel: "chrome"` work, also for the Playwright of a project. Playwright
# needs its own ffmpeg for recordVideo. pnpm comes from corepack, in the
# version that the project asks for.
ENV NODE_PATH=/usr/local/lib/node_modules \
    PLAYWRIGHT_BROWSERS_PATH=/opt/playwright \
    PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 \
    COREPACK_ENABLE_DOWNLOAD_PROMPT=0 \
    TURBO_TELEMETRY_DISABLED=1
RUN npm install -g "playwright-core@${PLAYWRIGHT_VERSION}" \
 && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD= playwright-core install ffmpeg \
 && npm cache clean --force \
 && corepack enable pnpm \
 && mkdir -p /opt/google/chrome && ln -s /usr/bin/chromium /opt/google/chrome/chrome

# gh is behind a small wrapper. When the broker keeps the GitHub token (the
# run env has GC_GH_PROXY and GC_GH_CA), the wrapper sends gh through the
# GitHub proxy of the broker and makes it trust the CA of that proxy. Only gh
# gets these settings, no other program in the sandbox. It also tells the proxy
# the repository, because some requests of gh have no name of it. gh-checks
# answers "gh pr checks" when GitHub refuses it to a token.
COPY --from=gh /usr/local/bin/gh /usr/local/libexec/gh
COPY sandbox/gh-wrapper.sh /usr/local/bin/gh
RUN chmod 0755 /usr/local/bin/gh
COPY --from=swiftlint /usr/local/bin/swiftlint /usr/local/bin/swiftlint
COPY --from=macosrun /out/macos-run /out/web-fetch /out/usage /out/gc-task /out/audio-mcp /out/mobbin-mcp /usr/local/bin/
COPY --from=macosrun /out/gh-checks /usr/local/libexec/gh-checks
COPY LICENSE NOTICE /usr/share/licenses/groundcrew/
COPY --from=macosrun /licenses/ /usr/share/licenses/
COPY --from=gh /licenses/ /usr/share/licenses/
COPY --from=swiftlint /licenses/ /usr/share/licenses/
# With this name, the program sends Linux jobs.
RUN ln -s macos-run /usr/local/bin/linux-run

# Rename the base user `node` (uid/gid 1000) to `sandbox`, HOME /home/sandbox.
RUN groupmod -n sandbox node \
 && usermod -l sandbox -d /home/sandbox -m node \
 && id sandbox | grep -q 'uid=1000(sandbox) gid=1000(sandbox)'

# agy settings: telemetry off.
RUN install -d -m 700 -o sandbox -g sandbox /home/sandbox/.gemini /home/sandbox/.gemini/antigravity-cli \
 && printf '%s\n' '{"telemetryEnabled": false}' > /home/sandbox/.gemini/antigravity-cli/settings.json \
 && chown sandbox:sandbox /home/sandbox/.gemini/antigravity-cli/settings.json \
 && chmod 600 /home/sandbox/.gemini/antigravity-cli/settings.json

# Tools of a task platform are mounted read-only at /opt/gc-tools. Put their bin
# folder last in PATH so a platform tool cannot take the place of git, gh or claude.
# A login shell (bash -lc, which Codex uses) sets PATH again from /etc/profile.
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/gc-tools/bin
RUN printf '%s\n' 'PATH="$PATH:/opt/gc-tools/bin"' > /etc/profile.d/gc-tools.sh \
 && chmod 0644 /etc/profile.d/gc-tools.sh

ENV HOME=/home/sandbox
USER sandbox
WORKDIR /home/sandbox

# No image comes out without one of the small programs, for each type of computer.
RUN --mount=type=bind,source=scripts/test/sandbox_test.sh,target=/tmp/sandbox_test.sh sh /tmp/sandbox_test.sh

# ---- Stage 3: the programs of other companies ----
FROM public
COPY --from=programs /out/ /
