# Contributing to Groundcrew

Thank you for your interest in contributing to Groundcrew.

## Guiding principles

- **Connect, do not rebuild:** Groundcrew integrates existing products
  (OpenSandbox, OpenConnector, Open Artifacts, task platforms) behind one
  broker and one portal. Before adding a new feature or setting, check whether
  an existing product should handle it.
- **Use the product vocabulary:** read [`CONTEXT.md`](CONTEXT.md) first and use
  its exact words in code, UI text, docs, and commit messages.
- **Write in Simplified Technical English:** keep documentation, comments, UI
  copy, and commit messages short, clear, and direct.
- **Official programs only:** only unmodified official agent binaries may talk
  to model providers using a person's subscription sign-in. Do not add direct
  provider HTTP calls to the broker.

## Before changing code

1. Find the root cause or write down a short plan before editing.
2. Write a failing test first that fails for the right reason, then implement
   the fix.
3. Keep each change small and focused; do not mix unrelated cleanups into the
   same commit.
4. Keep `docs/api.md` updated when broker endpoints change, and update
   `docs/threat-model.md` when a trust boundary changes.
5. Never commit real secrets, tokens, private addresses, or personal data.

## Running tests

All Go, Node, and browser checks run inside Docker containers (do not run Go or
Node builds directly on your host):

```sh
# Go formatting, vet, staticcheck, govulncheck, and race tests
make -C sandbox check

# Mesh host agent module checks
make -C sandbox mesh-check

# Portal typecheck, Biome lint/format, and unit tests
make -C sandbox portal-check

# Portal Playwright browser checks and screenshots
make -C sandbox page-check

# All suites (lint, scripts, broker, others, portal, pages, race, mesh)
bash scripts/test/suites.sh
```

If you change the portal (`portal/`), run both `portal-check` and `page-check`
and inspect the generated screenshots at computer width and phone width.

## Pull requests

- Rebase your branch onto `main` instead of creating merge commits.
- Describe the behavior change clearly (for example with Given / When / Then
  scenarios) and include screenshots for any portal change.
- By contributing, you agree that your contributions are licensed under the
  Apache License 2.0 (see [`LICENSE`](LICENSE)).
