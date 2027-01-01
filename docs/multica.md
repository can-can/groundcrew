# The Multica adapter

Multica is optional. With it, the agents of a Multica installation run
their programs in Groundcrew sandboxes. The folder `adapters/multica/` has all
parts of it. The broker knows nothing about Multica:
[adapters.md](adapters.md) tells what an adapter is.

> **Verified** in a virtual machine (26 December 2026), with a Multica 0.17.1
> installation and its real daemon. The agent program was a fake one that asks no
> model:
>
> - an update from the version with Multica inside the broker, with an active task: the
>   task continued with no gap, and the daemon got its new container when the task ended.
>   One time with the settings of the page, and one time with the settings in files;
> - a new version whose adapter does not connect: the old version came back, and the task
>   continued;
> - new issues before and after the change of the daemon container; the names, the skills
>   and the agents in the portal; the clean-up of the sandbox after an issue is done;
> - a wake-up after a usage limit, also with an update during the wait, and a wake-up
>   after a Linux job;
> - at the same time, the adapter for GitHub Issues (with a fake GitHub);
> - `platform remove multica`, then `platform add multica`.
>
> Before that, on the test engine (19 December 2026, Multica 0.17.0): with each runtime
> (Claude, Codex, Antigravity, Grok) one agent got an issue, ran the real program in a
> Groundcrew sandbox, and wrote its comment on the issue.

## What it adds

