# Groundcrew

Everything your coding agents need, connected on your own computer.

Groundcrew is a self-hosted gateway and broker that connects official coding
agent programs (Claude Code, Codex, Grok, Antigravity) to isolated sandboxes,
connected tools, skills, artifacts, and optional macOS/Linux build machines,
using the subscriptions you already have.

![Groundcrew portal — Now page](docs/portal/01-now.png)

See [`docs/portal/README.md`](docs/portal/README.md) for a walkthrough of all
portal screens.

**Status: an early version.** It is in daily use on one installation. No
person outside the project did a security review of it. It was tested on OrbStack
(macOS) and on Docker Engine (Ubuntu), and not on Docker Desktop. Where a document says
"not verified", nobody tested that part.

## What Groundcrew connects

Good products exist for each need. Groundcrew wires them together behind one
broker and one web portal, with minimal configuration:

- **Sandboxes** ([OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) + Docker):
  each task gets its own Linux container, away from the files on your computer. It
  reaches only the hosts on a list. It pauses when idle and resumes for the
  next run of the same task.
- **Sign-ins and usage limits**: connect Claude Code, Codex, Grok, and
  Antigravity from the portal using their official sign-in commands. Only the
  unmodified official programs talk to model providers; the broker never sends
  requests to a model provider directly.
- **GitHub accounts**: connect your own account and your organizations in the
  portal, with a GitHub App or with a token, and select who can use each one.
  Sandboxes do not get a token — `gh` and `git` talk through the broker proxy,
  which selects the account that can push to the repository.
