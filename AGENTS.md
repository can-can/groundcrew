# AGENTS.md

Rules for a coding agent that changes this repository. Read `CONTEXT.md` first
and use its words. Do you want to *install* Groundcrew? Then read `ONBOARD.md`,
not this file.

## The product in one sentence

Groundcrew connects coding agents to everything that they need (sandboxes,
tools, skills, artifacts) through other products. **For a new need, first look
for a product to connect. Do not build it here.** The value is the integration
and the small number of settings: each new setting needs a reason.

## Before you change something

1. Find the root cause, or have a plan. Do not fix a symptom.
2. Write a test that fails for the correct reason. Then change the code.
3. Keep the change small. No other improvements in the same commit.

## Where things are

| Path | Content |
|---|---|
| `sandbox/internal/broker/` | The broker: runs, sandboxes, jobs, sign-ins, proxies |
| `portal/` | The portal: React, TypeScript, TanStack Query and Vite. `make -C sandbox portal` builds it in a container into `sandbox/internal/broker/page/dist` (not in git), and `go build` puts it into the broker |
| `sandbox/cmd/` | The programs. `gc-host` runs on a Mac or a Linux machine, `gc-test` on a Mac, the others in Linux |
| `sandbox/pagecheck/` | The browser checks of the portal |
| `scripts/onboard.sh`, `scripts/lib-update.sh` | Install, and update with no stop |
| `macos/` | The host agent, the build VM image, the sample app |
| `linux/` | The join script of a Linux machine |
| `adapters/` | One folder for each task platform. Its program is in `sandbox/cmd/<name>-adapter` |
| `docs/api.md` | The API of the broker. Change it together with the code |
| `docs/adapters.md` | How to connect a task platform. The broker has no code of a platform |
| `docs/threat-model.md` | What protects the tokens. Change it when a trust boundary changes |

## Tests

Run Go only in a container, not on the computer of a person.

| Changed | Command |
|---|---|
| Go code | `make -C sandbox check` |
| The portal | `make -C sandbox portal-check` (format, types, unit tests), then `make -C sandbox page-check` (the browser), and look at the screenshots |
| The portal in a Groundcrew sandbox | `node sandbox/pagecheck/run.js` builds the portal, runs the browser checks and saves the screenshots in `sandbox/pagecheck/shots/` |
| `sandbox/meshhost/` | `make -C sandbox mesh-check` |
| `scripts/` | The files in `scripts/test/`. The first lines of each file have its command |
| The keys: `lock*.go`, `lib-unlock.sh`, `lib-host.sh`, the volumes in `compose.yml` | Also `scripts/test/unlock_real.sh` (real containers and power cuts, Linux job), `scripts/test/container_real.sh` (the same with the repository in a container, Linux job) and `scripts/test/keychain_real.sh` (real keychain, macOS job) |
| The full tests | `bash scripts/test/suites.sh`. It skips a suite when the branch changed none of its files |
| All suites, or some | `bash scripts/test/suites.sh all`, or with names: `lint scripts broker others portal pages race mesh`. It skips nothing |

To run only some browser checks in the sandbox, give a regular expression for
their names, for example `ONLY='^setup-' node sandbox/pagecheck/run.js`.
To test the command itself, run `node sandbox/pagecheck/run_test.js`.

In a sandbox, run this before each Linux job. It finds a wrong name or a ShellCheck
warning in seconds, and such a job does not wait for the Linux machine only to fail:

    bash scripts/check.sh

It runs gofmt, `go vet ./...` (which compiles the programs and their tests) and ShellCheck,
with the versions and the script list of the full tests. It runs no test and does not compile
`sandbox/meshhost/`, so it never replaces the full tests. The first run gets the tools from
GitHub (about 1 minute). A new script goes into `scripts/test/shellcheck.txt`.

For commands that need Docker, send a Linux job from the sandbox:

    linux-run submit -C . --timeout 90m -- bash scripts/test/suites.sh

