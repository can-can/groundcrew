# The `groundcrew` command

`groundcrew run` gives one task to the broker. The official program (`claude`
or `codex`) runs in a sandbox with your own subscription sign-in. The broker
keeps the task and its output, so the page Tasks of the portal shows the same
task. The command is in the broker image at `/usr/local/bin/groundcrew`.

The sandbox gets the pushed code from GitHub, not the files on your computer.

On your computer, use the command of [On the Docker host](#on-the-docker-host).

## Commands

| Command | What it does |
|---|---|
| `groundcrew run [flags] PROMPT` | Gives a task to the broker and shows its output. |
| `groundcrew status [TASK]` | Shows the tasks, or one task. |
| `groundcrew follow TASK [LINE]` | Shows the output of a task until its run ends. |
| `groundcrew stop TASK` | Stops the active run of a task. |
| `groundcrew report-client --cli V --skill V --skill-current V` | Tells the broker the versions of the command and of the skill on your computer. The wrapper on the Docker host uses it. |
| `groundcrew help` | Shows this list. |

## `run`

| Flag | Default | Meaning |
|---|---|---|
| `--program claude\|codex` | `claude` | The program to run. A continued task keeps its program. |
| `--repo owner/name` | none | A GitHub repository. The sandbox clones it. |
| `--ref REF` | the default branch | The branch, tag or commit. It needs `--repo`. |
| `--task ID` | a new task | Continues the task with this ID in the same sandbox and work folder. It keeps its repository. |
| `--no-follow` | off | Do not wait for the end of the task. |
| `--direct` | off | The [direct form](#the-direct-form). |

Flags come before the prompt.

The command prints `task <id>` on stderr. Then it reads the task each second
and prints the new output lines on stdout, until the run ends. The output lines
have no secret values. A line with more than 4000 characters is cut, and has
the sign `…` at its end. When the broker does not have some lines now, stderr
has `[... K lines are not shown ...]`.

Claude Code gives its answer at the end. Until then the output has only the
line of the repository, or nothing.

A task does not wait at a usage limit: it fails, and stderr has the reason with
the time of the reset, when it is known. To continue it later, use `--task`.

If the broker does not answer while the command reads the task (for example, it
starts again), the command tries again for 60 seconds. Then it ends with exit
code 3. The task can still run: see it with `groundcrew follow <id>`.

If the request that starts the run gets no answer (or an HTTP 5xx answer), the
broker can have started the task. The command says so and does not send the
request again. Look with `groundcrew status`.

Ctrl-C or SIGTERM to the program stops the task (exit code 130). Before the
command sends the request, no task starts. While that request has no answer,
the command does not know the task: look with `groundcrew status`. This is not
so for the command on the Docker host: see below.

## `follow`, `status` and `stop`

`groundcrew follow <id>` shows the output of the task until its run ends, and
gives the exit code of the task, as `run` does. With a line number it shows only
the lines after that line. Ctrl-C ends only the display: the task continues.

`groundcrew status <id>` prints one state line and the last 20 output lines.
The state line is `<task> <state> <program> <repo> <seconds> s`, with `-` for a
task with no repository. The state is `running`, `done` or `failed`. When the
run failed with a reason, stderr has it. `groundcrew status` prints one state
line for each task, the newest start first. With no task it prints
`There are no tasks.` on stderr and nothing on stdout.

The broker keeps only the last 50 tasks. For the ID of an older task, `status`,
`stop` and `run --task` give `there is no task with this ID`. The branches and
pull requests of the task stay on GitHub.

`groundcrew stop <id>` prints `task <id> stops` on stderr. It does not wait for
the end of the program.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | `run`: the task is `done`; with `--no-follow`, the task started. Other commands: good. |
| the code of the program | `run`, `follow`: the task failed with this code. |
| 1 | The task failed with no exit code of the program, or the request failed. The reason is on stderr. |
| 2 | The command line is wrong, or the broker refused the request (for example, the task runs now, or it is not known). |
| 3 | `run`, `follow`: the broker did not answer for 60 seconds. The task can still run. |
| 130 | Stopped by SIGINT or SIGTERM. Each command ends at once. |

## Environment

| Name | Default | Meaning |
|---|---|---|
| `BROKER_URL` | `http://broker:8090`. In the broker container: `http://127.0.0.1:8090`. | The broker address. |
| `GC_TOKEN_FILE` | `/run/gc-cli/broker_token` | The file with the broker token. It is in the memory volume `cli_mem`. |

A different container with this volume must set `BROKER_URL`. The `cli` service of `compose.yml` sets it:

    docker compose run --rm cli run "Write a hello world program in Go"

## The direct form

`groundcrew run --direct [flags] PROMPT` does not make a task of the broker.
The command makes the folders itself, sends the run to the run API and reads
its stream. It shows the full output of the program, and it waits at a usage
limit. The list of tasks on the page Tasks does not show these runs.

| Flag | Default | Meaning |
|---|---|---|
| `--program claude\|codex` | `claude` | The program to run. |
| `--agent NAME` | the program name | The agent name. It is a part of the sandbox key. |
| `--task ID` | a new random id | The task id. The same id continues the same sandbox and work folder. |
| `--model M` | the default of the program | The model. |
| `--no-wait` | off | At a usage limit, exit with code 75 and do not wait. |

`--agent`, `--model` and `--no-wait` need `--direct`. `--repo`, `--ref` and
`--no-follow` do not go with `--direct`. Names can have letters, digits, `_`
and `-`. The default broker address is always `http://broker:8090`.

The command needs the network of the broker, the work volume (read-write) and
the broker token. It must run as user 1000, the user of the sandbox. The `cli`
service has all of these:

    docker compose run --rm cli run --direct "Write a hello world program in Go"

The exit code is the exit code of the program. 1: the run did not start or the
connection broke. 2: the command line is wrong. 75: usage limit, with
`--no-wait`. 130, 143: stopped by SIGINT or SIGTERM.

### What the direct form does

1. It makes the folders. The broker does not make them for this form:
   - the work folder `/work/ws/local/<task>`;
   - the config folder: `/work/claude/<agent>` for claude,
     `/work/ws/local/<task>/.codex-home` for codex. All `--direct` runs of
     claude with the same agent name share the folder. A task of the broker
     has its own: `/work/ws/local/<task>/.claude-home`.
2. It sends `POST /v1/runs` to the broker. The sandbox key is workspace
   `local`, agent `<agent>`, kind `task`, parent `<task>`.
3. It shows the output of the run until the program exits.

The program runs with no person at the terminal and does not ask for
permission. The sandbox is the safety boundary. A task of the broker starts the
program in the same way.

| Program | Arguments |
|---|---|
| claude | `-p --dangerously-skip-permissions [--model M] -- PROMPT` |
| codex | `exec --dangerously-bypass-approvals-and-sandbox --skip-git-repo-check [--model M] -- PROMPT` |

The program gets no input from stdin.

### Usage limit: wait and run again

When the subscription is at its usage limit, the command prints one line:

    claude is at its usage limit until 07:21 UTC: <reason>. The task waits and runs again then.

Then it waits until that time plus 5 seconds, and runs again. If the broker
does not know the time, or the time is in the past, the wait is 15 minutes.
When the provider gave no time, the line says `Groundcrew permits runs again at
07:21 UTC` in place of `until 07:21 UTC`.

- The limit came before the run started (the broker answers HTTP 429): the
  same run starts again.
- The limit came in the middle of a run: the next run continues the same
  session with the prompt `Continue the task.`
  (claude: `--continue`; codex: `exec resume --last`).

Ctrl-C or SIGTERM during the wait ends the command (exit code 130 or 143).
To continue later, run the command again with `--direct` and the same `--task`.

With `--no-wait` the command prints the line and exits with code 75.

## Skills of the tools

A run gets one skill for each tool that its agent can use, with each task platform
and with a task of this computer (claude and codex). A skill tells the program when
and how to use the tool. The page Settings, part "Tool skills", shows the skills and
their agents. A run gets skills only when the API for sandboxes of the broker is on
(`--jobs-url`).

| Skill | The agent gets it when |
|---|---|
| `usage` | always |
| `web-fetch` | web fetch is on for this agent |
| `connector` | the connector is on for this agent |
| `artifacts` | artifacts are on for this agent (`docs/artifacts.md`) |
| `macos-run` | a Mac joined (or is in `.env`), and this agent can send macOS jobs |
| `linux-run` | a Linux machine joined, and this agent can send Linux jobs (`docs/linux.md`) |
| `audio` | audio is on for this agent and the key is there |
| `mobbin` | Mobbin is on for this agent and you signed in |

The broker writes `skills/<name>/SKILL.md` into the folder where the program looks for
skills (for a task of this computer: its config folder) at each run,
and removes the `SKILL.md` of each tool that is off now (and its folder, when
the folder is then empty). It changes only the files that have its mark. Your
own skills and files stay. If the broker cannot write a skill, the run starts
and the log of the broker has one line.

## On the Docker host

The install with one command (`docs/install.md`) puts `groundcrew` on your computer. It
has the commands of the first table, and these for the installation:

| Command | What it does |
|---|---|
| `groundcrew open` | Makes a new sign-in link for the portal, prints it and opens the browser. |
| `groundcrew info [--json]` | The version, the folder, the address and the state. With `--json`: the steps, as `GET /api/onboarding` gives them. |
| `groundcrew install [--port N]` | Starts or repairs the installation. It changes nothing when all is good. |
| `groundcrew update` | Gets the newest version. The tasks continue (`docs/install.md`, [Update](install.md#update)). |
| `groundcrew logs [SERVICE]` | The log of a service. The default is the broker. |
| `groundcrew platform list`, `add NAME`, `remove NAME` | The adapters of the task platforms. |
| `groundcrew mac-join NAME` | A join command for a Mac or a Linux machine. |
| `groundcrew wait [--minutes N]` | Waits until a step of the setup changes. |
| `groundcrew uninstall [--delete-data]` | Removes Groundcrew. The data stays without `--delete-data`. |

The exit codes of `install` and `update`: 0 good; 1 a fault, and after a fault of an update
the old version runs; 3 a run would end, so nothing changed.

With [one container](install.md#one-container) the command is in the container
(`docker exec groundcrew groundcrew open`). When it is also on your computer, it calls the one in
the container.

With the repository, install the command one time, from the root of the repository:

    sh scripts/onboard.sh cli

It has the commands of the first table, and `open`, `install`, `update`, `logs`, `platform`,
`mac-join` and `wait`. When the repository is in a container (Docker in Docker), the install
and each update put the command into that container. `groundcrew open` then works in its
terminal, and `docker exec <container> groundcrew open` works in each terminal of the computer.
Only `unlock` must run on the computer itself, where the keychain or the TPM is: in the folder
of the repository, `sh scripts/groundcrew unlock`. It finds the container.

It writes a small launcher with the name `groundcrew` into the first of these
folders that is in your `PATH` and that you can write: `~/.local/bin`, `~/bin`,
`/usr/local/bin`. If there is none, it uses `~/.local/bin`. When that folder is
not in your `PATH`, it prints the line that adds it:

    export PATH="$HOME/.local/bin:$PATH"

The launcher starts `scripts/groundcrew` of this repository
folder. If you move the folder, run the command again.

`scripts/groundcrew` runs the program `groundcrew` in the broker container and
gives back its exit code. If the broker does not run, the exit code is 1.
Ctrl-C ends only the output on your terminal (exit code 130). The task
continues in its sandbox. After Ctrl-C, `run` prints this line on stderr,
with the ID of the task, when a task started:

    The task continues. "groundcrew status" shows it, and "groundcrew stop <task>" stops it.

An update of Groundcrew replaces the broker container, and the program
`groundcrew` ends with it. The task continues. So `run` and `follow` wait at most
two minutes for the new broker, print
`Note: Groundcrew started again. The task continues.` on stderr, and show the
next lines. When the broker does not answer in that time, the exit code is 3,
and stderr has the `groundcrew follow` command that shows the rest.

Look at the task with `groundcrew follow <task ID>` or
`groundcrew status <task ID>`. Stop it with
`groundcrew stop <task ID>` or in the portal.
The command does not use `COMPOSE_FILE`, `COMPOSE_PROJECT_NAME`,
`COMPOSE_PROFILES` and `COMPOSE_ENV_FILES` from your shell, because they can
be for a different project.

### The repository of a task

The sandbox clones the repository from GitHub. It does not get the files on
your computer. `groundcrew run` looks at the folder where you run it:

| The folder or the flags | What the command does |
|---|---|
| The remote `origin` is on GitHub, and a branch of `origin` has the last commit | It adds `--repo owner/name --ref <the last commit>`. |
| The remote `origin` is on GitHub, but no branch of `origin` has the last commit | It stops with exit code 2. Push the commit to `origin` first. A different remote does not count. |
| There are changes that are not committed | It prints a note and continues. The sandbox does not get these changes. |
| No git repository, no remote `origin`, or an `origin` that is not on GitHub | It prints a note and runs the task without a repository. |
| `--repo owner/name` | It does not look at the folder. |
| `--ref REF` with no `--repo` | It adds only `--repo`. It does not look at the last commit. |
| `--no-repo` | It runs the task without a repository. |
| `--task ID` or `--direct` | It adds no repository. A continued task has its repository already. |

Flags come before the prompt.

### The skill for your coding agent

| Command | What it does |
|---|---|
| `groundcrew skill install` | Copies the skill `groundcrew` (its text and the scripts `api.sh` and `send.sh`) to `~/.claude/skills/`, and to `~/.codex/skills/` when `~/.codex` is there. It saves the address of this installation there too, in the file `address`. Run it again after an update of Groundcrew, and after a change of its port. |
| `groundcrew skill status` | Prints `installed`, `old` or `not installed` for Claude Code and for Codex. `old` means that the files or the port of this installation are different: run `groundcrew skill install`. |
| `groundcrew skill show` | Prints the text of the skill. |

Then say to your agent: "Give this task to Groundcrew."

Your agent can also use Groundcrew directly, with no task and no sandbox: say "Connect to
Groundcrew." It prints a page and a code. Compare the code on the page, select the services, the
macOS jobs, the Linux jobs and the artifacts that it can use, and click Allow. At the start nothing
is selected. Change it later on the pages Tools and Machines, and end it there with Remove access.
Such an agent is an *own agent* (see `CONTEXT.md`). Now this needs macOS: the token is in its keychain.

| Script of the skill | What it does |
|---|---|
| `api.sh connect [NAME]` | Asks for a connection, and waits for 5 minutes. `NAME` is the name that you see in the portal. |
| `api.sh METHOD PATH [-d JSON \| -d @FILE \| -T FILE] [-o FILE]` | One request to the [API](api.md#api-of-the-own-agents) with the token. |
| `send.sh test PLAN [--only NAME] [--failed-of JOB] [--build-only] [--full-because TEXT]` | Sends a test plan with the changes of this folder, also those with no commit. |
| `send.sh run`, `send.sh linux` `[--artifact PATH] -- COMMAND` | Sends one command to a Mac or to a Linux machine. |
| `send.sh wait JOB` | Waits for the end of a job, also during an update of Groundcrew. The exit code is 0 when it passed. |
| `send.sh files JOB [FOLDER]` | Downloads the log, the reports and the films. |

The scripts use the address of the installation that ran `groundcrew skill install`, so you set
nothing. `GC_URL` comes before it, for example `GC_URL=http://localhost:3300` for a second
installation. Without the two (a skill that you copied by hand), it is `http://localhost:3200`. It
can be only an address of this computer: with a different one the scripts stop, and send nothing.
The keychain has one token for each address, so after a change of the port, connect again. `GC_TASK`
is the name of the task, when it is not the repository and the branch. The scripts change nothing in
the repository. A job gets all files that git does not ignore.

`onboard.sh cli` and `skill install` tell the broker which versions are
installed. The Start page of the portal shows them.
