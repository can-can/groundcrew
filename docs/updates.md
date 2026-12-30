# Updates

On **Settings → Versions and health** the owner can update the four agent
programs without waiting for a Groundcrew release. **Update all** installs the
new release first when there is one. It checks that the active runs continued.
If the previous release comes back, select the programs alone to try them on
that release. A run that cannot continue delays the update.

The setup container downloads the list again. The numbers on the result are
the ones installed, even if the list changed after the click. The broker checks
each changed program in a new sandbox with no volumes. It checks for unexpected
credentials, starts the version command and, if signed in, asks Codex, Grok or
Antigravity for usage. For Claude it checks only local sign-in status.
No task or model request is part of this check. When a check fails, other
programs that passed can still change. Interrupted downloads resume on retry.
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

Renovate runs weekly with the built-in GitHub token. Enable permission for
Actions to create pull requests. Dependabot handles the Actions pins.
Review source commits, patches and corresponding checksums when a version
changes. Never remove a checksum to get a build to pass. The default CI
covers six suites. Before merge, record the full Linux run including pages
and race, and a real install, in the pull request. There is no automatic
merge or release. For a security release set the release workflow's fixed
version and short note. These become GC_FIXED and GC_NOTE in release.env.

The Mac tools are separate. A later Mac helper could consume a catalog and
wait for idle machines before changing Xcode or the build VM. Large VM images
would need a separate download and storage plan.
