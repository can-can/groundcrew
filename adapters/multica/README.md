# The adapter for Multica

How to use it: `docs/multica.md`. What an adapter is: `docs/adapters.md`.

| File | What it is |
|---|---|
| `manifest.json` | What Multica can do, its relay and its tools volume for its sandboxes. The broker reads it. |
| `compose.yml` | The services `multica-adapter`, `multica-relay` and `multica-agent`, and the volume `groundcrew-tools-multica`. |
| `Dockerfile` | The image of `multica-adapter`: `sandbox/cmd/multica-adapter`, the shim and the `multica` CLI. Its folder `/opt/agent` has our files for `multica-agent`. A release has only this image: an installation puts the folder into its own sandbox image (`scripts/lib-release.sh`, `release_agent`), because we cannot give the agent programs to others. |
| `agent.Dockerfile` | The image of `multica-agent` for an installation from the repository: the Multica daemon and `sandbox/cmd/multica-supervisor`. |
| `codex.toml` | The settings of Codex in `multica-agent`: no update check, no analytics. |
| `build.sh` | Builds the image of `multica-agent`. |
| `update.sh` | Gives `multica-agent` its new container at a moment with no active task. |
| `check-instructions.sh` | Finds out if the instructions for a sandbox are still good for a new version of Multica (below). |
| `from-inside.sh`, `import.yml` | The update from a version with Multica inside the broker (`docs/install.md`, Update). |

## A new version of Multica

The daemon of Multica writes instructions for an agent: they name the program `multica`.
A sandbox does not have it, so the package `sandbox/internal/multica/brief` changes them to
`gc-task`. A new version can have new texts. Do these steps before you use one:

1. Put the version and its checksums into `Dockerfile` and `agent.Dockerfile`.
2. `sh adapters/multica/build.sh`
3. `sh adapters/multica/check-instructions.sh`

The check starts a Multica of this version for itself (server, database and daemon, with no
way to the internet), and gives each kind of task to a recorder in place of the four agent
programs. It takes about 2 minutes. With a fault it names the section, the command, or the
sentence that sends an agent to a skill that a sandbox does not have: change the tables in
`brief.go` and `command.go`, or the rule in `reference.go`. Read also the translated texts in the folder that it prints:
the check cannot see that a sentence is not good for a sandbox.
