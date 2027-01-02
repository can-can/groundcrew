# Threat model

This document says what Groundcrew protects, what protects it, and what
does not. It is written from the code of 14 December 2026. The parts about
the secret store, the sessions of the portal, the page "Sign-ins and keys" and the check of
the GitHub token are from the code of 27 December 2026. What it says about the keys, the
tokens and the sign-ins that are not on the disk is from the code of 31 December 2026. Groundcrew is not
released, and no person outside the project did a security review of it.

Each statement names the file and the function that it comes from. "Not
verified" means: the code of this repository does not show it, or nobody
tested it.

**The short form:**

- Groundcrew runs an agent with no permission questions. The sandbox is the
  safety boundary. A sandbox is a Docker container, not a virtual machine.
- An agent in a sandbox **can read the model sign-in** of its program. The
  owner decided this.
- An agent in a sandbox **cannot read a GitHub token** when the GitHub
  proxy is on. But the agent can **use** each code account that the owner permits
  it, with all the rights of the account.
- OpenSandbox and the setup helper have the Docker socket. A person who controls
  OpenSandbox, or the broker, controls the Docker engine.
- An agent runs only read actions of a connected service, until the owner
  permits more for that service. This write rule is applied. It has unit tests, and
  it was verified from a real sandbox with a service that is not connected.
- An **own agent** (a coding agent on your computer that uses the API) has no sandbox of
  Groundcrew. It can use only what you turned on. But with jobs it **can get a GitHub token** (B9).
- The **remote entry** is the only part that the internet can reach, and it is off until you open it.
  Who has the key of a remote agent can do what you turned on for this agent, and no more (B10).
- Some parts are built but not verified to the end. The text says "not
  verified" at each of them.

## The parts

```mermaid
flowchart LR
  owner["Owner browser"]
  caller["Adapter<br/>(groundcrew, Multica, GitHub Issues)"]
  own["Own agent<br/>(Claude Code of the owner)"]
  remote["Remote agent<br/>(Claude Duet)"]
  cf["Cloudflare"]
  mac["Host agent of a Mac or a Linux machine<br/>(optional)"]

  subgraph engine["Docker engine"]
    subgraph net["Compose network"]
      broker["Broker<br/>8090 run API<br/>8091 sandbox API<br/>8092 portal and artifacts"]
      osb["OpenSandbox server<br/>has the Docker socket"]
      conn["OpenConnector"]
      arts["Open Artifacts<br/>(own network, no internet)"]
      relay["Relay"]
      door["Relay door"]
    end
    subgraph tnet["Network of the tunnel: no internet, no computer"]
      cfd["cloudflared"]
    end
    helper["Setup helper<br/>has the Docker socket, no network"]
    subgraph bridge["Default bridge"]
      sbx["Run sandbox<br/>agent program"]
      sign["Sign-in sandbox"]
    end
  end

  owner -- "B1: portal session / pairing / passkey, HTTP, port 3200" --> broker
  owner -- "B7: portal session, HTTP, port 3200" --> broker
  broker -- "B7" --> arts
  own -- "B9: token of the agent, HTTP, port 3200" --> broker
  caller -- "B2: broker token" --> broker
  remote -- "B10: HTTPS, key of the agent" --> cf
  cfd -- "connects out" --> door --> cf
  cfd -- "B10: only port 8094" --> door --> broker
  sbx -- "B3: run token" --> relay --> broker
  broker -- "B4: API key" --> osb
  osb -- "Docker socket" --> sbx
  osb --> sign
  helper -- "B4: docker exec: asks for work" --> broker
  broker -- "B5: runtime and admin token" --> conn
  mac -- "B6: TLS, Mac token, port 8093" --> broker
```

Published ports in `compose.yml`: the portal
(`${GC_BIND_ADDR:-127.0.0.1}:${GC_PAGE_PORT:-3200}`), the relay
(`${GC_GATEWAY}:18081`, the gateway address of the Docker default bridge), and
the port for the Macs (`${GC_MACOS_BIND:-0.0.0.0}:${GC_MACOS_PORT:-8093}`). The
broker listens on the port for the Macs only while a Mac has a token or a join
code is open (`macjoin.go`, `MacJoin.update`).
OpenSandbox also publishes one port for each sandbox, on the gateway address
of the default bridge, in the range 40000 to 60000
(`opensandbox/sandbox.toml`, `[docker]`).

## Assets