With no name, `portal`, `pages`, `mesh` and the sandbox image (a part of `scripts`) can be
skipped. `scripts/test/suite-files.txt` has the files of each one. The line of a skipped suite
has the commit of `main` that it was compared with:

    pages skipped: no change in its files since <commit>

This is a good result for a branch, but it is not "passed": write "skipped" in your result.
In doubt, all suites run, for example with a change that has no commit, or with no
`origin/main`; the first line then has the reason. So commit and push before you send the
job. A suite of the list sees only its files: when it does not find a file of the
repository, add the file to the list. CI on `main` and the release always run all eight.

The screenshots of the portal come back with the job (`artifacts/extra/tests/pages/`).
If you do not have `linux-run`, say in your result which tests you did not run. Never
write "tested" for them.

## Evidence for the owner

The owner looks at behavior: give the scenarios (Given, When, Then) with the
result of each one, and a screenshot of each page that changed, at computer width
and at phone width.

## Limits

- **Secrets:** never read, print or commit values from `.env` or `secrets/`.
- **Production:** you do not update it, and you do not run `docker compose`
  against it. The owner approves a version, then it is installed.
- **Agent programs:** only the official programs with the subscription of the
  person. No model API.
- **This repository is for the public.** No names of private projects, people,
  computers or addresses in files or commits.
- Files and commit messages are in English (Simplified Technical English).
  Use a rebase, not a merge commit.

## Lessons

Each line cost us time once. Add a line when you find a trap that the code does
not show. Delete a line when it is not true any more. Maximum 25 lines: a trap
that a test can catch belongs in a test, not here.

**Update and restart**

- The catalog has a processor column. The installer's GC_PROGRAMS file
  does not. Test the generated pins with programs.sh --rows. The installer
  silently falls back to its defaults for an invalid row.

- `scripts/onboard.sh update` keeps the runs. A new start of Docker or of the
  computer ends them.
- A new folder in a volume must be in `new_folders` (`scripts/lib-update.sh`):
  `check-state` runs before the new broker makes it. Test an update from a clean
  old installation, not from one that has the folder.
- Two Multica daemons with one ID do not work: the second one tells the server
  that the live tasks failed.
- Multica ends Grok with `SIGKILL` to the process group of the shim, directly after the
  answer. A `defer` or a signal handler of the shim does not run then: work for the end
  of a Grok run belongs in its guard (`cmd/claude-shim/guard.go`). Multica 0.19 and later
  also kills each process that has the `MULTICA_RUN_SCOPE` of the run.
- In one-container mode (`install/start.sh`), `GC_BIND_ADDR` is always `0.0.0.0`
  inside the container even when `docker run` only publishes `127.0.0.1`. Do not
  infer home-network exposure from `GC_BIND_ADDR` alone; check `GC_ONE_CONTAINER`
  or the `docker exec` command prefix.
- On Docker Desktop all of Groundcrew is in one container, and the folder of the command on
  the computer has no `.env`. `env_value` is empty there, and a default looks like the real
  value. Ask the container (`page_port` in `lib.sh`).
- A repository can be in a container with its own Docker engine ("Docker in Docker"). Its
  scripts run there, but the keychain, the TPM and the unlock service are on the computer,
  which has the same folder and no broker in its Docker. A command that needs the computer
  uses `find_container` (`lib-host.sh`), and its text never starts with `docker exec`.
- A step that changes a key first keeps the new key in a place that stays, then changes
  the data, and records the end last. The computer can stop between each two steps: the
  test of such a step stops it in the middle. A key that does not open the store means
  "locked", never an error that keeps the broker down.
- Labels, environment values and `docker logs` are on the disk of Docker. Give a token
  through a file in a `tmpfs` volume with a name (`noswap` needs Linux 6.4, and
  `docker run --tmpfs` refuses it). Antigravity replaces its sign-in file (rename), so a
  link to memory becomes a real file: its whole folder must be in memory.
- `/usr/bin/security` shows a dialog for a locked keychain: ask `SecKeychainGetStatus` with
  `osascript` first. Always give it the path of the keychain, or `-U` changes the first item
  with this name in any keychain. A system service cannot read the login keychain.

