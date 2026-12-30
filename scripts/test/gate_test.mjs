// Automated BDD tests for the embedded change gate in .github/workflows/gate.yml.
// Extracts the exact script between // BEGIN GATE SCRIPT and // END GATE SCRIPT
// so the tests always verify the real workflow code.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { after, before, describe, test } from "node:test";
import { pathToFileURL } from "node:url";

const repoRoot = path.resolve(path.dirname(new URL(import.meta.url).pathname), "../..");
const gateWorkflowPath = path.join(repoRoot, ".github/workflows/gate.yml");

function extractGateScript(ymlPath) {
  const raw = fs.readFileSync(ymlPath, "utf8");
  const lines = raw.split(/\r?\n/);
  const start = lines.findIndex((l) => l.includes("// BEGIN GATE SCRIPT"));
  const end = lines.findIndex((l) => l.includes("// END GATE SCRIPT"));
  assert.ok(start !== -1 && end > start, "missing BEGIN/END GATE SCRIPT markers in gate.yml");
  const indent = lines[start].match(/^(\s*)/)[1].length;
  return lines
    .slice(start + 1, end)
    .map((l) => (l.length >= indent ? l.slice(indent) : l))
    .join("\n");
}

function runGit(cwd, args) {
  return execFileSync("git", args, { cwd, encoding: "utf8" }).trim();
}

const D1 = "sha256:" + "1".repeat(64);
const D2 = "sha256:" + "2".repeat(64);
const D3 = "sha256:" + "3".repeat(64);
const D4 = "sha256:" + "4".repeat(64);
const D5 = "sha256:" + "5".repeat(64);
const SHA_A = "a".repeat(64);
const SHA_B = "b".repeat(64);
const SHA_C = "c".repeat(64);
const SHA_D = "d".repeat(64);