| Asset | Where it is | Who can read it |
|---|---|---|
| **Claude sign-in**: a token from `claude setup-token`. The code takes its life as 365 days (`admin.go`, `claudeTokenLife`). | The secret store, name `signin-claude`. A file `secrets/claude_oauth_token` that a person made goes into the store when it is new or changed (`secrets.go`, `takeHand`). | The broker. **Each `claude` run**: it is the environment value `CLAUDE_CODE_OAUTH_TOKEN` (`manager.go`, `envFileFor`). |
| **Codex and Grok sign-in**: a sign-in file with a refresh token | The secret store, names `signin-codex` and `signin-grok`. A file `secrets/codex_auth.json` or `secrets/grok_auth.json` that a person made is the first version of the sign-in (`loginservice.go`). | The broker has the full file. The sandbox of a renewal gets it for one renewal (`renew.go`). **Each run of that program** gets a copy with no refresh token (`logincodec.go`, `codexCodec.Access`, `grokCodec.Access`), in the memory of its sandbox (`/dev/shm`), until the run ends (`memlogin.go`). |
| **Antigravity sign-in**: a sign-in file with a refresh token | The secret store, name `signin-agy`. A file `secrets/agy_auth.json` that a person made goes into the store when it is new or changed. | The broker. **Each `agy` run gets the full file, with the refresh token** (`login.go`, `loginData`, `readLogin`), in the memory of its sandbox, until the run ends. |
| **GitHub token** of the first code account | The secret store, name `github-token`. A file `secrets/gh_pat` that a person made goes into the store when the store has no token, or when the file changes after that. Per-agent files `secrets/gh_pat_<agent>` are imported into the secret store (`github-agent-tokens`) on upgrade/finalize so the plain files on disk can be deleted. | The broker. A sandbox only when the GitHub proxy is off for that run. A build VM or a Linux machine during a job (`jobs_vm.go`). |
| **Tokens of the other code accounts, and keys of the GitHub Apps** | The secret store, names `code-<ID>`. The file `code-accounts.json` in the settings folder has the names and who can use each account, with no secret. | As above. The key of an app never leaves the broker: the broker makes a token of one hour with it. The token for a job is only for the repository of the job. |
| **Multica tokens** (optional): two personal access tokens, one for the daemon and one for the broker | `secrets/multica_token` and `secrets/bot_multica_pat`, or, when the owner gave them on the page, in the volume `groundcrew_multica_data`, encrypted with the key of the adapter. The daemon of Multica has the first one only in memory (`cmd/multica-supervisor/memory.go`). | The container `multica-adapter`. **The broker does not have them**: it only passes the values of the page to the adapter, one time, when the owner saves them. The container `multica-agent` gets the token for the daemon from the adapter (`GET /v1/multica/daemon`, only with the token of the adapter). No sandbox gets one of the two from Groundcrew. |
| **The token of a Multica run** (`mat_...`): Multica makes it for one run, and it has the rights of the agent in its workspace for 24 hours | With [`gc-task`](multica.md#agents-use-gc-task): in `/data/runs/`, encrypted with the key of the adapter (`internal/seal`), until the run ends (24 hours at most). Without it: the environment of the run. | With `gc-task`: `multica-agent` and `multica-adapter`. The broker and the sandbox do not have it. Without `gc-task`: also the broker, which passes it on, and the sandbox. |
| **The GitHub token of the adapter for GitHub issues** (optional) | The volume `groundcrew_github_issues_data`, encrypted with the key of the adapter | The container `github-issues-adapter` |
| **The keys of the adapters**: each adapter encrypts its files with one | The secret store, names `adapter-key-<platform>`. The adapter gets its key from the broker at its start (`GET /v1/adapters/{platform}/key`) and keeps it only in memory. | The broker, and the adapter of that platform |
| **Connector accounts**: the tokens of outside services | In OpenConnector, volume `groundcrew_connector_data`. Its encryption key (`connector-encryption-key`) lives in the broker secret store and reaches OpenConnector through a RAM-only `tmpfs` (`noswap`) file (`/run/gc-connector/encryption_key`), never `secrets/connector.env` or `docker inspect`. | OpenConnector. No sandbox. The broker has the admin token and the runtime token of the connector, not the tokens of the services. |
| **The Docker socket** | Mounted in `opensandbox-server` (`compose.yml`), in `groundcrew-agent-update` while an update of the Multica daemon waits (`adapters/multica/update.sh`), in `groundcrew-helper` ([B4](#b4-broker-to-opensandbox)), and in the container `groundcrew-setup` while an install or update from a release runs ([B8](#b8-the-install-and-the-update-of-a-release)) | OpenSandbox. This is the place with the most power: the socket gives control of the Docker engine, and usually of the computer. |
| **The Mac hosts** (optional module) | Each Mac runs the host agent `gc-host`. Its token is in the keychain of the Mac. A Linux machine has it encrypted for its TPM, or only in memory ([B6](#b6-broker-and-the-mac-host-agents)). | The broker can make, start, stop and delete build VMs and run commands in them. See `docs/macos.md`. |
| **The code of the owner** | Volume `groundcrew-work` (`/work/ws/...`), and on GitHub | A sandbox reads and writes the work folders that its run names. Through the GitHub proxy an agent reaches each repository that its code accounts can reach. |
| **The tokens between the containers**: the broker token, the API key of OpenSandbox, the admin and runtime token of the connector, the token of each adapter, the token of Open Artifacts | Only in memory: one `tmpfs` volume for each reader. The container `key-holder` makes the first four when they are not there, so they are new after each start of the computer (`compose.yml`). Each adapter and Open Artifacts make their own. | Only the containers that mount the volume. The broker mounts all of them, read-only. |
| **The control token of a sandbox** (execd) | Nowhere. The broker makes it from a key in the secret store (`sandbox-control-key`) and a random value in the label `gc.execd_nonce` (`innerkeys.go`). | The broker. The random value alone gives no access. |
| **The key of the secret store** | System secure storage on the host (macOS Keychain via `/usr/bin/security` with `-T /usr/bin/security`, or Linux TPM2 via `systemd-creds --with-key=tpm2`), or an `age`-encrypted passphrase file (`store/.key.age`) on computers without secure storage. Held in RAM-only `tmpfs` (`noswap`, `/run/gc-keys/store_key`) across broker restarts by `key-holder`. Optional recovery code wraps the same key in `store/.recovery.age`. New installations never write `secrets/store_key`. | The broker (through `keys_mem`, not mounted in `connector` or sandboxes), and the host user / unlock service. After a computer or outer-container restart, RAM is empty and the broker starts locked until unlocked. |
| **The sessions of the portal** | `/work/home/.settings/sessions.json` in the volume `groundcrew-key-homes` (`sessions.go`) | The broker. The file has the SHA-256 of the token of each session, the name of the browser, sign-in method/source/address, and times. It has no value that signs a browser in. |
| **The tokens of the own agents** | On the computer of the owner: in the login keychain of macOS. In the broker: only the SHA-256, in `/work/home/.settings/own-agents.json` (`own_agents.go`). | Each program of the same user can ask the keychain for it (B9). The file of the broker has no value that gives access. |
| **The keys of the remote agents** | At the maker of the agent, where the owner pasted the key. In the broker: only the SHA-256, in `/work/home/.settings/remote-agents.json` (`own_agents.go`). | The maker of the agent, and Cloudflare, which sees each request (B10). |
| **The key of the tunnel** | The secret store, name `tunnel-key`. While the remote entry is open, also in a `tmpfs` volume (`tunnel_mem`). | The broker and the container `tunnel`. Who has it can take the public address, but not open the remote entry. |
| **The passkeys of the portal** | `/work/home/.settings/passkeys.json` in the volume `groundcrew-key-homes` (`passkeys.go`) | The broker. Public keys, credential metadata, and per-host random user handles only. Never private keys. |

## What is inside a run sandbox

This list is the base of the rest of the document. A program in the sandbox,
and each command that it starts, runs as user `sandbox` (uid 1000) and can
read all of this.

| Thing | Detail |
|---|---|
| The model sign-in of the program of the run | See the table above. One run gets the sign-in of one program, in the memory of the sandbox (`/dev/shm`). When two runs of the same key are active at the same time, each can read the sign-in of the other. The broker removes the sign-in at the end of the run. |
| The work folders of the run | Read and write. Only the folders that the adapter named (`mounts.go`, `MountsFor`). The broker also reads and writes there: the skills of the program and the results of a job. An agent can put a link or a pipe there at any time, so the broker uses no path into a work folder. It opens the mount folder, which the agent cannot replace, and all other names are below it (`jobs_files.go`). |
| The home folder of the key | Read and write, `/home/sandbox`. It stays between runs of the same key. It has no sign-in. |
| The config folder of the program | A task of the broker (page, `groundcrew run`) has its own: `/work/ws/local/<task>/.claude-home` or `.codex-home`. Claude with `groundcrew run --direct`: `/work/claude/<agent>`. **All `--direct` tasks of the same agent name share it.** |
| The token for the sandbox API | `GC_JOBS_TOKEN`. Each run gets one. Good until the run ends. The token of an agent that is not in the list of macOS job agents cannot send a macOS job (`jobs.go`, `JobGrant.NoMacOS`). |
| The GitHub proxy token | In `GC_GH_PROXY` and `GIT_CONFIG_VALUE_0`. Good until the run ends. |
| The names of the code accounts | In `/home/sandbox/.gc/gitconfig`: the GitHub names and noreply addresses of the accounts that the agent can use, and names of their repositories, for the author of the commits (`gitidentity.go`). No token. An agent can write a different author into a commit: the author proves nothing. |
| `GH_TOKEN` | The placeholder `gc-github-proxy` when the proxy is on. The real token when the proxy is off. |
| Network | Deny by default. The permitted hosts are in boundary B3. |

Not in the sandbox: the Docker socket, `secrets/`, the secret store, the
local admin socket, the broker token, the OpenSandbox API key, connector tokens,
the refresh tokens of Codex and Grok.

The broker gives the environment in a file of mode 0600 in the memory of the sandbox. The
start command reads the file and deletes it before the program starts
(`manager.go`, `programCommand`; `memlogin.go`, `runEnvFile`). The values are then in the environment of
the program. This removes the file; it does not hide the values from the
program or from its child processes.

## Trust boundaries

### B1. Owner browser to portal

Code: `admin_api.go` (`AdminAPI`, `AdminHandler`), `sessions.go`, `link.go`,
`pair.go`, `passkeys.go`.

What protects it:

- **No fixed owner key.** There is no `secrets/broker_admin_key` file and no
  `Authorization: Bearer` check on TCP. A backup of `secrets/` cannot open the
  portal.
- **Local channel.** Host commands (`portal-link`, `approve`, `status`, `api`,
  `helper-wait`, `helper-note`, and the other broker CLI subcommands) talk to
  the broker over a Unix domain socket inside the broker container
  (`/tmp/groundcrew-admin/admin.sock`, folder mode `0700`, socket mode `0600`,
  owned by the broker user). It is not in any volume and not published on TCP.
  Anyone who can run `docker exec` on the Docker host can use it — the same
  boundary as before, when `portal-link` read the key file. Task sandboxes and
  other containers cannot reach it.
- **The session cookie.** `HttpOnly`, `SameSite=Strict`, 90 days of no use
  (sliding: active use extends the session and refreshes the cookie at most
  once in 24 hours). Its name has the port of the installation
  (`broker_session_<port>`), because a browser sends the cookies of `localhost`
  to all its ports. So a second installation on this computer gets this cookie
  too, as each program there that listens on a port of `localhost`. Its value
  is a random token of 32 bytes for this browser. The broker keeps only the
  SHA-256 of the token, in a file (`sessions.go`, `PageSessions`), so a new
  start or update of the broker does not sign a browser out. There are 20
  sessions at most: one more ends the session with the oldest use.
- **The list of browsers and passkeys.** The page Settings → Browsers shows
  each session (browser, sign-in method, source, address, sign-in time, last
  use) and each passkey. The owner can end one session, remove one passkey, or
  end all sessions and delete all passkeys (`Sign out of all`).
- **One-time links and QR codes** (`link.go`, `LinkCodes`). Only a signed-in
  browser or the local socket can make one (`POST /api/link`). A QR code link
  lasts 5 minutes; a terminal link lasts 30 minutes. Both work once, the broker
  keeps only a SHA-256 hash in memory (at most 10 unused links), and the code
  stays after `#` so it is not sent in request URLs. The address in a QR code
  uses only a verified signed-in non-loopback origin, `GC_PAGE_URL`, or a host
  LAN address when open — never an unauthenticated `Host` header.
- **6-character pairing requests** (`pair.go`, `PairCodes`). A new browser
  generates a waiting request with a 256-bit secret kept on that browser (only
  its SHA-256 stays in broker memory) and a 6-character display code (5-minute
  TTL). A signed-in browser or terminal looks up the code, sees the requesting
  browser and address, and explicitly permits or refuses it. After 10 wrong
  codes in 1 minute, authenticated code checks wait 1 minute (`429`,
  `Retry-After: 60`); unauthenticated callers have no endpoint to guess codes.
  At most 20 requests wait at once.
- **Passkeys** (`passkeys.go`, `PasskeyStore`). WebAuthn discoverable passkeys
  work only on `localhost` or an `https` hostname (never IP addresses or plain
  `http` LAN hosts), scoped per hostname (`rp_id`), with user verification
  (biometric or device PIN) required. Only public keys and random handles are
  stored.
- **A header on each `POST` and `DELETE`.** Over TCP, a request without
  `X-Broker-Page` gets `403`. A different web site cannot add this header
  because the broker sends no CORS answer, and `http.CrossOriginProtection`
  rejects cross-origin browser writes.
- **A content security policy** and other headers on each answer: scripts,
  styles, fonts and videos only from the portal, no frames.
- **The default address.** `compose.yml` publishes the portal on `127.0.0.1`.
  Opening or closing the portal in the home network goes through the setup
  helper, which accepts only the fixed words `open` or `close` — never an
  arbitrary bind address or command.
- **No token in the data.** `GET /api/state` has no token (`Admin`, comment
  and `LoginView`). The page builds text as text, never as HTML: React does
  this, and no file of `portal/` uses `dangerouslySetInnerHTML`.
- **Few packages.** The scripts of the page come from the broker, not from a
  different server. `portal/package-lock.json` pins each package with a
  hash, and the build runs no install script of a package (`npm ci
  --ignore-scripts`).

What does not protect it:

- **No TLS.** The portal is plain HTTP. On `127.0.0.1` this is not a problem.
  If the owner opens it to the home network (`GC_BIND_ADDR=0.0.0.0` or the
  "Open it in my home network" button), session cookies, one-time link exchange
  requests, and pairing secrets go over the LAN as plain text. Put a TLS
  reverse proxy (for example Tailscale Serve or Caddy) in front for encrypted
  access and passkey support. The cookie gets the `Secure` flag only when the
  request came with TLS or `X-Forwarded-Proto: https` (`setCookie`).
- **A stolen session cookie stays alive while used.** Because sessions slide on
  each use (90 days idle), a stolen session that keeps being used does not
  expire on its own until the owner signs it out in Settings → Browsers (the
  same as before, when a session holder could mint fresh links). A session
  holder can also open the portal in the home network, make links, approve
  codes, add a passkey (visible in Settings and deleted by `Sign out of all`),
  or sign out other browsers. Browser names come from `User-Agent` and are not
  proof.
- **A one-time link is a key until used or expired** (5 minutes for a QR code,
  30 minutes for a terminal link). Anyone who reads it and can reach the port
  gets full control of the portal. Terminal links appear in terminal output
  (so a coding agent running the install sees them, `ONBOARD.md`, rule 5).
- **Waiting pairing slots can be filled on an opened port.** Anyone who can
  reach an opened portal port can create 20 waiting requests and block
  6-character code pairing for up to 5 minutes (`429`). Active sessions,
  passkeys, QR/one-time links, and `groundcrew open` keep working.
- **`--admin-open`.** With this flag the broker makes no session check
  (`open: true`). Each person and each program that can reach the port has full
  control of the portal. A web site in the browser of the owner cannot: the
  `X-Broker-Page` check stays, and the portal answers only to the names
  `localhost`, an IP address and the name in `GC_PAGE_URL` (`ownName`). So a
  site that gives its own name the address of the portal (DNS rebinding) gets
  `421`. `compose.yml` does not use the flag. Use it only when a different
  layer does the sign-in (for example a private mesh network), and know that
  each device on that network is then an owner.
- **One owner.** There are no users and no roles.

What a person with portal control can do: stop runs, delete idle sandboxes,
end a usage block, read the state and the last 60 log lines, and start a
sign-in of a program. A new sign-in **replaces** the sign-in of the owner,
so this person can make the agents work with a different account. On the
page Tools this person can also add and remove connections and MCP servers,
select the agents of a service and permit write actions. In Settings this person can add and
remove the adapter of a task platform. On the page Settings this person can add hosts to the
network rules of new sandboxes. This person can also connect, replace and
remove code accounts, and select who can use them, so the agents
then work with a different GitHub account. This person also sees the page
"Sign-ins and keys": the names of all keys, their end times, and the names of 20
repositories of each code account. No page has the value of a key (`keys.go`,
`codeaccounts_api.go`, `onboarding.go`, `gitHubView`). And this person can start a run
(the first run on the page Setup, and a task with its own text from "New
task"). Such a run uses the model sign-in and the GitHub token of the owner.

### B2. Adapter to run API

Code: `server.go` (`Server.auth`), `manager.go` (`StartRun`),
`key/key.go` (`Validate`), `mounts.go`, `envpolicy/envpolicy.go`.

What protects it:

- **The broker token**, in the header `X-GC-Token`, compared in constant
  time. An empty token in the broker refuses all requests.
- **A platform token for each task platform** (`adapters.go`). It is good only
  for runs with keys of its platform, and for the events and calls of its platform. It
  cannot read the tasks of the owner or the settings of a different platform. It can also
  start a model probe. A probe runs with the sign-in of the program, in a sandbox that all
  platforms share. For Antigravity it only shows the models. For Grok it is a session of the
  program, so an adapter can give it a prompt, also at a usage limit. The broker token cannot use the routes of a platform. For an adapter, a run of a
  different platform is not there. An adapter can do harm to its own platform only: say that
  a task is closed (the broker then deletes its sandbox and its home folder, but not
  the work folder), or that the platform is off.
- **The manifest is a file of the installation**, so an adapter cannot give itself
  more capabilities.
- **Texts of an adapter are not trusted.** The page shows them as text, and an address must
  start with `http://` or `https://`.
- **The port is not published.** Only containers on the compose network
  reach port 8090. The network rules of a sandbox do not permit it.
- **Checks of the request.** The key has a fixed character set, so two keys
  cannot get the same sandbox. A path must be below `/work/ws/<a>/<b>` or
  `/work/claude/<agent>`, also after symbolic links are resolved. An
  environment name must be safe for a shell; the broker puts each value and
  each argument in shell quotes (`shellQuote`). A request cannot set
  `CLAUDE_CODE_OAUTH_TOKEN`, `GH_TOKEN`, `LD_*` or the telemetry values.
- **A sandbox is never made with no network rules.** `createBody` in
  `opensandbox.go` refuses a create with no "deny by default" policy.

What does not protect it:

- **The adapter is trusted for its platform.** With its token, an adapter starts each
  program with each argument, for each key and each folder of its platform.
  It can mount the work folder of a different task of the platform. Its runs use the
  same subscriptions as all others.
- **The broker token also reads all tasks.** `GET /v1/tasks` gives the prompts
  and the output of all tasks, with no secret values that the broker knows by
  their form (`redact.go`), and the token can stop or continue each task.
- **The request selects the code accounts.** The broker reads the `agent_name`
  of the request, and then the agent ID of the key, to select
  `secrets/gh_pat_<name>`. It adds the accounts that the owner permits for the
  key of the request (`CodeAccounts.candidates`). For a key of the platform `multica` with no
  `agent_name`, the broker takes `MULTICA_AGENT_NAME` of the request environment
  (`wire.RunRequest.FillLegacy`). In these files and in all lists of agents, an
  agent of another platform has the name of its platform (`rights.go`), so the
  rights of an agent of Multica are not for an agent of another platform with the
  same name. A path of a request must be in the folders of its platform
  (`mounts.go`, `envRoot`). One folder is not of one platform: `/work/claude/<agent>`, for
  `local` and `multica`. So the Multica adapter can use the config folder of the Claude tasks
  that ran with `groundcrew run --direct`.
- **The broker token is good for two platforms**, `local` and `multica`, and the
  request says which one. The second one is for a Multica daemon from before the adapter
  for Multica: it keeps this token until it has its new container. But one key ID
  is never a task of two platforms: a key of `multica` cannot have a
  `workspace_id` that the broker uses (`local`, `probe`, `signin`, `macos`), and the
  hash of all other platforms has the name of the platform (`key.go`,
  `Key.Validate`, `Key.ID`).
- **No TLS** between the adapter and the broker. They are on the same
  compose network.
- **No rate limit.** The only limit is the usage limit of the subscription.
- **The output of a run says that the program is at its usage limit.** An agent can write
  such a text itself. The program then gets no new run for some time, in all tasks. The
  broker reads the real usage each 15 minutes and ends a wrong block, and the owner can end
  it in the portal ("Run now").
- A run of a program with no sign-in gets `409` and does not start
  (`server.go`, `writeStarted`).

### B3. Sandbox to the outside

This is the most important boundary: the thing in the sandbox is an agent
that reads text from the internet and from repositories, and code that
nobody read.

#### B3a. The container

Code: `opensandbox/sandbox.toml`, `manager.go` (`create`), `sandbox.Dockerfile`.

What protects it:

- Each key has its own sandbox and its own home folder.
- The program runs as a user that is not root (uid 1000).
- OpenSandbox drops capabilities (`NET_ADMIN`, `NET_RAW`, `SYS_ADMIN`,
  `SYS_PTRACE`, `SYS_MODULE` and more), sets `no_new_privileges`, and limits
  the number of processes to 4096.
- CPU and memory limits: 2 CPUs and 4 GiB by default (`--cpu`, `--memory`).
- The control program in the sandbox (execd) needs a token. The sandbox has
  only the SHA-256 of that token (`execdauth.go`).
- When a task platform declares `"tools": true` in its manifest, its volume
  (`groundcrew-tools-<platform>`) is mounted **read-only** at `/opt/gc-tools`
  in sandboxes of that platform only. Only the adapter writes to the volume.
  Sandboxes of other platforms, local tasks and runs with `task_tool` do not
  mount it, and `/opt/gc-tools/bin` is last in `PATH` so a platform tool cannot
  take the place of `git`, `gh` or `claude`.

What does not protect it:

- **It is a container.** A fault in the Linux kernel or in the container
  runtime that lets a process leave a container breaks this boundary. There
  is no virtual machine around a sandbox. Which seccomp and AppArmor
  profiles apply: not verified (they are the defaults of the Docker engine
  and of OpenSandbox).
- **The home and the config folder stay.** A run can write files that the
  next run of the same key reads and executes: shell start files, git hooks,
  settings of the program. The tasks of the broker share no folder. With
  `groundcrew run --direct`, all Claude tasks of the same agent name share one
  config folder: one task can read the sessions of the other tasks and change
  the settings of the next task.
- No limit on disk space: not verified.

#### B3b. The network

Code: `opensandbox.go` (`NetworkPolicyFor`, `githubHosts`, `packageHosts`,
`modelHosts`).

The policy is "deny", plus a list of names. OpenSandbox applies it with its
egress container (`mode = "dns+nft"` in `sandbox.toml`).

| Permitted | Hosts |
|---|---|
| The relay | The gateway address of the bridge, port 18081 only (the sandbox API). For a sandbox of a task platform with a relay and without `task_tool`, also the relay of that platform (Multica: port 18080). |
| The model hosts of one program: the program of the run that the sandbox was made for | `claude`: `api.anthropic.com`. `codex`: `api.openai.com`, `chatgpt.com`. `grok`: `api.x.ai`, `cli-chat-proxy.grok.com`. `agy`: five `googleapis.com` hosts. |
| GitHub | `github.com`, `api.github.com`, `codeload.github.com`, `objects.githubusercontent.com`, `release-assets.githubusercontent.com`, two `actions.githubusercontent.com` hosts, and `productionresultssa0` to `31` `.blob.core.windows.net` (CI logs) |
| Packages | `registry.npmjs.org` |
| Hosts that the owner added | The names from the page Settings of the portal (`settings.go`, `Manager.networkPolicy`). None by default. |

What does not protect it:

- **The permitted hosts are ways out for data.** A request to a model host
  or to GitHub can carry data of the owner. For example, an agent can write a
  secret into a public gist through the GitHub proxy.
- **Web fetch is a way out too.** `POST /v1/webfetch` sends a `GET` to each
  public address that the agent names. The address can carry data in its
  path or query. The limit is 60 fetches for each task in one broker run.
- **Direct GitHub stays open** when the GitHub proxy is on. The sandbox
  reaches `github.com` directly, with no token.
- **How strong the name rules are** (DNS answers that change, a permitted
  host that passes traffic on, direct IP addresses): this is the work of the
  OpenSandbox egress container. Not verified in this repository.
- The rules are set when a sandbox is made. A sandbox with old rules is
  replaced only when it has no run (`pickSandbox`, `specID`).
- **Each host that the owner adds on the Settings page is a new way out.**
  The broker accepts a host name or all names below a name
  (`*.pythonhosted.org`). It refuses IP addresses, ports, paths, a full
  top-level domain, and names that end in `.local`, `.internal` or
  `.localhost` (`validHostRule`). An added host applies to all programs and
  all agents. Verified with unit tests; not verified with a real sandbox.

#### B3c. The sandbox API

Code: `jobs_api.go`, `jobs.go` (`JobService.Grant`, `GrantOf`),
`webfetch.go`, `connector.go`.

What protects it:

- **A token for each run**: 32 random bytes, only in the memory of the
  broker, removed when the run ends (`Manager.EndRun`). The token gives the
  key of the run; an agent cannot act for a different key.
- **A list of agents** for each service.
- **Web fetch** refuses addresses that are not public and connects to the
  address that it checked (`WebFetchService.dial`, `publicAddr`). It sends
  no cookie and no secret. So an agent cannot use it to reach the broker,
  the compose network, the LAN or a cloud metadata address.
- **The relay** passes TCP only to `broker:8091`. The Multica relay passes TCP
  only to `multica-adapter:8094`, and the adapter passes these requests only to the
  Multica backend of its settings. It adds no token. Only the sandboxes of Multica have a
  network rule for this relay.
- **The two Multica tokens** go only to the host name of the Multica
  settings. The adapter follows no redirect of a write, and none to a different
  host name or from `https` to `http`. A token that is saved on the page is not
  sent to a different server (scheme, host or port): the owner must type it
  again.

What does not protect it:

- The relay listens on the gateway address of the default bridge. Each
  container on that bridge can connect to it, also containers that are not
  from Groundcrew. They have no token.
- No TLS between the sandbox and the broker. The tokens go as plain text
  over the bridge of the Docker engine.

#### B3d. The model sign-in is in the sandbox

This is a decision of the owner: the model token stays in the run sandbox for
now. The official programs do the model
requests from the sandbox, so they need the sign-in there.

The result: **an agent, and each dependency that it runs, can read the
sign-in and send it out** through a permitted host.

| Program | What an attacker gets | For how long |
|---|---|---|
| Claude | The token `CLAUDE_CODE_OAUTH_TOKEN` | Until the token ends or the owner removes it at the provider. The code takes 365 days as its life. |
| Codex, Grok | An access token with no refresh token | Until the access token ends. Codex: a comment in `logincodec.go` says 10 days. Grok: not verified. |
| Antigravity | The full sign-in, with the refresh token | Until the owner removes it at the provider |

The broker keeps the refresh tokens of Codex and Grok out of the sandbox
(`Access` in `logincodec.go`), and makes Codex in the sandbox not able to
refresh (`CODEX_REFRESH_TOKEN_URL_OVERRIDE`). The network rules do not
permit the refresh hosts (`modelHosts`, comment). Only the sandbox of a
renewal has the refresh token (see "The broker itself"). There is no such
protection for Antigravity: its program renews the sign-in in each sandbox.

#### B3e. The GitHub token is not in the sandbox, but its rights are

Code: `ghproxy.go` (`GitHubProxy.ServeHTTP`, `forward`), `manager.go`
(`githubProxyFor`, `githubProxyEnv`).

`compose.yml` turns the proxy on for all agents
(`--github-proxy-agents=${GC_GITHUB_PROXY_AGENTS:-all}`).

What protects it:

- The sandbox gets a placeholder for `GH_TOKEN`. The real token stays in the
  broker. An agent cannot copy the token and use it later or from a
  different place.
- The proxy token is good for one run. After the run it is not valid, also in a connection
  that is still open: the proxy looks at the token at each request.
- The proxy connects only to a fixed list of GitHub hosts, on port 443.
- The key of the CA of the proxy is only in the secret store of the broker
  (name `github-proxy-ca`), which no sandbox mounts. The CA stays
  the same after a broker start, so that `gh` and `git` programs continue
  during an update. The broker makes a new one 30 days before its end (366
  days). Its name constraints limit it to the proxy hosts. The sandbox
  trusts it only in `gh` and in `git` for `https://github.com/`. As X.509
  defines the constraints, the CA could also sign names below the listed
  names (for example `x.github.com`).
- The broker writes a log line for each request (key ID, method, host, path,
  status).

What does not protect it:

- **The proxy adds a token to each request.** The owner selects which agents can
  use an account (`Access` in `codeaccounts.go`), but in an account there is no
  rule for repositories, no rule for branches and no rule for the type of request.
  During its run, an agent can do all that its accounts can do on GitHub: read
  each private repository that they reach, push to each branch,
  delete a branch, merge, change settings, make a gist. To protect a branch, use
  the branch rules of GitHub.
- So the scope of the account is the real limit. A GitHub App has only the
  permissions that the broker asks for (`AppForm`: code and pull requests; it
  reads checks and actions) and the repositories that the owner selected. For a
  token, use a fine-grained one with the least rights and the fewest repositories.
- **The agent can name the repository.** The proxy finds the account by the
  repository of the request. When a request has no name (some requests of `gh`), it
  takes the user name of the proxy address, which the agent can write, or the last
  repository of the run. This changes only which of the accounts of **that agent**
  is used.
- **With the proxy off, the sandbox has the token.** This is so when
  `GC_GITHUB_PROXY_AGENTS` does not name the agent, or `--jobs-url` is empty.
- **A macOS or Linux job has a token.** The broker gives a real token to the
  build VM or the Linux machine as `GH_TOKEN` (`jobs_vm.go`). With a GitHub App it is
  good for one hour and only for the repository of the job. An agent that can send
  jobs selects the command of the job, so it can read the token there.
- The proxy was tested with unit tests, with the real `gh` and `git` in
  containers, and in real runs.
- **The request selects the token file**, see B2.

**The connection of a GitHub App** (`githubapp.go`). The portal sends the browser to
GitHub with a random `state` value that is good for one hour and one time. GitHub sends the
browser back with a code, and the broker gets the key of the app with it. These pages
of the return have no session check, because the session cookie does not come with a
request from a different site; a return with a different `state` makes no account. The page after the selection of
the repositories has no `state`: it only makes the broker ask GitHub about its own apps, at most
each 2 seconds. The page
that opens GitHub is the only one of the portal that can send a form to `github.com`. This
was verified with a fake GitHub only.

#### B3f. Connector tokens never enter a sandbox

Code: `connector.go` (`ConnectorService.ServeHTTP`, `connectorAllowed`),
`connector_admin.go` (`ConnectorAdmin.Allow`), `connector_access.go`
(`Access.Has`), `connector_mcp.go`.

What protects it:

- A sandbox has no route to OpenConnector. The broker adds the runtime token
  of the connector (`--connector-token-file`). Only two headers of the
  request go on (`Content-Type`, `Idempotency-Key`).
- The broker permits only: read the catalog, read the connected accounts,
  list, search and read actions, and run one action. It refuses the
  connection API, the raw provider proxy, triggers, the MCP endpoint of
  OpenConnector and the admin API.
  So an agent cannot read a stored token and cannot make a connection.
- The broker does not follow redirects of the connector.
- **Who can use a service.** Each service has a list: all agents, workspaces or
  single agents. A service gets an empty list with its first account, so
  nobody can use it before the owner selects somebody. The broker knows the
  agent from the token of its run. It compares the platform, the workspace
  and the ID, not the name. An agent that is not in the list gets `403`, and
  the service is not in its list of connected accounts.
- **The write rule.** Before the broker runs an action, `ServeHTTP` calls
  `ConnectorAdmin.Allow`. Each service has a level that the owner sets on
  the page Tools: `read` (the default), `write` or `all`. An action
  above the level gets `403`. An action with no known type counts as
  destructive. Verified with unit tests, and from a real sandbox with a service
  that is not connected.
- **The call log.** The broker records each action that an agent ran, and
  each refusal (the last 500), with no input and no output of the action.

What does not protect it:

- **The rule needs the admin token of the connector.** `main.go` gives the
  `ConnectorAdmin` to the `ConnectorService` only when the file of
  `--connector-admin-token-file` is there and not empty. `key-holder` makes it in
  memory. With your own OpenConnector (`GC_CONNECTOR_URL`), that is the file of
  `GC_CONNECTOR_ADMIN_TOKEN_FILE`. With no such file the broker applies no
  rule, and an agent can run each action, also write and destructive
  actions, of each connected service. The broker log then has the line
  `connectors page: on false`.
- The type of an action (`read`, `write`, `destructive`) comes from the
  catalog of OpenConnector. A wrong type in the catalog gives a wrong
  decision.
- The levels and the call log are one plain file in the volume
  `groundcrew-key-homes` (`.connectors/state.json`). If the file is not good
  JSON, all services go back to `read`. The lists of the agents are in
  `.connectors/state-access.json`. If that file is not good JSON, nobody can
  use a service until the owner selects the agents again, and the broker keeps
  the bad file with the end `.bad`. If it is not there, each service that has
  an account is for all agents: this is the state of an older version.
- **An MCP server of a stranger.** The names and the descriptions of its tools,
  and its answers, are text that a stranger wrote and that an agent reads. It
  can try to change what the agent does. Its marks "only reads" are its own
  words too. The broker takes only an `https` address, and OpenConnector refuses
  an address in a private network. Add only servers that you trust.
- **Read actions are not harmless.** They give the agent the data of the
  connected accounts (mail, files, issues), and the agent has ways to send
  data out (B3b).

#### B3g. Neutral sandboxes and the task tool

Code: `task_tool.go` (`TaskToolService`), `manager.go` (`networkPolicy`,
`toolsVolume`, `envFileFor`), `adapters.go` (`getFile`, `putFile`).

When a run starts with `"task_tool": true`, the sandbox knows only Groundcrew
and talks to its task platform only through `/v1/task/...` on the sandbox API.

What protects it:

- **No platform token or platform address in the sandbox.** The broker omits the
  platform relay from the network policy, omits the tools volume mount (changing
  `specID` so an idle older sandbox is replaced), omits `relay.to` from the
  environment, and refuses (`400`) any request environment variable whose name
  starts with the platform prefix (`relay.to` up to the first `_`, or
  `wire.LegacyEnvPrefix`).
- **Bound to one run.** Each call uses the `Key` and `ExternalRunID` recorded in
  the run's `JobGrant` (from the bearer run token). A sandbox cannot name a
  different key or run. Runs without `task_tool` get `404`.
- **Per-run file isolation and limits.** Files live in
  `task-files/<run ID>/<in|out>/<id>` (mode `0600`) on the broker state volume,
  with 32-hex IDs checked by pattern. A sandbox can download only `out/` files
  that the adapter gave to its own run; an adapter can download only `in/` files
  uploaded by runs of its own platform. Limits: 50 MB per file, 20 files and
  100 MB per run (the files of a new operation replace those of an earlier one),
  4 operations at the same time per run, 1 MiB request and answer JSON, 60-second
  timeout, 10-minute file expiry after last use. When the run ends, active
  operations are cancelled and the run's folder is deleted.
- **No agent text in logs and token redaction.** Broker logs record only run ID,
  operation name, duration and answer kind. Refused messages pass through
  `safetext.Secrets`.

What does not protect it:

- **Operations have the rights that the adapter grants to the run.** The broker
  does not inspect `task` or `args`; the adapter must verify that any target
  task belongs to the workspace of `Key` and that the run is still valid. The adapter
  for Multica does this with the token of the run, and it refuses a task of a different
  workspace. In its workspace, an agent can read and change each task, as with `multica`.

### B4. Broker to OpenSandbox

Code: `opensandbox.go` (`Client.do`), `compose.yml`.

- The broker calls the lifecycle API of OpenSandbox with the header
  `OPEN-SANDBOX-API-KEY`. The key is 32 random bytes, only in memory
  (volume `opensandbox_mem`), and new after each start of the computer. Port 8080 of OpenSandbox is not published.
- **OpenSandbox has the Docker socket.** It must start containers. A person
  who controls the OpenSandbox process controls the Docker engine: each
  container, each volume, and usually the host.
- **The broker is one step from that power.** A person who controls the
  broker has the API key and can ask OpenSandbox for containers. What the
  OpenSandbox API permits in such a request (host paths, privileged mode):
  not verified.
- **The container `groundcrew-agent-update` has the Docker socket too.**
  `onboard.sh update` starts it on the Docker host when the Multica daemon has a
  new version. It runs one script of this repository as root, with no network
  and no open port, and it ends when the daemon has its new container. The setup container can also start it during a portal update.
- **The setup helper, `groundcrew-helper`, has the Docker socket all the time**
  (`scripts/lib-helper.sh`). It adds or removes an adapter, opens or closes
  the portal in the home network, starts or removes the tunnel (B10), or starts
  fixed update jobs for the broker. It
  runs as root, with no network and no open port, and it mounts the installation
  folder and nothing else of the computer.
  - It takes only fixed actions from the broker: `add` or `remove` with the
    name of a folder in `adapters/`, `network` or `tunnel` with `open` or `close`, and for
    a release `programs`, `update` or `auto-update` without arguments and
    `retry`, `return` or `works` with one name from the program table. No
    version, command, path, image or download address comes from the broker.
  - Nobody can send it a request. It asks the broker with `docker exec` over
    the local channel. A signed-in owner (B1) can request adapter changes,
    network switches, the remote entry, a release, or a retry. Automatic program updates and
    automatic Groundcrew updates have separate switches and both start off. For
    both `update` and `auto-update`, the setup container verifies the Sigstore
    signature of `release.env` against the pinned Groundcrew signing identity
    before pulling any image; for `auto-update`, it also enforces the bad-version
    skip list (`.groundcrew/release-skip`), `GC_MANUAL_BELOW` across skipped
    releases, and unrecognized `release.env` lines itself. The broker can request
    a one-step return after a failed task or discard the previous copy on
    success; a compromised broker can do either while that copy exists (and can
    already control OpenSandbox). No sandbox or agent API exposes a helper
    action.
  - A remove stops with a message while a run of that platform is active. The
    settings of the platform stay.
  - The files that it runs are those of the installation folder. A person who
    can write there controls the helper, and also each install and update.
  - `docker rm -f groundcrew-helper` removes it until the next update. The portal
    then shows commands for a terminal.
- The broker container itself has no Docker socket. It runs as uid 1000 in
  an image with no shell (`broker.Dockerfile`, distroless).
- **`key-holder` holds the volumes in memory** (`compose.yml`): a minimal
  `alpine` container (`user: "1000:1000"`, `network_mode: none`, `read_only: true`,
  `cap_drop: [ALL]`, `no-new-privileges:true`, `mem_limit: 16m`) that keeps the
  `tmpfs` (`noswap`) volumes while the broker container is replaced during an
  update. It also makes the tokens between the containers. Each other container mounts
  only its own volume, read-only: `connector` has `connector_mem`,
  `opensandbox-server` has `opensandbox_mem`, and the command groundcrew has `cli_mem`.
  Only the broker mounts `keys_mem`, with the key of the secret store.
  A start of the computer or of the outer container clears all of them.
- **The Docker socket reaches the memory too.** A person who controls the Docker
  engine can mount these volumes, or read the memory of the broker.
- The broker talks to execd in each sandbox over plain HTTP, at the address
  that OpenSandbox gives for the sandbox, with the header
  `X-EXECD-ACCESS-TOKEN`. The broker makes the token of a sandbox from its key and
  the random value in the label `gc.execd_nonce` (`innerkeys.go`), so a restarted
  broker finds it again, and the label alone gives no access. While the secret store is
  locked, the broker controls no sandbox. A sandbox of an older version has its token in the
  label `gc.execd_token` until the sandbox is replaced.
- The images of OpenSandbox are fixed by digest in `compose.yml` and
  `sandbox.toml`. The execd image is built from a fixed upstream commit plus our
  patches (`scripts/build-execd.sh`): on the computer of the owner, or by us for a
  release (B8).
- No TLS on the compose network.

### B5. Broker to OpenConnector

Code: `connector.go`, `connector_admin.go` (`ConnectorAdmin.do`,
`callbackProxy`), `compose.yml`.

- OpenConnector has no published port. The broker is its only client.
- The broker has two tokens of the connector: the runtime token (for agent
  requests) and the admin token (for the page Tools).
  `key-holder` makes both, only in memory, and they are new after each start of the
  computer.
- OpenConnector keeps the tokens of the outside services. Its encryption key
  (`connector-encryption-key`) is stored encrypted in the broker secret store
  and delivered to `connector` through a RAM-only `tmpfs` (`noswap`) file
  (`/run/gc-connector/encryption_key`, mounted read-only). The container wrapper
  reads the file into `OOMOL_CONNECT_ENCRYPTION_KEY` in process memory before
  `exec /usr/local/bin/open-connector serve`, so the key does not appear in
  `secrets/connector.env` or `docker inspect`. On upgrade from a pre-GC-8
  installation, `scripts/lib-unlock.sh` rotates the key via stdin using
  `node scripts/runtime-data.ts rotate-key` before deleting
  `secrets/connector_encryption_key` and `connector.env`. What the
  connector encrypts internally with it: verified with key rotation in tests;
  full internal audit of OpenConnector is outside this repository.
- OpenConnector can reach the internet; it must call the outside services.
  It is a program of a different project, fixed by digest at version 1.12.1.
- `GET /oauth/callback` of the portal has no owner check. It must not: the
  provider sends the browser there. The broker passes only this path to the
  connector, with no header of the portal, and removes cookies from the
  answer. The connector checks the `state` value. Not verified with a real
  OAuth sign-in.
- The origin of the callback address is `GC_PAGE_URL` in `.env`
  (`OOMOL_CONNECT_ORIGIN` in `compose.yml`); the default is
  `http://localhost:<GC_PAGE_PORT>`.

### B6. Broker and the Mac host agents

This boundary exists only while there is a Mac, a Linux machine or an open join code.
What is written here for a Mac is also true for a Linux machine, if there is no
other text.
`docs/macos.md`, "Security
model", has the full text. In short:

- The Mac connects out to the broker (port 8093, TLS 1.3). The Mac accepts
  only the certificate with the configured SHA-256 fingerprint
  (`hostlink/agent.go`, `sameCert`).
- The broker knows a Mac by its token. The broker keeps only the SHA-256 of
  each token and compares in constant time (`hostlink/server.go`,
  `Server.auth`).
- A Mac gets its token with a join code of the portal: 8 characters, one use, 30
  minutes, one code for each Mac. After 10 bad codes in 10 minutes all open codes
  end (`macjoin.go`, `JoinCodes`). So a person on the LAN can end an open code,
  and cannot find one. The join command has the pin of the public key of the
  broker, so the Mac takes the join script, the program and the token only from
  this broker.
- **The token of a Mac is in its keychain** (`macos/install-host-agent.sh`,
  `hostcmd/token.go`): the login keychain, or the system keychain when the host agent is
  a system service. `/usr/bin/security` reads it, so each program that runs as this user
  can read it too while the keychain is open, the same as the key of the secret store.
- **The token of a Linux machine is not in a file** (`linux/join.sh`). With a TPM 2, the
  token is encrypted for the TPM of this machine, and a system service puts it into
  `/run` at the start. With no TPM, it is only in memory. After a restart the machine asks
  the broker for a new one (`hostlink/ask.go`, `macask.go`), and the owner selects Allow in
  the portal.
- **What a question gives.** The file `~/.config/gc-host/ask` lets the machine ask. It
  gives no access: with a copy of it, a person can only make the portal show one more
  question. The page then says that more than one computer asks, and each question has a
  code that is also in the log of the real machine. The broker keeps the SHA-256 of the
  key, at most 4 questions for each machine, and an answer for at most 10 minutes. The page cannot
  show a trusted address of the machine that asks, because Docker can hide it.
- **An older host agent keeps its token in the file `~/.config/gc-host/token`.** It
  works with this version. The page Machines says it, and a new join command moves the
  token.
- For the jobs, the host agent runs only `tart`, and only for VMs with the name form
  `gc-<16 hex>`. It also runs one script on the Mac itself: the one that makes the
  image of the build VM. The script comes from the broker (`docs/macos.md`).
- **A person who controls the broker controls the build VMs** of each Mac,
  and uses the CPU, memory and disk of the Mac.
- **All jobs of a Mac share one build VM** and one macOS user. An agent that
  can send macOS jobs can read and change the code of all other projects in
  the VM, and it can read the GitHub token of a job that runs at the same
  time. See `docs/macos.md`, "Security model".
- **The broker sends jobs of its own** to a new Mac (`maccheck.go`): a fixed
  command with no code, and the sample test plan with the sample app from the
  broker image. These jobs get no token. An agent cannot send a job with this key and
  cannot choose a Mac. The page
  shows the last lines of a check job that failed; the broker removes secrets and
  addresses from them by pattern.
- The film of the check stays on the volume of the key homes. Only the session of
  the owner can read it (`GET /api/macs/{name}/film`), and the name must be in the
  list of the Macs.
- **A build VM can reach the LAN of the Mac** and the internet. It is not
  limited as a sandbox is.
- **A Linux machine has no VM between the jobs and the machine.** The host agent
  runs each job as its user, and this user controls Docker, so a job controls the
  machine (`hostlink/linux.go`). This is why the machine must have no other work
  (`docs/linux.md`, "Which machine"). A person who controls the broker, and each
  agent that can send Linux jobs, controls the machine. Its agents are a list of
  their own: an agent of a Mac cannot send Linux jobs, and an agent of a Linux
  machine cannot send macOS jobs (`jobs.go`, `JobService.Submit`).
- A join code is good for one system: with the code of a Mac, a Linux machine
  gets no token (`macjoin.go`).
- `docs/macos.md` says that this module was not run on a Mac in its present
  form.

### B7. The artifacts

Code: `artifacts_gate.go` (`artifactGate`), `artifacts.go`.

An agent writes the pages, so a page can have hostile scripts. The daemon of
Open Artifacts has no sign-in: each program that reaches its port is the owner.

What protects it:

- Only the broker reaches the daemon. It has a Docker network of its own, with
  no internet and no open port. A sandbox has no route to it.
- **The gate.** The broker passes a request for `localhost:3200` on only with the
  session cookie of the portal. There the owner reads, comments, asks and
  shares. The cookie is `SameSite=Strict` and never goes on to the daemon.
- **An origin for each part.** The page of an agent runs at
  `<id>.frame.localhost`, an editor at `<type>.type.localhost`. The browser does
  not send the cookie there, and a script there cannot read `localhost:3200`. A page at a
  different port of `localhost` has the cookie, but cannot change an artifact: the gate
  refuses a request from another origin.
- **One folder for each key.** The broker names the caller of each tool call. The
  daemon refuses each path that is not in the folder of the caller. Verified from
  a second sandbox: the list is empty, and the first artifact is `not_granted`.
- Agents cannot share (`share`), and the service cannot fetch (`import`).
- Only a comment or a request of the owner starts a run, at most 20 in one hour
  for each task.

What does not protect it:

- **The frame around an artifact and the portal have the same origin.** The frame
  is code of Open Artifacts, from one fixed commit, and no agent can change it.
  But a fault in it that lets a page run a script in the frame also gives that
  script the portal.
- **The names `*.frame.localhost` and `*.type.localhost` have no cookie check**,
  because the browser does not send the cookie there. Their addresses have an ID
  or a token of 80 bits or more. A program on this computer that knows such an
  address can read that page.
- **A comment is an instruction to an agent.** The owner can copy hostile text
  into it. This is the same as for a prompt.
- The text of a page can try to deceive the owner. The frame around the page
  shows that an agent made it, not that it is true.

### B8. The install and the update of a release

Code: `install/install.sh`, `install/start.sh`, `scripts/lib-release.sh`,
`scripts/lib-host.sh`, `scripts/release.sh`. An install from the repository does not
have this boundary: it builds its images from the files that the person has.

- **What a person trusts.** The first install downloads `install.sh` and the
  bootstrap `release.env` over HTTPS from `ez2.dev` (or pulls `:latest` for one
  container), so the very first installation trusts the website or registry once.
  After a verifying release is installed, every subsequent update (`groundcrew
  update`, portal manual updates, and automatic updates) checks public GitHub
  Releases directly and verifies `release.env` and `release.env.bundle` with
  digest-pinned Sigstore `cosign` v3.1.7 (`gc-verify` inside `setup.Dockerfile`)
  against the pinned identity (`can-can/groundcrew`,
  `.github/workflows/release.yml@refs/heads/main`, issuer
  `https://token.actions.githubusercontent.com`) and Fulcio certificate
  repository ID OID `1.3.6.1.4.1.57264.1.15` (`1515771191`). OID `1.23`
  (Deployment Environment) is not checked because GitHub leaves it empty on the
  signing job. Downgrades are rejected, and temporary network or Sigstore TUF
  errors fail closed without installing.
- **Release signing and pipeline boundaries.** The workflow
  `.github/workflows/release.yml` builds and tests releases on GitHub-hosted Linux
  runners from `refs/heads/main`. Its baseline commit comes from the highest
  verified signed `release.env` certificate (OID `1.3.6.1.4.1.57264.1.13`,
  repository ID `1515771191`), never from mutable tags. Only the isolated `sign`
  job has `id-token: write`; it checks out no repository code, runs no repository
  scripts, uses no caches, and signs `release.env` into `release.env.bundle` with
  digest-pinned Sigstore `cosign` bound to `can-can/groundcrew`,
  `.github/workflows/release.yml@refs/heads/main`, and repository ID `1515771191`.
  Reusable images (`execd`, `relay`, `artifacts`) come only from the previous
  verified signed release's `images.env` digest (`release.sh`, `reused_digest`),
  never mutable `inputs-*` tags, and `:latest` moves only after signing by the
  immutable digest inside the signed `release.env`.
- **GitHub account boundaries for automated updates.** Dependency auto-merge
  (`.github/workflows/deps-update.yml`) and automatic dependency releases rely on
  three GitHub settings: the agent GitHub App has no `Workflows` or `Packages`
  write permission; only the owner can approve the `release` environment (with 2FA
  enabled on the GitHub account); and branch protection on `main` blocks force
  pushes and deletion. A direct push of an allowlisted minor/patch bump to `main`
  skips the 3-day pull request wait, so harm requires both a compromised writer
  and a compromised upstream dependency. Write and signing workflows never use
  workflow caches and never run repository scripts in privileged jobs.
- **One value fixes all the rest.** `release.env` on the website has the version and the
  digest (SHA-256) of the setup image. The setup image has the digests of all other
  images (`images.env`) and the checksums of the agent programs
  (`scripts/programs.txt`). So the registry cannot give a different content for a
  version, and a changed program of an agent maker does not go into a sandbox.
- **The setup container has the Docker socket** (`lib-host.sh`, `start_setup`): it starts the
  services. It runs as root, only for the time of an install, an update or a command
  such as `platform add`. It has no open port. It mounts the installation folder and
  nothing else of the computer. The helper can start it for the jobs in B4.
- **The program catalog is another trust boundary.** The four official downloads
  use addresses in the installed release. The setup container compares versions
  and verifies the selected bytes against the catalog. A repository writer can
  bypass the waiting period and checks or select an unsafe official version.
  A compromised vendor can supply a bad build. The catalog cannot redirect
  downloads or request a downgrade. A return uses only the last saved files
  and verifies their local checksum. Only the program being checked receives
  its own sign-in. No work volume, code account or connector is attached.
- With one container the host command checks the container version before each
  use. It copies only the known regular files when the version differs. A
  person who controls that container can run code as the host user on the
  next command. Previously this happened on the next update.
- **The command does not need root.** A user who can use Docker has, by this, the power of
  root on most computers. The install does not change this.

**The Docker socket and `--privileged` in one container.** With
`docker run --privileged … groundcrew`, all of Groundcrew has its own Docker engine:

- The socket of the computer is not in the container. OpenSandbox, the setup container and
  an update control only the engine inside.
- But `--privileged` gives the container all capabilities and all devices of the machine
  that runs Docker. **It is not a safety boundary against a person who controls the
  engine inside, OpenSandbox or the broker**: that person can reach the machine. On a
  Mac that machine is the Linux VM of OrbStack or Docker Desktop, with the folders that
  the VM shares. For an agent in a sandbox nothing changes: it is in a container with no
  such rights, inside the engine inside (B3a).
- With a repository in such a container, `sh scripts/groundcrew unlock` and the unlock
  service on the computer look for the container: it has the folder of the repository as a
  mount, and its engine has a broker of this folder. They give it the key of the secret
  store through stdin of `docker exec`, never in an argument. So a person who can start a
  container with this folder can get the key. That person can use Docker and has the power
  of root already.
- The gain is order, not safety: nothing of Groundcrew is in your Docker beside the
  container and its volume, and each Groundcrew has its own networks and volumes.

**Two installations on one computer.** The browser sends a cookie to each port of
`localhost`, so each installation has its own cookie name (`broker_session_<port>`,
`admin_api.go`). A broker gets also the cookie of the other one, but cannot use it: it knows
only its own sessions.

### B9. An own agent to the broker

Code: `own_api.go`, `own_agents.go`, `own_files.go`, `own_page.go`, `own_connectors.go`,
`skills/groundcrew/api.sh`, `skills/groundcrew/send.sh`.

A coding agent on the computer of the owner calls `/v1/` at the address of the portal. It runs as
the owner, outside of each sandbox of Groundcrew.

What protects it:

- **The owner permits each agent.** The agent shows a code, and the signed-in owner compares it on
  the page (the way of `pair.go`: 5 minutes, one time). Nothing is selected at the start. "All
  agents" in the list of a service does not include own agents.
- **A token for each agent**, 32 random bytes. The broker keeps only the SHA-256. `Remove access`
  ends it at the next request. It ends also after 30 days with no request. It is not valid for the
  portal, the run API or the API of the sandboxes.
- **The token is in the keychain.** `api.sh` gives it to `security` and to `curl` by standard input:
  it is in no argument, no file and no output. `api.sh` sends it only to this
  computer: it checks the address from `GC_URL` and the one that `groundcrew skill install` saved (the
  file `address` of the skill) in the same way, before it reads the token.
- **No web page can call the API.** A request with `Origin` or `Sec-Fetch-Site` gets `403`, before
  the broker looks at the token. A name other than `localhost` gets `421` (DNS rebinding). The
  API sends no CORS header.
- **One folder for each agent and task.** All file requests go through `os.Root`: `..`, a link that
  leads out, and a pipe do not open. The results of a job go out as a download, never as a page.
- **The same rules as for a sandbox**: the write rule of the connector and its log, the limits of the
  jobs, the count of failed tests.

What does not protect it:

- **An agent that can send jobs can get the GitHub token of the job.** It selects the command of the
  job, and the job has the token as `GH_TOKEN` (B3e). With a GitHub App the token ends after one hour
  and is only for that repository. With a personal token it has all the rights of that token.
- **The keychain does not protect against other programs of the same user.** Each of them can run
  `security` as `api.sh` does.
- **A program that controls Docker on this computer controls Groundcrew already** (B1, local channel).
  It can permit itself. So the page with the code protects against a mistake, not against a hostile
  program that runs as the owner.
- **The `Host` header is no proof.** It stops a browser. A person on the LAN who reaches the port
  (`GC_BIND_ADDR`) can write `localhost` there. They still need a token, and there is no TLS.
- **Text of issues, mails and logs comes from other people.** The agent reads it with the rights of the
  owner on this computer. Keep the permission questions of the coding agent on.
- **The level of a service is for all agents.** To let only the own agent write is not possible.
- **A job gets all files that git does not ignore**, also new ones. `send.sh` prints the names of the
  new files. It does not know if one is private.
- **The name of an agent is its own text.** Another program can use the name "Claude Code". The code is
  the proof.

### B10. A remote agent to the broker

Code: `remote_entry.go`, `remote_mcp.go`, `remote_page.go`, `compose.tunnel.yml`,
`scripts/lib-tunnel.sh`. Check with real containers: `scripts/test/remote_try.sh check`.

An agent in the cloud of its maker calls `https://<address of the owner>/mcp`. The request goes to
Cloudflare, through the connection that `cloudflared` opened from inside, to the relay `door`, and to
port 8094 of the broker. No port of the computer or of the router opens.

What protects it:

- **Off until the owner opens it.** With the switch off, the broker has no listener on port 8094, and
  the two containers are not there. The listener is also closed while the secret store is locked.
- **A listener of its own.** It knows one path, for one host name. Each other request gets the same
  empty `404`, with or without a key. The portal, the run API, the sandbox API and the API of the own
  agents are on other ports, and the rule of the own agents (only the name `localhost`) is as before.
- **A key for each agent**, 32 random bytes. The broker keeps only the SHA-256. No key, a wrong key and
  a removed key get the same empty `401`, with no name of a product. `Remove access` ends the key at the
  next request. It ends also after 30 days with no request. It is not good for another API, and the
  token of an own agent is not good here.
- **Nothing is selected at the start**, and "All agents" in the list of a service has no remote
  agents. There is no tool for jobs, so a remote agent does not come to a GitHub token or a machine.
- **cloudflared can reach only the relay.** Its network has no internet and no address of the computer
  (`gateway_mode_ipv4: isolated`, from Docker Engine 28; the setup helper refuses an older one). The
  relay has three fixed routes: the remote entry, and the two addresses of Cloudflare for a tunnel. So
  a wrong service address at Cloudflare, or a person in the account at Cloudflare, does not reach the
  portal, the connector or the home network.
- **The setup helper takes two words** for it: `tunnel open` and `tunnel close`. The key of the tunnel
  does not go through the helper.

What does not protect it:

- **Cloudflare ends the TLS.** It can read each request and answer, with the key of the agent in it. A
  person who controls the account of the owner there can do this too, or send the address elsewhere.
- **The key is the only proof.** Who has it is the agent, from each place. There is no second step and
  no list of addresses. Make a new key when you do not know where the old one is.
- **No limit for requests or wrong keys** yet, other than those of Cloudflare. A key has 256 bits, so
  trying does not find one.
- **The answer is for a model in the cloud.** The names of the services that you turned on leave your
  computer. An agent that follows injected instructions can give them to others.
- **`cloudflared` is a program of Cloudflare**, in the official image at a fixed digest. It runs with no
  root, no capabilities and a file system that is read-only.

### The broker itself

The broker is the centre. A person who controls the broker process has: all
files in `secrets/`, the secret store with its key and so all sign-ins and refresh tokens,
the OpenSandbox API key (and so the Docker engine, see B4), the connector
tokens, and the build VMs.

The broker still does some work with the sign-ins itself:

- **It keeps the refresh tokens of Codex and Grok, and does not send them.**
  Before a sign-in ends, the broker gives it to the official program in a
  sandbox for this one renewal (`renew.go`, `Manager.RenewLogin`), and reads
  the login file that the program writes. That sandbox runs no agent and has
  no volume, no GitHub token and no other token. It can reach only the
  sign-in hosts and the API hosts of the program (`RenewNetworkPolicy`), and
  the broker deletes it only after it writes the new sign-in to the store.
  When the broker stops during a renewal, the sandbox stays: the next broker
  takes the new sign-in out of it (`leftRenewal`), and deletes it after 30
  minutes once the stored sign-in no longer needs it.
- **It does not read the usage of an account itself.** The official program
  gives the values: in the output of each run (`ratelimit_watch.go`), or as
  the answer to a question. The question is a run of the program in its probe
  sandbox (`official.go`, `Manager.AskUsage`), with the sign-in of the program
  and no other token. A test (`TestNoDirectRequestToAModelProvider`) fails
  when any `.go` file under `sandbox/` has an `http://` or `https://` literal
  pointing to a model provider API.
- **Sign-in from the portal:** the broker starts the official command in a
  sign-in sandbox and reads the result out of it. That sandbox has no
  volume and can reach only the sign-in hosts (`SignInNetworkPolicy`). The
  Claude token goes through the output of the command; the broker does not
  log it (`signin.go`). Verified on the test engine
  (19 December 2026): a real sign-in of each of the four programs, to its
  end.

Secrets at rest:

- **A new installation writes no key and no token into `secrets/`.** The master keys are
  in the secure storage of the computer, the certificate for the machines
  (`machines-cert`) and the keys of the adapters are in the secret store, and the tokens
  between the containers are only in memory. `scripts/add-mac.sh` prints the join block once
  to stdout and never writes `secrets/mac_<name>.join`.
- **An older installation keeps its files until the move ends**, because the older version
  must be able to come back. After the new version passes its checks, the master and
  connector keys are rotated and read back, and each secret opens (`unlock-finalize`), these
  files go away: `store_key`, `connector_encryption_key`, `connector_admin_token`,
  `connector_runtime_token`, `broker_token`, `opensandbox.env`, `connector.env`,
  `adapter_*_token`, `hosts_cert.pem`, `hosts_key.pem`, `mac_*.join`, and the files that a
  person put there and that are in the store (`claude_oauth_token`, `gh_pat`, `gh_pat_*`,
  `*_auth.json`, `elevenlabs_api_key`). From then on, no older version can use this
  installation.
- **These files of a person stay**, because Groundcrew does not make them:
  `multica_token` and `bot_multica_pat`, the files that `GC_CONNECTOR_TOKEN_FILE` and
  `GC_CONNECTOR_ADMIN_TOKEN_FILE` name, and the values `GC_TEST_ACCOUNTS` and
  `ELEVEN_LABS_APIKEY` in `.env`.
- **The built-in store** (`secretstore/builtin.go`) is one file for each
  secret in the folder `store/` of the volume `groundcrew-login-store`,
  mode 0600. It encrypts each value with AES-256-GCM. The master key lives in
  macOS Keychain (`-T /usr/bin/security`), Linux TPM2 (`systemd-creds --with-key=tpm2`),
  or an `age` scrypt-wrapped file (`store/.key.age`, passphrase >= 12 chars,
  3-fail exponential backoff 1 min to 15 min persisted across restarts in
  `unlock-attempts.json`, refused over non-loopback plain HTTP). An optional
  26-character recovery code wraps the same key in `store/.recovery.age`.
  Key rotation writes an encrypted `.rotation` recovery file so a power loss
  mid-rotation never loses a secret: the broker starts locked, and the new key opens
  the secrets with the new and with the old key. OpenConnector gets its new key only
  after the secret store has it (`connector-encryption-key-next`). The unlock service
  does the last steps of a move that stopped. The name, the version and the time of a
  secret are bound as AAD: a file copied to a different name does not open.
  During runtime the master key stays in RAM-only `tmpfs` (`noswap`) so broker
  updates stay unlocked while machine or outer-container reboots clear RAM. On a
  kernel before 6.4, `noswap` does not exist: there the key can go to the swap space.
- **Legacy 24-hour plain files in `groundcrew-login-store`** are removed
  immediately by `unlock-finalize` (`st.DropOld()`) once the upgrade verifies
  that every encrypted secret opens cleanly. If an upgrade rolls back before
  Step 4, they stay intact so the older version still runs.
- **A hand-placed file in `secrets/`** (`claude_oauth_token`, `gh_pat`,
  `gh_pat_*`, `*_auth.json`, `elevenlabs_api_key`) is imported into the secret
  store and deleted on `groundcrew update` / `groundcrew unlock --setup`. If
  dropped manually later, the page "Sign-ins and keys" lists it for deletion.
- **The home folders of the sandboxes are plain files** in the volume
  `groundcrew-key-homes`, and they have no sign-in. A sign-in and the environment of a run are only
  in the memory of the sandbox (`/dev/shm`), and the broker removes them at the end of the
  run. When it cannot, for example because it stopped, it does so after its start and before it
  pauses the sandbox (`memlogin.go`, `cleanMemory`). Antigravity renews its sign-in
  itself, so its whole folder is in memory during a run, and the conversations are links to
  the disk. An agent can still copy a sign-in into a file of its own (B3d).
- **`/dev/shm` of a sandbox, and `/run` of a Linux machine, can go to the swap space.** Docker
  has no setting against it for `/dev/shm`. Use an encrypted disk or encrypted swap when
  this is important.
- The memory of the broker has a copy of each secret that it used.
- The broker removes secret values from error texts of OpenSandbox and execd
  before it logs them (`redact.go`, `redactBody`). This is a filter by
  pattern, not a guarantee.

## Attacker and result

| Attacker | What they get | What stops them |
|---|---|---|
| **An agent that follows injected instructions** (text in a web page, an issue, a file of a repository), in a run sandbox | Commands as uid 1000 in that sandbox. The model sign-in of the program (B3d). All files of the work folders and of the key home. All rights of the GitHub token on GitHub during the run (B3e). The read actions of all connected services, and the write or destructive actions of each service where the owner set that level (B3f). 60 web fetches. Ways to send data out: the model host, GitHub, web fetch. Files that stay for the next run of the same key, and, with `groundcrew run --direct`, for the next Claude task of the same agent name. | No route to the broker run API, the portal, OpenSandbox, OpenConnector, the LAN or other sandboxes. No Docker socket. No `secrets/`. No copy of the GitHub token (proxy on, no macOS jobs). No connector token. No refresh token of Codex or Grok. The work folders of other keys are not mounted. |
| **An own agent that follows injected instructions**, on the computer of the owner | All that the coding agent can do there, which Groundcrew does not limit. In Groundcrew: the services, jobs and artifacts that the owner turned on for it, and with jobs the GitHub token of the job (B9). | The list of the owner, the level of each service, `Remove access`, and the permission questions of the coding agent. |
| **A person on the internet**, with the remote entry open | Learns that the address answers: an empty `404` or `401`. With the key of a remote agent: what the owner turned on for that agent. Today this is the list of its services. | No open port. One path, one key for each agent, and `Remove access` (B10). |
| **A malicious dependency** that runs in a sandbox (an npm package, a build script, a test) | The same as the row above. It runs as the same user, with the same files, environment and network. It needs no injected text: a normal `npm install` is enough. | The same as the row above. The package host is `registry.npmjs.org` only, so the code cannot download a second stage from a different host; it can get one from npm or from GitHub. |
| **A person on the LAN**, default settings | Nothing. The portal is on `127.0.0.1`. The relay and the execd ports are on the gateway address of the Docker bridge. If that address answers from the LAN on the Docker engine in use: not verified. | The bind addresses. And for each port its own authentication: portal sessions/pairing/passkeys, run token, execd token. |
| **A person on the LAN**, portal opened to the LAN (`GC_BIND_ADDR=0.0.0.0`) | The sign-in page (and can fill the 20 waiting pairing slots for 5 minutes, blocking 6-character code sign-in while other methods still work). With a view of the network traffic: the session cookie or pairing exchange, because there is no TLS; then full portal control (B1). With `--admin-open`: full portal control at once. | No fixed key to guess; explicit owner approval for pairing codes, one-time links, or passkeys, when the traffic is not visible to them. |
| **A person on the LAN**, with a Mac or an open join code | Port 8093 (default bind `0.0.0.0`). With no token: the join script, the install script and the program `gc-host` (no secret), and tries of a join code. They can end the open codes with 10 bad ones. | TLS 1.3, and a token for each Mac; a wrong token gets "refused" and a log line. The limit for bad codes. At most 128 connections with no token, each with a time limit; one more ends the oldest one. A flood of new connections can still keep a new connection out, but not end the one of a Mac. |
| **A person with a copy of `secrets/` and the Docker volumes (or an offline disk backup)** | **Cannot open the secret store** or the encrypted data of OpenConnector and the adapters, except with the passphrase of the owner when the store has one (`.key.age`). Gets the code of the owner, the conversations of the agents, the settings, and the files of a person that stay (see "Secrets at rest"). Cannot open the portal: there is no fixed owner key. | The master key is in macOS Keychain, Linux TPM2, or an `age`-wrapped passphrase file. The tokens between the containers and the sign-ins of the runs are only in memory. The keys are new after an upgrade, so a backup from before it cannot open the store of today. A backup from before still opens its own old copy: make new sign-ins if a person got it. |
| **A person with a copy of the volume `groundcrew-login-store` alone** | The names of the secrets, their versions and times. No value, when the store is encrypted. Legacy 24-hour plain files are removed immediately once `unlock-finalize` completes. A session of the portal: nothing (the list is not in this volume, and it has only hashes). | AES-256-GCM with the master key in system secure storage or `age`-wrapped passphrase; RAM-only `tmpfs` (`noswap`) during runtime. Not verified by a person outside the project. |
| **A person who controls the broker container** | All of the two rows above together, with each secret of the secret store as plain text, plus control of the Docker engine through OpenSandbox. | Nothing in Groundcrew. |

## Not done yet

Each item was checked in the code.

- **The remote entry is in its first part.** A remote agent can only ask what it can use. There are no
  tools for the services or the artifacts, no page in the portal, no limit for requests and no list of
  the calls yet. It was not tested with a real address at Cloudflare.
- **The own agents work only on macOS**, and only on the computer with Docker. The scripts store no
  token on Linux.
- **No real connection of a connector service was made.** The write rule
  was verified from a real sandbox with a service that is not connected; a
  connection with an API key or an OAuth app is not verified.
- **No rule in the GitHub proxy** for branches or types of request, and none for
  the repositories of an account (`ghproxy.go`, `forward`).
- **The model sign-in is in the sandbox** (decision of the owner, "for
  now").
- **The renewal of the Codex and Grok sign-ins needs functions of the
  programs that a new version can change** (`renew.go`): the request
  `account/read` of `codex app-server`, and the setting
  `GROK_AUTH_EARLY_INVALIDATION_SECS` of `grok`. Measured on 28 December 2026
  with codex 0.179.0, grok 1.0.116 and a local sample token service (no real
  sign-in): both programs write the new sign-in to their file. When the
  renewal fails, the broker tries again after 1, 2, 4, 8, and then 15 minutes
  while the sign-in is still valid (and at most 1 minute once it has expired),
  and the runs use the sign-in until it ends. The portal shows the error.
- **The full sign-in file of Antigravity**, with the refresh token, goes
  into each `agy` sandbox.
- **No TLS** on the portal, the run API, the sandbox API, or between the
  broker and OpenSandbox, execd and OpenConnector. Only the listener for the
  Macs has TLS.
- **No audit log file for portal actions.** The broker writes a log line for
  most owner actions (stop a run, delete a sandbox, cancel a job, clean-up,
  a refused sign-in, a sign-in of a program) to the log of the container.
  The portal shows the last 60 of 200 lines that the broker keeps in memory
  (`logring.go`). There is no separate record that an attacker with portal
  control cannot fill or that stays after the container is made again. The
  call log of connector actions is a file (the last 500 calls).
- **No users and no roles.** One owner.
- **Not verified for the keys and tokens that left the disk.** A real TPM 2 chip
  (the checks use one in software); a restart of a real Mac with the sign-in of the
  person (the checks lock the keychain of a virtual Mac); Docker Desktop (`tmpfs` with
  `noswap`); a Linux kernel before 6.4; and the move of the container `multica-agent` with a real
  Multica server.
- **The broker container still mounts the full folder `secrets/`.** The
  design of 27 December gives each container only its own files. That part
  is not built.
- **No store service.** A different secret store (for example of a cloud)
  needs the protocol and a program of its own. They are not built.
- **The secret store was tried in one test installation, with sample
  secrets.** With Docker on Linux: an update that takes the plain files, an
  update that fails and goes back to the old version, a wrong key file, and
  a Codex and a Claude run that got their sign-ins from the store. No real
  sign-in was renewed there.
- **The check of the GitHub token was not tried with a real token.** The
  end time comes from the header `GitHub-Authentication-Token-Expiration`,
  and the form of its value is not in the documents of GitHub. When the
  broker cannot read it, the page says that GitHub did not tell an end.
- **The added hosts** (`settings.go`) are not verified with a real sandbox,
  and there is no added host for one program or one agent only.
- **Sandbox escape is not in scope of a test.** Nobody tested the sandbox
  against a container escape, and nobody tested the egress rules against DNS
  tricks.
- **Not tested on each Docker engine.** `scripts/tested-engines.txt` has those that were
  tested. Docker Desktop is not one of them. The bind address of the relay and of the
  sandbox ports depends on the engine.
- **First install trusts the website; there is no `move-to-release`** (B8).
  Updates on any verifying installation check Sigstore `cosign` signatures, but
  a brand-new `curl ... | sh` install still trusts `ez2.dev` once. Moving a
  source-tree installation to releases (`groundcrew move-to-release`) and
  pausing automatic updates while the secret store is locked are not built.
- **The terms of each provider are yours to read.** Groundcrew runs the official
  programs with your own sign-in. It does not know the terms of your subscription.
- **Some names of Multica are in the code** (see the table "Names" in
  `docs/api.md`).

## What the owner can do today

- Keep the portal on `127.0.0.1`. To use it from a different computer, use
  an SSH tunnel or a private mesh network with TLS, not `GC_BIND_ADDR` on a
  shared LAN. Then set `GC_PAGE_URL` in `.env` to the address that the
  browser uses.
- Add a host on the Settings page only when a task needs it.
- Connect GitHub with a GitHub App, or with a fine-grained token: only the
  repositories of the tasks, only the rights that are necessary. Permit an account
  only for the agents that need it. Protect the main branch on GitHub.
- Keep each connected service at the level `read`, unless a task needs
  more. To turn the connector off for agents, set `GC_CONNECTOR_AGENTS` in `.env` to a value that names no
  agent, for example `none`. An empty value does not work: the compose file
  uses `${GC_CONNECTOR_AGENTS:-all}`, and an empty value becomes `all`.
- Think of each model sign-in as a thing that an agent can copy. Remove a
  sign-in at the provider when a run did something that you did not expect.
- Do not give a task to an agent together with data that must not leave the
  computer.
- Make a recovery code on the page "Sign-ins and keys", and keep it in a password
  manager. A backup of the volumes does not open without the key of this computer, the
  passphrase or this code.
- Turn on jobs for an own agent only when you would also give it the GitHub token of the
  repository. Connect GitHub with a GitHub App: its token for a job ends after one hour. Remove the
  access of an agent that you do not use.
- Look at the page "Sign-ins and keys". Delete a file that it names, and renew a key before
  its end.
- On the page Settings, sign a browser out when you do not know it.