- **Tools** ([OpenConnector](https://github.com/oomol-lab/open-connector), MCP
  servers, GitHub, Mobbin, ElevenLabs): connect a service once, choose which
  agents can use it and at what level (`read`, `write`, `all`), and review
  every call in the portal.
- **Artifacts** ([Open Artifacts](https://github.com/openartifactsai/open-artifacts)):
  agents create pages, documents, and slides. Write a comment on an artifact,
  and the same task continues in its sandbox to update it.
- **Optional build machines**: connect an Apple silicon Mac for iOS/Xcode/Maestro
  test plans (`docs/macos.md`) or a Linux machine for Docker jobs (`docs/linux.md`).
- **Optional task platforms**: start tasks directly from the portal, from the
  `groundcrew` CLI, from your own coding agent, or connect GitHub Issues
  (`docs/github-issues.md`) or Multica (`docs/multica.md`) via adapters
  (`docs/adapters.md`).

## Quick start

Groundcrew needs Docker and a subscription for at least one supported agent
program (Claude Code, Codex, Grok, or Antigravity). See
[`scripts/tested-engines.txt`](scripts/tested-engines.txt) for tested Docker
engines.

```sh
curl -fsSL https://ez2.dev/groundcrew/install.sh | sh
```

This gets the images, starts the services, and prints a one-time link to the portal
at `http://localhost:3200` (valid for 30 minutes, one use). It writes the folder
`~/.groundcrew` and the command `groundcrew`:

- `groundcrew open` gives a new link.
- `groundcrew update` gets the newest version without stopping active runs.
- `groundcrew uninstall` removes the services and the images.

Your coding agent can do it too: "Read https://ez2.dev/groundcrew/agent.md and
install Groundcrew for me." [`docs/install.md`](docs/install.md) has all the steps,
and a way with [one container](docs/install.md#one-container).

### Install from this repository

This way builds the images. It is for a person who changes the code, and it needs
Docker Compose.

```sh
git clone https://github.com/can-can/groundcrew.git
cd groundcrew
sh scripts/onboard.sh install
```

This generates local settings and random keys, builds the images, starts the
services, and prints a one-time link to the portal at `http://localhost:3200`
(valid for 30 minutes, one use).

- Re-running `sh scripts/onboard.sh install` on an existing installation makes
  no changes.
- `sh scripts/onboard.sh status` prints installation status as JSON.
- `sh scripts/onboard.sh portal-link` generates a fresh one-time sign-in link.
- `sh scripts/onboard.sh update` updates to a new commit without stopping
  active runs.

You can also hand installation to your own coding agent:

> "Install Groundcrew from this repository. Follow `ONBOARD.md`."

On first open, the portal walks you through onboarding one step per screen:
sign in to an agent program, connect GitHub, and run a first task.

See [`docs/install.md`](docs/install.md) for full details, manual step-by-step
commands, and standalone container options.

## Use Groundcrew

One task runs in one sandbox. You can start a task in three ways:

1. **From the portal:** open **New task**, describe what the agent should do,
   and select **Run**.
2. **From a terminal on the Docker host:** install the CLI once, then run it
   inside a GitHub repository:

   ```sh
   sh scripts/onboard.sh cli
   groundcrew run "Fix the failing test and open a pull request"
   ```

3. **From your own coding agent:** install the skill once with
   `groundcrew skill install`. Then ask your agent to use the services, Macs and
   artifacts of Groundcrew directly, or to delegate a task to
   Groundcrew.

**Pushed code only:** sandboxes clone from GitHub rather than mounting files
from your computer. Commit and push first; results return as a branch, pull
request, or artifact.

See [`docs/cli.md`](docs/cli.md), [`docs/artifacts.md`](docs/artifacts.md), and
[`docs/api.md`](docs/api.md) for details.

## Security

Coding agents run without interactive permission prompts inside their sandbox,
so the sandbox and broker proxies are the security boundary.

- Sandboxes are Docker containers, not virtual machines.
- Connected service credentials, the local admin socket, and the Docker socket
  never enter task sandboxes.
- GitHub tokens and the keys of GitHub Apps stay in the broker. An agent can use
  its accounts through a proxy during its run, with all their rights, but cannot copy a token. Two
  exceptions: a macOS or Linux job gets the token itself, and so does a sandbox
  when you turn the proxy off. Use a fine-grained token with few repositories.
- Refresh tokens for Codex and Grok stay in the broker's encrypted secret store
  and are only given to short-lived, isolated renewal sandboxes running the
  official program.
- An agent in a task sandbox can read its own active model sign-in for that
  run.

Read [`docs/threat-model.md`](docs/threat-model.md) for the complete trust
model and known limits, and [`SECURITY.md`](SECURITY.md) for reporting
vulnerabilities.

## Architecture decisions

- **Connect, do not rebuild:** for each capability (sandboxes, connectors,
  artifacts, task platforms), Groundcrew integrates an existing product rather
  than reimplementing it.
- **Official programs only:** only the unmodified official binaries (`claude`,
  `codex`, `grok`, `agy`) talk to model providers with the owner's sign-in.
  Usage limits (`sandbox/internal/broker/official.go`) and Codex/Grok sign-in
  renewals (`sandbox/internal/broker/renew.go`) both run through the official
  programs in isolated sandboxes.
- **Platform-neutral broker:** the broker contains no task-platform-specific
  code; each task platform runs as a separate adapter (`docs/adapters.md`).

## Repository layout

| Path | Content |
|---|---|
| `sandbox/` | Go module: the broker (`cmd/sandbox-broker`, `internal/broker`), CLI (`cmd/groundcrew`), host agent (`cmd/gc-host`), and sandbox tools |
| `portal/` | Web portal: React, TypeScript, TanStack Query, and Vite (embedded into the broker binary) |
| `sandbox/pagecheck/` | Playwright browser checks and screenshots of the portal |
| `adapters/` | Optional task platform adapters (`github-issues`, `multica`) |
| `scripts/` | Install, update (`onboard.sh`, `lib-update.sh`), build, release, and test scripts |
| `install/` | Standalone install script, setup image entrypoint, and agent install guide |
| `macos/`, `linux/` | Join scripts, host agent setup, and sample iOS test app (`docs/macos.md`, `docs/linux.md`) |
| `opensandbox/` | OpenSandbox configuration and upstream `execd` patches |
| `skills/groundcrew/` | Skill for your own coding agent: call Groundcrew directly, or delegate a task |
| `docs/` | Documentation (`install.md`, `api.md`, `adapters.md`, `threat-model.md`, `cli.md`, `artifacts.md`, `portal/`) |
| `CONTEXT.md` | Ubiquitous product terminology used across code, UI, and docs |
| `AGENTS.md` | Rules and test workflow for coding agents working on this repository |

## Development and tests

All Go, Node, and browser checks run inside containers (never directly on your
host):

```sh
# Go format, vet, staticcheck, govulncheck, and race tests
make -C sandbox check

# Portal typecheck, lint, format, and unit tests
make -C sandbox portal-check

# Portal browser checks and screenshots
make -C sandbox page-check

# The full tests of a branch (lint, scripts, broker, others, portal, pages, race, mesh)
bash scripts/test/suites.sh
```

See [`CONTRIBUTING.md`](CONTRIBUTING.md) before opening a pull request.

## License

Groundcrew has the license Apache-2.0 (see [`LICENSE`](LICENSE)). The projects that it
connects keep their own licenses, and two of them have more conditions:
[`docs/licenses.md`](docs/licenses.md).

Groundcrew is not a product of Anthropic, OpenAI, xAI, Google, GitHub or the other
companies that this page names, and they did not approve it. The names belong to their
owners. Your subscription and its terms are between you and the provider.