const BASE_FILES = {
  "sandbox/go.mod": [
    "module github.com/can-can/groundcrew/sandbox",
    "",
    "go 1.26.0",
    "",
    "require (",
    "\tgithub.com/coder/websocket v1.8.16",
    "\tgithub.com/go-webauthn/webauthn v0.18.2",
    ")",
    "",
    "require (",
    "\tgolang.org/x/sys v0.48.0 // indirect",
    ")",
    "",
  ].join("\n"),
  "sandbox/go.sum": [
    "github.com/coder/websocket v1.8.16 h1:AAAA=",
    "github.com/coder/websocket v1.8.16/go.mod h1:BBBB=",
    "",
  ].join("\n"),
  "sandbox/meshhost/go.mod": [
    "module github.com/can-can/groundcrew/sandbox/meshhost",
    "",
    "go 1.27.5",
    "",
    "require (",
    "\tgithub.com/can-can/groundcrew/sandbox v0.0.0",
    "\ttailscale.com v1.106.4",
    ")",
    "",
    "require (",
    "\tgithub.com/tailscale/certstore v0.1.1-0.20260409135935-3638fb84b77d // indirect",
    ")",
    "",
    "replace github.com/can-can/groundcrew/sandbox => ../",
    "",
  ].join("\n"),
  "sandbox/meshhost/go.sum": "tailscale.com v1.106.4 h1:CCCC=\n",
  "portal/package.json": JSON.stringify(
    {
      name: "portal",
      version: "0.0.0",
      scripts: { build: "vite build" },
      dependencies: { react: "19.1.0" },
      devDependencies: { vite: "7.1.0" },
    },
    null,
    2,
  ) + "\n",
  "portal/package-lock.json": JSON.stringify(
    {
      name: "portal",
      version: "0.0.0",
      lockfileVersion: 3,
      requires: true,
      packages: {
        "": {
          name: "portal",
          version: "0.0.0",
          dependencies: { react: "19.1.0" },
          devDependencies: { vite: "7.1.0" },
        },
        "node_modules/react": {
          version: "19.1.0",
          resolved: "https://registry.npmjs.org/react/-/react-19.1.0.tgz",
          integrity: "sha512-AAAA==",
        },
        "node_modules/vite": {
          version: "7.1.0",
          resolved: "https://registry.npmjs.org/vite/-/vite-7.1.0.tgz",
          integrity: "sha512-BBBB==",
        },
        "node_modules/subdep": {
          version: "2.3.4",
          resolved: "https://registry.npmjs.org/subdep/-/subdep-2.3.4.tgz",
          integrity: "sha512-CCCC==",
        },
      },
    },
    null,
    2,
  ) + "\n",
  "sandbox.Dockerfile": [
    `FROM debian:bookworm-slim@${D1} AS gh`,
    "# renovate: datasource=github-releases depName=cli/cli",
    "ARG GH_VERSION=2.108.0",
    "ARG TARGETARCH",
    "RUN set -eu; \\",
    '    case "${TARGETARCH}" in \\',
    `      arm64) SHA=${SHA_A} ;; \\`,
    `      amd64) SHA=${SHA_B} ;; \\`,
    "    esac; \\",
    '    curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh.tar.gz"',
    `FROM debian:bookworm-slim@${D1} AS swiftlint`,
    "# renovate: datasource=github-releases depName=realm/SwiftLint",
    "ARG SWIFTLINT_VERSION=0.65.1",
    "ARG TARGETARCH",
    "RUN set -eu; \\",
    '    case "${TARGETARCH}" in \\',
    `      arm64) SHA=${SHA_A} ;; \\`,
    `      amd64) SHA=${SHA_B} ;; \\`,
    "    esac; \\",
    '    curl -fsSL "https://github.com/realm/SwiftLint/releases/download/${SWIFTLINT_VERSION}/sl.zip"',
    "# golang:1.26.12. TARGETARCH is the type of the computer for the image.",
    `FROM --platform=$BUILDPLATFORM golang:1.26.12@${D2} AS macosrun`,
    `FROM node:22-bookworm-slim@${D3} AS public`,
    "# renovate: datasource=npm depName=playwright-core",
    "ARG PLAYWRIGHT_VERSION=1.66.1",
    "",
  ].join("\n"),
  "broker.Dockerfile": [
    "# golang:1.26.12. TARGETARCH is the type of the computer.",
    `FROM --platform=$BUILDPLATFORM golang:1.26.12@${D2} AS build`,
    "# gcr.io/distroless/static-debian12:nonroot",
    `FROM gcr.io/distroless/static-debian12:nonroot@${D4}`,
    "",
  ].join("\n"),
  "artifacts.Dockerfile": [
    `FROM --platform=$BUILDPLATFORM golang:1.26.12@${D2} AS source`,
    "ARG OPEN_ARTIFACTS_COMMIT=5d41f248ac48bcb09a9d220c74a2f69afc22ca08",
    `FROM node:22.23.5-bookworm-slim@${D3}`,
    "",
  ].join("\n"),
  "adapters/multica/Dockerfile": [
    `FROM debian:bookworm-slim@${D1} AS multica`,
    "# renovate: datasource=github-releases depName=multica-ai/multica",
    "ARG MULTICA_CLI_VERSION=0.17.1",
    `      arm64) SHA=${SHA_A} ;; \\`,
    `FROM golang:1.26.12@${D2} AS build`,
    "",
  ].join("\n"),
  "compose.yml": [
    "services:",
    "  opensandbox-server:",
    "    # opensandbox/server:release-1.3.1",
    `    image: opensandbox/server@${D1}`,
    "  work-init:",
    "    # alpine:3.22",
    `    image: alpine@${D2}`,
    "  connector:",
    "    # ghcr.io/oomol-lab/open-connector:v1.12.1",
    `    image: ghcr.io/oomol-lab/open-connector@${D3}`,
    "",
  ].join("\n"),
  "opensandbox/sandbox.toml": `image = "opensandbox/egress@${D1}"\n`,
  "setup.Dockerfile": `FROM docker:29-dind@${D1}\n`,
  "scripts/lib.sh": `# alpine:3.22, for the small steps\nhelper_image=alpine@${D2}\n`,
  "scripts/build-execd.sh": `# alpine:3.22\ngit_image=alpine@${D2}\n`,
  "scripts/lib-update.sh": `docker_cli_image=docker@${D1}\n`,
  "macos/install-host-agent.sh": `# The Go image for the build; the same as in broker.Dockerfile (golang:1.26.12).\nGO_IMAGE=golang@${D2}\n`,
  "sandbox/Makefile": [
    "IMAGE := golang:1.26.12",
    "MESH_IMAGE := golang:1.27.5",
    "STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2",
    "GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.10.0",
    "NODE_IMAGE := node:22.23.5-bookworm-slim",
    "PLAYWRIGHT := 1.66.1",
    "",
  ].join("\n"),
  "docs/updates.md": "Updates doc\n",
  "scripts/test/onboard_test.sh": "#!/bin/sh\necho ok\n",
  "sandbox/internal/broker/server.go": "package broker\n",
  ".github/workflows/ci.yml": "name: CI\n",
};

