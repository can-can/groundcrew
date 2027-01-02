# Updates

On **Settings → Versions and health** the owner can update Groundcrew itself and
the four agent programs independently. Both have their own **Automatic** switch,
and both start off. Turning on **Automatic** for agent programs does not turn on
automatic Groundcrew updates. **Update all** installs a newer Groundcrew release
first when there is one, then updates the agent programs. Active runs continue
during an update; any run that cannot continue delays the update.

Groundcrew checks public GitHub Releases directly with no tracking headers.
Before downloading or starting a new Groundcrew release (whether manual or
automatic), the setup container verifies `release.env` and `release.env.bundle`
with digest-pinned Sigstore `cosign` against the pinned signing identity
(`can-can/groundcrew`, `.github/workflows/release.yml@refs/heads/main`,
repository ID `1515771191`) and refuses downgrades. If the signature is invalid,
nothing starts and **Now** alerts the owner. If network or Sigstore public keys
cannot be reached, the update stops without claiming the signature is bad. The
broker tries again by itself after 1 minute, then 5 minutes, 15 minutes, 1 hour,
6 hours and 24 hours. A good read of the release list does not start these
intervals again; an answer of the signature check, a newer release or a click
does. If the signature check says that a person must decide, or that the signed
release is not newer, automatic updates do not try this version again until there
is a newer release or the owner clicks a button. When Groundcrew **Automatic** is on, an eligible signed
release installs when no runs are active or at most 24 hours after it was found
(while still waiting for any run that cannot continue). A release that returned
to the old version is skipped automatically until a newer release arrives or the
owner clicks **Try again**. Releases that declare `GC_MANUAL_BELOW` for the
current version (including across skipped releases) or contain unrecognized
`release.env` lines never install automatically and wait for the owner.

The setup container downloads the list again. The numbers on the result are
the ones installed, even if the list changed after the click. The broker checks
each changed program in a new sandbox with no volumes. It checks for unexpected
credentials, starts the version command and, if signed in, asks Codex, Grok or
Antigravity for usage. For Claude it checks only local sign-in status.
No task or model request is part of this check. When a check or a
download fails, the other programs still change, and the row of this program shows
the cause. A program that is not in the sandbox stops no update, and the next
`groundcrew update` gets it. Interrupted downloads resume on retry.
The portal works offline, shows the time of the last successful check and offers
**Check again** to re-check on demand (repeated clicks share one request). When
a check fails, previously found updates stay visible and usable, the page shows
the real cause (no network, missing list or server error), and the broker retries
with growing intervals instead of waiting 24 hours.

**New** means the first real task is still the test of an answer. A successful
answer changes the state to **Works**. For Antigravity, Grok and plain output,
the broker only knows whether the program exited successfully with output.
It cannot tell whether the model answered. Simultaneous runs can fail together.
One success wins. A quota limit or cancellation does not cause a return.
After a return, run the affected task again. Automatic updates skip the failed
version until a newer version arrives or the owner selects **Try again**.

## For maintainers

The daily workflow in `.github/workflows/programs.yml` uses GitHub-hosted
Linux machines for both architectures. The test jobs have no repository
permissions. Only the writer can publish the asset of release `programs`.
It recomputes every new checksum from the official address, compares the
hashes of the rows with the tested ones and never starts a downloaded program.
A failed job links its log in a GitHub issue. The first observation starts a
three-day wait. The GitHub advisory check for the npm packages can shorten
this for a known fix. It does not cover every vendor or every vulnerability.

The first line of the asset is `groundcrew-programs 1`. Each installable row
is `program NAME ARCH VERSION BYTES DIGEST`. The optional rows are
`pending NAME ARCH VERSION DATE CHECKSUM` and `note NAME ARCH VERSION FIXED TEXT`.
A dash means no known fix. The installer reads only program rows. Its
`.groundcrew/current` keeps the active pins across releases. Each archive in
`programs-prev` holds only one previous program. The helper checks it before
a return, then records the bad version in `programs-skip`.

| Dependency | Source of the pin | Check before release |
|---|---|---|
| Claude, Codex, Antigravity, Grok | `scripts/programs.txt` and the public catalog | `programs_test.sh`, catalog workflow, sandbox checks and first tasks |
| GitHub CLI, SwiftLint, Playwright | `sandbox.Dockerfile`, browser tests in `sandbox/Makefile` | Sandbox build, broker proxy tests, pages and real install |
| Multica CLI | `adapters/multica/Dockerfile` | Adapter tests and real sign-in before deployment |
| OpenSandbox server, egress, execd | `compose.yml`, `opensandbox/sandbox.toml`, `opensandbox/UPSTREAM` and patches | Broker, build execd and real install |
| OpenConnector and Open Artifacts | `compose.yml`, `artifacts.Dockerfile` | Broker, pages and real install |
| Go libraries, portal packages | Both Go modules and `portal/package-lock.json` | Lint, race, mesh, portal and pages |
| Debian packages and Debian, distroless, Alpine, Go, Node and Docker images | Dockerfiles, compose and build scripts | All suites and real install. Debian packages resolve at image build time. |
| Build and test utilities | `sandbox/Makefile`, `scripts/test/suites.sh`, workflows | CI and Linux suites |

