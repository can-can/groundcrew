# The HTTP API of the broker

This document is for a person who writes a new caller of the broker. A caller
is called an **adapter**. The `groundcrew` command (`sandbox/cmd/groundcrew`)
starts runs with the token of the broker. The adapter of a task platform, for
example Multica, has its own token, and the broker sends it events and calls. See
[Adapters of task platforms](#adapters-of-task-platforms-gc-adapterv1).

The broker has five HTTP surfaces. Each one has its own authentication. The portal API and
the API of the own agents have the same port.

| Surface | Who calls it | Port in the broker | How to reach it | Authentication |
|---|---|---|---|---|
| Run API | An adapter | 8090 | `http://broker:8090`, only on the compose network `groundcrew_default`. The port is not published. | Header `X-GC-Token` |
| Sandbox API | A program in a sandbox | 8091 | `$GC_JOBS_URL` in the sandbox. This is the relay on the bridge gateway, port 18081. | `Authorization: Bearer $GC_JOBS_TOKEN` (one token for each run) |
| API of the own agents | A coding agent on the computer of the owner | 8092, only below `/v1/` | `http://localhost:3200/v1/` on the Docker host | `Authorization: Bearer <token>` (one token for each agent that the owner permitted) |
| Remote entry | A remote agent: an agent in the cloud of its maker | 8094, only while the owner has it open | `https://<address of the owner>/mcp`, through the tunnel. The port is not published. | `Authorization: Bearer <key>` (one key for each remote agent) |
| Portal API | The browser of the owner | 8092 | `http://localhost:3200` on the Docker host (`GC_BIND_ADDR`, `GC_PAGE_PORT`) | Session cookie (from a one-time link, a 6-character code, or a passkey); local Unix socket inside the broker container for host commands |

Another listener (port 8093, TLS) is for the host agents of the Macs. It is
not an API for adapters. See `docs/macos.md`.

The API has no version number other than the `/v1` path part. It is not
stable: this repository is not released.

The table in [Names](#names) lists the names that a caller sees.

Contents:

- [Run API](#run-api)
- [Sandbox API](#sandbox-api)
- [API of the own agents](#api-of-the-own-agents)
- [Remote entry](#remote-entry)
- [Portal API](#portal-api)
- [Write an adapter](#write-an-adapter)
- [Names](#names)

---

## Run API

Code: `sandbox/internal/broker/server.go` (`Server.Handler`),
`manager.go` (`Manager.StartRun`), `limits.go`, `tasks_api.go`.

### Authentication

Each request (but not `GET /healthz`) must have the header
`X-GC-Token: <token>`. The broker compares it in constant time. A wrong or
missing token gets `401` with the text `unauthorized`. There are two types of
token:

| Token | Who has it | Good for |
|---|---|---|
| **Broker token**: `broker_token` in the memory volume `cli_mem`, new after each start of the computer | The `groundcrew` command | The routes of the runs with keys of the platform `local`, and all other routes in the table below, but not `/v1/adapters/...`. Also the runs with keys of `multica`: a Multica daemon from before its adapter uses this token until it has its new container. |
| **Platform token**: `token` in the memory volume of the adapter, at least 32 characters. The adapter makes it at its start | The adapter of this platform | The routes of the runs with keys of this platform, `POST /v1/probes`, `POST /v1/skills/render`, and `/v1/adapters/<platform>/...` |

The broker reads the file of a platform token at each request, so a new, changed
or deleted file counts at once. After an update from an older version, the files
`secrets/broker_token` and `secrets/adapter_<platform>_token` count too, until the move ends. A platform token is good only when the platform
has a manifest. For an adapter, a run of a different platform is a run that is not
there (`404`).

### Routes

| Method | Path | Use |
|---|---|---|
| `POST` | `/v1/runs` | Start a run |
| `GET` | `/v1/runs/{id}/stream` | The WebSocket stream of a run |
| `DELETE` | `/v1/runs/{id}` | End a run: its program does not start, or it stops. `204`; `404` when the run is not known or ended. |
| `POST` | `/v1/probes` | Start a model probe (Antigravity, Grok) |
| `GET`, `POST` | `/v1/tasks`, `/v1/tasks/{task}`, `/v1/tasks/{task}/stop` | [Tasks](#tasks) |
| `POST` | `/v1/client` | [The client report](#post-v1client) |
| `POST` | `/v1/skills/render` | The tool skills that the agents of the platform get, with their texts. Only with a platform token. See [below](#tool-skills). |
| `GET`, `POST`, `PUT` | `/v1/adapters/{platform}/...` | [Events and calls for the adapter of a platform](#adapters-of-task-platforms-gc-adapterv1) |
| `GET` | `/healthz` | Liveness. No token. |

Error answers are plain text (`text/plain`), with these exceptions: the `429`
answer of `POST /v1/runs` is JSON, and the routes of the tasks and
`POST /v1/client` give `{"error":"<text>"}` (but `401` is plain text).

### `POST /v1/runs`

The body is JSON, at most 1 MiB (`wire.RunRequest`,
`sandbox/internal/wire/wire.go`).

```json
{
  "key": {
    "platform": "local",
    "workspace_id": "local",
    "agent_id": "claude",
    "kind": "task",
    "parent_id": "a1b2c3d4e5f6"
  },
  "program": "claude",
  "argv": ["-p", "--dangerously-skip-permissions", "--", "Write a hello world program in Go"],
  "env": {"CLAUDE_CONFIG_DIR": "/work/claude/claude"},
  "cwd": "/work/ws/local/a1b2c3d4e5f6",
  "paths": ["/work/ws/local/a1b2c3d4e5f6", "/work/claude/claude"]
}
```

| Field | Type | Meaning |
|---|---|---|
| `key` | object | The sandbox key. See [The key](#the-key). |
| `program` | string | `claude`, `codex`, `agy` (Antigravity) or `grok`. Empty means `claude`. |
| `argv` | list of strings | The arguments of the program. The broker puts each one in shell quotes. |
| `env` | object, string to string | Environment values for the program. See [The environment](#the-environment). |
| `cwd` | string | The folder where the program starts. It is also a path (see below). |
| `paths` | list of strings | More folders that the sandbox must have. See [The paths](#the-paths). |
| `prompt` | string, optional | For an adapter: the broker makes `argv`, `env`, `cwd` and `paths`. See [A run with a prompt](#a-run-with-a-prompt). |
| `model` | string, optional | With `prompt`: the model of the program. Empty means its default. |
| `repo` | object, optional | A GitHub repository that the run clones before the program starts. See [The repository](#the-repository). |
| `no_wait` | boolean, optional | `true`: the caller does not run the task again after a usage limit. Then the task is not in the list of tasks that wait. The tasks of the broker use it. |
| `agent_name` | string, optional | The name of the agent. It selects the [GitHub token](#the-environment) and, with the agent of the key, the rights in the lists of agents. |
| `external_run_id` | string, optional | The ID of this run at the platform. The broker does not read it. When it refuses the run because of a usage limit, it gives the ID to the platform to cancel the run there. |
| `task_tool` | boolean, optional | `true`: the sandbox gets no relay address, no tools volume and no environment variable of the platform (prefix of `relay.to` up to the first `_`). Its agent uses `gc-task` through the sandbox API. |
| `skills_dir` | string, optional | The folder in which the program of this run looks for skills, in one of the folders of the run. The broker puts the [skills of the tools](#tool-skills) there. Not necessary for a run with `prompt`. |

#### A run with a prompt

An adapter needs no access to the work volume. It sends the key and the prompt, and the
broker does the other work:

```json
{
  "key": {"platform": "acme", "scope": "42", "agent": "mia", "kind": "task", "task_id": "7"},
  "program": "claude",
  "prompt": "Fix the sign-in page. Then push a branch.",
  "repo": {"name": "octo/app"},
  "external_run_id": "run-19"
}
```

- The key has one work folder, `/work/ws/p-<platform>/<key ID>`. The broker makes it at the
  first run. With a `repo`, the program starts in the clone in this folder.
- The next run of the same key continues the session of the last one. So its prompt can be only
  the new words of the person. Start one run of a key at a time.
- The program is `claude` or `codex`. It prints its last answer to stdout and its progress
  to stderr.
- `argv`, `env`, `cwd` and `paths` must be empty. The prompt has 20000 characters at most.
- The broker deletes the folder when the key has no sandbox for 7 days. For a closed task, that is
  7 days after the end. A person can open the task again before that, and the agent has all its files.

A request that does not obey these rules gives `400`. The platforms `local` and `multica` cannot
use `prompt`.

In Go, `adapter.Client.Runs` gives the client for this route. Its `Run` waits for the end of the
run and copies the output, and `Resume` continues after the adapter started again.

#### The repository

`repo` is `{"name":"owner/name","ref":"main"}`. `ref` (a branch, a tag or a
commit ID, also a short one) is optional. Only `claude` and `codex` can have a
repository.

| Field | Rule |
|---|---|
| `name` | `^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_.-]{1,100}$`, with no `..`; the part after the slash is not `.` |
| `ref` | `^[A-Za-z0-9][A-Za-z0-9_./-]{0,199}$`, with no `..` |

A value that does not obey its rule gives `400`.

Before the program starts, the sandbox does these steps in `cwd`:

- When `cwd` has no `.git`, it clones `https://github.com/<name>.git` into
  `cwd`, which must be empty. With a `ref`, it then fetches and checks out
  the `ref`. It writes `cloned <name> at <short commit>` to stdout. A clone
  that did not get to its end (a stopped run, a `ref` that is not there) has a
  mark in `.git`, and the next run does the check-out again.
- When `cwd` has a `.git`, it does not clone and does not check out. It writes
  `continues in <name> at <short commit>` to stdout.
- It adds `/.macos-jobs/`, `/.codex-home/` and `/.claude-home/` to
  `.git/info/exclude`, so that the results of macOS jobs and the config folder
  of the program do not go into a commit or into the patch of the next job.
- When the repository has no `user.name`, it sets `user.name` and
  `user.email`: the GitHub user of the token when the broker knows it, if not
  `Groundcrew`. The [git config of the run](#the-author-of-the-commits) does not
  count as a name here.
- When the run has `GH_TOKEN` and no GitHub proxy, `git` gets the token from
  `gh`: for the clone and the fetch, and through the credential helper
  `gh auth git-credential` in the configuration of the repository, so that the
  program can push. The token is not written to a file.

When the clone or the check-out fails, the program does not start and the exit
code is `128`. For a clone that fails, stderr has
`The sandbox could not clone <name>. Connect its account on the page Sign-ins and keys, or check the name.`
For a `ref` that is not there, it has
`The sandbox could not find <ref> in <name>.`

#### The key

Code: `sandbox/internal/key/key.go` (`Key.Validate`, `Key.ID`).

The key says which sandbox a run uses. Two runs with the same key use the
same sandbox and the same home folder. Two runs with different keys never
share a sandbox.

| Field | Other name | Meaning | Rule |
|---|---|---|---|
| `platform` | | The platform of the task: `local`, `multica` or the name of an adapter | `^[a-z][a-z0-9-]{0,31}$` |
| `workspace_id` | `scope` | The workspace, repository or team at the platform | 1 to 128 characters of `A-Z a-z 0-9 _ -` |
| `agent_id` | `agent` | The agent | 1 to 128 characters of `A-Z a-z 0-9 _ -` |
| `parent_id` | `task_id` | The task at the platform | 1 to 128 characters of `A-Z a-z 0-9 _ -` |
| `kind` | | The kind of the task | See the next table |

| Platform | Kinds | `workspace_id` |
|---|---|---|
| `local` | `task` | only `local` |
| `multica` | `issue`, `chat`, `autopilot`, `task` | not `local`, `probe`, `signin` or `macos` |
| All others | `task`, `session`, `job` | |

A request can use one of the two names of a field. Two different values for one
field give `400`. All answers have the first name, so an old client reads
them.

A key with no `platform` is from an old client. It gets `local` when
`workspace_id` is `local`, and `multica` in all other cases. For the platform
`multica` the broker also takes `agent_name` and `external_run_id` from the
environment values `MULTICA_AGENT_NAME` and `MULTICA_TASK_ID` when the request
does not have them (`wire.RunRequest.FillLegacy`). A new client sends the
fields.

The key ID is the first 16 hexadecimal characters of a SHA-256. The portal and
the logs show it. The text of the hash is:

| Platform | Text |
|---|---|
| `local`, `multica` | `v1\|<workspace_id>\|<agent_id>\|<kind>\|<parent_id>` |
| All others | `v2\|<platform>\|<workspace_id>\|<agent_id>\|<kind>\|<parent_id>` |

What the platform and the kind change:

| Kind | Clean-up (`gc.go`, `GC.tickKey`) | Other |
|---|---|---|
| A kind with no `task_state` in the [manifest](#the-manifest), and all tasks of `local` | The sandbox and its home are deleted after 24 hours with no run. | Can send macOS jobs. A wake-up needs `async_wake`. |
| A kind with `task_state`, for example `issue` of Multica | The sandbox and its home are deleted when the platform says that the task is closed. While the platform is [off](#away-and-off), they are deleted after 24 hours with no run, but never earlier than 24 hours after it went off. While the platform is away, or gives no state of the task, they are not deleted, only paused. | The same |

For all kinds: a sandbox with no run for 30 minutes is paused, and the next
run resumes it. A sandbox is also deleted when all its work folders below
`/work/ws` are gone.

The kinds `build`, `probe`, `signin` and `mac_check` and the platform
`groundcrew` are for the broker only. A request with one of them gets `400`. The check of a Mac (`macos`, `macos`,
`mac_check`, the name of the Mac) uses the last one for its macOS jobs.

#### The paths

Code: `sandbox/internal/broker/mounts.go` (`MountsFor`).

The broker takes `cwd` and each entry of `paths`. For each one it finds the
folder to mount in the sandbox. The folder has the same path there. Each
platform has its own folders, and no path into those of another one:

| Platform of the key | The path is below | The sandbox gets |
|---|---|---|
| `local` | `/work/ws/local/<task>/...` | `/work/ws/local/<task>` |
| `multica` | `/work/ws/<a>/<b>/...`, where `<a>` is not `local` and does not start with `p-` | `/work/ws/<a>/<b>` |
| `local`, `multica` | `/work/claude/<agent>/...` | `/work/claude/<agent>` |
| All others | `/work/ws/p-<platform>/<key ID>/...` | `/work/ws/p-<platform>/<key ID>` |

Rules:

- A path must be absolute.
- A path that is not below a folder of its platform gets `400`.
- The broker resolves symbolic links in the part of the path that exists. If
  the result is outside the folder to mount, the request gets `400`.
- The adapter must make the folders before the request. The broker does not
  make them. The owner of the folders must be user 1000, the user of the
  sandbox.
- `/work` is the default work root (`--work-root`). The work volume is
  `groundcrew-work`.

The sandbox also gets a home folder at `/home/sandbox`. It is one folder for
each key, in the volume `groundcrew-key-homes`. The adapter does not name it.

If a later run of the same key names a new folder, and the sandbox has no
run, the broker deletes the sandbox and makes a new one with all folders. If
the sandbox has a run, the new run gets a second sandbox for that key (with
the same home), and the broker deletes it when the run ends.

#### The environment

Code: `sandbox/internal/envpolicy/envpolicy.go`, `manager.go`
(`Manager.envFileFor`, `Manager.startRun`).

- A name must match `^[A-Za-z_][A-Za-z0-9_]*$`. A different name gets `400`.
- The broker **drops** the names in the next table and gives no error.
- All other names go to the program.

| Dropped from the request | Reason |
|---|---|
| `PATH`, `HOME`, `TMPDIR`, `TMP`, `TEMP`, `USER`, `SHELL`, `PWD`, `OLDPWD`, `HOSTNAME`, `BASH_ENV`, `ENV` | They belong to the computer of the adapter. |
| `EXECD_ACCESS_TOKEN` | The token of the control program in the sandbox. |
| `BROKER_URL`, `GC_TOKEN_FILE` | Settings of the adapter. |
| `CLAUDE_CODE_OAUTH_TOKEN`, `GH_TOKEN` | The broker sets them from its own files. |
| `MULTICA_SERVER_URL`, `MULTICA_CLAUDE_PATH`, `MULTICA_WORKSPACES_ROOT`, `MULTICA_TASK_ENV_FILE`, `MULTICA_ANTIGRAVITY_PATH`, `MULTICA_GROK_PATH` | Settings of the Multica daemon. |
| `GROK_AUTH_PATH`, `GROK_HOME` | Paths of the Grok sign-in. |
| Each name that starts with `LD_`, `DYLD_` or `MULTICA_DAEMON_` | |
| Each telemetry name in `envpolicy.TelemetryOff` (for example `DO_NOT_TRACK`, `DISABLE_TELEMETRY`, `DISABLE_AUTOUPDATER`) | The broker sets them to "off". A request cannot change them. |

The broker adds these values:

| Name | When | Value |
|---|---|---|
| The telemetry names in `envpolicy.TelemetryOff` | Always | Telemetry and automatic updates off |
| `CLAUDE_CODE_OAUTH_TOKEN` | `program` is `claude` | The Claude token of the owner |
| `CODEX_REFRESH_TOKEN_URL_OVERRIDE` | `program` is `codex` | `http://127.0.0.1:9/`, so that Codex in the sandbox cannot refresh the sign-in |
| The variable `relay.to` of the manifest | The platform of the key has an adapter with a [`relay`](#the-manifest), and it is not off | The value of the variable `relay.from` of the broker |
| `GH_TOKEN` | A GitHub token file is there | The token, or the placeholder `gc-github-proxy` when the GitHub proxy is on for this run |
| `GC_JOBS_URL`, `GC_JOBS_TOKEN` | `--jobs-url` is set (it is, in `compose.yml`) | The address and the token of the [sandbox API](#sandbox-api). Each run gets them, also a run of an agent that cannot send macOS jobs. |
| `GC_GH_PROXY`, `GC_GH_CA`, `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_0`, `GIT_CONFIG_VALUE_0`, `GIT_CONFIG_KEY_1`, `GIT_CONFIG_VALUE_1` | The GitHub proxy is on for this run and a GitHub token file is there | See [GitHub proxy](#github-proxy) |
| `GIT_CONFIG_SYSTEM` | Always | `/home/sandbox/.gc/gitconfig`, see [The author of the commits](#the-author-of-the-commits) |

The broker reads no request value of the environment, but the two of an
[old client](#the-key). It selects the GitHub token file with the `agent_name` of
the request. It looks for the file in this sequence and uses the first one that is
there and not empty (`Manager.ghToken`):

1. `secrets/gh_pat_<name>`, with the `agent_name` of the request;
2. `secrets/gh_pat_<name>`, with the `agent_id` of the key;
3. `secrets/gh_pat`, the shared token.

In the file name, the name is in lower case, and each group of other
characters than `a-z 0-9` becomes `-`. The list of agents for macOS jobs
reads the same two names. For a platform that is not `local` or `multica`, the
two files are `secrets/gh_pat_<platform>.<name>`: see
[the names of agents](#the-names-of-agents).

The Codex, Grok and Antigravity sign-ins are not environment values. The
broker writes a sign-in file into the home folder of the sandbox
(`login.go`, `Manager.installLogin`).

#### The author of the commits

Code: `sandbox/internal/broker/gitidentity.go`.

An agent can clone a repository itself. `git commit` and `git rebase` work there with no
setup: the broker writes a git config for each run, and `GIT_CONFIG_SYSTEM` names it. It has
the identity of the code account of the repository: the author of the GitHub App, or the
GitHub user of the token, with the noreply address of GitHub.

- With more than one account, `git` selects the identity by the addresses of the remotes
  (`includeIf "hasconfig:remote.*.url:..."`, git 2.36 or newer). The strongest first: the
  account that the owner selected for the repository; the account of the owner of the
  repository; an account with a token whose list at GitHub has the repository (the broker
  knows the first 20 names). For each other repository, and with no remote, it is the
  first account.
- The broker does not ask GitHub for this at the start of a run. So with two accounts for
  one repository, the author can be a different one than the account that pushes.
- With no GitHub proxy, the run has the token of one account, and only its identity.
- With no account, or when the broker does not know the user yet, the author is
  `Groundcrew <groundcrew@localhost>`.
- It is the weakest config of `git`. A name in the repository, in `~/.gitconfig`, in
  `/etc/gitconfig` or in `GIT_AUTHOR_NAME` wins, and the broker changes none of them.

The files have only names and addresses: no token, and no right to push.

#### The names of agents

Code: `sandbox/internal/broker/rights.go`.

The lists of the owner (`GC_CONNECTOR_AGENTS`, the agents of a Mac, ...) and the
token files name agents. The entry for an agent depends on its platform:

| Platform | In a list | Token file |
|---|---|---|
| `local`, `multica` | `mia` | `gh_pat_mia` |
| All others, for example `acme` | `acme/mia` | `gh_pat_acme.mia` |

So an adapter cannot get the rights of an agent of a different platform with its
name. The word `all` and the file `gh_pat` are for the agents of all platforms.

#### Answers

| Status | Body | When |
|---|---|---|
| `201` | `{"run_id":"<32 hex>"}` (with `"task_tool":true` when requested and supported) | The run is ready. Open the stream now. |
| `400` | Text | The body is not JSON; a key field is not correct; a path is not correct; the program is not known; an environment name is not correct. |
| `400` | Text | The manifest of the platform does not have the kind of the key. |
| `401` | `unauthorized` | The token is wrong or missing. |
| `403` | Text | The token is not for the platform of the key. |
| `409` | Text | The program has no sign-in, or its sign-in ended. No run started. |
| `429` | JSON, see below | The program is at its usage limit. No run started. |
| `500` | `start run: <cause>` | All other faults. Examples: OpenSandbox did not make the sandbox; a file upload into the sandbox failed. |

The text of a `409` has the step for the owner (`NoSignInError`,
`writeStarted`):

- No sign-in: `<program>: no sign-in. Open the portal, page "Sign-ins and
  usage", and connect <program>.`
- The provider refused to renew a sign-in: `<program>: the sign-in
  ended. Open the portal, page "Sign-ins and usage", and connect <program>
  again.`

An adapter must not try again after a `409`: the owner must sign in first.

The `POST` can take minutes: the broker makes or resumes the sandbox before
it answers. The `groundcrew` command waits 5 minutes at most
(`runclient.PostTimeout`).

After `201` the adapter must open the stream in 2 minutes
(`Config.TakeTimeout`). If not, the broker ends the run.

#### The `429` answer: usage limit

```http
HTTP/1.1 429 Too Many Requests
Content-Type: application/json
Retry-After: 4012

{"code":"LIMIT","program":"claude","until":"2026-12-14T07:21:00Z","reason":"claude rate_limit_event rejected","guess":false,"error":"claude is at its usage limit until 2026-12-14T07:21:00Z; the task waits and can run again then"}
```

| Field | Meaning |
|---|---|
| `code` | Always `LIMIT` |
| `program` | The program that is at its limit |
| `until` | The time when the broker permits a new run (RFC 3339, UTC) |
| `reason` | The text that the program or the provider gave. It can be empty. |
| `guess` | `true`: the provider gave no reset time. `until` is only the time when the broker permits runs again (15 minutes after the limit). |
| `error` | One text for a person. With `no_wait`, it does not say that the task waits. |

The header `Retry-After` has the seconds until `until`, plus 1.

The broker makes this check before it looks at the key, the paths and the
environment. It makes the check only when `program` is a known program.

#### Example

Run it in a container on the compose network (the port is not published).

```sh
curl -sS -X POST http://broker:8090/v1/runs \
  -H "X-GC-Token: $(cat /run/gc-cli/broker_token)" \
  -H "Content-Type: application/json" \
  -d '{"key":{"workspace_id":"local","agent_id":"claude","kind":"task","parent_id":"demo1"},
       "program":"claude",
       "argv":["-p","--dangerously-skip-permissions","--","Say hello"],
       "env":{"CLAUDE_CONFIG_DIR":"/work/claude/claude"},
       "cwd":"/work/ws/local/demo1",
       "paths":["/work/ws/local/demo1","/work/claude/claude"]}'
```

The answer is `{"run_id":"..."}`. `curl` cannot read the stream; use a
WebSocket client for the next step.

### `GET /v1/runs/{id}/stream`

This is a WebSocket. Send the header `X-GC-Token` in the opening request,
and offer the subprotocol `gc-run.v1` (`wire.Subprotocol`).

| Status before the upgrade | When |
|---|---|
| `401` | The token is wrong or missing. |
| `404` `unknown run` | The run ID is not known, the stream was opened before, or the run ended. |

A run has **one** stream. The program starts when the stream opens. If the
upgrade fails, the run ends and the adapter must send a new `POST`.

#### Frames from the adapter to the broker

| Frame | Content | Meaning |
|---|---|---|
| Binary | Byte `0x00`, then data | Input for the program (stdin) |
| Text | `{"type":"stdin_close"}` | The input is at its end (EOF) |
| Text | `{"type":"signal","signal":"SIGTERM"}` | Send a signal to the program. The `groundcrew` command sends `SIGINT` and `SIGTERM`. |

The broker drops a binary frame that does not start with `0x00`. It passes
each text frame on to the control program in the sandbox (execd of
OpenSandbox) and does not check it.

#### Frames from the broker to the adapter

| Frame | Content | Meaning |
|---|---|---|
| Binary | Byte `0x01`, then data | Output of the program (stdout) |
| Binary | Byte `0x02`, then data | Error output of the program (stderr) |
| Text | `{"type":"limit","data":"<RFC 3339 time>","error":"<reason>"}` | The run stopped at a usage limit. It comes directly before `exit`. `data` is the time when the limit ends. With `"guess":true` the provider gave no time, and `data` is only the time when the broker permits runs again. |
| Text | `{"type":"exit","exit_code":<number>}` | The program ended. This is the last frame; the broker then closes the WebSocket. |
| Text | `{"type":"error","code":"<CODE>","error":"<text>"}` | A fault. See the next table. |

The prefix `0x03` (`wire.Replay`) is only between the broker and execd. The
broker changes such a frame into a `0x01` frame.

| `code` of an `error` frame | Meaning | An `exit` frame comes after it |
|---|---|---|
| `EXECD_START` | The broker could not start the program in the sandbox. | No. The broker closes the WebSocket. |
| `EXECD_GONE` | The connection to the sandbox closed before the program ended. | No |
| `CACHE_THRASH` | Only for `claude`: the broker stopped the run because the prompt cache was made again and again (`cacheguard.go`). | No |
| `OWNER_STOPPED` | The owner stopped the run in the portal. The adapter must close the WebSocket. If it does not, the broker closes it after 5 seconds. | No |
| A code that starts with `STDIN_` | It comes from execd: a write to stdin failed, usually because the program ended. Ignore it and wait for `exit`. (The list of execd codes: not verified.) | Yes |

When the adapter closes the WebSocket before `exit`, the broker sends
`SIGTERM` to the program. If the program does not end in 15 seconds, the
broker sends `SIGKILL` (`Server.relay`).

#### A stream that can break: `gc-run.v2`

The `groundcrew` command and `claude-shim` use the subprotocol `gc-run.v2`
(`wire.Subprotocol2`). Its program does not end with the WebSocket, so a run
continues while the broker is replaced. The frames are the same, with these
differences:

- The URL has the output that the adapter has: `?stdout=<bytes>&stderr=<bytes>`.
  After a break the adapter opens the same URL again with its new numbers, each
  second for 10 minutes at most, and gets the output from there.
- The first frame of the broker is `{"type":"connected","stdout":N,"stderr":N,"stdin":N}`.
  `stdin` is the input that the program has. The adapter sends its input from
  there.
- An input frame is the byte `0x00`, the position of the data in the input
  (8 bytes, big endian), then the data. `stdin_close` has the length of the
  input in `stdin`. The broker confirms input with `{"type":"stdin_ack","stdin":N}`.
- The adapter confirms its output with `{"type":"ack","stdout":N,"stderr":N}`.
  The sandbox keeps the output that is not confirmed. At 8 MB the program waits.
- The adapter confirms the `exit` frame with `{"type":"exit_ack"}`.
- `404` says that the run is not known, `410` that it ended, `502` that the
  sandbox does not answer now.

When does the program of a run stop with no adapter?

| Case | The broker stops the program |
|---|---|
| The adapter sent a `signal` and then left | At once |
| `DELETE /v1/runs/{id}` | At once |
| `claude-shim` left with no signal | After 30 seconds |
| `claude-shim` does not come back after a start of the broker | After 2 minutes |
| An adapter of `gc-adapter.v1` left, or does not come back | After 1 hour, because an adapter with a fault starts again and takes its runs. When it told the broker that the platform is `off`: as for `claude-shim` |

Multica kills `claude-shim` 5 seconds after it cancels a task. When the broker is
away at that time, `claude-shim` leaves a small process that sends the `DELETE`
as soon as the broker is back (10 minutes at most).

Multica ends Grok in a different way: it closes the input after the answer and kills
`grok-shim` at once. So each Grok run has a guard, a small process next to the shim. When
the shim is killed, the guard connects to the stream as the client of the run and sends
`stdin_close`. Grok then ends by itself. When it did not end after 5 seconds, the guard
sends the `DELETE`.

### Wait and run again

Code: `sandbox/internal/broker/limits.go` (`LimitService`).

The broker does not move a task to a different program. When a subscription
is at its usage limit, the task waits and runs again. A run with `no_wait`
(each [task](#tasks) of the broker) does not wait: it fails, and the person
continues it after the reset.

1. The broker reads the output of each run (`ratelimit_watch.go`). When the
   output shows a usage limit, and the run ends with an error, the broker
   records a **block** for that program and sends the `limit` frame.
2. The end time of the block is: the reset time that the program gave; if
   there is none, the reset time from the usage data of the account; if
   there is none, 15 minutes from now.
   A window that is not full does not make the block longer.
3. During the block, each `POST /v1/runs` for that program gets `429`.
   Runs that are in progress continue.
4. The block ends when: the time is over (the broker looks each 30
   seconds); or the usage data shows that the program can work again (the
   broker asks each 15 minutes at most, only for a block with more than 15
   minutes left); or the owner selects "Run now" or "Permit runs now" in the portal
   (`POST /api/limits/{program}/release`).
5. The block and the list of tasks that wait are in the file
   `/work/home/.limits/state.json`. They stay through a restart of the
   broker.

What the caller does: it waits until `until` and sends the request again. For a kind
with `async_wake` in the [manifest](#the-manifest), it must not wait: the broker sends
the event `limit.reset` when the block ends, 6 times in 24 hours for a task at most.

While a task waits for this event, each new run of it is refused also. When the kind
has `cancel_run`, the first refused run fails at the platform, and the broker takes
each later one back with the call `run.cancel`. So the platform does not show a failure
for each of them.

After a `limit` frame, the work folder and the session of the program are
still there. The `groundcrew` command starts the next run with "continue"
arguments (`claude --continue`, `codex exec resume --last`).

### `POST /v1/probes`

A probe lists the models of a program. It runs in a probe sandbox with the
sign-in of the program, no work folder and no GitHub token
(`probe.go`, `Manager.StartProbe`).

Body, at most 64 KiB (`wire.ProbeRequest`):

```json
{"program": "agy", "argv": ["models"]}
```

The broker accepts exactly two requests (`wire.ProbeArgvOK`):

| `program` | `argv` |
|---|---|
| `agy` | `["models"]` |
| `grok` | `["--no-auto-update", "agent", "--always-approve", "stdio"]` |

Answers: `201` with `{"run_id":"..."}`, then the same stream as for a run;
`400` `not a model probe: ...`; `401`; `409` when the program has no
sign-in (the same text as for a run); `500` `start probe: <cause>`. The start
continues for 2 minutes at most when the caller goes away.

### Tasks

Code: `tasks_api.go`, `pageruns.go`.

A **task** is one conversation with Claude Code or Codex. Each run of the task
continues it. The broker makes the folders, the key and the arguments, and
reads the output itself, so the caller does not open a stream. The portal has
the same routes below `/api` (see [Routes of the tasks](#routes-of-the-tasks));
the page Tasks and the `groundcrew` command show the same tasks.

The sandbox gets the pushed code from GitHub, not the files on the computer of
the caller (see [The repository](#the-repository)).

| Method | Path | Answer |
|---|---|---|
| `GET` | `/v1/tasks` | `200` with `{"tasks":[<view>...]}`, the newest start first. `output` is empty. |
| `GET` | `/v1/tasks/{task}?after=N` | `200` with the view; `output` has the lines from line `N`+1. Without `after`, all lines that the broker keeps. `400` when `after` is not a number of 0 or more; `404` when the task is not known. |
| `POST` | `/v1/tasks` | Starts a run. `201` with the view. It does not wait for the end of the run. |
| `POST` | `/v1/tasks/{task}/stop` | Stops the active run. `204`, also when no run is active; `404` when the task is not known. |

The body of `POST /v1/tasks`, at most 1 MiB:

```json
{"program":"claude","prompt":"...","repo":"owner/name","ref":"main","task":"","continue":false}
```

| Field | Meaning |
|---|---|
| `program` | `claude` or `codex`. A continue does not use it. |
| `prompt` | The text for the program: 1 to 20,000 characters |
| `repo`, `ref` | Optional. The [repository](#the-repository) and its branch, tag or commit. A `ref` needs a `repo`. A continue does not use them, but a bad value gets `400`. |
| `task` | The task ID: 1 to 64 characters of `A-Z a-z 0-9 _ -`. For a new task it is empty (the broker makes an ID) or an ID that no task has. |
| `continue` | `true`: one more run of the task `task`, with the program and the repository of its first run |

| Status | When |
|---|---|
| `400` | The body is not correct; the program, the prompt, the repository, the `ref` or the task ID is not correct; or a new task has the ID of an old one |
| `404` | `continue` for a task that is not known |
| `409` | `This task runs now.`: a run of the task is active. `Connect Claude Code on the Setup page first.` (or `Codex`): the program has no good sign-in. `The broker must first delete the old sandbox of this task. ...`: see below. |

When the broker stops, the programs of the active tasks continue in their
sandboxes. The next broker finds them in its run list and continues the tasks
(`pageruns_resume.go`). It also continues them after a hard stop. When it cannot
find the run of a task again, the task is `failed`, and the broker deletes the
sandbox of that task in the background (`pageruns_lost.go`,
`PageRuns.CleanUp`): the program could still run there. The broker does the same
when the connection to the sandbox breaks and does not come back, and when a stop
does not end the program. Until the sandbox is gone, a continue of the task gets
`409`. The home and the work folder stay.

Each task has its own config folder in its work folder:
`/work/ws/local/<task>/.claude-home` or `.codex-home`. A Claude task of an older
broker used a folder that all Claude tasks shared. The broker deletes its old
sandbox in the same way. When such a task continues, the program starts a new
conversation with the files of the task, and `output` has a line that says so.

The view:

| Field | Content |
|---|---|
| `task`, `program`, `agent`, `repo`, `ref` | The values of the task |
| `prompt` | The prompt of the last run, with no secret values. For a run from the page of an artifact: only the words of the person |
| `from` | Who started the last run: `command` (run API), `page` (portal) or `artifact` (the page of an artifact) |
| `state` | `running`, `done` (exit code 0) or `failed` |
| `stopping` | `true`: a stop is in progress, and the program did not end yet |
| `started`, `ended`, `seconds` | The times of the last run. `ended` is not there while it runs. |
| `exit_code` | `null` when there is no exit code |
| `error` | Why the run failed, for example `The broker stopped.` or a usage limit with the time of the reset. A task does not wait at a usage limit. |
| `runs` | The number of runs of the task |
| `output` | Output lines of all runs, with no secret values. A line with more than 4000 characters is cut and ends with `…`; a URL is cut only after a slash. A line `--- <prompt> ---` is before each run that continues the task. |
| `first_line` | The number of the first entry of `output`, counted from 1 over all runs |
| `lines` | The number of complete lines |

An entry of `output` with a number more than `lines` is a line with no end
yet. Read it again: ask with `after` = `lines`.

The broker keeps the last 50 tasks, and of each task the last 2000 lines, 1 MiB
at most. The history file (`--tasks-file`) keeps the last 200 lines, 64 KiB at
most, so only these are there after a start of the broker. An older task gets
`404`.

### `POST /v1/client`

The `groundcrew` command tells the broker its versions. The body:

```json
{"cli":"<version>","skill":"<installed version, or empty>","skill_current":"<version>"}
```

Each value has at most 40 characters of `A-Z a-z 0-9 . _ -`. The broker keeps
the report and its time in the onboarding file, and `GET /api/onboarding`
shows it in `client`. `204`, or `400`.

### Adapters of task platforms: `gc-adapter.v1`

Code: `sandbox/internal/adapter` (the types, and a client for an adapter in
Go), `sandbox/internal/broker/adapters.go`, `adapter_queue.go`,
`adapter_remote.go`.

A task platform has the tasks of the owner: an issue tracker, a chat. Its adapter is a
program in its own container. The adapter opens all connections: it reads one stream
from the broker, and it sends its answers with new requests. So it has no open port.

#### The manifest

`adapters/<platform>/manifest.json` is a file of the installation. The broker
reads it at its start. So the broker knows the platform also when the adapter does not
run, and an adapter cannot give itself more rights.

```json
{
  "protocol": "gc-adapter.v1",
  "platform": "acme",
  "title": "Acme Issues",
  "kinds": {
    "task": ["task_state", "async_wake", "human_reply", "cancel_run", "transcript"]
  }
}
```

| Field | Meaning |
|---|---|
| `protocol` | Always `gc-adapter.v1` |
| `platform` | The name of the folder. It is the `platform` of each key: a small letter, then small letters, digits and `-`, 32 characters at most. Not `local`, `groundcrew`, or a platform that is in the broker. |
| `title` | The name for a person, 40 characters at most |
| `kinds` | The kinds of tasks (`task`, `session`, `job`), each with its capabilities. A run with a different kind is refused. |
| `relay` | Optional: `{"from":"GC_ACME_URL","to":"ACME_URL"}`. The program in a sandbox can then reach one address of the platform, for example with a command-line tool. `from` is a variable `GC_...` of the broker with the address (`compose.yml` of the adapter sets it), and `to` is the variable of each run that gets it. Only the sandboxes of this platform can reach the address. |
| `tools` | Optional boolean. When `true`, the broker mounts the volume `groundcrew-tools-<platform>` read-only at `/opt/gc-tools` in each sandbox of this platform (`/opt/gc-tools/bin` is last in `PATH`). The adapter fills `/tools/bin/` in this volume at its start. |

| Capability | What the platform does | With no such capability |
|---|---|---|
| `task_state` | It tells if a task is open. The sandbox of an open task stays, and the one of a closed task goes away. | The sandbox goes away after 24 hours with no run. |
| `async_wake` | It starts the agent of a task again when it gets an event. | A job of the agent can take only as long as its command `macos-run` waits. |
| `human_reply` | It tells if a person answered on the task. | The agent does not get a stop after some failures of a test. |
| `cancel_run` | It takes back a run that the broker refused because of a usage limit. | The run fails at the platform. |
| `transcript` | It has the runs of a task and their steps, for the page Tasks of the portal. | The page Tasks does not show the task. |

A manifest that is not good is not used, and the log has the cause. A field that is
not in this table is a fault.

#### Away and off

- **Away**: the adapter has no stream. The broker keeps all sandboxes of the
  platform, and the events wait on the disk. A platform with no token or no
  manifest is also away.
- **Off**: the person took the connection to the platform away. Only the adapter
  can say this, with `PUT /v1/adapters/{platform}/off`. Then a sandbox goes away
  after 24 hours with no run. Do not use it for a fault of the platform.

#### Routes

Each route needs the platform token.

| Method | Path | Body | Answer |
|---|---|---|---|
| `GET` | `/v1/adapters/{platform}/stream` | | `200`, server-sent events, header `X-Groundcrew-Features: task-tool`. See below. |
| `POST` | `/v1/adapters/{platform}/ack` | `{"ids":["..."]}` | `204`, also for an ID that is not there |
| `POST` | `/v1/adapters/{platform}/calls/{id}` | An answer | `204`; `404` when the broker does not wait for it any more |
| `PUT` | `/v1/adapters/{platform}/off` | `{"off":true}` or `{"off":false}` | `204` |
| `GET` | `/v1/adapters/{platform}/files/{id}` | | `200`, file bytes uploaded by a run of this platform (`id`: 32 lowercase hex); `404` when missing or of another platform |
| `PUT` | `/v1/adapters/{platform}/files/{id}` | File bytes (50 MB at most) | `204` (stage a file before answering `task.tool`); `413` when too large or too many staged files |

`404` also tells that the platform has no good manifest.

#### The key of an adapter

`GET /v1/adapters/{platform}/key` gives `{"key":"<64 hexadecimal characters>","seal":true}`: the
key for the tokens that the adapter keeps on its volume. It is in the secret store, one for each
platform, and the adapter keeps it only in memory.

- `seal` is `false` until the keys of Groundcrew left the disk. The adapter then writes plain
  files, as an older version does, because that version can come back. When `seal` is
  `true`, the adapter encrypts its files (`internal/seal`, AES-256-GCM, bound to the name of the file).
- `423`: the secret store is locked. The adapter asks again.
- `404`: an older broker, which has no such key.

#### The stream

There is one stream for each platform. A new one ends the old one. Each frame has
an `event:` line and one `data:` line with JSON.

| Frame | Data | What the adapter does |
|---|---|---|
| `ping` | `{}` | Nothing. It comes at the start and then each 20 seconds. With no frame for 60 seconds, connect again. |
| `skills` | `{}` | The tool skills of the broker may have changed. Ask `POST /v1/skills/render` again. It comes at the start of the stream and after each change of tools; no ID and no ack. |
| `event` | An event | Start the agent of the task, then send the ack |
| `call` | A question of the broker | Send the answer |

```
event: event
data: {"id":"4f0c...","type":"jobs.completed","at":"2026-12-26T09:00:00Z","key":{"platform":"acme","scope":"42","agent":"mia","kind":"task","task_id":"7"},"text":"The macOS jobs of this task ended. ..."}

event: call
data: {"id":"9b1e...","method":"task.state","params":{"key":{"platform":"acme","scope":"42","agent":"mia","kind":"task","task_id":"7"}}}
```

#### Events

| Type | When |
|---|---|
| `jobs.completed` | All macOS jobs and Linux jobs of the task ended, or one failed some minutes ago and others did not end (docs/macos.md, "When the agent wakes up"). A task can get more than one, each with different jobs |
| `limit.reset` | The program of the task was at its usage limit and can run again |
| `artifact.commented` | A person wrote a comment on a page of the task |

- `text` is the instruction for the agent. Give it to the agent as the prompt or as a
  comment.
- An event stays on the disk of the broker until its ack. The broker sends all open
  events again at the start of each stream, in their order. So **an event can come more
  than one time**: use its `id` to do it one time.
- Send the ack only after the platform has the event. One event with no ack does not
  hold the others.
- The broker keeps 1000 events and 14 days for each platform. Then the oldest go away,
  with a line in the log.

#### Calls

The answer is `{"result":{...}}`, or `{"error":"<text for the log>"}`. The broker waits
10 seconds (`task.runs` and `task.steps`: 30 seconds, `page.action` and `task.tool`: 60 seconds). An answer has
1 MiB at most (`task.runs` and `task.steps`: 32 MiB).

| Method | Parameters | Result | Needs |
|---|---|---|---|
| `task.state` | `key` | `{"state":"open"}` or `{"state":"closed"}` | `task_state` |
| `task.replied` | `key`, `since` | `{"replied":true}` when a person answered on the task after this time | `human_reply` |
| `task.labels` | `keys`, 100 at most | `{"labels":[...]}`, one for each key in the same order: `name`, `title`, `status`, `url`, `agent`, `scope`; each field is optional | |
| `task.runs` | `key` | A task: `label`, `runs` (the newest first), `work_dirs` (folders of its runs below `/work/ws/p-<platform>/`; the page shows the results of the jobs there) | `transcript` |
| `task.steps` | `key`, `run`, `after` | `{"steps":[...],"last":7}`: the steps with a number that is higher than `after` | `transcript` |
| `run.cancel` | `key`, `external_run_id` | `{}` | `cancel_run` |
| `page.view` | `runs` (the active runs of the platform), `first_task` | The [cards](#the-cards-of-a-platform) of the platform; `{}` when it has none | |
| `page.action` | `card`, `action`, `rev`, `fields`, `runs`, `force` | `text` after a good action, or `error` (with `field`) for a refusal, or `stale` | |
| `task.tool` | `key`, `external_run_id`, `request_id`, `op`, `task`, `args`, `files` | `result` (JSON), `refused` (one sentence for the agent), `files` (staged with `PUT .../files/{id}` before the answer). Answer `{"error":"unsupported"}` when not implemented | Runs with `task_tool` |

#### The cards of a platform

With `page.view`, the owner sets a platform up in the portal, and the adapter needs no settings file.
The portal draws each card as a step on the page Setup. A card with fields is also on the page Settings, part "Task platforms".
The adapter keeps the values in its own volume.

```json
{"cards": [{"id": "connect", "title": "Connect to Acme", "who": "person", "state": "todo",
  "lines": [{"text": "Make a token on this page.", "kind": "step"}, {"text": "Tokens", "url": "https://acme.example/tokens"}],
  "fields": [{"id": "token", "label": "Token", "secret": true}],
  "actions": [{"id": "save", "text": "Connect", "look": "main", "form": true}]}],
 "agents": [{"id": "mia", "name": "Mia"}]}
```

- `who` is `person` or `groundcrew`. `state` is `todo`, `running`, `done`, `failed` or `skipped`.
- An action with `form` sends the fields of its card. The broker asks the owner before an action with
  `confirm`, and before one with `ends_runs` while runs are active. It sends `force` when the owner agreed.
- The value of a field with `secret` never goes to the portal. A field with `check` is a check box (`"true"` or `"false"`).
- `rev` goes back with an action. When it is old, answer with `stale`, and the owner sees the new card.
- `agents` are the agents that the owner can select in the lists of the portal. Each one has `id` (as `agent` in the key of a run), `name`, `scope` (the name of the workspace) and `scope_id` (as `scope` in the key). With `scope_id`, the owner can give a service to all agents of a workspace.
- The broker reads the page when somebody looks at the portal, each 2 seconds at most. So
  `page.view` must be fast: do not ask your platform in it.

The type is `Page` in `sandbox/internal/adapter/page.go`, with the limits of each list and text.

#### Tool skills

The broker writes the skills of the tools into the sandbox at each run, into the folder
where the program looks for skills: `skills_dir` of [the run](#post-v1runs), or
the folder of the program in its config folder. It changes only a `SKILL.md` with the mark
of Groundcrew, its last line. So an adapter has nothing to do.

`POST /v1/skills/render` gives the same skills as texts, for a platform that must show
them. The token determines the platform. The body has at most 500 agents:

```json
{"agents": [{"scope": "42", "agent": "mia", "name": "Mia"}]}
```

`scope` and `agent` must match `key.ValidID`. `name` is optional. The answer:

```json
{
  "version": "1a2b3c4",
  "skills": {"usage": {"description": "...", "content": "..."}},
  "agents": [["usage", "macos-run"]]
}
```

`skills` has each skill that at least one of the agents gets. `agents` gives the
skill names for each agent in the order of the request. Errors: `401` with no
good platform token, `400` for a bad body, a bad ID or more than 500 agents.

In Go, `adapter.Client.Skills` calls this route, and `adapter.Client.SkillsChanged`
runs when the stream gets a `skills` frame.

The broker deletes the work of a task only after the answer `closed`. When the adapter
cannot tell the state, it must answer with an error, not with a state. The broker then keeps all.

The types are in `sandbox/internal/adapter/protocol.go`. An adapter in Go uses the client in
the same folder:

```go
c := &adapter.Client{
	URL: "http://broker:8090", Platform: "acme", Token: readToken,
	Event: startAgent, // nil sends the ack; an error tries it again
	Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskStateMethod: adapter.Method(taskState),
	},
}
err := c.Run(ctx)
```

### `GET /healthz`

No token. The answer is `200` with the text `ok`. The health check of the
container uses it (`sandbox-broker health`).

---

## Sandbox API

Code: `sandbox/internal/broker/jobs_api.go` (`SandboxAPI`, `JobsHandler`),
`webfetch.go`, `connector.go`, `ghproxy.go`, `audio.go`, `mobbin.go`.

### Who calls it and where it listens

Programs in a sandbox call it. A sandbox has no route to the compose network.
The broker listens on port 8091. The `relay` service of `compose.yml`
listens on the gateway address of the Docker default bridge, port 18081, and
passes each TCP connection to `broker:8091`. The network rules of each
sandbox permit that address and port.

In the sandbox, the address is in `GC_JOBS_URL` and the token is in
`GC_JOBS_TOKEN`. The tools in the sandbox image use them: `web-fetch`,
`macos-run`, `audio-mcp`, `mobbin-mcp`.

### Authentication

Each request has `Authorization: Bearer $GC_JOBS_TOKEN`.

- The broker makes one token for each run (64 hexadecimal characters,
  `JobService.Grant`).
- The token is good until the run ends (`Manager.EndRun`), or until the
  broker stops. The tokens are only in the memory of the broker. A macOS job
  continues after a broker stop (docs/macos.md); the run that sent it gets
  its result with the wake-up, or reads `result.json` in the results folder.
- The token says which key the run has. An agent cannot name a different
  key.

A token that is not known gets `401`:
`{"error":"job token not valid (the session ended or the broker restarted)"}`.

Each service has a list of agents (`agent_id` of the key, or `all`). An agent
that is not in the list gets `403`. In `compose.yml`, web fetch, the
connector and the GitHub proxy are on for `all`. Audio and Mobbin are off,
and macOS jobs need a Mac (`docs/macos.md`).

The `403` text says what the owner must do. For the connector and web fetch
it names the setting in `.env`: `the owner must add it to
GC_CONNECTOR_AGENTS in .env`, `... GC_WEBFETCH_AGENTS in .env`. For audio,
Mobbin and test accounts it says `the owner must add its ID to the ...
agents of the broker`. For macOS jobs it names the page Machines of the
portal, and `GC_MACOS_JOB_AGENTS` in `.env`; for Linux jobs the page Machines.
For one service of the connector it names the page Tools of the portal, "Who can use it".

Error answers are JSON: `{"error":"<text>"}`.

### Routes

| Method | Path | Use | On in `compose.yml` |
|---|---|---|---|
| `POST` | `/v1/task/{op}` | Send one `gc-task` operation to the adapter of the run | Runs with `task_tool` |
| `PUT` | `/v1/task/files/{id}` | Upload one file for a `gc-task` operation | Runs with `task_tool` |
| `GET` | `/v1/task/files/{id}` | Download a file returned by a `gc-task` operation | Runs with `task_tool` |
| `POST` | `/v1/webfetch` | Read one public web page | Yes |
| `GET`, `POST` | `/v1/connector/...` | The connector proxy | Yes |
| `POST` | `/v1/artifacts/{tool}` | A tool of Open Artifacts | Yes |
| `CONNECT` | `<host>:443` | The GitHub proxy | Yes |
| `POST` | `/v1/jobs` | Send a macOS job | With a Mac |
| `GET` | `/v1/jobs` | List the jobs of this key | With a Mac |
| `GET` | `/v1/jobs/{id}` | The state of one job | With a Mac |
| `POST` | `/v1/jobs/{id}/cancel` | Cancel a job | With a Mac |
| `POST` | `/v1/audio` | Make audio with ElevenLabs | No |
| `GET` | `/v1/mobbin/tools` | List the Mobbin tools | No |
| `POST` | `/v1/mobbin` | Call one Mobbin tool | No |
| `GET` | `/v1/mobbin/image` | Get one picture of a Mobbin result | No |

### Task tool: `/v1/task/...`

Code: `task_tool.go` (`TaskToolService`).

A run started with `"task_tool": true` reaches its task platform only through
these routes. The broker sends the operation to the adapter of the run's key as
a `task.tool` call, and stores temporary files under `task-files/<run ID>/<in|out>/<id>`
(mode `0600`) in the broker state volume.

| Method | Path | Request | Answer |
|---|---|---|---|
| `POST` | `/v1/task/{op}` | JSON, 1 MiB at most: `{"request_id","task","args","files":[{"id","name"}]}`. `{op}` has 1 to 20 letters `a`-`z`. | `200` `{"result":...,"files":[...]}` |
| `PUT` | `/v1/task/files/{id}[?request=ID]` | File bytes, 50 MB at most. `id` is 32 lowercase hex characters. | `204`. The same `id` with the same content is `204`; different content is `409`. With `?request=<request_id>` the file belongs to that operation. Limit: 20 files and 100 MB for one operation (`413`, see below). |
| `GET` | `/v1/task/files/{id}` | `id` is 32 lowercase hex characters. | `200`, bytes of a file that the adapter gave to this run; `404` otherwise. |

| Status | When |
|---|---|
| `400` | Bad `{op}`, bad file `id`, bad `request_id`, bad JSON, or more than 20 `files` |
| `401` | Run token is not valid or the run ended |
| `404` | The run has no `task_tool` (`"This task has no task platform tool."`), or the output file is not there for this run |
| `409` | The adapter refused the operation (`refused`), or does not support `task.tool` (`"This task platform cannot do this here."`), or a `PUT` reused a file `id` with different content |
| `410` | One or more input files named in `files` are not on disk (`{"error":"...","missing":[...]}`); upload them again |
| `413` | Request body over 1 MiB, file over 50 MB, or more than 20 files / 100 MB for one operation |
| `429` | More than 4 operations at the same time for this run, or a `PUT` while the files of operations that run need the place (`"Wait for the operation that runs."`) |
| `503` | The adapter is away, did not answer in 60 seconds, or the run is in state `"gone"` after a broker restart |

Two concurrent `POST /v1/task/{op}` requests for the same run and `request_id`
make one call to the adapter, and both get its answer. The broker does not keep
answers after the call ends. When an operation ends with `200` or `409`, its
input files are deleted so the run can upload more files; on `503` they stay for
the next try. Unused files expire 10 minutes after their last use.

The limit of 20 files and 100 MB is for one operation, and a run never keeps more
than that on the disk. When there is no place for a new file, the broker deletes the
files of the other operations of the run that do not run now, the oldest first. So the
files of a command that failed or was killed do not stop the next one. An operation that
still needs its files gets `410`, and `gc-task` uploads them again with the same
`request_id`. When an operation is over this limit, the broker deletes all its files.
Uploads with no `request` (an older `gc-task`) count as one operation. The text of a
comment is in `args` and is not a file. `gc-task` checks the limits before the first
upload.

When the run ends, active operations and file transfers stop and the run's file folder
is deleted. After a broker restart, files of runs that continue stay on disk. The
broker logs only the run ID, the operation, the duration and the kind of answer
(no agent text).

### Web fetch: `POST /v1/webfetch`

A sandbox has no route to the public internet. This route is the one way to
read a public page. The broker sends one `GET` with no cookie and no
`Authorization` header.

Request (at most 64 KiB; a field that is not in this table gets `400`):

| Field | Type | Meaning |
|---|---|---|
| `url` | string | `http` or `https`. No user name or password. Port 80 or 443 only. |
| `raw` | boolean | `true`: give the body as it is. `false`: change HTML into text. |
| `max_chars` | number | The most bytes of text in the answer. 0 or more than 65536 means 65536. |

Answer `200`:

| Field | Meaning |
|---|---|
| `url`, `final_url` | The address in the request, and the address after redirects |
| `status` | The HTTP status **of the site**. The answer of the broker is `200` also when the site gives `404`. |
| `content_type`, `title`, `text` | The content |
| `truncated` | `true` when the broker cut the content |
| `remaining` | Fetches that are left for this task |

Limits (`webfetch.go`): the host must have only public addresses (the broker
refuses private, loopback, link-local, CGNAT and other ranges, and it
connects to the address that it checked); 5 redirects, each one checked; 20
seconds; 2 MiB read from the site; 8 fetches at the same time for all runs;
60 fetches for each `workspace_id` + `kind` + `parent_id`. The count is in
memory and starts again when the broker restarts.

| Status | When |
|---|---|
| `400` | The request is not correct, or the address is not permitted (`URL not allowed: ...`) |
| `401`, `403` | The token is not valid; the agent is not in the list |
| `415` | The content is not HTML, JSON or plain text |
| `429` | The 60 fetches are used |
| `502`, `504` | The site did not answer, or not in 20 seconds |

```sh
curl -sS -X POST "$GC_JOBS_URL/v1/webfetch" \
  -H "Authorization: Bearer $GC_JOBS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"url":"https://example.com/","max_chars":4000}'
```

### Connector proxy: `/v1/connector/...`

The broker passes a request to OpenConnector (the `connector` service) and
adds the runtime token of the connector. The sandbox never gets that token.
The path after `/v1/connector` is the path at the connector.

The broker permits only these requests (`connectorAllowed`):

| Method | Path after `/v1/connector` | Use |
|---|---|---|
| `GET` | `/v1/health` | Health of the connector |
| `GET` | `/v1/providers` | The catalog of services |
| `GET` | `/v1/apps` | The apps |
| `GET` | `/v1/apps/authenticated` | The connected accounts |
| `GET` | `/v1/apps/services/<name>` | A path of four parts with `services` as the third part. Its meaning is in the API of OpenConnector (not verified here). |
| `GET` | `/v1/actions` | List actions |
| `GET` | `/v1/actions/search` | Search actions (the query string goes on) |
| `GET` | `/v1/actions/<id>` | Read one action |
| `POST` | `/v1/actions/<id>` | Run one action |

Each other request gets `403`. This includes the connection API
(`/v1/connections`), the raw provider proxy (`/v1/proxy`), triggers, MCP and
the full admin API (`/api`). So an agent can find and run actions, but it
cannot make, change or read a connection.

The meaning of the paths and the bodies is the API of OpenConnector 1.12.1.
This document does not describe it.

From the request, only the headers `Content-Type` and `Idempotency-Key` go to
the connector. The request body is 1 MiB at most, the answer 4 MiB at most,
and the time limit is 120 seconds. The status and the body of the answer are
those of the connector. The lists of the services and of the connected accounts have
only the services that the agent can use, and those that the owner did not connect yet.

| Status from the broker | When |
|---|---|
| `401`, `403` | The token is not valid; the agent is not in the list; the path is not permitted; [the service is not for this agent](#who-can-use-a-service); the write rule refused the action |
| `502` | The connector does not answer |
| `503` | The broker has no runtime token or no address for the connector |

#### The write rule

Code: `connector_admin.go` (`ConnectorAdmin.Allow`).

> **Verified and not verified.** The broker applies the rule:
> `ConnectorService.ServeHTTP` in `connector.go` calls `ConnectorAdmin.Allow`
> before it runs an action. Verified with unit tests, and on 15 December 2026 from
> a real sandbox on the test engine (a write action got 403, a read action
> went to the connector, the call log had the two calls). The rule needs the admin token of the connector
> (`admin_token` in the memory volume `connector_mem`, made by `key-holder`). If that
> file is missing or empty, the broker applies no rule and an agent can run
> each action.

Each action of the connector has a type (`read`, `write` or
`destructive`). Each service has a level that the owner sets in the portal.

| Level of the service | `read` action | `write` action | `destructive` action, or the type is not known |
|---|---|---|---|
| `read` (the default) | Runs | `403` | `403` |
| `write` | Runs | Runs | `403` |
| `all` | Runs | Runs | Runs |

The service of an action is the part of the action ID before the first `.`
(`github.create_issue` belongs to `github`). The broker reads the types from
the catalog of the connector and keeps the catalog for 10 minutes. A
refused action gets `403`, and the text names the action and the service.
The broker records each run of an action, and each refusal, in a call log
(the last 500), with no input and no output of the action. The levels and
the call log are in the file `/work/home/.connectors/state.json`
(`--connector-state-file`).

```sh
curl -sS "$GC_JOBS_URL/v1/connector/v1/actions/search?q=issue" \
  -H "Authorization: Bearer $GC_JOBS_TOKEN"
```

### GitHub proxy

Code: `ghproxy.go` (`GitHubProxy`), `manager.go` (`githubProxyEnv`).

When the GitHub proxy is on for a run, the sandbox does not get a GitHub
token. `GH_TOKEN` is the placeholder `gc-github-proxy`, which GitHub
refuses. `gh` and `git` send their requests through the proxy. For each request
the proxy selects a code account of the agent and adds its token
(`codeaccounts.go`, `Pick`).

The proxy is an HTTP `CONNECT` proxy on the same port as the sandbox API. A
`CONNECT` request goes to the proxy; each other method goes to the routes
above (`WithGitHubProxy`).

| Thing | Value |
|---|---|
| Proxy address in the sandbox | `GC_GH_PROXY`: `http://x:<proxy token>@<gateway>:18081` |
| Authentication | `Proxy-Authorization: Basic`, the password is the proxy token. The user name can be the repository of the command, as `owner%2Fname` in the address: the wrapper of `gh` puts it there (`sandbox/gh-wrapper.sh`). Each other user name has no meaning. One token for each run (64 hexadecimal characters). It ends with the run; it stays good after a broker start while the run continues. |
| CA certificate in the sandbox | `GC_GH_CA`: `/home/sandbox/.gc/github-ca.pem` |
| Who uses it in the sandbox | `gh`, through a wrapper in the sandbox image; and `git` for `https://github.com/` only, through the `GIT_CONFIG_*` values. No other program uses it. |

The proxy ends the TLS connection with its own certificate, reads the HTTP
request, sets the `Authorization` header and sends the request to GitHub.

| Host (port 443 only) | The proxy adds |
|---|---|
| `github.com` | `Authorization: Basic` with user `x-access-token` and the token (git over HTTPS) |
| `api.github.com`, `uploads.github.com` | `Authorization: Bearer <token>` |
| `codeload.github.com`, `objects.githubusercontent.com`, `release-assets.githubusercontent.com`, `results-receiver.actions.githubusercontent.com`, `pipelines.actions.githubusercontent.com`, `productionresultssa0.blob.core.windows.net` to `productionresultssa31.blob.core.windows.net` | Nothing. These are download hosts. |

**The account of a request.** The repository comes from the path (git, `/repos/<owner>/<name>`)
or from a GraphQL request that names it. The address of the next page of a list
(`/repositories/<number>`) is about the last repository of the run. For each other request it
is the user name of the proxy address, or else the last repository of the run. The accounts of the agent are its token file, and each
account whose list "Who can use it" has the agent. With more than one, the proxy takes:

1. the account that the owner selected for the repository;
2. the first one that can push: GitHub answers `200` to `GET /<owner>/<name>.git/info/refs?service=git-receive-pack`,
   the first request of a push, which changes nothing. The API of GitHub is not good for this
   question: it says `push` also for a token that cannot push;
3. the first one that can read, and then the first one.

The broker keeps an answer of GitHub for 10 minutes. After a change of the accounts, or after a
push that GitHub refused, it asks again.

When GitHub refuses the start of a push, `git` shows
`Groundcrew: the code account of this agent cannot push to <owner>/<name>.` and what the agent
and the owner can do. When no account of the agent can push there, the page Now shows it
(`code_needs` in `GET /api/state`). When GitHub refuses the token of a GitHub App, the broker
looks at the app again: the owner can have installed it again.

| Status | When |
|---|---|
| `407` | The proxy token is not valid (the run ended) |
| `403` | The host is not in the list, or the port is not 443; or, for a request in an open connection, the run ended; or the code account does not work now |
| `502` | The proxy cannot reach the GitHub host |

The CA (`NewGitHubProxy`):

- The CA key (ECDSA P-256) and its certificate are in the login store of the
  broker (`secrets/github_proxy_ca`). They stay the same after a broker start.
  The broker makes new ones 30 days before their end, or when the list of the
  hosts changes.
- The CA certificate has name constraints, marked critical: it can sign only
  the host names in the table above. As X.509 defines name constraints, a
  name such as `github.com` also permits the names below it
  (`x.github.com`).
- The CA cannot sign a second CA (`MaxPathLenZero`).
- A certificate for one host is good for 7 days.
- The sandbox trusts the CA only in `gh` and in `git` for
  `https://github.com/`. It is not in the system trust store of the sandbox.

The proxy has no rule for branches or types of request. Each
request to a host with a token gets the full rights of the account. The broker
writes one log line for each request: key ID, method, host, path and status.

```sh
curl -sS --proxy "$GC_GH_PROXY" --cacert "$GC_GH_CA" https://api.github.com/user
```

### macOS jobs and Linux jobs

These routes work only with a Mac (`docs/macos.md`) or a Linux machine
(`docs/linux.md`). Each run
has a token for the sandbox API, but the token of an agent that is not one of
the job agents (`--macos-job-agents`, and the agents of [the Macs](#the-macs) of
the portal) cannot send a job:
`POST /v1/jobs` gets `403` (`JobGrant.NoMacOS`). A Linux job needs an agent of a
Linux machine (`JobGrant.Linux`). A key of each run kind can
send a job, also a local task. A run with a key of kind `issue` gets a wake-up
from Multica when its jobs are done, or some minutes after one failed. A different run gets no wake-up (the job
has `"wake":false`) and waits with `macos-run wait <ID>`.

| Method, path | Request | Answer |
|---|---|---|
| `POST /v1/jobs` | `multipart/form-data`: field `spec` (JSON, see below) and optional file `patch` (64 MiB at most) | `201` with the job |
| `GET /v1/jobs` | | A list of the jobs of this key, newest first |
| `GET /v1/jobs/{id}` | Optional `?wait=0`. A value above 0 gets `400`: the API does not wait. | The job |
| `POST /v1/jobs/{id}/cancel` | | The job |

`spec` (`JobSpec`): `os` (`linux`: a Linux job; not there: a macOS job), `repo` (`owner/name` on github.com), `base` (a commit ID
of 40 characters), `cmd` (runs with `bash -lc` in the repository),
`artifacts` (32 relative paths at most), `timeout_s` (default 3600, 14400 at
most), `test_account`, and `test` (in place of `cmd`, only for a macOS job) for a test plan: `plan`
(its path), `select` (a part of the tests), `build_only`, `commit`, `dirty` and
`full_because` (one line of 500 bytes at most: the reason for a full plan while
a test of it is known to fail). `failed_of` (a job ID) in the place of `select` runs only the
tests that failed or did not run in that job of the same key and the same plan.

The job (`Job`): `id`, `os`, `state` (`queued`, `running`, `passed`, `failed`,
`cancelled`), `position`, `exit_code`, `error`, `host`, `repo`, `cmd`, `dir`
(the results folder, `<cwd>/.macos-jobs/<id>`), `queued`, `started`, `ended`,
`timeout_s`, `artifacts`, `attempt` (2 when the broker ran the job a second
time after a fault of the Mac), `fault` (the name of that fault, see
docs/macos.md) and `next` (the next step for the agent after a test plan).

| Status | When |
|---|---|
| `400` | The spec is not correct |
| `403` | The agent cannot send jobs for this system |
| `404` | No such job for this key. The broker keeps jobs only until it restarts. |
| `409` | The full plan waits for the tests that failed, or a test failed 3 times in a row and no person answered on the issue (see "Test plans: the runner owns the Simulators" in docs/macos.md). The text tells the agent what to do. |
| `429` | The queue is full (50); the key has 6 jobs that are not done; or, for a run that gets a wake-up, more than 5 status or list calls while a job is active. Such a run sends the job and ends its turn; it does not poll. |

### Artifacts: `POST /v1/artifacts/{tool}`

Code: `artifacts.go`. `{tool}` is `Artifact`, `ArtifactData` or
`ArtifactComments`. The body is a JSON object with the arguments of that tool, as
Open Artifacts 0.36.0 describes them. The answer is the answer of the tool; a
call that the tool refused has `error` in a `200` answer. The skill `artifacts`
has examples.

The broker names the caller: the key of the run. So an agent reaches only the
artifacts of its own key. `docs/artifacts.md` tells what the broker changes.

| Status | When |
|---|---|
| `400` | The body is not a JSON object |
| `403` | The agent has no access (`GC_ARTIFACTS_AGENTS`), or an action that no agent can do: `share`, `import`, `wait` |
| `404` | There is no such tool |
| `413` | The body has more than 8 MiB. Write large files into the folder of the artifact. |
| `502` | The service does not answer |

### Audio and Mobbin

`compose.yml` does not turn these on. They come from the setup of the owner
and have settings of that setup in the code (for example a fixed voice).

- `POST /v1/audio`: body `{"kind":"voice"|"sound"|"music","text":"...","language":"en"|"zh"|"es","seconds":<number>}`.
  The answer is `audio/mpeg`, with the header `X-Audio-Left`. Needs
  `GC_AUDIO_AGENTS` in `.env` and the file `secrets/elevenlabs_api_key`.
  The voice of `voice` is `GC_AUDIO_VOICE`; a request cannot change it.
- `GET /v1/mobbin/tools`, `POST /v1/mobbin` with
  `{"tool":"search_screens"|"search_flows"|"search_sections","arguments":{...}}`,
  `GET /v1/mobbin/image?url=...`. Needs `--mobbin-agents` (agent IDs, or
  `all`) and a Mobbin sign-in by the owner in the portal.

---

## API of the own agents

Code: `own_api.go`, `own_files.go`, `own_connectors.go`, `own_agents.go`. An own agent is a
coding agent on the computer of the owner, for example Claude Code. It uses the same services as
a sandbox, but no sandbox and no run starts. The skill `groundcrew` has two scripts for this API
([docs/cli.md](cli.md#the-skill-for-your-coding-agent)).

The address is the address of the portal. It answers only at the names `localhost`, `127.0.0.1`
and `::1` (`421` for others), and never a browser: a request with the header `Origin` or
`Sec-Fetch-Site` gets `403`.

| Header | Value |
|---|---|
| `Authorization` | `Bearer <token>`. Not for `POST /v1/access` |
| `X-Groundcrew-Task` | The name of the task, 200 bytes at most. Jobs, counts of failed tests and artifacts of one name belong together, and the page Tasks shows them as one task. |

| Method, path | What it does |
|---|---|
| `POST /v1/access` | Asks for a token. Body `{"agent":"Claude Code"}`: the answer is `{"code","secret","page","expires_in"}`. The owner compares `code` on the page. Body `{"secret":"..."}`: the answer is `{"state":"waiting"\|"refused"\|"expired"}`, or, one time, `{"state":"allowed","token":"..."}`. |
| `GET /v1/me` | What the agent can use now: `services` (with `level`), `macos_jobs`, `macs`, `linux_jobs`, `linux_machines`, `artifacts`, `artifact_folder`, and `ends` |
| `/v1/connector/...` | As [in a sandbox](#connector-proxy-v1connector), with the same write rule and the same log |
| `POST /v1/jobs`, `GET /v1/jobs`, `POST /v1/jobs/{id}/cancel` | As [in a sandbox](#macos-jobs-and-linux-jobs). `409` also when no machine is connected |
| `GET /v1/jobs/{id}?wait=300` | The job, at its end or after that number of seconds (300 at most). When the broker stops, it answers earlier, and the job continues. |
| `GET /v1/jobs/{id}/files/` | `{"files":[{"path","size"}],"more":false}`: the results of the job |
| `GET /v1/jobs/{id}/files/{path}` | One file, also in parts (`Range`). The broker deletes the results 7 days after the end of the job. |
| `POST /v1/artifacts/{tool}` | As [in a sandbox](#artifacts-post-v1artifactstool). A comment of the owner does not start the agent. |
| `PUT /v1/artifacts/files/{path}` | Stores a file of an artifact: 512 MiB for one file, 2 GiB for a task. `{path}` is below the folder of the task, or `root` of an artifact without the first `/`. |

Errors are `{"error":"..."}`, and the text says what the owner can turn on, and where.

| Status | When |
|---|---|
| `400` | The name of the task is not there, or the request is not correct |
| `401` | No token, a wrong token, the owner removed the access, or no request for 30 days |
| `403` | The owner did not permit this |
| `404` | No such job or file of this agent and this task |
| `413` | The file is too large |
| `429` | 20 agents wait for the owner, or a limit of the jobs |
| `503` | This Groundcrew does not have the connector or the artifacts |

The broker keeps the SHA-256 of each token, the rights and the names of the tasks in
`/work/home/.settings/own-agents.json` (`--own-agents-file`). The rights for services are in the
list of each [service](#who-can-use-a-service).

---

## Remote entry

Code: `remote_entry.go`, `remote_mcp.go`. A remote agent is an agent in the cloud of its maker, for
example Claude Duet. It speaks MCP (Streamable HTTP, with no session) at one path: `/mcp`.

| Request | Answer |
|---|---|
| A different path, or a host name that is not the public address | `404` with no body, also with a good key |
| `/mcp` with no key, a wrong key, a removed key, or a key with no request for 30 days | `401` with no body and `WWW-Authenticate: Bearer` |
| `/mcp` with the key of a remote agent | MCP. A body has at most 4 MiB |

| Tool | What it gives |
|---|---|
| `what_can_i_use` | `agent` (its name), `services` (`service`, `name`, `level`; the level of a remote agent is always `read`), `artifacts`, and `note`: what the owner must do first. It changes nothing. |

The broker keeps the SHA-256 of each key and the rights in `/work/home/.settings/remote-agents.json`
(`--remote-agents-file`), and the switch and the address in `remote-entry.json`
(`--remote-entry-file`). The key of the tunnel is in the secret store.

---

## Portal API

Code: `sandbox/internal/broker/admin_api.go` (`AdminAPI`, `AdminHandler`), `admin.go`,
`connector_admin.go` (`ConnectorAdmin.routes`), `settings.go`
(`SettingsService.routes`), `onboarding_api.go` (`OnboardingService.routes`),
`tasks_api.go` (`OnboardingService.taskRoutes`), `skills_api.go`
(`SkillService.routes`), `platform_page.go` (`Admin.platformPageRoutes`),
`link.go` (the one-time link and QR code), `pair.go` (the 6-character pairing
code), `passkeys.go` (WebAuthn passkeys), `sessions.go` (`adminAPI.sessionRoutes`),
`keys.go` (`Admin.keyRoutes`).

The page of the portal uses this API. A script on the Docker host can use it
too, through the local Unix socket inside the broker container. `compose.yml`
publishes the TCP listener on `127.0.0.1:3200` of the Docker host, with plain
HTTP.

### Authentication

There is no fixed owner key, and the TCP listener does not accept
`Authorization: Bearer`.

- **Sign in from a browser:** use a one-time link (`POST /api/sign-in/link`,
  from `groundcrew open`, `sh scripts/onboard.sh portal-link`, or a QR code),
  a 6-character pairing code confirmed in a signed-in browser or terminal
  (`POST /api/sign-in/request` + `POST /api/sign-in/requests/permit` +
  `POST /api/sign-in/poll`), or a WebAuthn passkey
  (`POST /api/sign-in/passkey/begin` + `finish`, only on `localhost` or
  `https`). Each sets the cookie `broker_session_<port>`. The port is that of
  `--page-url`: a browser has the same cookies for all ports of a computer, and
  each installation needs a cookie of its own.
- **The cookie:** good for 90 days of no use (sliding: each use extends the
  end time by 90 days, and the broker sends a fresh `Set-Cookie` header at most
  once in 24 hours), `HttpOnly`, `SameSite=Strict`, and `Secure` when the
  request came over TLS or with `X-Forwarded-Proto: https`. Its value is a
  random token for this browser. Each sign-in makes a session, and the broker
  keeps the SHA-256 of its token, the sign-in method (`link`, `code`, or
  `passkey`), source, and address in `/work/home/.settings/sessions.json`
  (`--sessions-file`), so a session stays after a new start or update of the
  broker. There are 20 sessions at most: one more sign-in ends the session with
  the oldest use. If an installation upgraded from a version with a fixed key,
  the broker preserves any existing `key_sum` field in `sessions.json` so a
  rollback keeps working.
- **A script or host command** runs inside the broker container over the local
  Unix socket `/tmp/groundcrew-admin/admin.sock` (`--admin-socket`, folder
  `0700`, socket `0600`, not in any volume): use
  `sandbox-broker api METHOD PATH` (or `status`, `portal-link`, `approve`,
  `mac-join`, `platform-state`, `onboarding`, `update-state`, `helper-wait`,
  `helper-note`). Requests on the local socket count as signed in.
- **Each `POST` and `DELETE`** over TCP must have the header `X-Broker-Page`
  with a value that is not empty (the page sends `1`). Without it the answer is
  `403` `The request is not from the broker page.` A page of a different site
  cannot send this header, because the broker gives no CORS answer.
- A `POST`, `PUT` or `DELETE` that a browser sends from another origin (a
  different site, or a different port of the same host) gets the same `403`
  (`http.CrossOriginProtection`); a request with no browser headers passes.
- A request with no session gets `401` `Sign in first.`
- **Code check limit:** after 10 wrong 6-character codes in 1 minute on
  `POST /api/sign-in/requests/{check,permit,refuse}` (authenticated callers
  only), each wrong or further check gets `429` with `Retry-After: 60` and the
  text `Too many incorrect codes. Wait 1 minute, then try again.` Active
  sessions, one-time links, and passkeys are not affected.
- **Waiting device cap:** at most 20 unapproved 6-character sign-in requests
  wait at once (each expires in 5 minutes). A 21st gets `429`. Active sessions,
  one-time links, and passkeys are not affected.
- With the flag `--admin-open` the broker makes no session check: each request
  is signed in. The portal then answers only to the names `localhost`, an IP
  address and the name in `GC_PAGE_URL`; another name gets `421`. `compose.yml`
  does not use the flag.

Error answers are JSON: `{"error":"<text>"}`.

Most action routes answer in the same way: `204` when done, `404` when the
thing is not there (`it is not there anymore`), `409` when it is busy, `500`
for other faults.

### Routes that are in the broker now

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/`, `/assets/{name}` | No | The portal. The files of `/assets/` have a hash of their content in the name, so the browser keeps them. `503` at `/` when the broker was built with no portal (`make -C sandbox portal`) |
| `GET` | `/api/sign-in/options` | No | Tells the sign-in page what this address supports: `{"open":false,"passkey":true,"passkey_eligible":true}`. `passkey` is `true` only on `localhost` or `https` when at least one passkey is stored for that hostname. |
| `POST` | `/api/link` | Yes | Makes a one-time link to the portal. Optional body: `{"ttl":300,"method":"qr","qr":true,"qr_only":false}`. `200` with `{"url":"..."}` (plus `qr_png` data URL when `qr:true`, or `qr_text` terminal blocks when `qr_only:true`). Default TTL is 30 minutes (terminal) or 5 minutes (`qr:true`); at most 10 unused links stay open. The URL origin uses only a verified signed-in non-loopback address, `GC_PAGE_URL`, or a host LAN address when open — never an unauthenticated `Host` header. With `--admin-open` the URL has no code. |
| `POST` | `/api/sign-in/link` | No | Body `{"code":"..."}`, the code of a one-time link. Sets the cookie. `204`, or `401` `This link was used, or it is too old.` |
| `POST` | `/api/sign-in/request` | No | Starts a 6-character pairing request for a new browser. No body. `200` with `{"code":"...","secret":"...","expires_in":300}`. The 6-character code uses an unambiguous 32-character alphabet (no `0/O/1/I`); the 256-bit `secret` stays on the new browser (only its SHA-256 is kept in memory). `429` when 20 requests already wait. |
| `POST` | `/api/sign-in/poll` | No | Body `{"secret":"..."}`. Checks the state of a pairing request: `200` with `{"status":"pending"}`, `{"status":"refused"}`, `{"status":"expired"}`, or `{"status":"approved"}` (which sets the session cookie and removes the request). |
| `POST` | `/api/sign-in/requests/check` | Yes | Body `{"code":"..."}`. Looks up a waiting 6-character request without approving it: `200` with `{"code":"...","browser":"...","address":"...","expires_in":...}`, `404` when no waiting request matches, or `429` (`Retry-After: 60`) after 10 wrong codes in 1 minute. |
| `POST` | `/api/sign-in/requests/permit` | Yes | Body `{"code":"..."}`. Approves a waiting request so the new browser receives its session on its next poll. `204`, `404`, or `429`. |
| `POST` | `/api/sign-in/requests/refuse` | Yes | Body `{"code":"..."}`. Refuses a waiting request so the new browser stops waiting. `204`, `404`, or `429`. |
| `POST` | `/api/sign-in/passkey/begin` | No | Starts a discoverable WebAuthn login on `localhost` or `https` (`userVerification: "required"`). `200` with `{"ceremony_id":"...","publicKey":{...}}`, `400` on an ineligible address, `404` when no passkey exists for this host. |
| `POST` | `/api/sign-in/passkey/finish` | No | Body `{"ceremony_id":"...","response":{...}}`. Verifies the WebAuthn assertion, updates sign count and `last_use`, and sets the session cookie (`204`), or `401`. |
| `POST` | `/api/passkeys/register/begin` | Yes | Starts WebAuthn passkey creation for the current host (`localhost` or `https`, discoverable resident key + user verification required). `200` with `{"ceremony_id":"...","publicKey":{...}}`, or `400` on an ineligible address. |
| `POST` | `/api/passkeys/register/finish` | Yes | Body `{"ceremony_id":"...","name":"...","response":{...}}`. Verifies the attestation and stores the public key in `/work/home/.settings/passkeys.json` (`--passkeys-file`). `200` with `{"passkey":{...}}`. |
| `DELETE` | `/api/passkeys/{id}` | Yes | Deletes one stored passkey. `204`, or `404` when not in the list. |
| `POST` | `/api/network` | Yes | Body `{"open":true}` or `{"open":false}`. Asks the setup helper to open (`GC_BIND_ADDR=0.0.0.0`) or close (`GC_BIND_ADDR=127.0.0.1`) the portal in the home network without stopping active runs. `202` when queued, `409` in one-container mode, when already in that state, or when no helper runs. |
| `POST` | `/api/sign-out` | No | Ends the session of this browser and removes the cookie. `204`. |
| `GET` | `/api/sessions` | Yes | The browsers, passkeys, and home-network state: `{"open":false,"sessions":[...],"passkeys":[...],"passkey_eligible":true,"passkey_rpid":"localhost","network":{...}}`. Each session has `id` (not a secret), `browser`, `method` (`link`, `code`, or `passkey`), `from`, `address`, `signed_in`, `last_use`, `expires`, and `current`. The newest use is first. `open` is `true` with `--admin-open`. |
| `POST` | `/api/sessions/{id}/sign-out` | Yes | Ends one session. `204`, or `404` when the session is not in the list. |
| `POST` | `/api/sessions/sign-out-all` | Yes | Ends all sessions (also that of the request), removes its cookie, and deletes all stored passkeys. `204`. |
| `GET` | `/api/keys` | Yes | For the page Sign-ins and keys: the secret store and each thing that the owner gave to Groundcrew. See [The keys](#the-keys). It has no value of a key. |
| `GET` | `/api/state` | Yes | All data of the page as JSON (`AdminState`): sandboxes and runs, faults, sign-ins and usage, limits, Macs and jobs, the last log lines. It has no token. A run has `step` and `step_at`: what its agent did last, from the output of its program. A Mac has `places` and `plans`: how many jobs and test plans it can run at the same time. `platforms` has the title of each task platform by its name. Each `label` has `platform`. The `label` of a sandbox, run or job of a task of the [task service](#tasks) has `task`, the task ID. The `label` of a task whose platform has `transcript` has `workspace_id` and `issue_id`. |
| `POST` | `/api/runs/{id}/stop` | Yes | Stops a run. The adapter gets the `OWNER_STOPPED` frame. |
| `POST` | `/api/sandboxes/{id}/delete` | Yes | Deletes the sandboxes of a key that has no run. `{id}` is the key ID. The home and the work folders stay. |
| `POST` | `/api/faults/{id}/hide` | Yes | Removes one fault from the page. |
| `GET` | `/api/update` | Yes | The numbers of the runs and the note about the last update (below). |
| `POST` | `/api/update` | Yes | `scripts/onboard.sh update` leaves the note here. Answer as `GET`. `400` for a value that is not correct. |
| `POST` | `/api/clean-up` | Yes | Starts one clean-up pass in the background. `409` if one is in progress. |
| `POST` | `/api/limits/{id}/release` | Yes | "Run now" and "Permit runs now": ends the block of the program `{id}`. `404` if it has no block. |
| `POST` | `/api/logins/{id}/connect` | Yes | Starts the sign-in of the program `{id}` (`claude`, `codex`, `grok`). See below. `409` when [there is no sandbox yet](#the-download-of-the-sandbox). |
| `POST` | `/api/logins/{id}/cancel` | Yes | Cancels the open sign-in of the program. |
| `POST` | `/api/logins/{prog}/code` | Yes | Body `{"code":"..."}`. Gives the code from the provider to the sign-in program (Claude). `400` bad code, `409` no sign-in waits for a code, `502` the program did not take it. |
| `POST` | `/api/jobs/{id}/cancel` | Yes | Cancels a macOS job. |
| `GET` | `/api/artifacts` | Yes | `{"on":true,"artifacts":[...]}`: the artifacts with `id`, `title`, `type`, `url`, `task`, `kind`, `agent`, `working`, `waiting` (requests that no run took) `changed` and `label` (the names of the task), the newest change first. `502` when the service does not answer. |
| `POST` | `/api/mobbin/connect` | Yes | Starts the Mobbin sign-in. Answer `{"url":"..."}`. `404` when Mobbin is off. |
| `POST` | `/api/mobbin/disconnect` | Yes | Removes the Mobbin sign-in. |
| `GET` | `/mobbin/callback` | No | Mobbin sends the browser here. The `state` value in the query is the proof. |

#### The update

`GET /api/update` gives `{"runs":{...},"note":{...}}`. `scripts/onboard.sh
update` uses it to know if the runs continue ([Update](install.md#update)); on the
Docker host, `sandbox-broker update-state` in the broker container prints the
numbers of `runs` in one line, in the order of this table.

| Field of `runs` | Value |
|---|---|
| `active` | The runs that a client follows now, or can come back to |
| `ending` | The part of them that a new start of the broker ends: their sandbox is from a version before this function |
| `restored` | The runs from before the start of this broker |
| `back`, `lost` | The part of `restored` with its client connected again, and the part that ended without it |

| Field of `note` | Value |
|---|---|
| `result`, `at` | `done`, or `returned` when the old version runs again; the time |
| `runs`, `missing` | The runs that continued; with `returned`, the runs that did not come back to the new version |
| `version`, `reason` | The commit of the new version; the cause of a return |
| `agent`, `agent_at` | `waiting` while the new container of an adapter with tasks inside (the Multica daemon) waits for a moment with no task, then `done`; the time of this value |

`note` is `null` before the first update. It is in `/work/home/.settings/update.json`
(`--update-file`). `sandbox-broker check-state` reads the saved data of the
installation, as the broker does at its start, and changes nothing: exit code 1
names each file that this version cannot read.

#### The Macs

Code: `macjoin.go` (`MacJoin`) and `macs_api.go`. `docs/macos.md`, "Add a Mac",
tells what a person does. The Linux machines are in the same list, with
`"os":"linux"` (`docs/linux.md`). What is different for them is below the tables.

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/api/macs` | Yes | The Macs with their settings (below). No token and no join code. |
| `POST` | `/api/macs` | Yes | Adds a Mac and makes its first join command. Body `{"name":"mini-1","agents":["claude"],"address":"192.0.2.20"}`. `agents` has the names of the agents that can send macOS jobs, or `all`; at least one. `address` is the host name or the IPv4 address of the Docker host as the Mac sees it, with no port; empty: the first address of the host checks. `200` with a join command (below), `400` for a bad value, `409` when the list has this name. |
| `POST` | `/api/macs/{name}` | Yes | Changes the agents and the limits of a Mac. Body `{"agents":["claude"],"cpu":4,"memory_mb":8192,"disk_gb":120,"jobs":1,"plans":2,"lanes":1}`. It replaces all saved values: a number that is 0 or not there is not set. `agents` is necessary; only a Mac of `.env` can have an empty list. The change is good at once: no start of the broker, and no job stops. `204`, `400` for a bad value or a field that is not known, `404` for a name that is not in the list and not in `.env`. |
| `POST` | `/api/macs/{name}/code` | Yes | Makes a new join command; the code before it ends. No body, or `{"address":"..."}` to change the address. `200`, `400` for a Mac that is only in `.env`, `404` for a name that is not in the list. |
| `DELETE` | `/api/macs/{name}` | Yes | Removes the Mac: its token, its connection and its code end. `204`, `404`, `409` while a job runs on it, `400` for a Mac that is only in `.env`. A Mac that is also in `.env` stays, with the values of `.env`. |
| `POST` | `/api/macs/{name}/check` | Yes | Body `{"step":"image"}`, `"job"` or `"test"`. Starts the check of the Mac again at this step; the steps after it run again too. An earlier step that is not done runs first. For a Mac of `.env` this is the only start of a check. `202` at once: read the result from the steps. `400` for a different step, `404` for a name that is not known, `409` while the check of this Mac runs. |
| `GET` | `/api/macs/{name}/film` | Yes | The film of the last sample test that passed on this Mac, `video/mp4`, also with range requests. `404` for an unknown Mac or with no film. The route gives this one file only. |

`GET /api/macs` gives `{"env_agents":[...],"macs":[...]}`. `env_agents` has the
agents of `.env` that can send jobs to all Macs. Each entry of `macs` has:

| Field | Value |
|---|---|
| `name` | The name of the Mac |
| `env`, `saved` | The Mac is in `.env`; the page has values for it |
| `address`, `agents`, `limits` | The values of the page. `limits` has `cpu`, `memory_mb`, `disk_gb`, `jobs`, `plans` and `lanes`; 0: not set |
| `base` | The values for a limit that is not set: those of `.env`, or the defaults. 0: as the base image, or 1 for `jobs`, `plans` and `lanes` |
| `steps` | The six steps of this Mac, as in [the part macos](#the-part-macos) |
| `film` | The time of the sample test with the film, or `null` |
| `old_agent` | The host agent cannot tell the state of the VM image |
| `code_until` | The end of the open join code of this Mac: the `until` of its join command. `null`: the code was used or ended, or there is none |
| `token_on_disk` | `true`: the host agent has its token in a file, because it joined with an older version. A new join moves it. Not there: no |

The code of the check and the film is in `maccheck.go` (`MacCheck`). In `GET /api/state`,
each entry of `macs` has `steps` (the three steps `mac_image`, `mac_first_job`
and `mac_first_test` of [the part macos](#the-part-macos)), `film` (the film is
there), and `note.no_image` when the Mac has no VM image and thus gets no job of
an agent. `no_image` is not there for a Mac of `.env`, or after a job passed on
the Mac: it has its build VM and works with no image.

A Linux machine:

- `POST /api/macs` has `"os":"linux"` in the body. The name cannot be the name of a
  Mac of `.env`.
- Its entries in `GET /api/macs` and `GET /api/state` have `"os":"linux"`. A Mac has
  no `os`.
- With no TPM, it asks for a new token after a restart. Its entry in `GET /api/state` then
  has `asks`, only while the machine is not connected: `[{"id","code","since"}]`. `code` is the
  start of the ID, and is in the log of the machine too. `POST /api/macs/{name}/allow/{id}` with
  the body `{}` permits one: `204`, `409` when it is not open now, or `404` for a name that is not known. The machine then gets its
  token at its next question, for 10 minutes at most.
- From the limits, only `jobs` has an effect.
- It has four steps: `mac_added`, `mac_agent`, `mac_online` and `mac_first_job`. The
  check takes only the step `job`.

A join command is `{"name","address","command","until"}`. `command` is the line
for the Mac, with a code that is good one time until `until`. No other answer
has the code. `GET /api/onboarding` has `addresses`, the LAN addresses of the
Docker host from the last host checks, the best one first.

The listener for the Macs (port 8093, TLS) has these routes with no token. It is
open only while a Mac has a token or a join code is open. All other requests
there need the token of a Mac. A connection there has one request (HTTP/1.1)
with 20 seconds for the request and 10 minutes for the answer; the connection of
a host agent has no such limit. At most 128 connections with no token are open:
one more ends the oldest one.

| Method | Path | What it does |
|---|---|---|
| `GET` | `/join.sh` | The join script (`macos/join.sh`) with the address of the request and the fingerprints of the certificate |
| `GET` | `/v1/join/gc-host` | The host agent for macOS on Apple silicon |
| `GET` | `/v1/join/install.sh` | The install script (`macos/install-host-agent.sh`) |
| `GET` | `/join-linux.sh` | The same for a Linux machine (`linux/join.sh`) |
| `GET` | `/v1/join/gc-host-linux-amd64`, `/v1/join/gc-host-linux-arm64` | The host agent for a Linux machine |
| `POST` | `/v1/join` | Body `{"code":"XXXX-XXXX"}`, and `"os":"linux"` from a Linux machine. `409` for the code of a computer with a different system; this code then ended. A Linux machine also sends `"ask"`, the SHA-256 of the key with which it can ask later. `200` with `{"name","token","cert_sha256"}`. `403` with one text for a code that is wrong, was used, is too old, or ended after too many bad codes: 10 bad codes in 10 minutes end all open codes. |

| `POST` | `/v1/join/ask` | A machine that has no token asks for one (`hostlink/ask.go`). Body `{"name","key","id"}`: the key of the file `ask`, and a random ID of 32 hexadecimal characters for this question. It asks again each 5 seconds. `202`: the owner did not permit it yet. `200` with `{"token"}`: a new token; the one before it ends when the machine connects. `403` for a name or a key that is not known. `429`: more than 4 questions are open. |

The first message of a host agent has `token_store`: `keychain`, `tpm` or `memory`. An older one
does not send it, and then its token is in a file.

#### Sign-in of a program

> **Verified and not verified.** The code is in `signin.go`,
> `signin_sandbox.go` and `signin_output.go`, and the three routes above are
> in `AdminHandler`. **Verified:**
> a real sign-in of each of the four programs went to its end on
> the test engine (19 December 2026).

The broker has no OAuth code for the sign-in. It starts the official command
of the program in a **sign-in sandbox** and reads what the command prints.

| Program | Command | What the owner does |
|---|---|---|
| `claude` | `claude setup-token` | Opens the link, signs in, and gives the code from the provider to the portal (`/api/logins/claude/code`). The broker types it into the command. The command prints a token; the broker keeps it. |
| `codex` | `codex login --device-auth` | Opens the link and types the device code that the portal shows. |
| `grok` | `grok login --device-auth` | Opens the link and types the device code that the portal shows. |

The link and the code are not in the answer of `connect`. They come with
`GET /api/state`, in the entry of the program in `logins`: `signing_in`,
`sign_in_link`, `sign_in_code`, `sign_in_paste`, `sign_in_error`. The portal
shows a link only when its host is a known sign-in host of the program
(`signInPrograms`).

A sign-in sandbox has no volume, no GitHub token and no token for the
sandbox API. Its network rules permit only the sign-in hosts of the program
(`SignInNetworkPolicy`). It stays for one sign-in, 15 minutes at most; then
the broker deletes it. The result goes to the secret store of the broker
(the name `signin-<program>`).

Antigravity (`agy`) has no sign-in command. The broker starts `agy` in the
sign-in sandbox, chooses "Google OAuth" in the menu of the program, shows
the link, and types the code that the owner pastes (`sign_in_paste`). Then
it reads the login file of the program from the sandbox and writes it to
the login store as `agy_auth.json`. A run uses the newer of that file and
`secrets/agy_auth.json`. Verified with a real sign-in to its end (19 December 2026), with the
sign-in hosts of `signInHosts`.

### Routes of the page Tools

> **Verified and not verified.** These routes are in `connector_admin.go`
> (`ConnectorAdmin.routes`), and `AdminHandler` adds them when the broker
> has a connector address and the admin token file of the connector (it has
> both in `compose.yml`). Verified with unit tests, and with `curl` on the
> real stack for the list route and the route of one service. **Not
> verified:** a real connection with an API key or with an OAuth app.

The broker calls the admin API of OpenConnector with the admin token of the
connector. The owner does not open the page of OpenConnector.

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/api/connectors` | Yes | The list of services. Query: `q` (text), `way` (`ready`, `key`, `oauth_app`), `connected=1` (also the MCP servers that wait for their sign-in), `limit` (default 50, 200 at most), `offset`. Answer `{"total":n,"items":[...]}`. Each item has `connected`, `level`, `access` ([who can use it](#who-can-use-a-service)) and, for an MCP server, `mcp`: `url` (with no query), `auth`, `header`, `read_at` and `fault` (the last read of the tools failed). |
| `POST` | `/api/connectors` | Yes | Adds a [remote MCP server](#mcp-servers). `200` with `{"service":"<id>"}`, or `400` with `{"error":"...","field":"..."}`. |
| `POST` | `/api/connectors/{service}/sync` | Yes | Reads the tools of an MCP server again. `204`. |
| `POST` | `/api/connectors/{service}/delete` | Yes | Deletes an MCP server with its key, its level and its list of agents. `204`. |
| `POST` | `/api/connectors/{service}/access` | Yes | Body: [who can use the service](#who-can-use-a-service). Optional `was`: the list that the owner saw. With a different list in the broker the answer is `409` and nothing changes. `204`, or `400` for a value that no agent can have. |
| `GET` | `/api/agents` | Yes | All agents that the broker knows, by workspace ([below](#who-can-use-a-service)). |
| `GET` | `/api/connectors/log` | Yes | The last 100 actions that agents ran or that the broker refused: `at`, `key_id`, `agent` (the ID), `action`, `op` (`read`, `write`, `destructive`, or empty when it is not known), `status`, `refused`, `error`, `millis`. |
| `GET` | `/api/connectors/{service}` | Yes | One service: its actions, its sign-in forms, and the state of the OAuth app with the callback address (`redirect_uri`). |
| `POST` | `/api/connectors/{service}/key` | Yes | Body `{"api_key":"...","extra":{...}}`. Connects with an API key. The broker passes the key on and does not keep it. |
| `POST` | `/api/connectors/{service}/credential` | Yes | Body `{"values":{"<field key>":"<text>"}}`: account data in the named fields of a "custom credential" sign-in (the field list is in `auth` of the service). Empty fields are not sent. `204`, or `400` with the text of the connector. The broker does not keep the values. |
| `POST` | `/api/connectors/{service}/oauth-app` | Yes | Body `{"client_id":"...","client_secret":"..."}`. Sets the OAuth app of the owner. Optional `extra` and `secret_extra` (objects, field key to text): more values of the app that the service needs; the field list is `oauth.fields` of the service. `oauth.needs_secret` is false for a public client. |
| `POST` | `/api/connectors/{service}/connect` | Yes | Starts the OAuth sign-in. Answer `{"url":"..."}` for the browser. After the sign-in, the browser comes back to the page Tools, at the service. With the body `{"from":"onboarding"}` it comes back to the onboarding, at the screen of the service. A different `from` gives `400`. |
| `POST` | `/api/connectors/{service}/disconnect` | Yes | Removes the connection. |
| `POST` | `/api/connectors/{service}/level` | Yes | Body `{"level":"read"|"write"|"all"}`. Sets the level of the service for the [write rule](#the-write-rule). The default is `read`. |
| `GET` | `/oauth/callback` | No | The provider sends the browser here after an OAuth sign-in. The broker passes the request to the connector, which checks its `state` value. |

A status of the connector goes back to the page, but `401` from the connector
becomes `502`. A request that is not correct gets `400`.

#### Who can use a service

Code: `connector_access.go`, `agents_api.go`. The lists are in
`/work/home/.connectors/state-access.json`.

```json
{"all": false,
 "scopes": [{"platform": "multica", "scope": "<workspace ID>"}],
 "agents": [{"platform": "acme", "scope": "42", "agent": "mia"}]}
```

| Field | Who |
|---|---|
| `all` | Each agent |
| `scopes` | All agents of a workspace, also those that come later. With no `scope`: all workspaces of the platform. This computer is the platform `local` with the scope `local`. |
| `agents` | One agent, by its ID |

Three empty values mean nobody: this is the state of a service that got its first account.
A service that needs no account is for all agents until the owner changes it. A call of an
agent that is not in the list gets `403`, and the service is not in its answer of
`GET /v1/connector/v1/apps/authenticated`. 500 entries at most.

`GET /api/agents` gives the agents for this list: `{"groups":[...],"away":["Multica"]}`.
`away` has the titles of the platforms that do not answer. A group is a workspace, or this
computer:

| Field of a group | Content |
|---|---|
| `platform`, `title` | The platform and its title |
| `scope`, `name` | The ID and the name of the workspace |
| `whole` | `true` when the owner can select the group. It is `false` for an adapter that gives only the name of the workspace |
| `agents` | For each agent `agent` (its ID), `name`, `ref` (its value in the lists of the owner), `old` (a short name in lists of an older version) and `skills` (the names of the skills that its next run gets) |

#### The own agents

Code: `own_page.go`. They are for the pages Connect, Tools and Machines. Each one needs a session.

| Method | Path | What it does |
|---|---|---|
| `GET` | `/api/own-agents` | `requests` (`code`, `name`, `expires`): the agents that wait. `agents`: those with access (`id`, `name`, `created`, `last_use`, `macos`, `linux`, `artifacts`, `services`). Also `macs`, `linux_machines` and `artifacts_on`. |
| `POST` | `/api/own-agents/allow` | Body `{"code":"...","macos":false,"linux":false,"artifacts":false,"services":["linear"]}`. `204`, or `404` when no agent waits with this code. |
| `POST` | `/api/own-agents/refuse` | Body `{"code":"..."}`. `204`. |
| `POST` | `/api/own-agents/{id}/rights` | Body: `macos`, `linux`, `artifacts`. Good from the next request. `204`. |
| `POST` | `/api/own-agents/{id}/remove` | Ends the access at once. Jobs that run continue. `204`. |

In the list of a service, an own agent is `{"platform":"own","scope":"own","agent":"<id>"}`. `all`
has no own agents: the owner selects each one.

#### The remote entry and the remote agents

Code: `remote_page.go`. The portal has no page for them yet. Each one needs a session, or the local
socket (`sandbox-broker api`).

| Method | Path | What it does |
|---|---|---|
| `GET` | `/api/remote` | `on` (the switch), `opening`, `open` (the listener), `locked` (it waits for the secret store), `host`, `address` (for the agent), `target` (the service address for Cloudflare), `has_key`, `connected`, `seen` (the last good answer at the public address), `lost` (since when there is none), `fault`, and `agents` (`id`, `name`, `created`, `last_use`, `artifacts`, `services`). No key. |
| `POST` | `/api/remote/open` | Body `{"address":"https://agents.example.com","tunnel_key":"..."}`. Without a value, the one of before is good. `202`: the setup helper starts the tunnel, and the broker calls the public address for 90 seconds at most. With no answer, it closes again, `fault` has the cause, and the address stays. `400` for a wrong address or key, `409` when the secret store is locked or the setup helper is busy or away. |
| `POST` | `/api/remote/close` | Closes the listener at once, and then the setup helper removes the tunnel. The agents and their keys stay. `204`. |
| `POST` | `/api/remote/agents` | Body `{"name":"Claude Duet","artifacts":false,"services":["linear"]}`. `{"id","key","address"}`: the only time that the key is in an answer. |
| `POST` | `/api/remote/agents/{id}/key` | Makes a new key, with the same answer. The old key ends at once, and the choices stay. |
| `POST` | `/api/remote/agents/{id}/remove` | Ends the access at once, and takes the agent out of all lists. `204`. |

In the list of a service, a remote agent is `{"platform":"own","scope":"remote","agent":"<id>"}`. `all`
has no remote agents.

#### MCP servers

Code: `connector_mcp.go`. OpenConnector keeps the server, its key and its tools. For the
broker it is one more service, with a level, a list of agents and the call log.

| Field of `POST /api/connectors` | Meaning |
|---|---|
| `name`, `url` | The name for the owner, and the address (`https://`) |
| `auth` | `none`, `key` or `oauth` |
| `header`, `prefix`, `key` | For `key`: the header (default `Authorization`), the text before the key (default `Bearer ` for `Authorization`, nothing for a different header) and the key |
| `client_id`, `client_secret` | For `oauth`: only for a server that does not make the OAuth app by itself |

The broker asks the server before it says that all is good. When the key is wrong, it
deletes the server again and answers `400` with the field `key`. A new key goes to
`POST /api/connectors/{service}/credential`, with the name of the header as the field.

### Routes of the page Settings

These routes are in `settings.go` (`SettingsService.routes`), and
`AdminHandler` adds them. The broker keeps the added hosts (and the time of
the last download of the tool skills) in the file
`/work/home/.settings/settings.json` (`--settings-file`).

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/api/settings` | Yes | The fixed hosts of the sandbox network rules, the hosts that the owner added, and the versions of the three services. `program_check` is the last daily check: `at`, `running`, `image` (the revision of the sandbox image of the check), `error`, and for each program `program`, `ok`, `version` or `error`. |
| `POST` | `/api/settings/hosts` | Yes | Body `{"hosts":["pypi.org","*.pythonhosted.org"]}`. Sets the hosts that the owner added: names only, 100 at most. `204`, or `400` for a value that is not a host name (an IP address, a port, a path). |
| `POST` | `/api/settings/check` | Yes | Starts a daily check now: the broker makes a sandbox with no network and no sign-in and asks each program for its version. `204` at once; read the result from `GET /api/settings`. `409` when a check runs, or when [there is no sandbox yet](#the-download-of-the-sandbox). |

The added hosts go into the network rules of each new run sandbox
(`Manager.ExtraHosts`, `Manager.networkPolicy`). A sandbox that was made
with a different list is replaced at its next run, when it has no run.

### Routes of the tool skills

These routes are in `skills_api.go` (`SkillService.routes`), and
`AdminHandler` adds them. The page Settings uses them. A broker with no job
API (`--jobs-url` is empty) gives no tool skills and has no such routes.

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/api/skills` | Yes | The tool skills. `200` with `{"version":"<commit>","downloaded":"<time>" or null,"skills":[...]}`. There is one entry for each skill, in the order `usage`, `web-fetch`, `connector`, `artifacts`, `macos-run`, `linux-run`, `audio`, `mobbin`: `name`, `description`, `on` (at least one agent can get it), `agents` (`["all"]`, or the agents that can get it; for `macos-run` the values of `--macos-job-agents`, which are agent names or IDs) and `why`. `why` is empty when `on` is true. If not, it is one of: `Web fetch is off.`, `The connector is off.`, `Artifacts are off.`, `There is no Mac that joined.`, `No agent can send macOS jobs.`, `There is no Linux machine that joined.`, `No agent can send Linux jobs.`, `Audio is off.`, `Audio has no key.`, `Mobbin is off.`, `Mobbin is not signed in.` |
| `GET` | `/api/skills.zip` | Yes | The file `groundcrew-skills.zip` with `<name>/SKILL.md` for each skill with `on` true, for an agent of another platform. The broker keeps the time of the download in the settings file. |

### Routes of the task platforms

Code: `platform_page.go` (`Admin.platformPageRoutes`), `sandbox/internal/adapter/page.go` (`Page.Check`), `helper.go` (`Helper.routes`).

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/api/platforms` | Yes | Array of registered task platforms in name order: `[{"name":"multica","title":"Multica","connected":true,"away_since":null,"runs":0,"page":{...},"agents":[{"ref":"ada","name":"Ada","scope":"Demo"}]}]`. It never waits: the broker keeps the last good page of each platform, and reads it again in the background when it is older than 2 seconds. A platform whose last read failed or did not pass `Page.Check` has `connected: false`, `away_since` set to the first fault time, and no `page`. `runs` is the number of active runs with a key of that platform. `agents` are the agents that the platform gives; `ref` is the value of an agent in the lists of the owner, for example in `POST /api/macs/{name}`: `ada`, or `acme/bot` for an agent of a platform that is not Multica. |
| `POST` | `/api/platforms/{platform}/act` | Yes | Body `{"card":"tokens","action":"save","rev":"7","fields":{...},"force":false}` (64 KiB max, 60 s timeout). Sends the action to the adapter (`page.action`), and reads the page again before the answer (5 s at most). The values of the secret fields are not in answers and not in the log. `200` with `{"text":"..."}` on success; `400` with `{"error":"...","field":"..."}` on refusal; `409` with `{"error":"...","stale":true}` when `rev` is old or active runs block the change; `404` for a platform that is not known; `502` when the adapter does not answer. |
| `POST` | `/api/platforms/{platform}/adapter` | Yes | Gives the setup helper the job to add the adapter, and keeps the yes for its part. No body. `202` when the helper has the job; `404` when no folder `adapters/<platform>` has this name; `409` with the cause when it is installed and answers, when the helper does a different job, or when there is no helper (the text then has the command). |
| `DELETE` | `/api/platforms/{platform}/adapter` | Yes | The same for the remove. `409` also while a run of this platform is active. |

In `GET /api/platforms`, `can_remove` is `true` when the setup helper can remove the adapter of
this platform. `adapter` is its job, while it works or after it failed: `action` (`add` or
`remove`), `state` (`running` or `failed`), `text` (the present step, or the cause), `output` (the
last lines of a job that failed), and `done` and `total` (the bytes of a download).

#### Updates from the portal

`GET /api/state` includes `upgrades` when a setup helper is configured.
`programs` maps names to the installed version, first-task state, check and returned
version. The check `download-failed` has also a `cause`: this program did not come, and the
other programs of the same update changed. `offers` maps names and `groundcrew` to a version, note, wait date,
security fix, or Groundcrew decision flags (`manual_below`, `decide_note`,
`unknown`). The response also includes the last successful check (`checked`),
whether a check runs now (`checking`), errors, independent automatic switches
(`automatic` for agent programs and `gc_automatic` for Groundcrew, both off by
default), Groundcrew scheduling and result state (`gc_busy`, `gc_planned_at`,
`gc_waiting_runs`, `gc_active_runs`, `gc_needs_decision`, `gc_last_change`,
`gc_by_self`, `gc_last_runs`, `gc_last_note`, `gc_returned*`, `gc_refused*`, and
`gc_held`: the version that automatic updates do not try again, because the
signature check said that a person must decide, `gc_held_note`, or that it is
not newer), progress and terminal command. Reading it makes no download. Groundcrew release
checks read public GitHub Releases directly with the constant `User-Agent`
`"groundcrew"` (no version, installation, or owner information). A failed
check keeps the previously found `offers`, records the actual cause (network,
HTTP 404, or upstream HTTP error) and retries automatically with growing
intervals (1 min up to 24 h). A temporary failure of the signature check retries
in the same way, and its intervals grow until a signature check gives an answer. Stopping the broker during a check writes no error.

A signed-in owner with the page header can send `POST /api/updates/all`,
`/api/updates/groundcrew`, `/api/updates/programs`,
`/api/updates/retry?program=NAME`, `/api/updates/automatic`,
`/api/updates/manual`, `/api/updates/gc-automatic`, `/api/updates/gc-manual` or
`/api/updates/check`. No body is needed. The response is 202 on acceptance, 400
for an unknown action, 409 when the helper is unavailable or busy (`check` does
not require the setup helper, shares an in-flight check, and reuses a recent
check within 30 seconds so repeated clicks do not send many requests). A portal
started with `--admin-open` cannot start these actions from a browser.

#### The setup helper

Release jobs are `update`, `auto-update` and `programs` with no argument, or
`retry`, `return` and `works` with one program name in the platform field. Only
the broker queues `auto-update`, `return` and `works`. For `update` and
`auto-update`, the setup container verifies the Sigstore `cosign` signature of
`release.env` (`release.env.bundle`) against the pinned repository identity and
repository ID before pulling any image; for `auto-update` it also enforces the
local bad-version skip list (`.groundcrew/release-skip`), `GC_MANUAL_BELOW`
(including across skipped releases) and unrecognized `release.env` lines. The
helper reports installed versions with `inventory`. During a job the setup
container asks for a `probe` of a candidate or a `startup` check of the final
image. Neither request accepts an image, URL or command.


The setup helper asks the broker for its work. It has no network: it runs the commands
`helper-wait` and `helper-note` of the broker program in the broker container
(`scripts/lib-helper.sh`), and they send these requests over the local Unix socket.

| Method | Path | What it does |
|---|---|---|
| `GET` | `/api/helper` | Waits at most 25 seconds for a job: `200` with `{"action":"add","platform":"multica"}` or `{"action":"network","platform":"open"}` (`open` or `close`; the same for the action `tunnel`), or `204`. A job comes again until there is a note about it. A remove whose platform has an active run now becomes `failed`. |
| `POST` | `/api/helper` | Tells about the job: `action`, `platform`, `state` (`waiting`, `running`, `done`, `failed`), `text`, `output`, `done`, `total`. `waiting` gives the job back: an install or update runs, and the helper asks again after it. |

There is a helper when it asked in the last 15 seconds. A job with no news for 1 minute is
`failed`: "The setup helper stopped before the end." The broker keeps the job in a file, so a new
start of the broker (the adapter for Multica needs one) does not lose it.

The cards of Multica are in [multica.md](multica.md#the-card-of-the-settings). The cards of
GitHub issues are in [github-issues.md](github-issues.md).

### The keys

Code: `keys.go` (`Admin.Keys`). `GET /api/keys` gives one view. The broker
makes it at each request from the secret store and from its other parts.
It has names, places and times, and no value of a key.

| Field | Content |
|---|---|
| `store` | The secret store of the installation: `title` (`built-in`), `place` (a sentence), `encrypted`, `count` (the secrets in it), `error` when the store does not answer, plus key custody fields `key_mode` (`mac_keychain`, `linux_tpm`, `passphrase`, `disk`, `ephemeral`, `unencrypted`), `key_place`, `key_tag` (`Automatic`, `Passphrase`, `On disk`), `has_recovery`, `recovery_at`, `recovery_remind`, and `can_type_secret` |
| `keys` | One row for each key, in this order: the sign-in of each agent program, the code accounts, the GitHub token files of one agent, the Mobbin sign-in, the ElevenLabs key, the two certificate keys of the broker, the key of each connected tool, the tokens of each task platform, each Mac and Linux machine |
| `hand_files` | The names of the files in `secrets/` that a person made and that the secret store has taken. The person can delete them |
| `tools_error` | Why the keys of the tools are not in the list: OpenConnector did not answer in 5 seconds, or it gave a fault. Not there when they are in the list |

A row of `keys`:

| Field | Content |
|---|---|
| `id` | The name of the row: the name of the secret in the store (`signin-claude`, `github-token` for the first code account, `code-<ID>` for each other one, `mobbin-signin`, `elevenlabs-key`, `github-proxy-ca`, `machines-cert`), or `file:<name>`, `connector:<service>`, `adapter:<platform>`, `machine:<name>` |
| `title`, `who` | The name for the person, and a sentence that says who can use the key |
| `kept` | `store` (the secret store), `connector` (OpenConnector), `adapter` (the adapter of the task platform), `machine` (the machine itself) or `file` (a file in `secrets/`) |
| `state` | `ok`, `ending` (it ends soon), `ended`, or `fault` (the broker cannot read it, or its check failed) |
| `ends`, `ends_text` | The end time, or `null` with a text that says why there is none |
| `since` | The time when Groundcrew got it, or `null` |
| `warn` | A sentence for the person when the key needs them. The page Now shows it in "Needs you" |
| `page` | The page of the portal where the person changes it, for example `access/github` (a code account) or `tools/linear` |

A GitHub token is `ending` in its last 14 days. A GitHub App has no end. The sign-in of Claude is
`ending` as on the page "Sign-ins and usage".

### Unlock and recovery

Code: `lock.go`, `lock_api.go`. While the secret store is locked after a
restart, `POST /v1/runs` returns `503` with `{"code":"LOCKED","error":"..."}`
and `Retry-After: 15`, queuing the task until unlock (when `broker.unlocked`
wakes waiting tasks). `GET /api/state` includes `lock` (`LockView`).

Routes that accept a passphrase, recovery code, or empty-store confirmation
refuse (`403`) requests arriving over non-loopback plain HTTP. Local-only routes
accept requests only over the broker's local Unix socket (`403` over TCP).

| Method | Path | Access | What it does |
|---|---|---|---|
| `GET` | `/api/unlock/status` | Session or local | `200` with `LockView` (`locked`, `needs_setup`, `mode`, `on_disk` (old key files are in `secrets/` still), `host_save` (only the memory has the key: the unlock service saves it), `since`, `timed_out`, `host_error`, `can_type_secret`, `has_recovery`, `recovery_at`, `recovery_remind`, `attempts_left`, `retry_after_seconds`, `command`, `setup_command`, `waits`) |
| `POST` | `/api/unlock` | Local only | Body `{"key":"<64-hex>","source":"mac_keychain|linux_tpm|passphrase","init":false}`. Unlocks (or initializes) the secret store and writes keys to RAM-only tmpfs. `200` |
| `POST` | `/api/unlock/host-status` | Local only | Body `{"error":"keychain_refused|keychain_missing|tpm_failed|","detail":"..."}`. Records the host unlock service error for the portal. `204` |
| `POST` | `/api/unlock/passphrase` | Session + localhost/HTTPS | Body `{"passphrase":"..."}`. Unlocks `.key.age`. Enforces persistent 3-fail exponential backoff (1 min doubling to 15 min, `429` + `Retry-After`). `200` |
| `POST` | `/api/unlock/passphrase/setup` | Session + localhost/HTTPS | Body `{"passphrase":"..."}` (>= 12 chars). Initializes a fresh store or rotates an `on_disk`/`ephemeral` store to passphrase protection. `200` |
| `POST` | `/api/unlock/recovery` | Session + localhost/HTTPS | Body `{"code":"XXXX-...","return_key":false}`. Unlocks `.recovery.age` (`400` if < 26 chars). `return_key: true` includes the recovered 64-hex key only on the local Unix socket. `200` |
| `POST` | `/api/unlock/recovery/make` | Session + localhost/HTTPS | Unlocked only. Creates a 26-character recovery code wrapping the active master key in `.recovery.age` and returns `{"code":"...","created_at":"..."}` once. `200` |
| `POST` | `/api/unlock/recovery/dismiss` | Session or local | Dismisses the one-time recovery code reminder on Now. `204` |
| `POST` | `/api/unlock/empty` | Session + localhost/HTTPS | Locked only. Body `{"confirm":true}`. Clears all encrypted secrets and unlocks with a fresh empty store; tasks, work folders, settings, sessions, passkeys, and artifacts stay intact. `200` |
| `POST` | `/api/unlock/rotate/begin` | Local only | Body `{"key":"<64-hex>","source":"mac_keychain\|linux_tpm"}`. The secure storage must have the key before this call. Starts crash-safe re-encryption of the store to the new key and verifies all secrets open. `200` |
| `POST` | `/api/unlock/rotate/commit` | Local only | Body `{"source":"..."}`. Commits rotation, updates RAM tmpfs key, and saves the new custody mode. `200` |
| `POST` | `/api/unlock/rotate/abort` | Local only | Cancels a pending rotation marker. `200` |
| `GET` | `/api/unlock/key` | Local only | The key of the open store, for the unlock service that saves it (`409` when the store is locked, or when its key is a file of an older version or behind a passphrase). `200` |
| `POST` | `/api/unlock/connector-key/next` | Local only | The new key for a rotation of OpenConnector. The store keeps it, and gives the same key again until `POST /api/unlock/connector-key`. `200` |
| `GET`, `POST` | `/api/unlock/connector-key` | Local only | Reads or rotates the OpenConnector encryption key in the secret store and RAM tmpfs file. `200` |
| `POST` | `/api/unlock/finalize` | Local only | Verifies every secret opens, imports hand files (`gh_pat_*`, managed login seeds), drops legacy 24-hour plain files immediately, and returns verified `hand_files`. `200` |

### Routes of the code accounts

These routes are in `codeaccounts_api.go`. They need the session. The file
`code-accounts.json` in the folder of `onboarding.json` has the accounts with no secret.

| Method | Path | What it does |
|---|---|---|
| `GET` | `/api/code-accounts` | `200` with `accounts` (below) and `problem`: why the last connection of a GitHub App failed, not there when it did not fail |
| `POST` | `/api/code-accounts/token` | Body `{"token":"...","read_only":false}`. The broker saves the token only after GitHub accepted it. `201` with `{"id":"..."}`. `422` with `{"error":"...","code":"cannot_push","repo":"owner/name"}` when the token can push to none of its repositories; `"read_only":true` saves it also then. `400` with the reason in each other case. The new account is for all agents when no other account can work (an app with no repositories does not count), else for nobody. With `access` (as below) in the body, this list is used |
| `POST` | `/api/code-accounts/app` | Body `{"org":"","from":""}`: starts the connection of a GitHub App for the organization `org` (empty: the account of the owner). `from` is `onboarding` or empty: where the browser comes back to. `200` with `{"url":"/github/app/new?state=..."}`: open it in the browser |
| `POST` | `/api/code-accounts/{id}/token` | Body as for a new token. Replaces the token. `204` |
| `POST` | `/api/code-accounts/{id}/access` | Body `{"all":false,"scopes":[...],"agents":[...],"was":{...}}`, as for [a service](#who-can-use-a-service). `204`, or `409` when `was` is not the list of now |
| `POST` | `/api/code-accounts/{id}/repo` | Body `{"repo":"owner/name","on":true}`: this account is for the repository, before all others. `false` takes this away. `204` |
| `POST` | `/api/code-accounts/{id}/check` | Asks GitHub now. `200` with the account |
| `DELETE` | `/api/code-accounts/{id}` | Deletes the account and its secret. `204`. A GitHub App stays on GitHub until the owner deletes it there. `400` when the token is the content of `secrets/gh_pat` |
| `POST` | `/api/code-accounts/needs/{need}/hide` | Hides a line of `code_needs`. `204` |

An account:

| Field | Content |
|---|---|
| `id`, `platform`, `way` | The ID (`github` for the first token), `github`, and `token` or `app` |
| `owner`, `login` | Whose repositories it reaches, and the GitHub user of a token |
| `state`, `detail` | `ok`, `pending` (the app has no repositories yet), `checking`, `ended` (GitHub refuses it) or `fault` (the broker cannot read it), and the reason |
| `source`, `agents` | `page`, `file` (`secrets/gh_pat`) or `agents` (token files of agents: `agents` has their names, and the page cannot change them) |
| `ends`, `ends_soon`, `added` | The end of a token (`null`: none, or GitHub did not tell it), `true` in the last 14 days, and the time of the connection |
| `repos`, `repo_count`, `more_repos`, `repos_known` | The first 20 repositories with `name`, `push` (`yes`, `no`, `unknown`) and `selected`; how many there are; and if GitHub gave the list |
| `access` | Who can use it: `all`, `scopes`, `agents` |
| `app` | For an app: `name`, `manage` (the page of GitHub for the repositories) and `settings` (the page of the app) |

A line of `code_needs` in `GET /api/state` has `id`, `repo`, `owner`, `agent`, `at`, and
`account`: the ID of an account that can push there and that the agent cannot use. It goes away
when an account of the agent can push there, and after 7 days.

Three pages are for the way to GitHub and back. They have no session check: the browser
does not send the session cookie on the way back from a different site.

| Page | What it does |
|---|---|
| `GET /github/app/new?state=` | Sends the form of the new app to GitHub (its "manifest") |
| `GET /github/app/created?state=&code=` | GitHub made the app. The broker gets its key with the code and sends the browser to the selection of the repositories. The `state` is good for one hour and one time |
| `GET /github/app/installed` | The owner selected the repositories. The broker asks GitHub about its own apps, and sends the browser to the page of the account. It takes no data from the address but the number of the installation |

### Routes of the onboarding

These routes are in `onboarding_api.go` (`OnboardingService.routes`), and
`AdminHandler` adds them. The broker computes the state of each step from
real checks at each request. The file `/work/home/.settings/onboarding.json`
(`--onboarding-file`) keeps the host checks, the skip of the GitHub step, the
choice for each optional part, the first task of each platform, the results of
the check of each Mac, the result of
the first run, and the last [client report](#post-v1client).

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/api/onboarding` | Yes | The steps. `200` with the view below. |
| `POST` | `/api/onboarding/host` | Yes | Body `{"engine":{"name":"...","tested":true},"repo":"<commit>","steps":[{"id":"images","state":"done","detail":"..."}]}`: the checks that `scripts/onboard.sh` does on the Docker host. The broker accepts only the steps `engine`, `settings`, `images` and `services`, with the states `done`, `todo`, `running`, `failed` and `old`; it ignores all others. Only `images` takes its state from the host checks: the other three steps are `done` when the broker answers. `200` with the view below, or `400` for a body that is not correct or that has no usable step. `download` (`{"done":<bytes>,"total":<bytes>,"stopped":false}`) is there while the install gets the sandbox image: the step `images` is `running`, no sandbox starts, and after 90 seconds with no report (or with `stopped`) the step is `failed`. The checks with the step `images` at `done` end the download, and the broker starts the sandbox check at once. `missing` has the programs (`claude`, `codex`, `agy`, `grok`) that the install could not get. With no host checks the step `images` is `done`; when the `repo` commit (or the version of a release) of the host checks is not that of the broker, it is `old`. |
| `POST` | `/api/onboarding/github` | Yes | Body `{"token":"..."}` or `{"skip":true}`. The broker saves the token only after GitHub accepted it, and never shows it. A skip does not delete a token. With a skip, the step is `skipped` for each token that is not known to be good (refused, not readable, or not checked); it stays `done` for a good token. `204`, or `400` with the reason. |
| `DELETE` | `/api/onboarding/github` | Yes | Deletes the shared token from the secret store. A token file `secrets/gh_pat` stays, and the store takes it again. `204`, also when there is no token. |
| `POST` | `/api/onboarding/parts` | Yes | Body `{"part":"multica","choice":"yes"}`: the choice of the person for an optional part. `part` is `macos` or the name of a task platform, `choice` is `yes` or `no`. The broker keeps the choice, and a `no` can change to a `yes` later. `platform remove` takes the choice for that platform away. `204`, or `400` for a different part or choice. `409` for a `no` when the part is complete, when files set up the part, or while a Mac of the page is in the list. |
| `POST` | `/api/onboarding/flow` | Yes | Body `{"open":false}`: the person left the onboarding of the portal, so an address with no page does not open it again. `{"open":true}` opens it again. `204`, or `400` with no `open`. |
| `POST` | `/api/onboarding/first-run` | Yes | Body `{"program":"claude"}` or `{"program":"codex"}`. Starts the first run. `202` at once; read the result from `GET /api/onboarding`. `400` for a different program, `409` when a first run is active, when the program has no good sign-in, or when [there is no sandbox yet](#the-download-of-the-sandbox). |

The view:

| Field | Content |
|---|---|
| `version` | The git commit of the broker build |
| `engine` | `name` and `tested` from the last host checks; `null` when there are none |
| `next` | The ID of the first step that is not `done`, not `skipped` and not a question (`ask`). When only questions are open, the first question. `null` when all steps are `done` or `skipped` |
| `steps` | The steps in their order. First the 8 steps of the core part: `engine`, `settings`, `images`, `services`, `sandbox_check`, `sign_in`, `github`, `first_run`. Then the [steps of the optional parts](#steps-of-the-optional-parts). Each step has `id`, `part` (`core`, `macos` or the name of a platform), `who` (`terminal`, `groundcrew`, `person`) and `state` (`done`, `todo`, `running`, `failed`, `ask`, `skipped`, `old`). When they apply: `detail`, `say` (the text for the person), `do` (a command), `where` (where the command runs; `mac:<name>` is a Mac), `output` (the last lines of a check job or of the setup helper that failed, with no secret and no address), `act` (the action of a page that does the step) and `progress` (`done` and `total`: the bytes of a download). The step `github` has `source` when there is a token: `page` (the person gave it on the page) or `file` (the token is the content of `secrets/gh_pat`). For a good token, its `detail` says when GitHub lists no repository for it, and when the token ends in 14 days or less. When GitHub gives no answer about a token that was good before, the step stays `done` and `detail` says this. The step `sandbox_check` is `running` until there is a result for the sandbox image that the broker has. A failed check runs again after 5 minutes, then after 15 minutes, then each hour. |
| `active_runs` | The number of active runs in all sandboxes |
| `agent_seen` | The time of the last host checks, or `null` |
| `first_run` | The last first run: `task`, `program`, `agent`, `prompt`, `state`, `started`, `seconds`, `exit_code`, `error`, `output`; `null` before the first try |
| `first_run_prompt` | The task that the next first run gets |
| `first_run_file` | `name` and `bytes` of the file that the first run made, or `null`. `text` is its first line, with no secret and at most 200 characters. The page shows it as the first words of the agent |
| `flow` | `true` while the onboarding of the portal is open: it opens on a new installation, and it closes when the person leaves it |
| `client` | The last [client report](#post-v1client): `cli`, `skill`, `skill_current`, `seen`; `null` before the first report |
| `addresses` | The LAN addresses of the Docker host, for the join of a Mac |
| `mac` | `name` and `film` of the Mac whose steps the view shows; `null` with no Mac |
| `github` | What GitHub told about the first code account at the last good check; `null` with no good token. `way` (`token` or `app`), `login` (the GitHub user), `ends` (the end time, or `null`: the token has no end, or GitHub did not tell it), `ends_soon` (`true` in the last 14 days), `repos_known` (`true` when GitHub gave the list of the repositories), `repos` (the first 20 names, as `owner/name`), `repo_count` (the repositories on the first page of GitHub, 100 at most) and `more_repos` (`true` when GitHub has more). The broker reads the end time from the answer header `GitHub-Authentication-Token-Expiration`, and the list from `GET /user/repos`. Not verified with a real token. |
| `download` | The download of the sandbox image: `percent` and `state` (`running`, or `stopped`: the person must continue it with the command `install`). `null` when there is none. See [the download of the sandbox](#the-download-of-the-sandbox) |
| `commands` | The commands of the Docker host for the texts of the page: `install`, `update`, `open` (makes a one-time link) and `cli` (installs the command `groundcrew` on the Docker host; empty in a release, which has it already; with all of Groundcrew in one container it is the `curl` line of the install). `folder` is `true` when they run in the repository folder. The flag `--command` of the broker tells how a person calls the command `groundcrew` in a release (`GC_COMMAND` in `.env`: `groundcrew`, `docker exec NAME groundcrew`, or `sh ~/FOLDER/scripts/groundcrew` for the folder of a repository); with an empty flag they are the scripts of the repository, and they work only in its folder. `command` and `setup_command` of `LockView` need the keychain or the TPM of the computer: for a repository in a container (`docker exec …`) they are `sh scripts/groundcrew unlock`, for the folder on the computer. The page for the sign-in has no session, so the broker writes `open` in the page itself (`data-open`). |

#### The download of the sandbox

A new installation from a release starts its services first. Then it gets the sandbox
image, and the install sends the host checks with `download` each 3 seconds. Until the
end of the download, these requests answer `409` with the text for the person: a sign-in,
the first run, a new task and the daily check. The step `sandbox_check` is `todo`. It is
`todo` also while the secret store is locked, and `say` tells the person what to do.

A program of a different company (Claude Code, Codex, Antigravity, Grok) can be away from its
address. The install goes on without it and names it in `missing`. The daily check does
not count it as a fault: it is in `missing` of the check and not in `programs`. Its login
in the state of the page has `missing: true` and `can_sign_in: false`. `groundcrew
update` tries again.

#### Steps of the optional parts

The parts are the task platforms and `macos`. First come the platforms of this
installation in the order of their names, then those whose adapter is only a folder of
the repository, then `macos`. Each part starts with one step that is a question. Its
ID is the name of the part, and `who` is `person`:

| Choice | State of the question | Other steps of the part |
|---|---|---|
| None, the core part is not complete | The step is not there | No |
| None, the core part is complete | `ask` | No |
| `no` | `skipped` | No |
| `yes` | `done`, `source` is `page` | Yes |
| The person added a Mac on the page (also with no choice, or after a `no`) | `done`, `source` is `page` | Yes |
| Files set up the part | `done`, `source` is `file` | Yes |

Files set up the part `macos` when `GC_MACOS_HOSTS` names a Mac, and the part of a task
platform when its adapter is installed: its token is there, in memory or in a file of an older
version. The
files win over a `no`. While an installed adapter does not answer, its question has the
state `failed` with the cause, and the part has no other step.
`next` names a question (`ask`) only when no other step is open. The core part is
complete when no step with `part` `core` is open: `next` can be `null`, a
question, or a step of a part that the person started. The portal does not count
a question as a step that waits for the person.

An adapter with a manifest and no token is not installed. `detail` of its question tells what
the platform gives. With the setup helper, the question has `act: "add_adapter"`: a page then
sends `POST /api/platforms/<platform>/adapter`, and the choice `yes` is not necessary. After a
`yes`, the part has one step, `<platform>_add`:

| State | `who` | Fields |
|---|---|---|
| `todo` | `person` with the setup helper (`act` is `add_adapter`), or `terminal` | `do`: the command `platform add <platform>` |
| `running` | `groundcrew` | `detail`: the present step. `progress` (`done`, `total`): the bytes of a download |
| `failed` | `person` or `terminal` | `detail`: the cause. `output`: the last lines. `act` or `do` as above |

The command makes the token. Then the
part has a step for each [card](#the-cards-of-a-platform) of the adapter, with no new
start of the broker. The person can say `no` until then, but not while the setup helper works.
While it removes the adapter, the step `<platform>` is `running`. After the remove, the
question is back.

#### The part macos

The other steps of the part `macos` are in `maccheck.go` (`MacCheck`). They are
the steps of one Mac: the first one in the list that is not complete. Each Mac
has its own check, and the checks run at the same time.

| Step | `who` | State |
|---|---|---|
| `mac_added` | `person` | `done` when the Mac is in the list and an agent can send macOS jobs. `todo` with no Mac or no agent. A Mac of `.env` with no agent is `done`, and `detail` tells it. |
| `mac_agent` | `terminal` | `todo` until the Mac used its join code; `do` is `sh scripts/onboard.sh mac-join <name>`. Then `running` until the first connection of the host agent, and `done` after that. |
| `mac_online` | `groundcrew` | `done` when the Mac is connected. `running` while it is not. A Mac that is complete stays `done`; `detail` says that it is not connected now. |
| `mac_image` | `groundcrew` | `running` while the VM image builds: `detail` has the time and the phase. `done` when the image is there. `failed` when the build failed or cannot start, or when the host agent is too old to tell the state of the image and no job passed on this Mac; `detail` then tells how to update the host agent. |
| `mac_first_job` | `groundcrew` | `done` when the job `xcodebuild -version` passed. `failed` with the cause and `output`. |
| `mac_first_test` | `groundcrew` | `done` when the sample test plan (`macos/sample/plan.yml`) passed and its film is there. `failed` with the cause and `output`, or when the broker image does not have the sample app. |

How the check works:

- The first job runs in an empty folder. The sample app for the sample test is in
  the broker image and goes to the Mac with the job. The two jobs get no token and
  use no GitHub.
- The jobs go only to the Mac that they check. They do not count for the limit of
  the queue. While such a job waits for its Mac, `detail` says "The job waits for
  a free place on the Mac.", no job joins the VM of that Mac, and the other Macs
  work as usual.
- The results stay in the state file. After a new start of the broker, the check
  continues at the first step that is not `done`. The build and the job continue
  on the Mac in that time.
- When the Mac goes away during a job, the step stays `running` and tells it. The
  job continues, or it runs again when the Mac is online; the steps before it do
  not run again.
- When a Mac that is connected gives a fault each time that the broker asks for its
  image (24 times, one after the other: 2 minutes or more), `mac_image` is `failed`
  with the cause: "The Mac gives a fault each time that Groundcrew asks for its VM
  image: ...". One good answer, or a Mac that goes away, starts the count again. In
  the same way, a job is `failed` when 3 jobs lost the connection while the Mac was
  connected.
- A step that is `failed` waits for `POST /api/macs/{name}/check`. There are four
  causes after which the check continues with no request: an old host agent, a
  fault of the Mac that goes away, no known repository, and a broker with no macOS
  jobs.
- No check starts for a Mac of `.env`. Its three steps are `done`, and `detail`
  says that a job passed on this Mac, or that Groundcrew did not check it.
- The film and the files of the check job that runs are in
  `/work/home/.settings/mac-checks/<name>/`. They go away with the Mac.

`sandbox-broker onboarding` in the broker container prints the view. With
`--host-json FILE` (`-` for stdin) it sends the host checks first.

### Routes of the tasks

The portal has the routes of [Tasks](#tasks) with `/api` in place of `/v1`:
the same bodies, answers and view. Each route needs the session of the owner,
and `from` of a run that starts here is `page`.

| Method | Path | Session | What it does |
|---|---|---|---|
| `GET` | `/api/tasks` | Yes | The list of tasks |
| `GET` | `/api/tasks/{task}?after=N` | Yes | One task with its output |
| `POST` | `/api/tasks` | Yes | Starts a run |
| `POST` | `/api/tasks/{task}/stop` | Yes | Stops the active run |
| `GET` | `/api/tasks/{task}/jobs` | Yes | `{"jobs":[...]}`: the macOS jobs of the task, the newest first, 50 at most |
| `GET` | `/api/platforms/{platform}/tasks/{scope}/{task}` | Yes | One task of a platform with `transcript`: `label`, `runs` and `jobs`. The IDs must match `key.ValidID` |
| `GET` | `/api/platforms/{platform}/tasks/{scope}/{task}/runs/{run}?after=N` | Yes | The transcript of one run: `last` and `steps` |

The last two are for the page of a task (`taskview.go`). A platform that is not
there or has no `transcript` gives `404`. The broker reads the runs and the
messages from the platform at each request and keeps no copy. A run has
`id`, `agent`, `status`, `from` (`artifact`, `comment`, `macos`, `limit`,
`wakeup` or `issue`), `text`, `error`, `queued`, `started` and `ended`. A step has
`n`, `at`, `kind` (`say`, `tool` or `error`), `tool` and `text`. Secret values are
replaced. The results of the tools and the data of the person who started the run
are not in the answer. When the platform cannot give the runs, the answer has the
status 200 and `error`, and the jobs are there. The jobs that ended before the last
start of the broker come from `result.json` in the work folder. A job with no result
there has the state `lost`.

### Example

Run Portal API calls from the Docker host through the local Unix socket inside
the broker container (pass a JSON body on stdin when needed):

```sh
docker compose exec -T broker /usr/local/bin/sandbox-broker api GET /api/state
```

```sh
docker compose exec -T broker /usr/local/bin/sandbox-broker api POST /api/limits/claude/release
```

`sandbox-broker status` in the broker container prints the same data as the
first command.

---

## Write an adapter

**For a task platform (an issue tracker, a chat), read [adapters.md](adapters.md).** Its adapter sends a
[prompt](#a-run-with-a-prompt), and the broker does steps 1, 3 and 4 below.

This section is for a program that makes the folders and the arguments itself, for
example a command line. The small example is `sandbox/cmd/groundcrew/run.go` (about 290
lines). It uses the client in `sandbox/internal/runclient/runclient.go`. The shim of
Multica (`sandbox/cmd/claude-shim`) is such a program too
([multica.md](multica.md#the-shim)).

### What an adapter needs

| Thing | Why | In `compose.yml`, the `cli` service |
|---|---|---|
| The network of the broker | The run API is not published | The compose network |
| The broker token | Header `X-GC-Token` | `cli_mem` at `/run/gc-cli` |
| The work volume, read and write, at `/work` | The adapter makes the folders. The paths in the request must be the paths of the broker. | `work:/work` |
| User 1000 | The sandbox user is user 1000 and must write the folders | `user: "1000:1000"` |

### The steps

1. **Make the folders.** Make the work folder `/work/ws/<a>/<b>` and the
   config folder of the program. `groundcrew run --direct` uses
   `/work/ws/local/<task>`, and `/work/claude/<agent>` for Claude or
   `/work/ws/local/<task>/.codex-home` for Codex. All Claude tasks of one
   agent name then share a config folder. The tasks of the broker do not: they
   use `/work/ws/local/<task>/.claude-home`.
2. **Build the key.** Select `workspace_id`, `agent_id`, `kind` and
   `parent_id` so that one task has one key. Use `task` for the kind. Use the
   same key again to continue in the same sandbox. Set `agent_name` when the
   agent has a name that is different from its ID.
3. **Build the environment.** Give the program its config folder:
   `CLAUDE_CONFIG_DIR` for Claude, `CODEX_HOME` for Codex. The folder must be
   in `paths`. Do not send a token: the broker adds the sign-in.
4. **Build the arguments.** The program runs with no person at a terminal.
   The `groundcrew` command uses `-p --dangerously-skip-permissions -- PROMPT`
   for Claude and `exec --dangerously-bypass-approvals-and-sandbox
   --skip-git-repo-check -- PROMPT` for Codex.
5. **Start the run.** `POST /v1/runs`. If the broker has no listener (it
   restarts), try again; `runclient` tries for 90 seconds.
6. **Handle `429`.** Read `until`, wait until that time plus some seconds,
   and send the same request again. If `until` is not there or is in the
   past, wait 15 minutes.
7. **Stream.** Open `GET /v1/runs/{id}/stream` in 2 minutes. Send input as
   `0x00` frames and then `stdin_close`, or only `stdin_close` when the
   prompt is in the arguments. Write `0x01` frames to stdout and `0x02`
   frames to stderr.
8. **Handle the `limit` frame.** Keep it, and wait for `exit`. Then wait as
   in step 6 and start a run that continues the session.
9. **Handle the end.** `exit` gives the exit code. An `error` frame with a
   code that does not start with `STDIN_` means that there is no exit code.
   A WebSocket that closes with no `exit` frame is a fault.
10. **Pass signals.** To stop the program, send a `signal` frame, or close
    the WebSocket.

---

## Names

The names of the product start with `GC_`, `gc-` or `gc.`. The names that
start with `MULTICA_` are for Multica only; a caller that is not Multica does not
need them.

| Name | Where an adapter or an agent sees it | What it is |
|---|---|---|
| `X-GC-Token` | Run API, request header | The broker token, or a platform token |
| `gc-run.v1` | Run API, WebSocket subprotocol | The stream protocol |
| `GC_JOBS_URL`, `GC_JOBS_TOKEN` | Environment in the sandbox | Address and token of the sandbox API. The name says "jobs", but all sandbox services use them. |
| `GC_GH_PROXY`, `GC_GH_CA` | Environment in the sandbox | GitHub proxy address and CA file |
| `gc-github-proxy` | `GH_TOKEN` in the sandbox | The placeholder token |
| `/home/sandbox/.gc/` | Folder in the sandbox | CA file, and the git config with the author of the commits. No token |
| `/dev/shm/gc-*` | Memory of the sandbox | The sign-in and the environment file of a run (`memlogin.go`) |
| `.gc-auth.sha256`, `.gc-home-pending` | Files in the home of a key | Markers of the broker |
| `MULTICA_SERVER_URL` | Environment in a sandbox of Multica (`relay.to` in its manifest) | The address of `multica-relay` |
| `MULTICA_AGENT_NAME`, `MULTICA_TASK_ID` | Request `env` | `claude-shim` sends them as `agent_name` and `external_run_id`. The broker reads them only for an old `claude-shim`. |
| `MULTICA_WORKSPACE_ID`, `MULTICA_AGENT_ID`, `MULTICA_TASK_ID`, `MULTICA_AUTOPILOT_RUN_ID`, `.multica/daemon_task_context.json` | `claude-shim` only | The source of the key in Multica |
| `MULTICA_CLAUDE_PATH`, `MULTICA_WORKSPACES_ROOT`, `MULTICA_TASK_ENV_FILE`, `MULTICA_ANTIGRAVITY_PATH`, `MULTICA_GROK_PATH`, `MULTICA_DAEMON_*`, `GC_TOKEN_FILE` | The denied names of `envpolicy` | Dropped from the request `env` |
| `GC_TOKEN_FILE`, `BROKER_URL` | Environment of `claude-shim` and of the `groundcrew` command | Token file and broker address |
| Key kinds `issue`, `chat`, `autopilot` | Request `key.kind` | Things of Multica. Its manifest tells what each can do. |
| `gc.key`, `gc.key_json`, `gc.mounts`, `gc.extra`, `gc.instance`, `gc.spec`, `gc.execd_nonce`, `gc.signin` | Metadata of a sandbox in OpenSandbox | How the broker finds its sandboxes. `gc.execd_nonce` is a random value, and gives no access alone. A sandbox of an older version has `gc.execd_token`. |
| `/var/lib/gc-logins` | Path in the broker container | The login store |
| `GC_HOSTS_LISTEN`, `GC_HOSTS_CERT`, `GC_HOSTS_KEY`, `GC_HOSTS_TOKENS`, `GC_BACKUP_STATUS_FILE` | Environment of the broker | Defaults of flags |
| `GC_MACOS_JOB_AGENTS` | `.env`, for the Macs of `compose.macos.yml` (the old way) | The agents that can send macOS jobs. The list of the portal has the agents of each Mac. |
| `gc-host`, VM names `gc-<16 hex>`, `GC_ARTIFACTS` | macOS module | Host agent, build VMs, artifact folder of a job |
| `GC_TEST_ACCOUNTS`, `TEST_ACCOUNT_TOKEN` | Environment of the broker, and of a macOS job | Test accounts: `name=token,name=token` at the broker; a job gets one token |
| `sandbox-broker`, `multica-adapter`, `github-issues-adapter`, `claude-shim` | Program names | The broker, the adapters, and the shim of Multica |

### Usage of the providers

`GET /v1/usage` on the sandbox API gives the usage limits of the programs
that the broker knows (the same data as the page "Sign-ins and usage"). The
program `usage` in the sandbox reads it: `usage` shows a table, `usage
--json` gives JSON. It is read-only. An agent that gives work to other
agents can use it to select a program that has usage left.

The broker sends no request to a model provider for these values. It takes them
from the output of the runs. When the last value is older than 15 minutes and
somebody reads it, the broker asks the official program in its probe sandbox:

| Program | The question |
|---|---|
| Claude | A run `claude -p` with a very short prompt, no tools and the smallest model (about 460 tokens). Its output has the limits. |
| Codex | `codex app-server`, request `account/rateLimits/read` |
| Grok | `grok agent stdio`, request `_x.ai/billing` |
| Antigravity | `agy usage --json` |