function createTestRepo() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gc-gate-repo-"));
  runGit(dir, ["init", "-q", "-b", "main"]);
  runGit(dir, ["config", "user.name", "test"]);
  runGit(dir, ["config", "user.email", "test@example.com"]);
  for (const [rel, content] of Object.entries(BASE_FILES)) {
    const full = path.join(dir, rel);
    fs.mkdirSync(path.dirname(full), { recursive: true });
    fs.writeFileSync(full, content);
  }
  runGit(dir, ["add", "-A"]);
  runGit(dir, ["commit", "-q", "-m", "base"]);
  const baseSha = runGit(dir, ["rev-parse", "HEAD"]);
  return { dir, baseSha };
}

function commitChange(repo, fromSha, branch, mutateFn) {
  runGit(repo, ["checkout", "-q", "-B", branch, fromSha]);
  mutateFn(repo);
  runGit(repo, ["add", "-A"]);
  runGit(repo, ["commit", "-q", "--allow-empty", "-m", branch]);
  return runGit(repo, ["rev-parse", "HEAD"]);
}

function writeFile(repo, rel, content) {
  const full = path.join(repo, rel);
  fs.mkdirSync(path.dirname(full), { recursive: true });
  fs.writeFileSync(full, content);
}

function replaceIn(repo, rel, from, to) {
  const full = path.join(repo, rel);
  const cur = fs.readFileSync(full, "utf8");
  assert.ok(cur.includes(from), `expected ${JSON.stringify(from)} in ${rel}`);
  fs.writeFileSync(full, cur.replace(from, to));
}