| Service | What |
|---|---|
| `multica-adapter` | It has the settings of Multica and the two tokens. At its start it copies the `multica` CLI into the volume `groundcrew-tools-multica`, which the broker mounts read-only at `/opt/gc-tools` in Multica sandboxes only, and not in a sandbox with [`gc-task`](#agents-use-gc-task). It tells the broker the status of issues (the broker deletes the sandbox of an issue that is done), the names of issues and agents for the portal, and the runs of an issue for its page. It wakes an agent after a usage limit or a macOS job. It tells the broker which agents there are in each workspace. It does not change an agent. |
| `multica-agent` | A Multica daemon in a container. It waits until the adapter has Multica settings, then it starts the daemon. It starts the daemon again when the settings change, or 30 seconds after the daemon ends. Multica shows it as one runtime. For each task, the daemon starts a shim (`claude-shim`, `codex-shim`, `agy-shim`, `grok-shim`), and the shim asks the broker to run the official program in the sandbox of the issue. The container gets the shim from the adapter and keeps it in `/home/node/.groundcrew/bin`. So a new version of the adapter or of the broker does not start the daemon again, and the tasks continue. A new version of the daemon itself starts only when no task is active ([Update](install.md#update)). |
| `multica-relay` | A relay on the bridge gateway, so that the `multica` program in a sandbox reaches the Multica backend. It passes the traffic to the adapter, and the adapter passes it to the backend of its settings. Only the sandboxes of Multica can reach it, and not one with [`gc-task`](#agents-use-gc-task). |

The model sign-ins are those of the portal of Groundcrew. The daemon has no
model sign-in.

## Add the adapter

This connects the Multica that you already run. It does not install Multica.

In the portal, open Settings, Setup. At "Multica adapter", select **Add adapter**.
In a terminal, the same is `groundcrew platform add multica` (from the repository:
`sh scripts/onboard.sh platform add multica`).

It gets or builds the images and starts the three services. The broker starts one time
more, because it gets the address of `multica-relay`: the tasks continue. It is not necessary after an
update from a version with Multica inside the broker: the update adds the adapter
with its settings ([Update](install.md#update)).

To remove it: Settings, Task platforms, **Remove adapter**, or `platform remove multica` in
a terminal. It stops the services. While a task of Multica runs, it changes nothing and
says so. The settings stay in the volume `groundcrew_multica_data`.

## Connect Multica on the page

This is the first method. You need no file.

1. In the settings of your Multica, make two personal access tokens (`mul_`).

   | Token | Its use |
   |---|---|
   | For the daemon | The runtime shows in the workspaces of the user of this token. |
   | For the broker | The adapter reads the issues and the agents. |

2. In the portal, open Settings, Setup. When the adapter answers, "Address and tokens" is there.
3. Give the address of the Multica backend and the two tokens. The adapter runs
   in a container: give the name or the IP address of the computer that runs
   Multica, not `localhost`. The web address is optional. The portal uses it for
   the links to your issues.
4. Select "Connect". The adapter asks Multica if the address and the tokens are
   good, saves them, and the daemon starts. An error shows at its field, and
   nothing is saved then. The page does not keep a token after "Connect", so
   type the tokens again after an error.
5. Wait until the row "Runtime online" is done.
6. In Multica, open the settings of an agent and select the runtime of
   Groundcrew. Then give an issue to this agent. The row "First issue" shows the
   result.

The page Tools, part "Agents", then shows the agents of each workspace. There is nothing
to do in Multica for the [skills of the tools](#the-skills-of-the-tools).

To change the settings, open the page Settings, part "Task platforms":

| Button | What it does |
|---|---|
| "Change" | Opens the same form. An empty token field keeps the token that you saved on the page, if the address is the same server (scheme, host and port). For a different server, type the two tokens again: a saved token goes only to the server that you saved it for. |
| "Remove" | Removes the settings of the page. The settings in files are then valid again, if there are some. |

A different address, web address or daemon token, and the remove, start the
daemon again. This ends the active runs of Multica tasks. The page tells the
number of the runs, and makes the change only after a second click. A new token
for the broker ends no run.

## Agents use gc-task

The page Settings, part "Task platforms", has the card "Agents use gc-task" with one box for
each workspace. All boxes are off at the start.

| | Off | On |
|---|---|---|
| The program for the task in the sandbox | `multica` | `gc-task`, which is a part of Groundcrew |
| The token of the task | In the sandbox | Only in the container `multica-adapter`, until the run ends |
| Multica on the network of the sandbox | Yes, through `multica-relay` | No |
| The instructions of Multica for the agent | As Multica wrote them | The commands of `multica` are commands of `gc-task`. The texts of the owner stay, but for a command in them that `gc-task` has. |

With the box on, an agent can do the work of an issue or of a chat: read and change its
issue, read and write comments, make sub-issues, ask the owner a question, set a wake-up
on an issue, find issues, agents and projects, send and get files, and find, read, make and
edit the documents of the workspace. It cannot do other work of `multica`, and `gc-task`
tells it so:

- the other work on documents (`multica doc`): folders, versions, the discussion on a
  document, a new title, and a list of the private documents of a person.
- a wake-up of a chat (`multica chat wakeup`).
- changes of the workspace, for example of an agent or a skill.

The instructions name the command for a chat as Multica wrote it, and say at the start that
there is no `multica` program.

- **When a change counts.** For the next run. An active run stays as it is. The next run of
  an issue that has a sandbox gets a new sandbox. Its work folder, its home folder and its
  session stay.
- **Runs of an autopilot** with no issue, runs from a discussion on a document, and the
  "quick create" of an issue, are as with the box off.
- **To go back,** take the box away and select "Save".
- **After a return to an old version** of Groundcrew that has no `gc-task`, new runs use
  `multica` again. A run that was active with `gc-task` continues, but its `gc-task` works no
  more: it tells the agent to write its text in the last answer, which becomes a comment.
  A status or a file that the agent did not give before is not there: start the agent again.

## Install with the settings in files

Use this method for an installation that has its settings in files. The page then
shows the source "From files". "Change" on the page does not change the files: the
values that you save there are used in their place, all together, so give the
address and the two tokens. "Remove" makes the files valid again.

The adapter reads these settings at its start. Settings that a person saves on the
page have priority over them. After a change of a file in `secrets/`, run
`docker compose restart multica-adapter`.

1. Put two personal access tokens of Multica in `secrets/` (mode 600, user
   1000): `multica_token` for the daemon and `bot_multica_pat` for the
   broker. The runtime shows in the workspaces of the user of
   `multica_token`.
2. In `.env`:

   ```
   GC_MULTICA_BACKEND=<host:port of the Multica backend>
   GC_MULTICA_APP_URL=<web address of Multica>
   GC_MULTICA_DEVICE_NAME=groundcrew
   ```

   If a different relay uses the ports 18080 and 18081 on the same bridge
   gateway (for example a second installation on the same Docker engine), set
   `GC_MULTICA_RELAY_PORT` and `GC_RELAY_PORT` to free ports.
3. `sh scripts/onboard.sh platform add multica`. When the adapter is there already,
   `sh scripts/onboard.sh install`.
4. In Multica, open the settings of an agent and select the runtime with the
   name of `GC_MULTICA_DEVICE_NAME`.

An agent needs no setting for its Claude configuration folder: it is
`/work/claude/<agent ID>`. An agent that has `CLAUDE_CONFIG_DIR` in its custom
env keeps that folder. The value must be below `/work/claude/`.

The daemon keeps its token in its settings (`~/.multica`). They are only in memory, and a
sign-in that you made yourself is encrypted on the volume `multica_agent_home`. (After an
update from an older version, the settings are plain files on this volume until the keys
leave the disk.) A token of `secrets/multica_token` goes into the settings only when they
have none: a sign-in that is there stays. To give the daemon a different token, sign in again
with `docker compose exec multica-agent multica login --token`, then run
`docker compose restart multica-agent`.

Settings that you save on the page replace this sign-in. After "Remove", the
daemon uses `secrets/multica_token`, not the sign-in from before: if that file is
empty or old, sign in again with the command above.

`docker compose logs multica-agent` shows the output of the daemon, with no
token.

## Two installations at the same time

You can keep a different runtime for the same Multica. Each agent uses the
runtime that you select for it, so you can move one workspace at a time.
Each installation has its own sign-ins: sign in to each program again in the
portal of Groundcrew.

The two installations do not share skills: each one puts the skills of its tools into its
own sandboxes. An installation of an older version still writes them into Multica. Its
skills stay there, and the broker writes its own text over them in a sandbox.

## How the adapter works

This part is for a person who changes the adapter. The code is in
`sandbox/internal/multica` and `sandbox/cmd/multica-adapter`. The protocol between
the adapter and the broker is [`gc-adapter.v1`](api.md#adapters-of-task-platforms-gc-adapterv1).

| | Port | Who uses it |
|---|---|---|
| Broker | 8090 of `broker` | The adapter connects to it, and the shims in `multica-agent` start the runs there |
| Proxy to Multica | 8094 of `multica-adapter` | The sandboxes, through `multica-relay` |
| API for the daemon | 8095 of `multica-adapter` | `multica-supervisor` in `multica-agent` |

No port is published but the one of `multica-relay`.

### The card of the settings

The card `tokens` has two actions (`POST /api/platforms/multica/act`,
[API](api.md#routes-of-the-task-platforms)): `save` (fields `address`, `app_url`,
`daemon_token`, `broker_token`) and `remove`. `rev` is the generation of the settings.

- **`address`** is the backend, as the container of the adapter reaches it: a host
  name or an IP address, with a port if necessary, with or without `http://` or
  `https://`. A path, a query, a user name and `localhost` are refused, and
  also the addresses of Groundcrew itself: `broker`, `multica-adapter`,
  `multica-relay`, and the address of the relay (`GC_MULTICA_RELAY_URL`).
  **`app_url`** is the web address for links; it is optional and can be
  `localhost`.
- **The tokens** are personal access tokens of Multica (`mul_`). An empty
  token keeps the token that was saved **on the page**, but only when `address`
  has the same scheme, host and port as the saved address (a default port
  counts). If not, the answer is `400` with
  `This is a different server. Type the two tokens again.`, and no request goes
  to the new address. No answer and no log line shows a token.
- **The check**, 10 seconds at most for each request: the address gives the
  answer of Multica to a request with no token, and `GET /api/me` and
  `GET /api/workspaces` accept each token.
- **`400`** has the name of the field:
  `{"error":"Multica refused this token.","field":"daemon_token"}`. Nothing is
  saved then.
- **`409`**: a run of a Multica task is active, and the change starts the
  daemon again (a different address, web address or daemon token, or the
  remove), which ends the run, or `rev` does not match the current settings
  generation. Send the request again with `"force":true` (and the new `rev`) to
  make the change. A new token for the broker ends no run. While the saved settings
  cannot be used, each change asks for `force` when a run is active.

The addresses are in `/data/multica.json`, the tokens in `/data/secrets/` (volume
`groundcrew_multica_data`), encrypted with the key of the adapter
([API](api.md#the-key-of-an-adapter)). While the secret store is locked, the adapter waits for
this key. The settings of the page have priority, as a
whole, over the settings of files: `GC_MULTICA_BACKEND`, `GC_MULTICA_APP_URL`,
`secrets/multica_token` and `secrets/bot_multica_pat`. The adapter reads the
files only at its start. After a remove, the file settings are valid again.

**Saved settings that cannot be used.** The adapter reads the settings of the
page at its start. When it cannot read a file, or when the tokens do not belong
to the address (the adapter stopped during a save; `multica.json` has the SHA-256
of the two tokens for this check), this is a fault and not "no settings":

- The card has the tag "Not usable" with the cause. The log has one line.
- The adapter works with no Multica. It does not use the file settings.
- The broker deletes no sandbox and no home of an issue: the adapter cannot tell the
  state of an issue, and it is not `off`.
- `GET /v1/multica/daemon` answers `503`, so a daemon that runs goes on.
- The adapter reads the settings again when it needs them, at most each 30
  seconds. A short fault repairs itself.
- A new `save` action on card `tokens` with both tokens replaces the bad
  settings. A `remove` action removes them.

When `multica.json` is not there at the start of the adapter, there are no
settings of the page. The adapter then deletes the two tokens of the page: a remove that stopped can leave them there. It does not touch
the files in `secrets/`.

**Redirects.** The adapter does not follow a redirect of a request that writes:
the request fails with the status, for example `HTTP 301`. It follows the
redirect of a `GET` only to the same host name, and not from `https` to `http`.
The check of new settings follows no redirect.

**What a remove or a new address does to the work of issues:**

- **Sandboxes.** After a remove with no token for the broker in the file settings, the
  adapter tells the broker that the platform is [off](api.md#away-and-off). The broker
  then deletes the sandbox and the home of an issue after 24 hours with no run. The
  24 hours start at the last run or at the remove, the later of the two. After a
  change to a different Multica, the new one does not know the old issues, so
  their sandboxes and homes stay until their work folders are gone. The
  sandboxes are paused after 30 minutes with no run, as all others. The same is
  true while Multica does not answer.
- **Wake-ups.** While Multica is off or does not answer, the adapter tries a wake-up
  (a usage limit that ended, macOS jobs that are done) again each 30 seconds, 24 hours
  at most. After that it is lost, with a line in the log: start such an issue again in
  Multica with a comment. The files of the results of a job stay in the results folder.
  With a different Multica, the wake-ups of the old issues go to the new one, which
  does not know them.

### The card of gc-task

Code: `switch.go`, `runtoken.go`. The card `sandboxes` has one field for each workspace (its
ID with no `-`) and the action `save`: the value `true` is on. `409` when `rev` is not the
current one. It shows 8 workspaces at most. The workspaces with the box on are in
`/data/sandboxes.json`. This file is not a part of `multica.json`, so an old version of the
adapter can still read its settings. A file that is not correct means off, with a line in
the log.

### The skills of the tools

Code: `sandbox/internal/broker/skills.go` (`SkillService.Install`), `agents.go`
(`AgentList`), `skillclean.go` (`SkillCleanUp`).

At each run the broker writes the skills of the tools that the agent can use into the
sandbox, into the folder where its program looks for skills. The shim of the daemon names
the folder. The skills that you gave to the agent in Multica are in the same folder, and
the broker does not touch them: it writes over a skill only when it has the mark of
Groundcrew, the last line of its text. So Groundcrew keeps no skill in Multica and does
not change an agent there. A tool that you turn on is good for the next run.

The adapter reads the workspaces, the agents that are not archived, and their runtimes,
and gives the broker the agents that use a runtime of the daemon of this installation.
The page Tools shows them by workspace. A workspace that did not answer keeps its last
known agents.

**Skills of an older version.** An older version of Groundcrew wrote these skills into
Multica. 24 hours after the first start of this version, the adapter takes them out, one
time. Until then, a return to the older version finds them. The 24 hours start again when
the adapter of this version did not run for 12 hours.

- It takes only a skill with the mark of Groundcrew away from an agent, and only from an
  agent on a runtime of this installation.
- It deletes a skill only if no agent has it, the user of the token for the broker made it
  and is an owner or admin of the workspace, nobody changed its text or added a file, and
  no agent of a different runtime uses a skill of Groundcrew.
- In each case of doubt the skill stays. It does no harm.
- The log of the adapter has one line for each skill. After a fault it tries again in 10
  minutes. The file `/data/skills.json` has the times and the end.

### The steps of the setup

Code: `setup.go`. Each card is a step of the part `multica` on the page Setup and in
`GET /api/onboarding`, with the ID `multica_<card>`:

| Step | `who` | State |
|---|---|---|
| `multica_tokens` | `person` | `done` when there are settings and the last check of Multica did not refuse a token. `failed` with `Multica refused the token for the daemon (HTTP 401). Give a new token.` (or `for the broker`; then the error of the daemon, when there is one), or when the saved settings cannot be used. `todo` when the settings or a token are not there. |
| `multica_runtime` | `groundcrew` | `done` when Multica shows a runtime of the reported `daemon_id` as `online`; `detail` has the name of the device and the number of workspaces. `running` while the daemon starts, 3 minutes at most; the time starts again when a daemon that was running starts again, but not at the next try after a failure. `failed` with the cause in `detail`: the error of the daemon, a refused token, no answer of Multica, a user with no workspace, a runtime of another user, or a runtime that the token for the broker cannot see. `todo` with no settings. |
| `multica_first_issue` | `person` | `done` when a run with a key of the kind `issue` ended with code 0. `failed` after a different end, until a good run: `The run ended with exit code 1. Open the issue in Multica to see the cause.` (or `with no exit code`). Also `failed` when a run did not start: `The run did not start. Look at "Needs you" on the page Now.` `running` while such a run is active before that. |

The adapter asks Multica in the background: at once after a change of the
settings, each 15 seconds while the part is not complete, and each 5 minutes
after that. `GET /api/onboarding` never waits for it. When Multica gives no
answer, `multica_runtime` tells it: `running` for 3 minutes, then `failed`. In
the first 3 minutes of the adapter, an error of the daemon does not show as
`failed`, because Multica can start at the same time.

The steps go to agents also, so `detail` never has the address of Multica (it is
in `GET /api/platforms`). When Multica does not answer, the cause is one of these
texts: `the connection was refused`, `the name is not known`, `the network has
no way to it`, `the TLS certificate is not good`, `no answer in 10 seconds`,
`HTTP 503` (the status), or `the request failed, or the answer is not from
Multica`. In the errors of the daemon,
`[address]` replaces URLs, IP addresses and host names.

The results are for one address of Multica. With a different address, or with no
settings, the adapter forgets them. A run that was active during a change of the
daemon settings does not count. The results are in `/data/multica-setup.json`.

### A usage limit

For an issue, the broker sends the event `limit.reset` when the usage limit of the
program ends ([wait and run again](api.md#wait-and-run-again)), and the adapter wakes
the agent.

A run that fails makes Multica wake the agent that gave the work. The comment of that
agent starts a new run of the agent at the limit, and the two agents wake each other
until the reset. To prevent this, only the first refused run of an issue and agent
fails. While that task waits for its wake-up, the broker takes back each later refused
run (`run.cancel`), and the adapter cancels it in Multica
(`POST /api/tasks/{id}/cancel`). The agent reads the new comments after the wake-up.

### The proxy to Multica

Code: `proxy.go`, `sandbox/cmd/multica-adapter/tools.go`. The base sandbox image has no
`multica` binary. `multica-adapter` copies `multica` from `/opt/multica/bin` into the
volume `groundcrew-tools-multica` (`/tools/bin/`) at its start, and the broker mounts
that volume read-only at `/opt/gc-tools` in Multica sandboxes only (`/opt/gc-tools/bin`
is last in `PATH`). The daemon names its own program in `MULTICA_CLI_PATH`, and the shim
changes this value to the path in the sandbox. The `multica` program in a sandbox
reaches Multica through the service `multica-relay` (port 18080 on the gateway address), which passes each
connection to port 8094 of the adapter. The manifest names this address (`relay`), so the
broker gives it to the runs of Multica as `MULTICA_SERVER_URL`, and only their sandboxes
have a network rule for it. The adapter passes each request, WebSocket included, to the
backend of the settings that are valid at that time, with the host header of the
backend. It adds no token: the sandbox gives its own. `503` when there are no settings,
`502` when Multica does not answer. The same fault gives one log line in an hour, until
Multica answers again.

`docker compose exec multica-adapter /usr/local/bin/multica-adapter check` asks Multica
through this proxy, and prints the answer in one line.

### The API for the daemon

Code: `daemon.go`, `sandbox/cmd/multica-adapter/shim.go`. The program
`multica-supervisor` in the container `multica-agent` uses this API, on port 8095 of the
adapter. Each request needs the token of the adapter in the header `X-GC-Token`.

`GET /v1/shim` gives the program `claude-shim` for the runs of the daemon. The `ETag` is
the SHA-256 of the file; with `If-None-Match` the answer is `304` when it is the same.

`GET /v1/multica/daemon?generation=N` gives the settings for the daemon. It
answers at once when `N` is not the current generation. If it is, it waits for
a change, 30 seconds at most. `-1` always gets an answer at once.

```json
{"generation":1798012800000,"source":"page","on":true,"url":"http://multica.example.com:8080","app_url":"","token":"mul_..."}
```

| Field | Meaning |
|---|---|
| `generation` | It changes with each change of the settings and with each start of the adapter |
| `source` | `page`, `file` (the environment and `secrets/`) or empty (no settings) |
| `on` | There is a Multica backend |
| `url`, `app_url` | The address of the backend, and the web address |
| `token` | The token for the daemon. For the source `file` it is the content of `secrets/multica_token`, or empty. |

`POST /v1/multica/daemon` with `{"state":"running","daemon_id":"...","error":""}`
reports the state of the daemon: `waiting`, `starting`, `running` or `failed`.
The adapter keeps only the last report, in memory, with at most 300 characters
of each text and with no token. It forgets the report when the settings of the
daemon change. `204`, or `400` for a body that is not correct.

`GET` answers `503` while the saved settings of the page
[cannot be used](#the-card-of-the-settings). `multica-supervisor` then
keeps its settings and its daemon, and asks again after 5 seconds.

`PUT /v1/multica/runs/{id}` gives the token of a run to the adapter, before the shim starts
the run. `id` is `MULTICA_TASK_ID`.

```json
{"token":"mat_...","workspace_id":"...","agent_id":"...","kind":"issue","task_id":"..."}
```

| Status | When |
|---|---|
| `200` | `{"task_tool":true}`: the run uses `gc-task`, and the adapter has the token. `{"task_tool":false}`: the box of the workspace is off, or the broker is an old one. The adapter does not keep the token then. |
| `400` | The body is not correct |
| `503` | The box is on, but the adapter has no connection to the broker now. Try again. |

`DELETE /v1/multica/runs/{id}` removes the token (`204`). The shim sends it when the run
ends. When the shim cannot send it, the adapter deletes the token after 24 hours. No agent
can use it after the end of the run. The tokens are in
`/data/runs/` (one file for each run, mode 0600, encrypted as the tokens above).

### The operations of gc-task

Code: `tasktool.go`, `documents.go`, `answers.go`, `internal/tasktool`, `sandbox/cmd/gc-task`. `gc-task` in
the sandbox sends an operation to the broker, and the broker sends it to the adapter as the
call `task.tool` ([API](api.md#task-tool-v1task)). The adapter finds the token of the run,
and does the operation at Multica with it. So Multica sees the agent, as with `multica`.

- An issue, a comment or a file must be in the workspace of the run.
- **A second try.** `gc-task` tries again when there is no answer (until 100 seconds after its
  start), with the same `request_id`. The adapter keeps the answer of each operation that
  changes something for 10 minutes, and gives it again. It does the same for each file that
  Multica has. The answer of Multica can also be lost, or the adapter can start again between
  the tries. Then a comment has an `Idempotency-Key`, and for `create`, `wake create`,
  `outcome`, `doc create` and `doc edit` the adapter looks at Multica first. A double is still possible in three rare
  cases: the lost answer of an upload, of a `create` with a closed status, and of a wake-up
  that came between the two tries.
- **Files.** The adapter sends an attached file to Multica, and puts its address in the
  text in place of the name (`![](./shot.png)`). One command can have 20 files, 50 MB each and
  100 MB together ([API](api.md#task-tool-v1task)). Multica itself (0.17.1) permits 100 MB for
  each file and has no limit for their number.
- **The words of `gc-task`** (its help) are the text that the agent gets in its instructions.

### The instructions of Multica

Code: `internal/multica/brief`. The daemon writes instructions with commands of `multica`
into the work folder (`CLAUDE.md`, `AGENTS.md`, `.agents/rules/`) and into the first message
of a run. The shim changes them after the broker answered that the run has `gc-task`, and
before the program starts. It also removes the skill `multica-platform` and the hook of
Multica for Antigravity, which need the program `multica`. (This hook brings a new comment to
an active run of Antigravity. It does not work in a sandbox, with or without `gc-task`.)

A new version of Multica can have different texts. Then the log of the run has the line
`the instructions of Multica changed: ...`, and the run goes on. Before you use a new version, run
`adapters/multica/check-instructions.sh` ([README](../adapters/multica/README.md)).

### The shim

Code: `sandbox/cmd/claude-shim`. The Multica daemon starts it in place of `claude`,
`codex`, `agy` or `grok`. It starts the run at the broker, with the token of the
adapter ([write an adapter](api.md#write-an-adapter)).

- It builds the key from the Multica environment and a marker file
  (`cmd/claude-shim/taskkey.go`): `MULTICA_WORKSPACE_ID`, `MULTICA_AGENT_ID`, the file
  `.multica/daemon_task_context.json`, `MULTICA_AUTOPILOT_RUN_ID`,
  `MULTICA_TASK_ID`.
- It sends the environment of the daemon, minus the denied names. It sends
  `MULTICA_AGENT_NAME` as `agent_name` and `MULTICA_TASK_ID` as
  `external_run_id`.
- It answers version questions of the daemon with a local program, and sends
  model probes to `POST /v1/probes`.
- It reads the broker address from `BROKER_URL` and the token file from
  `GC_TOKEN_FILE`.
- For an issue or a chat, it gives the token of the run to the adapter. When the answer is
  `task_tool`, it asks the broker for a run with `task_tool` and with no variable of Multica,
  and it [changes the instructions](#the-instructions-of-multica). When the broker is an old one,
  whose answer has no `task_tool`, it releases this run and starts it as with the box off. When
  the adapter gives no answer in 60 seconds, the run is as with the box off.
- It ignores the `limit` frame: the daemon gets only the exit code. The
  adapter wakes the issue when the block ends.
- For Grok, it starts a guard (`cmd/claude-shim/guard.go`), because Multica kills this shim
  with `SIGKILL` when it has the answer. The guard then ends the run
  ([when a program stops](api.md#a-stream-that-can-break-gc-runv2)) and removes the token of the run from the
  adapter. The next Grok run of the same task waits for the guard (10 seconds at most), so
  that two programs do not write one session.