`scripts/check.sh`, the quick check in a sandbox, has no versions of its own: Go and
ShellCheck come from `sandbox/Makefile`, as in the suites. Renovate opens a pull request for
a new ShellCheck, and the gate leaves it to the owner, because a new version can have new
warnings.

CI (`.github/workflows/ci.yml`) runs all eight suites on GitHub-hosted Linux
runners for the public repository (`lint`, `scripts`, `broker`, `others`,
`portal`, `pages`, `race`, `mesh`). It gives their names to `suites.sh`, and so do the
release and the update gate: a suite with its name is never skipped. The `lint` suite also runs
`sandbox/cmd/workflow-lint` over `.github/workflows/` to catch dynamic
`${{ ... }}` interpolation in `run:`, disallowed contexts such as `runner.temp`
in job or workflow `env:`, caller jobs missing permissions required by local
reusable workflows, and stale `cosign` v2 `trusted_root.json` paths.

Renovate (`.github/workflows/renovate.yml`) runs daily using a digest-pinned
`renovate/renovate` image with `RENOVATE_ALLOW_SCRIPTS=false` and the built-in
GitHub token. Enable permission for Actions to create pull requests. Each
dependency gets its own pull request (Playwright's two pins are grouped).
Dependabot handles GitHub Actions pins.

A shared reusable change gate (`.github/workflows/gate.yml`) runs only `git`
and an embedded validator — no repository scripts and no workflow caches. It
enforces the allowlist: minor and patch bumps of Go and npm libraries (0.x
minor counts as major), base image digest rebuilds and patches (`golang`,
`node`, `debian`, `alpine`, `distroless`), sandbox tools (`gh`, `SwiftLint`,
`Playwright` with paired checksums), and lint tools in `sandbox/Makefile`.
Major versions, services (`OpenSandbox`, `OpenConnector`, `Open Artifacts`,
`Multica CLI`), the Docker engine, workflow files, modified test scripts,
product code, and any tampered dependency file wait for a person. Security
acceleration requires a GitHub-reviewed advisory
(`api.github.com/advisories?type=reviewed`); pull request titles and labels
are ignored.

`.github/workflows/deps-update.yml` runs daily, selects at most one eligible
pull request (after the 3-day wait, or immediately for a reviewed security
fix), runs all eight suites and a clean-machine install with zero repository
permissions or secrets, re-runs failed suites three times on unchanged `main`
to spot flaky tests, merges only the exact tested commit SHA without running
repository scripts, and maintains one GitHub issue (`Dependencies that wait
for a person`) for waiting or failed items.

`.github/workflows/release.yml` runs daily and on manual dispatch. It reads
the baseline commit SHA from the highest verified signed `release.env`
certificate (OID `1.3.6.1.4.1.57264.1.13`, repository ID `1515771191`) and
evaluates `baseline..HEAD` through the same change gate. Allowlisted
dependency-only changes release automatically on a weekly schedule (or same
day for a reviewed security fix) with zero manual inputs. Product code, major
versions, services, modified tests, missing or unverified baselines, and
manual dispatches require one owner approval in the `release` environment.
Each of these installations must start all four agent programs in its sandbox
(`scripts/test/programs_there.sh`), or the check fails with the name of the program.
After all eight suites pass, `release.sh` builds per-architecture images,
reuses `execd`, `relay` and `artifacts` only by verified digests from the
previous signed release (never mutable `inputs-*` tags), passes immutable
digests between `images` and `join`, and tests fresh installs (`direct`,
`container`) plus `upgrade` (active run, deliberately broken rollback, and
rollback compatibility unless `GC_MANUAL_BELOW` covers the previous version).
Only the isolated `sign` job has `id-token: write`; it checks out no code,
runs no repository scripts, signs `release.env` with digest-pinned Sigstore
`cosign`, verifies the commit SHA and repository ID, publishes `release.env`,
`release.env.bundle`, `install.sh` and `agent.md` to GitHub Releases, and
moves `:latest` afterwards by the digest inside the signed `release.env`.
Installations running a verifying release check GitHub Releases and verify
`release.env.bundle` with `cosign` v3.1.7 (`gc-verify` inside `setup.Dockerfile`)
using `~/.sigstore/root/tuf-repo-cdn.sigstore.dev/targets/trusted_root.json`.
Moving source-tree installations with `groundcrew move-to-release` and pausing
automatic updates while the GC-8 secret store is locked follow once GC-8 lands.

Review source commits, patches and corresponding checksums when a version
changes manually. Never remove a checksum to get a build to pass. For a manual
security or non-rollbackable release, set `fixed`, `note`, `manual_below` and
`decide_note` in the release workflow inputs; these become `GC_FIXED`,
`GC_NOTE`, `GC_MANUAL_BELOW` and `GC_DECIDE_NOTE` in `release.env`.

The Mac tools are separate. A later Mac helper could consume a catalog and
wait for idle machines before changing Xcode or the build VM. Large VM images
would need a separate download and storage plan.