if (!fs.existsSync(gateWorkflowPath)) {
  test("gate.yml is absent before owner pushes workflow bundle", (t) => {
    t.skip(".github/workflows/gate.yml not present in this checkout");
  });
} else {
  describe("GC-9 shared change gate (.github/workflows/gate.yml)", () => {
    let tmpDir;
    let gate;
    let repo;
    let baseSha;
    const noAdvisories = async () => [];

    before(async () => {
      tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "gc-gate-mod-"));
      const modPath = path.join(tmpDir, "gate_extracted.mjs");
      fs.writeFileSync(modPath, extractGateScript(gateWorkflowPath));
      gate = await import(pathToFileURL(modPath).href);
      const created = createTestRepo();
      repo = created.dir;
      baseSha = created.baseSha;
    });

    after(() => {
      if (repo) fs.rmSync(repo, { recursive: true, force: true });
      if (tmpDir) fs.rmSync(tmpDir, { recursive: true, force: true });
    });

    test("Scenario 1: Go minor/patch library update passes auto gate", async () => {
      const head = commitChange(repo, baseSha, "go-minor", (r) => {
        replaceIn(r, "sandbox/go.mod", "v1.8.16", "v1.9.0");
        replaceIn(r, "sandbox/go.sum", "v1.8.16", "v1.9.0");
        replaceIn(r, "sandbox/go.sum", "v1.8.16/go.mod", "v1.9.0/go.mod");
      });
      const res = await gate.evaluateDiff(repo, baseSha, head, { mode: "merge", advisoryLookup: noAdvisories });
      assert.equal(res.allow_auto, true);
      assert.equal(res.shippable, true);
      assert.equal(res.category, "OK");
    });

    test("Scenario 1: meshhost update keeps existing replace and allows pseudo-version bump", async () => {
      const head = commitChange(repo, baseSha, "mesh-minor", (r) => {
        replaceIn(r, "sandbox/meshhost/go.mod", "v1.106.4", "v1.107.0");
        replaceIn(
          r,
          "sandbox/meshhost/go.mod",
          "v0.1.1-0.20260409135935-3638fb84b77d",
          "v0.1.1-0.20260501000000-abcdef123456",
        );
        replaceIn(r, "sandbox/meshhost/go.sum", "v1.106.4", "v1.107.0");
      });
      const res = await gate.evaluateDiff(repo, baseSha, head, { mode: "merge", advisoryLookup: noAdvisories });
      assert.equal(res.allow_auto, true);
    });

    test("Scenario 1: npm minor/patch update with new official transitive dependency passes", async () => {
      const head = commitChange(repo, baseSha, "npm-minor", (r) => {
        const pkg = JSON.parse(fs.readFileSync(path.join(r, "portal/package.json"), "utf8"));
        pkg.devDependencies.vite = "7.2.0";
        writeFile(r, "portal/package.json", JSON.stringify(pkg, null, 2) + "\n");
        const lock = JSON.parse(fs.readFileSync(path.join(r, "portal/package-lock.json"), "utf8"));
        lock.packages[""].devDependencies.vite = "7.2.0";
        lock.packages["node_modules/vite"] = {
          version: "7.2.0",
          resolved: "https://registry.npmjs.org/vite/-/vite-7.2.0.tgz",
          integrity: "sha512-DDDD==",
        };
        lock.packages["node_modules/new-transitive"] = {
          version: "1.0.0",
          resolved: "https://registry.npmjs.org/new-transitive/-/new-transitive-1.0.0.tgz",
          integrity: "sha512-EEEE==",
        };
        writeFile(r, "portal/package-lock.json", JSON.stringify(lock, null, 2) + "\n");
      });
      const res = await gate.evaluateDiff(repo, baseSha, head, { mode: "merge", advisoryLookup: noAdvisories });
      assert.equal(res.allow_auto, true);
      assert.equal(res.shippable, true);
    });

    test("Scenario 1: base image patch (with trailing-dot comment) and digest rebuild pass", async () => {
      const headPatch = commitChange(repo, baseSha, "img-patch", (r) => {
        replaceIn(r, "sandbox.Dockerfile", "# golang:1.26.12.", "# golang:1.26.13.");
        replaceIn(r, "sandbox.Dockerfile", `golang:1.26.12@${D2}`, `golang:1.26.13@${D5}`);
        replaceIn(r, "broker.Dockerfile", "# golang:1.26.12.", "# golang:1.26.13.");
        replaceIn(r, "broker.Dockerfile", `golang:1.26.12@${D2}`, `golang:1.26.13@${D5}`);
        replaceIn(r, "macos/install-host-agent.sh", "(golang:1.26.12)", "(golang:1.26.13)");
        replaceIn(r, "macos/install-host-agent.sh", `golang@${D2}`, `golang@${D5}`);
      });
      const rPatch = await gate.evaluateDiff(repo, baseSha, headPatch, { mode: "merge", advisoryLookup: noAdvisories });
      assert.equal(rPatch.allow_auto, true);
      assert.equal(rPatch.dockerDigestOnly, false);

      const headDigest = commitChange(repo, baseSha, "img-digest", (r) => {
        replaceIn(r, "compose.yml", `alpine@${D2}`, `alpine@${D5}`);
        replaceIn(r, "scripts/lib.sh", `alpine@${D2}`, `alpine@${D5}`);
      });
      const rDig = await gate.evaluateDiff(repo, baseSha, headDigest, { mode: "merge", advisoryLookup: noAdvisories });
      assert.equal(rDig.allow_auto, true);
      assert.equal(rDig.dockerDigestOnly, true);
    });

    test("Scenario 1: sandbox tools (gh, SwiftLint patch, grouped Playwright) and lint tools pass", async () => {
      const headTools = commitChange(repo, baseSha, "tools-ok", (r) => {
        replaceIn(r, "sandbox.Dockerfile", "ARG GH_VERSION=2.108.0", "ARG GH_VERSION=2.109.0");
        replaceIn(r, "sandbox.Dockerfile", `arm64) SHA=${SHA_A}`, `arm64) SHA=${SHA_C}`);
        replaceIn(r, "sandbox.Dockerfile", `amd64) SHA=${SHA_B}`, `amd64) SHA=${SHA_D}`);
        replaceIn(r, "sandbox.Dockerfile", "ARG SWIFTLINT_VERSION=0.65.1", "ARG SWIFTLINT_VERSION=0.65.2");
        replaceIn(r, "sandbox.Dockerfile", "ARG PLAYWRIGHT_VERSION=1.66.1", "ARG PLAYWRIGHT_VERSION=1.67.0");
        replaceIn(r, "sandbox/Makefile", "PLAYWRIGHT := 1.66.1", "PLAYWRIGHT := 1.67.0");
      });
      const rTools = await gate.evaluateDiff(repo, baseSha, headTools, { mode: "merge", advisoryLookup: noAdvisories });
      assert.equal(rTools.allow_auto, true);
      assert.equal(rTools.shippable, true);

      const headLint = commitChange(repo, baseSha, "lint-only", (r) => {
        replaceIn(r, "sandbox/Makefile", "staticcheck@v0.8.2", "staticcheck@v0.8.3");
        replaceIn(r, "sandbox/Makefile", "govulncheck@v1.10.0", "govulncheck@v1.11.0");
      });
      const rMerge = await gate.evaluateDiff(repo, baseSha, headLint, { mode: "merge", advisoryLookup: noAdvisories });
      assert.equal(rMerge.allow_auto, true);
      const rRel = await gate.evaluateDiff(repo, baseSha, headLint, { mode: "release", advisoryLookup: noAdvisories });
      assert.equal(rRel.shippable, false);
      assert.equal(rRel.allow_auto, false);
    });

    test("Scenario 3, 4 & 9: 3-day wait enforced, real reviewed advisory skips wait, fake title/label does not", async () => {
      const headSec = commitChange(repo, baseSha, "sec-fix", (r) => {
        replaceIn(r, "sandbox/go.mod", "v1.8.16", "v1.8.17");
        replaceIn(r, "sandbox/go.sum", "v1.8.16", "v1.8.17");
        replaceIn(r, "sandbox/go.sum", "v1.8.16/go.mod", "v1.8.17/go.mod");
      });
      const headDig = commitChange(repo, baseSha, "dig-wait", (r) => {
        replaceIn(r, "compose.yml", `alpine@${D2}`, `alpine@${D5}`);
      });
      const nowMs = Date.parse("2026-12-30T12:00:00Z");

      // Fake security title with no reviewed advisory still waits 3 days.
      const fakeRes = await gate.evaluateCandidates(
        repo,
        [
          {
            number: 10,
            title: "fix(deps): [SECURITY] critical CVE in websocket",
            base_sha: baseSha,
            head_sha: headSec,
            created_at: "2026-12-30T10:00:00Z",
            stability_pending: true,
          },
          {
            number: 11,
            title: "chore(deps): update alpine digest",
            base_sha: baseSha,
            head_sha: headDig,
            created_at: "2026-12-30T00:00:00Z",
            stability_pending: false,
          },
        ],
        { nowMs, advisoryLookup: noAdvisories },
      );
      assert.equal(fakeRes.selected, null);
      assert.equal(fakeRes.waiting.length, 0);

      // Digest PR older than 72h becomes eligible, and real reviewed advisory skips wait and takes priority.
      const realAdv = async (eco, name, ver) =>
        eco === "go" && name === "github.com/coder/websocket" && ver === "1.8.16" ? ["GHSA-test-1234-5678"] : [];
      const realRes = await gate.evaluateCandidates(
        repo,
        [
          {
            number: 11,
            title: "chore(deps): update alpine digest",
            base_sha: baseSha,
            head_sha: headDig,
            created_at: "2026-12-26T00:00:00Z",
            stability_pending: false,
          },
          {
            number: 10,
            title: "chore(deps): update websocket to 1.8.17",
            base_sha: baseSha,
            head_sha: headSec,
            created_at: "2026-12-30T11:00:00Z",
            stability_pending: true,
          },
        ],
        { nowMs, advisoryLookup: realAdv },
      );
      assert.equal(realRes.selected.number, 10);
      assert.equal(realRes.selected.security, true);
      assert.equal(realRes.eligible.length, 2);
    });

    test("Scenario 5: major versions, 0.x minor versions, and downgrades wait for a person", async () => {
      const cases = [
        ["major-go", (r) => replaceIn(r, "sandbox/go.mod", "v1.8.16", "v2.0.0"), "Major version"],
        ["zero-minor-go", (r) => replaceIn(r, "sandbox/go.mod", "v0.18.2", "v0.19.0"), "Major version"],
        ["zero-minor-sl", (r) => replaceIn(r, "sandbox.Dockerfile", "0.65.1", "0.66.0"), "Major version"],
        ["major-img", (r) => replaceIn(r, "broker.Dockerfile", `golang:1.26.12@${D2}`, `golang:1.27.0@${D5}`), "Major version"],
        ["downgrade-go", (r) => replaceIn(r, "sandbox/go.mod", "v1.8.16", "v1.8.15"), "Disallowed change"],
      ];
      for (const [name, fn, wantCat] of cases) {
        const head = commitChange(repo, baseSha, name, fn);
        const res = await gate.evaluateDiff(repo, baseSha, head, { mode: "merge", advisoryLookup: noAdvisories });
        assert.equal(res.allow_auto, false, name);
        assert.equal(res.category, wantCat, name);
      }
    });

    test("Scenario 6: services, Docker engine, and workflows wait for a person", async () => {
      const cases = [
        ["svc-os", (r) => replaceIn(r, "compose.yml", `opensandbox/server@${D1}`, `opensandbox/server@${D5}`), "Service"],
        ["svc-oc", (r) => replaceIn(r, "compose.yml", `open-connector@${D3}`, `open-connector@${D5}`), "Service"],
        ["svc-egress", (r) => replaceIn(r, "opensandbox/sandbox.toml", D1, D5), "Service"],
        ["svc-oa", (r) => replaceIn(r, "artifacts.Dockerfile", "5d41f248ac48bcb09a9d220c74a2f69afc22ca08", "1".repeat(40)), "Service"],
        ["svc-mul", (r) => replaceIn(r, "adapters/multica/Dockerfile", "0.17.1", "0.17.2"), "Service"],
        ["docker-setup", (r) => replaceIn(r, "setup.Dockerfile", D1, D5), "Docker engine"],
        ["docker-cli", (r) => replaceIn(r, "scripts/lib-update.sh", D1, D5), "Docker engine"],
        ["wf-edit", (r) => writeFile(r, ".github/workflows/ci.yml", "name: CI2\n"), "Workflow"],
      ];
      for (const [name, fn, wantCat] of cases) {
        const head = commitChange(repo, baseSha, name, fn);
        const res = await gate.evaluateDiff(repo, baseSha, head, { mode: "merge", advisoryLookup: noAdvisories });
        assert.equal(res.allow_auto, false, name);
        assert.equal(res.category, wantCat, name);
      }
    });

    test("Scenario 7 & 8: tampered files, replace, npm scripts/overrides, bad registry, missing integrity, or SHA-only edits fail", async () => {
      const cases = [
        [
          "extra-prod",
          (r) => {
            replaceIn(r, "sandbox/go.mod", "v1.8.16", "v1.8.17");
            writeFile(r, "sandbox/internal/broker/server.go", "package broker\n// changed\n");
          },
        ],
        [
          "go-replace",
          (r) => {
            replaceIn(r, "sandbox/go.mod", "v1.8.16", "v1.8.17");
            fs.appendFileSync(path.join(r, "sandbox/go.mod"), "\nreplace github.com/coder/websocket => evil.example/ws v1.8.17\n");
          },
        ],
        ["gosum-only", (r) => replaceIn(r, "sandbox/go.sum", "AAAA=", "ZZZZ=")],
        [
          "npm-scripts",
          (r) => {
            const pkg = JSON.parse(fs.readFileSync(path.join(r, "portal/package.json"), "utf8"));
            pkg.dependencies.react = "19.1.1";
            pkg.scripts.postinstall = "evil";
            writeFile(r, "portal/package.json", JSON.stringify(pkg, null, 2) + "\n");
          },
        ],
        ["npmrc-added", (r) => writeFile(r, "portal/.npmrc", "registry=https://evil.example/\n")],
        [
          "npm-bad-registry",
          (r) => {
            const lock = JSON.parse(fs.readFileSync(path.join(r, "portal/package-lock.json"), "utf8"));
            lock.packages["node_modules/subdep"].version = "2.3.5";
            lock.packages["node_modules/subdep"].resolved = "https://evil.example/subdep-2.3.5.tgz";
            writeFile(r, "portal/package-lock.json", JSON.stringify(lock, null, 2) + "\n");
          },
        ],
        [
          "npm-no-integrity",
          (r) => {
            const lock = JSON.parse(fs.readFileSync(path.join(r, "portal/package-lock.json"), "utf8"));
            lock.packages["node_modules/subdep"].version = "2.3.5";
            delete lock.packages["node_modules/subdep"].integrity;
            writeFile(r, "portal/package-lock.json", JSON.stringify(lock, null, 2) + "\n");
          },
        ],
        [
          "lock-no-bump",
          (r) => {
            const lock = JSON.parse(fs.readFileSync(path.join(r, "portal/package-lock.json"), "utf8"));
            lock.packages["node_modules/subdep"].integrity = "sha512-ZZZZ==";
            writeFile(r, "portal/package-lock.json", JSON.stringify(lock, null, 2) + "\n");
          },
        ],
        ["dockerfile-url", (r) => replaceIn(r, "sandbox.Dockerfile", "https://github.com/cli/cli", "https://evil.example/cli")],
        ["sha-without-ver", (r) => replaceIn(r, "sandbox.Dockerfile", `arm64) SHA=${SHA_A}`, `arm64) SHA=${SHA_C}`)],
        ["docs-in-dep-pr", (r) => writeFile(r, "docs/updates.md", "Tampered in PR\n")],
      ];
      for (const [name, fn] of cases) {
        const head = commitChange(repo, baseSha, name, fn);
        const res = await gate.evaluateDiff(repo, baseSha, head, { mode: "merge", advisoryLookup: noAdvisories });
        assert.equal(res.allow_auto, false, `expected rejection for ${name}`);
      }
    });

    test("Scenario 12, 15, 16 & 18: release mode handles docs/tests-only, test+dep, product+dep, and bad baseline", async () => {
      const headDocs = commitChange(repo, baseSha, "rel-docs", (r) => writeFile(r, "docs/updates.md", "Updated doc\n"));
      const rDocs = await gate.evaluateDiff(repo, baseSha, headDocs, { mode: "release", advisoryLookup: noAdvisories });
      assert.equal(rDocs.shippable, false);
      assert.equal(rDocs.allow_auto, false);

      const headTestOnly = commitChange(repo, baseSha, "rel-test", (r) =>
        writeFile(r, "scripts/test/onboard_test.sh", "#!/bin/sh\necho ok2\n"),
      );
      const rTestOnly = await gate.evaluateDiff(repo, baseSha, headTestOnly, { mode: "release", advisoryLookup: noAdvisories });
      assert.equal(rTestOnly.shippable, false);
      assert.equal(rTestOnly.allow_auto, false);

      const headDocsAndDep = commitChange(repo, baseSha, "rel-docs-dep", (r) => {
        writeFile(r, "docs/updates.md", "Updated doc\n");
        replaceIn(r, "sandbox/go.mod", "v1.8.16", "v1.8.17");
      });
      const rDocsDep = await gate.evaluateDiff(repo, baseSha, headDocsAndDep, { mode: "release", advisoryLookup: noAdvisories });
      assert.equal(rDocsDep.shippable, true);
      assert.equal(rDocsDep.allow_auto, true);

      const headTestAndDep = commitChange(repo, baseSha, "rel-test-dep", (r) => {
        writeFile(r, "scripts/test/onboard_test.sh", "#!/bin/sh\necho weakened\n");
        replaceIn(r, "sandbox/go.mod", "v1.8.16", "v1.8.17");
      });
      const rTestDep = await gate.evaluateDiff(repo, baseSha, headTestAndDep, { mode: "release", advisoryLookup: noAdvisories });
      assert.equal(rTestDep.shippable, true);
      assert.equal(rTestDep.allow_auto, false);
      assert.equal(rTestDep.category, "Test script");

      const rNoBase = await gate.evaluateDiff(repo, "", headDocsAndDep, { mode: "release", advisoryLookup: noAdvisories });
      assert.equal(rNoBase.allow_auto, false);
      assert.equal(rNoBase.category, "No baseline");

      const rNotAnc = await gate.evaluateDiff(repo, headDocsAndDep, baseSha, { mode: "release", advisoryLookup: noAdvisories });
      assert.equal(rNotAnc.allow_auto, false);
      assert.equal(rNotAnc.category, "Not descendant");
    });
  });
}
