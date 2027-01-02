# Licenses of other projects

Groundcrew has the license Apache-2.0 (`LICENSE`). It uses software of other
projects, and each one keeps its own license. This page says what is where. It is
not legal advice.

Each image that we build has the texts of the licenses in `/usr/share/licenses`:

```sh
docker run --rm --entrypoint ls groundcrew-sandbox:dev -R /usr/share/licenses
docker cp groundcrew-broker-1:/usr/share/licenses .   # this image has no shell
```

`scripts/licenses.sh` collects the texts of the Go modules and of the npm packages
in the build. A Go module with no license file stops the build.

## Two projects with conditions of their own

They have the Apache License 2.0 **with more conditions**. Read them before you
offer Groundcrew as a service to other people, or put it into a product.

| Project | Where it is |
|---|---|
| [OpenConnector](https://github.com/oomol-lab/open-connector) | The connected tools. Its own image, at the address in `compose.yml`. We do not change it. |
| [Multica](https://github.com/multica-ai/multica) | Only when you add the adapter for Multica: the program `multica` is in the image of the adapter. |

## In our images

| Project | License | Image |
|---|---|---|
| [OpenSandbox](https://github.com/opensandbox-group/OpenSandbox), execd, with the patches in `opensandbox/patches/` | Apache-2.0 | execd |
| [bubblewrap](https://github.com/containers/bubblewrap) | LGPL-2.0-or-later. Its source is next to its license text. | execd |
| musl, libcap | MIT, BSD-3-Clause | execd |
| [Open Artifacts](https://github.com/openartifactsai/open-artifacts), and the npm packages that it uses | Apache-2.0, different ones | artifacts |
| [Codex CLI](https://github.com/openai/codex) | Apache-2.0 | sandbox |
| [Playwright](https://github.com/microsoft/playwright), and its FFmpeg | Apache-2.0, LGPL-2.1. The texts are in the folders of the programs. | sandbox |
| [GitHub CLI](https://github.com/cli/cli) | MIT | sandbox |
| [SwiftLint](https://github.com/realm/SwiftLint) | MIT | sandbox |
| [tini](https://github.com/krallin/tini) | MIT | adapter for Multica |
| React, TanStack Query and the font Overpass | MIT, OFL-1.1 | broker (the portal) |
| Go, and the Go modules of `sandbox/go.mod` | BSD-3-Clause, MIT, ISC, Apache-2.0 | all images with our programs |

The base images are Debian, Alpine, Node.js, Distroless and Docker, at a fixed
address and with no change. The packages of Debian have their licenses in
`/usr/share/doc/<package>/copyright`, and Debian has their source.

OpenSandbox has two more images, the server and the egress proxy. An installation
gets them from the address of that project (`compose.yml`,
`opensandbox/sandbox.toml`).

## Not in our images

- **[cloudflared](https://github.com/cloudflare/cloudflared)** (Apache-2.0), only while the remote
  entry is open: the official image, at the address in `compose.tunnel.yml`.
- **Claude Code, Grok and Antigravity.** Their terms do not let us give copies to
  other people. Each installation gets them from the official addresses
  (`scripts/programs.txt`).
- **The programs of the build machines**, for example Tart, Xcode and Maestro. You
  install them on your Mac (`docs/macos.md`), and their terms apply to you.