**Runs**

- A new environment name of the broker must also be in `brokerShellEnv`
  (`claude-shim`). Without it, Codex removes the name from its commands with no error.
- GitHub has no permission "Checks" for a fine-grained token, and one field that it refuses
  ends the full command: `gh pr view` with no `--json` and `gh pr status` read checks too.
  Use `internal/ghchecks`, and never report a check that the token cannot see as passed.

**macOS jobs**

- An agent sends a test plan. `macos-run` makes and controls the Simulators. Do
  not give this work back to the agents.
- Change nothing in a build VM while a job runs there, and end a job with the cancel of
  the broker. A quiet log is not a hang: the log of a step comes when the step ends.
- The number of processes in a build VM has a limit that grows with its memory. But
  words in a job log ("Resource temporarily unavailable", "No space left on device")
  prove nothing: a test can print them, also one of this repository. Measure the
  computer, apart from the log (`vmUse`).
- `gc-host` reads its config only at its start.
- The check of a new Mac must not need GitHub: a new user has no token there.

**Linux jobs**

- All jobs of a machine share one Docker. Give containers and compose projects a
  name with `$GC_JOB_ID`, and publish no fixed port.

**Tests**

- A test that fails only sometimes has a cause. Repeat it (`-test.count`, many at
  the same time) on the unchanged code too, and find the cause. Do not only run it
  again until it passes: in December 2026 one of four such tests showed a real
  fault of the product.
- A short time limit in a test is wrong on a slow computer. Wait for an event, not
  for a time. The limit also counts the work before the wait: `Helper.Next` writes files
  first. Use `nextJob` for a job that must come, and `noJob` for one that must not.
- A port that a test opens and closes is free: a server of a different test can get it
  and answer there. For an address with no server, or for a server that starts later, use
  `testaddr.New`; for a server that the test closes and asks again, `testaddr.Server`.
- Wait for every file-writing goroutine before `serve` returns. This is also true for a
  `Run` that starts parts with `go`: its caller waits for `Run`, and does not know the parts.
- Before you trust a check, let it see the fault one time. The check of a new
  installation read a field that the broker does not give, so it was always green, and
  two releases came out with no Codex.

**Portal**

- The server of the portal reads a request for 30 seconds at most, and then it cancels
  the request, also when it has the full body. A route that waits or sends a large file
  needs its own `SetReadDeadline`.
- A sandbox shell can start without `NODE_PATH` and `PLAYWRIGHT_BROWSERS_PATH`.
  The sandbox image has playwright-core with npm and FFmpeg in `/opt/playwright`.
- The portal has few packages, with exact versions, and they install with
  `--ignore-scripts`. Before you add one, look if the browser or React can do it.
- TanStack Query removes the error of a query with no data at each new read. Use
  `useRead`: it keeps the last error on the page.
- Artifacts open only at the name `localhost`, because each one has its own
  sub-domain. They do not open at an IP address.
- Text that an agent or a page wrote is data. Do not show the internal
  instruction of a run as its title.

**Release and signing**

- Pin the signing identity (`can-can/groundcrew`, `.github/workflows/release.yml`,
  `refs/heads/main`, repo ID `1515771191`) in every installation and workflow;
  never read it from `release.env`, the website, or tags. OID `1.23` is empty
  on GitHub release certs; verify OID `1.15` (`1515771191`) instead.
- Workflows with write or signing permissions must never use workflow caches or
  run repository scripts; pass immutable digests instead of mutable tags.
- `api.github.com` rejects an empty `User-Agent` with HTTP 403 while `httptest`
  accepts it; send the fixed constant `"groundcrew"` (no version or install ID)
  on public release checks.

## At the end of a task

1. Did you find a new trap? Add it to "Lessons" in the same commit.
2. Did a word get a new meaning? Change `CONTEXT.md`.
3. Something private (a name, an address, a wish of the owner) does not go into
   this repository. Put it in the knowledge base of the workspace.
