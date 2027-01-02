IMAGE := golang:1.26.12
RUN := docker run --init --rm -v "$(CURDIR)":/src -v "$(CURDIR)/../macos":/macos:ro -v "$(CURDIR)/../linux":/linux:ro -v "$(CURDIR)/../adapters":/adapters:ro -v "$(CURDIR)/../.github/workflows":/.github/workflows:ro -w /src -v gc-gomod:/go/pkg/mod -v gc-gocache:/root/.cache/go-build $(IMAGE)

.PHONY: test build check portal portal-check page-check host-agent mesh-check

test:
	$(RUN) go test ./...

build:
	$(RUN) go build ./...

# The host agent of a Mac with Tart (macos/install-host-agent.sh copies it).
# It is the build with the mesh node (the module meshhost, which needs a newer
# Go than the other programs). Go signs a darwin/arm64 program ad hoc, so
# macOS runs it.
MESH_IMAGE := golang:1.27.5
MESH_RUN := docker run --init --rm -v "$(CURDIR)":/src -w /src/meshhost -v gc-gomod:/go/pkg/mod -v gc-gocache127:/root/.cache/go-build $(MESH_IMAGE)
host-agent:
	mkdir -p bin
	$(MESH_RUN) sh -c 'CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -buildvcs=false -trimpath -ldflags "-s -w -X main.version=$(shell git rev-parse --short HEAD 2>/dev/null || echo dev)" -o ../bin/gc-host .'

# The quality gate before a commit: format, vet, static analysis, known
# vulnerabilities, and all tests with the race detector. The tool versions
# are pinned, so the result does not change by itself.
# renovate: datasource=go depName=honnef.co/go/tools
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
# renovate: datasource=go depName=golang.org/x/vuln
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.10.0
# ShellCheck is for scripts/test/suites.sh and scripts/check.sh.
# renovate: datasource=github-releases depName=koalaman/shellcheck
SHELLCHECK := 0.12.0
check:
	$(RUN) sh -c 'test -z "$$(gofmt -l .)" || { echo "gofmt: these files need a format:"; gofmt -l .; exit 1; }; \
		go vet ./... && go run ./cmd/workflow-lint ../.github/workflows && go run $(STATICCHECK) ./... && go run $(GOVULNCHECK) ./... && go test -race ./...'

# The portal (the folder portal/ of the repository). Its build result goes to
# internal/broker/page/dist (not in git), and "go build" puts it into the broker.
NODE_IMAGE := node:22.23.5-bookworm-slim
NODE := docker run --init --rm -v "$(CURDIR)/..":/r -v gc-npm:/root/.npm -w /r/portal $(NODE_IMAGE)
portal:
	$(NODE) sh -c 'npm ci --ignore-scripts --no-audit --no-fund --silent && npm run build'

# Types, format, rules and unit tests of the portal.
portal-check:
	$(NODE) sh -c 'npm ci --ignore-scripts --no-audit --no-fund --silent && npm run check'

# Browser check of the portal with a sample state, at computer and phone width,
# light and dark. The screenshots go to pagecheck/shots (not in git).
# renovate: datasource=npm depName=playwright
PLAYWRIGHT := 1.57.0
page-check: portal
	mkdir -p pagecheck/shots
	docker run --rm -v "$(CURDIR)/internal/broker/page/dist":/page:ro -v "$(CURDIR)/pagecheck":/check:ro -v "$(CURDIR)/pagecheck/shots":/out \
		-w /tmp mcr.microsoft.com/playwright:v$(PLAYWRIGHT)-noble \
		sh -c 'npm i -s playwright@$(PLAYWRIGHT) >/dev/null 2>&1 && cp /check/run.js . && node run.js'

# The quality gate of the module meshhost (the host agent with the mesh node).
mesh-check:
	$(MESH_RUN) sh -c 'test -z "$$(gofmt -l .)" || { echo "gofmt: these files need a format:"; gofmt -l .; exit 1; }; \
		go vet ./... && go run $(GOVULNCHECK) ./... && go test -race ./...'
