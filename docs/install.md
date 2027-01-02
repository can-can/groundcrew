# Install Groundcrew

This document takes you from nothing to a first finished task.

> **What was tested, and where.** `scripts/tested-engines.txt` names the Docker
> engines that the install was tested on. **Docker Desktop is not tested on a real
> computer.** Read `docs/threat-model.md` before you give Groundcrew a token that has value.

Contents:

1. [What you need](#1-what-you-need)
2. [Install](#2-install)
3. [Open the portal](#3-open-the-portal)
4. [Sign in a program](#4-sign-in-a-program)
5. [Connect GitHub](#5-connect-github)
6. [Connect a service](#6-connect-a-service)
7. [Run a task](#7-run-a-task)
8. [Stop, update, back up](#8-stop-update-back-up)
9. [Problems](#9-problems)

## 1. What you need

| Thing | Why |
|---|---|
| Docker | All parts run in containers. `compose.yml` uses a volume `subpath`; old versions of Docker do not have it. The oldest version that works: not verified. Docker Compose is necessary only for the install from the repository. |
| 10 GB of free disk space | For the images. The work of the tasks comes on top. The install stops with less, before it changes anything. |
| A processor with amd64 or arm64 | There are images for these two. |
| A connection to the internet | To get the images and the agent programs. The install from the repository gets also the source of OpenSandbox. |
| A subscription for Claude or for Codex | The `groundcrew` command runs these two programs. The broker can also run Antigravity and Grok, but only for a different adapter. |

Each sandbox has a limit of 2 CPUs and 4 GiB of memory.

## 2. Install

There are three ways. They give the same Groundcrew.

| Way | The command | For whom |
|---|---|---|
| [One command](#one-command) | `curl -fsSL https://ez2.dev/groundcrew/install.sh \| sh` | A computer with Docker. The services are containers of your Docker. |
| [One container](#one-container) | `docker run …` | All in one container with its own Docker engine. Nothing of Groundcrew is in your Docker beside it. More than one Groundcrew on one computer. |
| [From the repository](#from-the-repository) | `sh scripts/onboard.sh install` | A person who changes the code of Groundcrew. It builds the images. |

In this document a command starts with `sh scripts/onboard.sh`. That is the third way.
For the two others, use the command `groundcrew`:

| From the repository | One command, one container |
|---|---|
| `sh scripts/onboard.sh install` | `groundcrew install` |
| `git pull` and `sh scripts/onboard.sh update` | `groundcrew update` |
| `sh scripts/onboard.sh status` | `groundcrew info --json` |
| `sh scripts/onboard.sh portal-link` | `groundcrew open` |
| `sh scripts/onboard.sh wait`, `mac-join NAME`, `platform add NAME` | `groundcrew wait`, `groundcrew mac-join NAME`, `groundcrew platform add NAME` |
| `docker compose logs SERVICE` | `groundcrew logs SERVICE` |
| `docker compose down` | `groundcrew uninstall` |

### One command

```sh
curl -fsSL https://ez2.dev/groundcrew/install.sh | sh
```

It needs Docker and nothing else: no copy of the repository, no root and no `sudo`. It
gets the images and builds none.

1. It writes the folder `~/.groundcrew` with the settings and the keys, and the command
   `groundcrew` in `~/.local/bin` (or in `~/bin` or `/usr/local/bin`, when only that
   folder is in your `PATH`).
2. It starts the services and prints a one-time link to the portal. You can start there
   at once.
3. It downloads the sandbox. The portal shows the progress, and a sign-in that you
   started waits for it.

- **The command was stopped** (the terminal closed, no connection): run it again. It
  continues with the parts that are there. The settings and the keys stay.
- **A port is in use.** The portal takes the first free port from 3200 on, the
  connection of the Macs from 8093 on, and the relay from 18081 on. The install says
  this. For a port that you choose:
  `curl -fsSL https://ez2.dev/groundcrew/install.sh | sh -s -- --port 3300`.
- **Claude Code, Codex, Antigravity and Grok** come from their makers, at a fixed version with a
  fixed checksum (`scripts/programs.txt`). They are not in our images. When one does not
  come, the install continues without it, and `groundcrew update` tries again.
- **Docker Desktop.** A service of Groundcrew needs a port at an address in the network of
  Docker, and Docker Desktop does not give that. So the command starts
  [one container](#one-container) there.
- **To delete it:** `groundcrew uninstall` removes the services, the sandboxes and the
  images. The settings, the sign-ins and the work of the tasks stay, and a new install
  uses them. `groundcrew uninstall --delete-data` deletes them too.
  Images that were on this computer before the install stay.
- **One direct installation on each Docker.** Its volumes have fixed names. When they are
  there and `~/.groundcrew` does not have their keys, the install stops and changes
  nothing: they are the data of a different installation. For a second Groundcrew, use
  [one container](#one-container).

### One container

```sh
docker run -d --name groundcrew --privileged --restart unless-stopped \
  -p 127.0.0.1:3200:3200 -v groundcrew:/data ghcr.io/can-can/groundcrew
docker logs -f groundcrew
```

The second command shows the progress and then the one-time link. The container has its
own Docker engine: the services, the sandboxes and their images are inside it, and all
data is in the volume `groundcrew`.

- **`--privileged`** is necessary because a Docker engine runs in the container.
  `docs/threat-model.md`, "The Docker socket", tells what this means.
- **The command `groundcrew`** is in the container: `docker exec groundcrew groundcrew open`.
  To have it on your computer too, run the `curl` line of the first way. It finds the
  container and installs only the command. It stops when `~/.groundcrew` still has the
  keys of a direct installation, and tells how to move them.
- **A different name:** when the name of the container is not the name of the volume, add
  `-e GC_NAME=<name>`. The container does not know its name, and the texts have it.
- **A second Groundcrew** on this computer needs a different name, volume and port:

  ```sh
  docker run -d --name gc-two --privileged --restart unless-stopped \
    -p 127.0.0.1:3300:3300 -e GC_PAGE_PORT=3300 -v gc-two:/data ghcr.io/can-can/groundcrew
  ```

- **For Macs and Linux machines**, add `-p 8093:8093`, and `-e GC_LAN=<the address of this
  computer in your network>` for the join command.
- **Update:** `docker exec groundcrew groundcrew update`. The tasks continue. The version is
  in the volume, so a new container with the same volume has it too. A new container with a
  newer image updates the volume, but a new container ends the tasks that run. When the
  newer version does not run, the old one continues.
- **To delete it:** `docker rm -f groundcrew`. The data stays in the volume, and a new
  container with this volume continues with it. `docker volume rm groundcrew` deletes the
  data. After that, `groundcrew uninstall` deletes the command on your computer.

### From the repository

From the repository root:

```sh
sh scripts/onboard.sh install
```

Run it as the user who owns the repository folder: this user must be able to
use Docker, and no root and no `sudo` are necessary. The files in `secrets/`
belong to user 1000, the user of the broker (see
"What `scripts/setup.sh` writes").

The command builds the images. It ends with a one-time link to the portal. The link is good for 30
minutes and for one use. A second run on a complete installation changes
nothing: no new key and no new start of the broker. The one-shot service
`work-init` runs again at each start (Compose runs it at each `up`). It
changes nothing in an installation that is complete.

| Command | What it does |
|---|---|
| `sh scripts/onboard.sh install` | The install. A new start of the broker (or of an adapter with tasks inside, for example Multica) is necessary after a new image, or a change of its configuration (`.env`, a compose file, the gateway). When it is necessary and runs are active, the command stops with exit code 3. With `--restart-now` it starts again and ends these runs. |
| `sh scripts/onboard.sh update` | The update after `git pull`, while runs are active: they continue. See [Update](#update). |
| `sh scripts/onboard.sh status` | Prints the state of the steps as JSON. It changes nothing. |
| `sh scripts/onboard.sh wait` | Waits until a step changes, at most 5 minutes (`--minutes N`), then prints the status. |
| `sh scripts/onboard.sh portal-link` | Prints a new one-time link. |
| `sh scripts/onboard.sh mac-join NAME` | Prints a new join command for a Mac that you added in the portal (`docs/macos.md`). |
| `sh scripts/onboard.sh platform add NAME` | Adds the adapter of a task platform: `multica` or `github-issues`. `platform list` shows the adapters, and `platform remove NAME` removes one. See [Task platforms](#task-platforms). |
| `sh scripts/onboard.sh cli` | Installs the command `groundcrew` on this computer. See section 7. |

`install`, `status` and `wait` use the compose files of the broker that
runs. A new installation has only `compose.yml`. Each adapter of a task platform adds
its file, and an older installation can have `compose.macos.yml` for Macs in `.env`.
`COMPOSE_FILE`, in the environment or in `.env`, has priority.

`scripts/tested-engines.txt` names the Docker engines that the install was
tested on. For a different engine, the status says `"tested": false`.

### What the command does

These are the single commands, as a reference:

```sh
docker run --rm --network bridge -v "$PWD":/gc -w /gc alpine:3 sh scripts/setup.sh
sh scripts/build-execd.sh
sh scripts/build-relay.sh
sh scripts/build-artifacts.sh
sh scripts/build-sandbox.sh
docker compose up -d --build
```

| Command | What it does |
|---|---|
| 1. `scripts/setup.sh`, in a container on the default bridge | Writes the local settings. See the next table. |
| 2. `scripts/build-execd.sh` | Runs `git` in a container (the host needs no `git`). Gets OpenSandbox at the commit in `opensandbox/UPSTREAM`, applies the patches in `opensandbox/patches/`, and builds the image `opensandbox-execd:stdin-close`. This is the control program that OpenSandbox puts into each sandbox. |
| 3. `scripts/build-relay.sh` | Builds the image `groundcrew-relay:dev`: the small program that passes the traffic of the sandboxes to the broker. It has its own image, so that it stays while the broker gets a new version: the requests of the agents wait in it. |
| 4. `scripts/build-artifacts.sh` | Builds the image `groundcrew-artifacts:dev` from the source of Open Artifacts, at the commit in `artifacts.Dockerfile`. This takes some minutes. |
| 5. `scripts/build-sandbox.sh` | Builds the image `groundcrew-sandbox:dev` from `sandbox.Dockerfile`: Claude Code, Codex, Antigravity, Grok, `gh`, the tools `web-fetch` and `macos-run`, and small programs such as `jq`, `python3` with Pillow (no `pip`), `file`, `zip`, `unzip`, `xxd` and `ss`. The build stops when one of the last seven does not work. This build is large. Then it writes the IDs of this image and of the execd image to `.env`, as `GC_SANDBOX_REV`. |
| 6. `up -d --build` | Builds the image `groundcrew-broker:dev` and starts the services. |

The services after command 6:

| Service | What | Open port |
|---|---|---|
| `broker` | The broker: run API, sandbox API, portal | `127.0.0.1:3200` (the portal and the artifacts). `0.0.0.0:8093` for the Macs (`GC_MACOS_BIND`, `GC_MACOS_PORT`): the broker listens on it only while there is a Mac or an open join code. |
| `opensandbox-server` | Makes the sandboxes. It has the Docker socket. | None |
| `connector` | OpenConnector: the accounts of outside services | None |
| `artifacts` | Open Artifacts: the pages, documents and slides of the agents (`docs/artifacts.md`) | None. Only the broker reaches it. |
| `relay` | Lets the sandboxes reach the sandbox API of the broker | `<gateway>:18081` |
| `work-init` | Runs one time at each start. It makes the top folders of the volumes and sets their owner. | None |

The container `groundcrew-helper` is beside them. It is the **setup helper**: it adds or removes
an adapter, opens or closes the portal in the home network, or starts an update from the portal. It has the Docker socket, no network and no port
(`docs/threat-model.md`, B4). The install and each update start it. `docker rm -f groundcrew-helper`
removes it until then, and the portal shows commands in place of the buttons. Do this also when
you go to an older commit that has no `scripts/lib-helper.sh`: that version does not remove it.

The sandboxes are not services of the compose file. OpenSandbox makes them
as containers on the default bridge of the Docker engine.

### Task platforms

The broker knows no task platform. An adapter connects one, in a container of its
own. The folder `adapters/` has the adapters:

| Name | Platform | Services | Document |
|---|---|---|---|
| `multica` | Multica | `multica-adapter`, `multica-relay` (open port `<gateway>:18080`), `multica-agent` | `docs/multica.md` |
| `github-issues` | GitHub issues | `github-issues-adapter` | `docs/github-issues.md` |

In the portal, open Settings, Setup, and select **Add adapter**. The setup helper does the
work, the page shows the progress, and then the form of the platform comes in the same
place. You can close the page: the work continues. The same in a terminal:

```sh
sh scripts/onboard.sh platform add multica
```

The command adds the compose file of the adapter to `COMPOSE_FILE` in `.env`, builds its
images and starts its services. The adapter makes its token for the broker itself, only in
memory.
Then connect the platform in the portal. For Multica, the broker
starts again, because it gets the address of `multica-relay`. Its runs continue.

`platform remove NAME` stops the services of the adapter, and the broker deletes the
sandboxes of its tasks. The settings of the platform stay in the volume of the adapter.
After a new `platform add`, they are there again.

### What `scripts/setup.sh` writes

The script must run in a container on the default bridge, because it reads
the gateway address of that bridge. It makes and prints no key.

| File | Content |
|---|---|
| `.env` | `GC_GATEWAY=<gateway address>`. If the line is there, the script changes its value. |
| `secrets/` | An empty folder, for the files that you put there yourself |
| `opensandbox/sandbox.toml.local` | A copy of `opensandbox/sandbox.toml` with the gateway address in `host_ip` and `publish_host` |

**Where the keys and the tokens are.** No key and no token of Groundcrew is a readable
file on the disk:

- The key of the secret store is in the keychain of the Mac, in the TPM of a Linux
  computer, or in a file that only your passphrase opens.
- The tokens between the containers are only in memory. The service `key-holder` makes
  them, and they are new after each start of the computer.
- The sign-in of a program is in the memory of its sandbox, and only during a run.

**An installation from an older version** has files with keys and tokens in `secrets/`. They
stay until `groundcrew update` or `groundcrew unlock --setup` verifies the new version,
makes new keys and deletes the files. Until then, the older version can come back by itself.
After that, a return to it is not possible.

You can run the script again: it changes no key file of an older version. At each run it
sets the owners and the modes again. "The owner" is the owner of the repository folder.

| Path | Owner : group | Mode |
|---|---|---|
| `secrets/` | user 1000 : group of the owner | 0710: the owner can open a file by its name and cannot list the folder |
| `secrets/opensandbox.env`, `secrets/connector.env` (only from an older version) | the owner | 0600: `docker compose` of the older version reads them as this user |
| All other files in `secrets/` | user 1000 : 1000 (the broker) | 0600 |
| `.env`, `opensandbox/sandbox.toml.local` | the owner | Not changed |

`secrets/`, `.env` and `*.local` are in `.gitignore`.

### Settings in `.env`

All are optional, but `GC_GATEWAY`. The scripts write `GC_GATEWAY`,
`GC_SANDBOX_REV` and `GC_COMMAND`.

| Name | Default | Meaning |
|---|---|---|
| `GC_GATEWAY` | Written by `setup.sh` | The gateway address of the default bridge |
| `GC_SANDBOX_REV` | Written by `build-sandbox.sh` | The ID of the sandbox image, `-`, and the ID of the execd image. The broker gets it as `--image-rev`. Do not change it by hand. |
| `GC_PAGE_PORT` | `3200` | The port of the portal on the host. After a change, run `groundcrew skill install` again. |
| `COMPOSE_FILE` | `compose.yml` | The compose files, with `:` between them. `platform add` and `platform remove` write it. |
| `GC_COMMAND` | Written by the install and the update | How you call the command `groundcrew` from each terminal and folder, for example `docker exec groundcrew groundcrew` or `sh ~/groundcrew/scripts/groundcrew`. The portal shows its commands with it. A value that you set stays. When you return to a version that does not have this setting, it can stay in `.env`. |
| `GC_MULTICA_RELAY_PORT` | `18080` | Only with the adapter for Multica: the port of `multica-relay` on the gateway address. Set it when a different program uses this port. |
| `GC_PAGE_URL` | `http://localhost:<GC_PAGE_PORT>` | The address of the portal in the browser of the owner. The broker uses it as its portal address (`--page-url`), and the connector uses it as the origin of the OAuth callback address (`OOMOL_CONNECT_ORIGIN`). Set it when you open the portal at a different address. |
| `GC_BIND_ADDR` | `127.0.0.1` | The address of the host where the portal listens. The portal has no TLS: read `docs/threat-model.md`, boundary B1, before you change it. |
| `GC_INSTANCE` | `main` | The name of this broker. A broker manages only the sandboxes with its name. |
| `GC_GITHUB_PROXY_AGENTS` | `all` | The agents whose sandboxes get no GitHub token |
| `GC_WEBFETCH_AGENTS` | `all` | The agents that can read public web pages |
| `GC_CONNECTOR_AGENTS` | `all` | The agents that can use connected services. For each service you select its agents on the page Tools ([Who can use it](#who-can-use-it)). |
| `GC_CONNECTOR_URL` | `http://connector:3000` | The address of a different OpenConnector that you have already. Without it, the connector of this compose project is used. |
| `GC_CONNECTOR_TOKEN_FILE` | empty: the connector of this compose project | The file in `secrets/` with the runtime token of that connector |
| `GC_CONNECTOR_ADMIN_TOKEN_FILE` | empty: the connector of this compose project | The file in `secrets/` with the admin token of that connector. A name of a file that is not there: the page Tools connects nothing, the rules for the agents do not apply, and you connect accounts on the page of that connector. |
| `GC_ARTIFACTS_AGENTS` | `all` | The agents that can make artifacts (`docs/artifacts.md`) |
| `GC_AUDIO_AGENTS` | empty | The agents that can make audio with ElevenLabs (`all`, or agent IDs). Needs the file `secrets/elevenlabs_api_key`. |
| `GC_AUDIO_VOICE` | empty | The ElevenLabs voice ID of spoken lines. Empty: the voice "Jessica", that each ElevenLabs account has. |
| `GC_MOBBIN_AGENTS` | empty | The agents that can search Mobbin (`all`, or agent IDs). Needs a Mobbin sign-in in the portal. |

An empty value is the same as the default (`all`). To turn a service off,
use a value that names no agent, for example `none`.

A list has names or IDs with a comma between them. An agent of a task platform
that is not Multica has the name of the platform before it, for example
`github-issues/reviewer`.

## 3. Open the portal

On a desktop computer, `groundcrew` or `sh scripts/onboard.sh install` opens
the portal in your browser automatically with a one-time link (30 minutes, one
use) and prints the link in the terminal. For a new link at any time, run
`groundcrew open` (or `sh scripts/onboard.sh portal-link`). A new start of the
broker ends unused links.

If your browser is on a different computer (for example over SSH), run this
command there first, and keep it open. The link then works in that browser:

```sh
ssh -L 3200:127.0.0.1:3200 <Docker host>
```

### Add a phone, a second computer, or a second address

There is no fixed owner key to copy or store. Sign in on another browser in any
of three ways:

1. **QR code or 6-character code from a signed-in browser:** select **Add a
   device** in the navigation bar (or **Settings → Browsers**).
   - If the portal still listens only on this computer (`127.0.0.1`), select
     **Open it in my home network** (restarts the broker on `0.0.0.0` without
     stopping active runs; the portal uses plain HTTP on the LAN — see
     `docs/threat-model.md`, boundary B1), or put it behind a reverse proxy or
     private HTTPS address (for example Tailscale Serve) and open that address.
   - Scan the 5-minute one-time QR code with a phone, copy the one-time link,
     or open the portal on the new browser and enter the 6-character code shown
     there into your signed-in browser to confirm and permit it.
   - To close the portal back to this computer only, select **Close home
     network** in **Settings → Browsers** (or run `sh scripts/onboard.sh network
     close`).
2. **Passkey (Touch ID, Face ID, or device PIN):** on `localhost` or an `https`
   address, select **Add a passkey** in **Settings → Browsers** (or the offer
   banner on **Now**). On future visits to that address, sign in with one click.
   Passkeys do not work on an IP address or plain `http` LAN address.
3. **Emergency terminal sign-in (when no browser is signed in):** run
   `groundcrew open` on the Docker host to open a one-time link, scan a QR code
   in the terminal, or approve a new browser's 6-character code with
   `groundcrew open --code <CODE>`.

Each browser has its own 90-day sliding session: using the portal extends the
session by 90 days automatically. **Settings → Browsers** lists each signed-in
browser (with its sign-in method, source, and address) and each passkey. You
can sign one browser out, remove one passkey, or select **Sign out of all** to
end all browser sessions and delete all passkeys. Existing installations keep
their signed-in browser sessions on update and remove the legacy
`secrets/broker_admin_key` file automatically once the update succeeds.

On a new installation the portal opens the **onboarding**: one step on each
screen. It has three parts:

| Part | Screens |
|---|---|
| Groundcrew works | What Groundcrew checked by itself (the engine, the images, one real sandbox) |
| An agent works | Connect Claude or Codex, connect GitHub (you can skip it), the first run |
| More | Connect tools, connect a task platform, add a Mac. Each one is optional |

The state of each step comes from a real check of the broker, so you can close
the browser and continue later at the same step. "Skip to the portal" leaves the
onboarding. The page Setup (a part of Settings) has the same steps as a list, and its
link "Show one step at a time" opens the onboarding again. An installation that was complete before this
version does not open it.

The portal has six pages. `docs/portal/` has pictures of them.

| Page | What you do there |
|---|---|
| Now | See which agents work, what needs you, the usage of the subscriptions, and what is done |
| Tasks | Read a task: its runs, its artifacts, its sandbox and its macOS jobs. The tab "Artifacts" has all artifacts |
| Tools | Connect a service or an MCP server, select who can use it, and read the calls |
| Machines | Add a Mac or a Linux machine, and look at its jobs |
| Sign-ins and keys | Sign in the agent programs, and see when each key ends |
| Settings | Setup, task platforms, allowed hosts, tool skills, versions and health, browsers, log |

"New task" is on each page.

To end the session of all browsers and remove all passkeys, select "Sign out of
all" on the page Settings, part "Browsers". With no browser:

```sh
docker compose exec -T broker /usr/local/bin/sandbox-broker api POST /api/sessions/sign-out-all
```

A check from the command line, with no browser:

```sh
docker compose exec broker /usr/local/bin/sandbox-broker status
```

It prints the data of the portal as JSON.

A check of the files in `secrets/` that the broker reads:

```sh
docker compose exec broker /usr/local/bin/sandbox-broker check-secrets
```

It prints one line for each file (`<name>: ok` or `<name>: FAIL <reason>`)
and never a value. No file is necessary. It checks
`store_key` (only from an older version), `claude_oauth_token`, `gh_pat` and each `gh_pat_<agent>` only when the file is there.

## 4. Sign in a program

A run needs the sign-in of its program. With no sign-in, the run does not
start. The broker answers with HTTP 409 and this text:
`<program>: no sign-in. Open the portal, page "Sign-ins and keys", and
connect <program>.`

There are two ways. Use one of them for each program.

### Way A: in the portal

> **Verified.** With this way, a real sign-in of each of the four programs went to its end on
> the test engine (19 December 2026).

The broker starts the official sign-in command of the program in a sign-in
sandbox. It has no OAuth code of its own for this.

| Program | Command that the broker runs | What you do |
|---|---|---|
| Claude | `claude setup-token` | Open the page "Sign-ins and keys". Select "Connect" in the row of Claude. Wait for the link (the sandbox can take one minute to start). Open the link and sign in. The provider shows a code. Put the code in the field of the portal. |
| Codex | `codex login --device-auth` | Select "Connect". Open the link. Type the device code that the portal shows. |
| Grok | `grok login --device-auth` | The same as Codex. |

A sign-in stays open for 15 minutes. The row changes when the sign-in is
done. The result goes to the secret store of the broker, not to
`secrets/`. The secret store is in the volume `groundcrew-login-store`, and
it is encrypted, and its key is not in this folder. The page "Sign-ins and keys" shows
each sign-in, where it is kept and when it ends.

Antigravity works as Claude does: open the link, sign in with Google, and
paste the code from the page of Google into the field of the row.

### Way B: a file in `secrets/`

Do the sign-in with the official program on your own computer, and copy the
result. No file of this table is necessary when you use way A.

| Program | File | How to get it |
|---|---|---|
| Claude | `secrets/claude_oauth_token` | Run `claude setup-token`. The file has the token and nothing more. |
| Codex | `secrets/codex_auth.json` | Run `codex login`. Copy `~/.codex/auth.json`. |
| Grok | `secrets/grok_auth.json` | The file `auth.json` of a Grok sign-in (`~/.grok/auth.json`: not verified) |
| Antigravity | `secrets/agy_auth.json` | The token file of an Antigravity sign-in, with a refresh token |

Only user 1000 and root can write into `secrets/`. So write the file with a
container, which also sets its owner and its mode. For example:

```sh
docker run --rm -i -v "$PWD/secrets":/s alpine:3 \
  sh -c 'umask 077; cat > /s/codex_auth.json; chown 1000:1000 /s/codex_auth.json' \
  < ~/.codex/auth.json
```

The broker looks at these files at each run start. A restart is not
necessary. It takes a file into the secret store when the file is new or
when its content changed. After that the file is a copy that Groundcrew does
not need: the page "Sign-ins and keys" names it, and you can delete it. To delete or to
empty a file does not remove the sign-in. To remove a sign-in, make a new
one, or end it at the provider.

At the first start of a version with the secret store, an installation can
have a file and a sign-in from the portal for the same program. Then the
broker keeps the newer of the two.

The broker lets the programs renew the Codex and Grok sign-ins in time and
keeps the new version in the secret store. The file in `secrets/` is then old. The
broker reads a file in `secrets/` again only when its content changes.

## 5. Connect GitHub

With no account, an agent can read public repositories and cannot push. Connect one or
more **code accounts**: your own GitHub account, and each organization whose
repositories the agents use.

Open the page **Sign-ins and keys** of the portal, and select **Connect an account**.
The onboarding has the same step. There are two ways.

**Way 1: a GitHub App (the first way).** You copy nothing, and it has no end date.

1. Select "My own" or "An organization" (give its name), and then **Continue on GitHub**.
2. GitHub shows a form that is filled in. Confirm it. The app is in your GitHub account,
   it is private, and only your Groundcrew has its key.
3. Select the repositories, and select **Install**. GitHub brings you back to the portal.

The app can read and write code and pull requests, and it can read the results of checks
and actions. It cannot change the files in `.github/workflows`: GitHub refuses such a
push. To make an app for an organization, you must be an owner of it. You change the
repositories on GitHub at any time; the page of the account has the link.

> **Verified with a fake GitHub only**, not with a real GitHub App.

**Way 2: a token.** Select **Use a token**. Make a fine-grained token on GitHub with only
the repositories of your tasks, and with **Contents** and **Pull requests** at "Read and
write". The broker asks GitHub if the token can push before it saves it. When it cannot
push, the page tells you which permission to change; you can also connect it to read only.
In the last 14 days before its end, the page Now says so in "Needs you".

**The difference for checks.** In a private repository, the app lets an agent read all checks
of a pull request; a token shows only GitHub Actions and commit statuses, because GitHub has no
permission "Checks" for a fine-grained token. For these two, also set **Actions** and **Commit
statuses** of the token to "Read-only". `gh pr checks` in a sandbox then gives their results and
says that other checks can be missing. Without these permissions it names the missing one.

**Who can use an account.** The first account is for all agents. For each other account,
select the agents or the workspaces on its page; before that, nobody can use it.

**Which account a request uses.** An agent does not select an account. For each request the
broker looks at the repository, and takes from the accounts of that agent:

1. the account that you selected for this repository (button "Use this account");
2. the first account that can push there;
3. the first account that can read there.

When no account of the agent can push, the push fails with a text that says so, and the
page Now shows it in "Needs you". After you connect an account, the next push uses it. You
do not start anything again.

With the default settings no sandbox gets a token or a key. `gh` and `git` in the sandbox
send their requests through the GitHub proxy of the broker, and the proxy adds the token.
An agent can use **all** rights of its accounts (see `docs/threat-model.md`, B3e).

**With files.** The two files below also work, for an installation with no portal.

- `secrets/gh_pat`: a token with nothing more in the file. It is the first account. Run this
  command, paste the token, press Enter, then press Ctrl-D:

  ```sh
  docker run --rm -i -v "$PWD/secrets":/s alpine:3 \
    sh -c 'umask 077; cat > /s/gh_pat; chown 1000:1000 /s/gh_pat'
  ```

  The broker looks at the file at each run start. It takes the token into the secret store
  when the store has no token, and when the content of the file changes after that. The
  newest of your two actions is used: a token that you give on the page replaces the token
  of the file, and a change of the file after that replaces the token of the page.
- `secrets/gh_pat_<agent>`: a token for one agent. The broker looks for the `agent_name` of
  the request (the Multica adapter sends the name of the agent in Multica), and then for the
  agent ID of the key (for the `groundcrew` command the value of `--agent`; the default is
  the program name). An agent with such a file uses it before all other accounts, and it does
  not get the account of `secrets/gh_pat` until you select who can use that account. The page
  shows these files, and you change them only on the computer.

`<agent>` is the name in lower case, with `-` for each group of other
characters than `a-z` and `0-9`. For an agent of a task platform that is not
Multica, the file is `secrets/gh_pat_<platform>.<agent>`.

## 6. Connect a service

A connected service gives the agents actions on an outside service (for
example: search issues, read a calendar). The tokens of the service stay in
OpenConnector. No sandbox gets them. You connect a service on the page Tools of
the portal: "All services" has the list, with a search field.

> **Verified and not verified.** The page Tools and the write rule are
> in the broker (`sandbox/internal/broker/connector_admin.go`,
> `connector.go`). They were verified with unit tests, and with `curl` on
> the real stack for the list of services and the page of one service.
> On 15 December 2026 the write rule was verified from a real sandbox on the
> test engine (a write action got 403, a read action went to the connector).
> With a real OpenConnector container: a connection with an API key that an agent
> can use, and an MCP server.
> **Not verified:** a real connection with an OAuth app. See
> `docs/threat-model.md`, B3f.

Each service has one of three ways. An [MCP server](#an-mcp-server) is a fourth one.

### Way 1: ready, with no account

Services that need no sign-in. They work after the install; there is no
step.

### Way 2: an API key

1. Make an API key or a personal token at the service.
2. Open the service on the page Tools and paste the key.

The broker passes the key to OpenConnector and does not keep it.

### Way 3: your own OAuth app

For services that sign in with OAuth. Groundcrew has no client secret of its
own, so you make an OAuth app at the service.

1. Open the service on the page Tools. The page shows the **callback
   address**. It is `<portal>/oauth/callback`; with the default settings
   this is `http://localhost:3200/oauth/callback`.
2. At the service, make an OAuth app and give it this callback address.
3. Copy the client ID and the client secret of the app into the page.
4. Select "Connect". The browser goes to the service; you sign in there; the
   service sends the browser back to the portal.

The callback address comes from `OOMOL_CONNECT_ORIGIN` in `compose.yml`.
Its value is `GC_PAGE_URL` from `.env`; the default is
`http://localhost:<GC_PAGE_PORT>`. With the default, do this sign-in in a
browser on the Docker host. For a portal on a different address, set
`GC_PAGE_URL` in `.env` to that address and run `docker compose up -d`
again: not tested with a real OAuth sign-in.

### An MCP server

A remote MCP server is a service too. On the page Tools, select "Add an MCP server",
and give a name and its `https` address.

| Sign-in of the server | What you give |
|---|---|
| None | Nothing |
| A key | The key, the name of the header (default `Authorization`), and the text before the key (default `Bearer ` for `Authorization`) |
| OAuth | Nothing, when the server makes the OAuth app by itself. If not, the client ID and the client secret of your app |

OpenConnector keeps the address, the key and the list of the tools. "Read the tools
again" gets a new list. The rules below are the same as for a service.

- **Many MCP servers do not say which tools only read.** Groundcrew then counts all of
  its tools as delete actions, and an agent can use none of them with the level
  "Read only". The page tells you, and you decide about the level "All".
- Only a server at an `https` address works, not a program on your computer (`stdio`).

### Who can use it

A service that you connect is for nobody at first. On its page, "Who can use it" has
the agents in groups:

| You select | Then |
|---|---|
| All agents | Each agent of each platform, also those that come later |
| A workspace, or this computer | Its agents, also those that come later |
| Single agents | Only these |

- A service that needs no account is for all agents until you change it.
- After the update from a version before this function, each service that had an
  account is for all agents, as before.
- An agent that is not selected does not see the service in the list of the connected
  accounts, and a call gets `403`.
- The page Tools, part "Agents", shows the same from the side of an agent: each
  service, what it can do, and its skills.

### Write actions

For each service, the owner selects a level on the page.

| Level | An agent can run |
|---|---|
| `read` (the default) | Read actions |
| `write` | Read and write actions |
| `all` | Read, write and destructive actions |

The broker refuses an action above the level with `403`. The page Tools, part
"Calls", shows the call log: each action that an agent ran, and each refusal, with no input
and no output of the action.

### Add a Mac for iOS tests

This is optional. You need a Mac with Apple silicon, Tart and 150 GB of free disk
space. The first build of the VM image takes an hour or more.

1. Open the page Setup of the portal. In the part "A Mac for iOS tests", select
   "Add a Mac". (When Setup is complete, use the page Machines.)
2. Give the name of the Mac, the agents that can send macOS jobs, and the address
   of this computer as the Mac sees it. Select "Add the Mac".
3. The page shows one command. Copy it, and run it on the Mac. The code in it is
   good one time, for 30 minutes; "New code" gives a new one.

Then Groundcrew builds the VM image, runs one job and one test, and shows the film
of the test on the page. There is no step for you. No start of the broker is
necessary. `docs/macos.md` has the details, and the way for a computer that cannot
open the portal.

## 7. Run a task

One task runs in one sandbox. There are three methods to give a task.

| Method | What you do |
|---|---|
| From the portal | Select "New task", write what the agent must do, and select "Run". A repository is optional. |
| From a terminal on the Docker host | Install the command `groundcrew` one time. Then run `groundcrew run "PROMPT"` in the folder of a GitHub repository. |
| From your own coding agent | Install the skill one time with `groundcrew skill install`. Then say to your agent: "Give this task to Groundcrew." |

> **Only pushed code.** The sandbox clones the repository from GitHub. It
> does not get the files on your computer. Commit and push your work first.
> The result comes back as a branch or a pull request.

Install the command:

```sh
sh scripts/onboard.sh cli
```

Give a task:

```sh
cd <the folder of your repository>
groundcrew run "Fix the failing test and open a pull request"
```

The command prints `task <id>` on stderr. Then the output of the task comes.
The exit code of the command is the exit code of the task. The first run of a
task is slower: the broker makes the sandbox.

More examples (`docs/cli.md` has the details):

```sh
# Codex in place of Claude
groundcrew run --program codex "Fix the failing test and open a pull request"

# No repository
groundcrew run --no-repo "Write a hello world program in Go"

# Continue the same task: same sandbox, same work folder
groundcrew run --task 3f9a1c22b7d0 "Add a test"

# The state and the last output lines
groundcrew status 3f9a1c22b7d0

# Stop the task
groundcrew stop 3f9a1c22b7d0
```

The files of the task are in the volume `groundcrew-work`, in the folder
`ws/local/<task>`. To look at them:

```sh
docker run --rm -v groundcrew-work:/work:ro alpine:3 ls -la /work/ws/local/3f9a1c22b7d0
```

What to know:

- The program runs with no permission questions. The sandbox is the safety
  boundary.
- If the subscription is at its usage limit, the task ends as failed and its
  output tells the cause. Continue it later with `--task`.
- Ctrl-C ends only the output on your terminal. The task continues. To stop
  it, run `groundcrew stop <task ID>`. The command tells this after Ctrl-C.
- The portal shows the run and has a "Stop run" control for it.
- A sandbox with no run is paused after 30 minutes. The sandbox and its
  home folder are deleted after 24 hours with no run. The work folder in
  `groundcrew-work` stays.
- The run sandbox can reach only a fixed list of hosts. To add a host (for
  example `pypi.org`), use the page Settings of the portal, part "Allowed hosts". The new list
  applies to new sandboxes; the broker replaces a sandbox with no run at
  its next run.

## 8. Stop, update, back up

### Stop

```sh
docker compose down
```

This stops and removes the containers of the compose file. The volumes
stay.

- **The sandboxes are not part of the compose project** (comment at the top
  of `compose.yml`). `docker compose down` does not remove them. Delete the
  idle sandboxes in the portal first, if you do not want them. If they stay,
  the broker finds them again at its next start.
- Do not use `docker compose down -v` unless you want to delete all state:
  `-v` removes the volumes.

Start again with `docker compose up -d`.

### Update

After the first update to a release with this feature, open **Settings → Versions
and health**. Select **Update all** to update Groundcrew first, then the agent
programs. The portal can reconnect twice. **Automatic** applies only to agent
programs and starts off. The settings, sign-ins and active tasks stay in place.
For the checks and the first task after an update, see [Updates](updates.md).
Use these commands for a repository installation or when the helper is away.

```sh
groundcrew update             # one command, one container
```

```sh
git pull                      # from the repository
sh scripts/onboard.sh update
```

`groundcrew update` looks for the newest version, gets its images and then does the steps
below. The images of the version before stay until the next update, so a return needs no
download.

You can do this while runs are active. The runs continue in their sandboxes,
the page is away for some seconds, and new runs wait for the new broker.

| Step | What the command does |
|---|---|
| 1. New version | It writes the settings, and gets the new images or builds those with changed inputs. The services continue. The images that run now get the tag `previous`. |
| 2. Checks | The new broker reads the saved data (`sandbox-broker check-state`). When it cannot, the command stops and changes no service. |
| 3. Start | It starts the services with a change. Then it waits until the broker is healthy and each run is back, at most 60 seconds. |
| 4. Result | It prints the number of the runs that continued. The page shows it too. |

- **Return to the old version.** When the new broker is not healthy, or one
  run does not come back, the command starts the old version again (images,
  compose files and OpenSandbox config) and ends with exit code 1. The runs
  come back to the old version. The end of the log of the new version is in
  `.groundcrew/update-failed.log`. The files of the repository folder do not go
  back: correct them, or get the older commit, before the next update.
- **The adapters.** Step 1 builds the images of the adapters too, and step 3 starts
  the adapters with a change. The broker waits for an adapter that is away, and a run
  of an adapter waits up to one hour for it. When the new broker is healthy, but an
  adapter does not connect to it in 90 seconds, the old version comes back. The same rule
  is valid when only an adapter has a change: the broker starts again then too, for about 2
  seconds.
- **The Multica daemon waits.** A new container of `multica-agent` ends its
  tasks. So the command does not touch it. When the daemon has a new image or a
  new configuration, the container `groundcrew-agent-update` waits until the
  daemon has no active task two times in a row (5 seconds between them). Then
  it gives the daemon its new container and ends. This can take hours. The page
  says that it waits. A task that starts in the moment of the stop can fail.
- **From a version with Multica inside the broker.** Before the adapters, the
  broker itself had the connection to Multica. The first `update` (or `install`)
  after such a version adds the adapter for Multica by itself, also when Multica is
  not connected. You do nothing, and the tasks continue:
  - It copies the settings, the two tokens and the state of the skills to the
    adapter. They do not leave the computer, and the command prints no token.
  - It starts the adapter next to the old broker, and asks Multica through each of
    the two. When the answers are not the same, the command stops, and no service
    changed.
  - After a return to the old version, that version has its settings still.
  - The next update deletes the copy of the old version.
- **The command was stopped** (for example, the terminal closed) in step 3: the
  services can have two versions. Run the command again. It then treats the
  installation as one with no copy of the old version.
- **Exit code 3:** a run would end, so no service was changed. This occurs for a
  run in a sandbox from a version before this function, and when there is no
  copy of the old version in `.groundcrew/running/` (the first update after a
  version before this function). Run the command again when the runs are done, or
  with `--restart-now`: this ends them.
- A run ends also when Docker or the computer starts again, or when a run
  writes more than 8 MB on one output while the broker is away.
- The folder `.groundcrew/` has the data of the command: the lock, and the copy
  of the version that runs. If you delete it, the next update cannot go back.

`sh scripts/onboard.sh install` updates too, but it does not start the broker
again while runs are active.

The single commands of an update with no active run, as a reference:

```sh
docker run --rm --network bridge -v "$PWD":/gc -w /gc alpine:3 sh scripts/setup.sh
sh scripts/build-execd.sh
sh scripts/build-relay.sh
sh scripts/build-artifacts.sh
sh scripts/build-sandbox.sh
docker compose up -d --no-deps --force-recreate opensandbox-server
docker compose up -d --build
```

- The OpenSandbox server reads its config at its start, and keeps execd in its
  memory from the first sandbox that it makes. So it gets a new start after a
  change of one of the two. `onboard.sh install` and `update` do this
  themselves, and only when it is necessary. The sandboxes continue.
- With an adapter, build its images before the last command:
  `sh adapters/multica/build.sh` for the Multica daemon; `--build` makes the images of
  the adapters. The last command alone starts the Multica daemon again at once when it
  has a new image.
- `setup.sh` keeps the keys. It writes `opensandbox/sandbox.toml.local`
  again from the new `opensandbox/sandbox.toml`.
- `build-execd.sh` is necessary only when `opensandbox/UPSTREAM`,
  `opensandbox/patches/` or the script changed. `onboard.sh install` finds
  this itself: the image has a label with a checksum of these files. An image
  with no label (an older installation) is built one time again. The same is
  true for `build-relay.sh` and `adapters/multica/build.sh`.
- **A new build of the sandbox image or of execd replaces the old sandboxes.**
  `build-sandbox.sh` writes a new `GC_SANDBOX_REV`, and `docker compose up
  -d` gives it to the broker (`--image-rev`; `manager.go`, `specID`). The
  broker then replaces each old sandbox at the next run of its task, when
  the sandbox has no run. The home and the work folders stay.
- OpenSandbox and OpenConnector have fixed versions in `compose.yml` (image
  digests). They change only when `compose.yml` changes.
- **Back to a version from before the page Machines.** That version knows only the
  Macs of `.env`: it does not read `macs.json`, and it refuses a Mac that the
  portal added. A Mac of `.env` that joined with a command of the portal needs a
  new token (`scripts/add-mac.sh` with `--new-token`) and a new install of the
  host agent (`docs/macos.md`, step 4 of the old way).
  `macs.json` stays, and its Macs work again after the next update. Groundcrew can
  then check them again.

### Unlock, recovery, and moving computers

After a computer or outer-container restart, the RAM-only key volume is empty
and the broker starts locked. Running tasks wait (`Waits`) and do not fail:

- **Mac:** the **unlock service** (a LaunchAgent using built-in `/usr/bin/security`)
  reads the master key from your login keychain and unlocks the broker automatically
  once you sign in to macOS. No password prompt or popup dialog appears. If your
  keychain is locked, the portal says so and the service retries every 30 seconds.
  To unlock manually in a terminal: `groundcrew unlock`.
- **Linux with TPM2:** the unlock service (`systemd-creds --with-key=tpm2`) unlocks
  automatically at boot.
- **Computers without secure storage (Linux without TPM, plain Docker container):**
  you choose a passphrase (12 characters or more) once. After each computer restart,
  enter it in the portal on `localhost` or HTTPS, or run `groundcrew unlock` in a
  terminal. Typing a passphrase is disabled over non-localhost plain HTTP.
- **Existing installations updated from the portal:** the Now page shows **Move the
  key off the disk** with `groundcrew unlock --setup` (or **Use a passphrase**).
  Running `groundcrew update` on the host runs this step automatically.
- **A repository in a container (Docker in Docker):** an update in the container cannot
  reach the keychain or the TPM of the computer. Run `sh scripts/groundcrew unlock --setup`
  one time on the computer itself, in the folder that the container has as a mount. The
  command finds the container by this folder, so it needs no name and no setting. After
  that, the unlock service opens Groundcrew after each restart of the container. When a
  move stops in the middle, run the same command again.
- **Recovery code (optional):** in the portal under **Sign-ins and keys → Secret
  store**, click **Make a code** to create a one-time 26-character **recovery code**.
  Store it in your password manager (not on the same computer).
- **Moving to a new computer:** copy the Docker volumes, start Groundcrew, and enter
  your recovery code in the portal or run `groundcrew unlock --recovery` (on a Mac
  or Linux TPM computer, this also saves the recovered key into the new computer's
  keychain or TPM).
- **Lost key without a recovery code:** on the locked screen select **Use a recovery
  code → I have no code → Empty the secret store**. Old encrypted secrets are
  cleared so you can reconnect programs and accounts; tasks, work folders, settings,
  and artifacts stay intact.

### Back up

With [one container](#one-container), all of this is in one volume: back up `groundcrew`.
With [one command](#one-command), "repository folder" in the table is `~/.groundcrew`.

The state is in three files or folders, five volumes, and the volumes of the adapters.

| What | Where | Content | If you lose it |
|---|---|---|---|
| `secrets/` | Repository folder | The tokens between the services of Groundcrew; a GitHub token file; sign-in files of way B. The keys of the secret store and of OpenConnector are not here (an older version: `store_key` and `connector_encryption_key`, until the upgrade moves them) | Run `setup.sh` for new tokens. Put your GitHub token there again. |
| `.env` | Repository folder | The gateway address, the ID of the sandbox image and your settings | `setup.sh` writes the gateway again. `build-sandbox.sh` writes the image ID again. |
| `opensandbox/sandbox.toml.local` | Repository folder | Made by `setup.sh` | `setup.sh` writes it again. |
| `groundcrew-work` | Volume | The work folders of all tasks (`ws/`), with the config folder and the sessions of the program in each task folder of `ws/local/`, the config folders of Claude for the other runs (`claude/`), and the files of the artifacts (`artifacts/`) | The work that was not pushed is lost, and the artifacts. |
| `groundcrew-key-homes` | Volume | The home folder of each key (with the sign-in copies of the sandboxes), the usage limit state (`.limits/state.json`), the levels and the call log of the connectors (`.connectors/state.json`), who can use each service (`.connectors/state-access.json`), and in `.settings/`: the added hosts (`settings.json`), the browsers that are signed in to the portal (`sessions.json`: only a hash of each session), the last 50 tasks with their prompts and output (`tasks.json`), the state of the page Setup with the results of the check of each Mac (`onboarding.json`), the Macs that are not in `.env` (`macs.json`), and the film of the check of each Mac (`mac-checks/<name>/film.mp4`). In `.adapters/<name>/`: the events that wait for an adapter | The broker makes new homes. Caches and program settings in the homes are lost. All services go back to the level `read`, and each connected service is for all agents. Add the hosts and the Macs again. The list of tasks is empty, and an old task cannot continue. The page Setup asks for the first run again, and Groundcrew checks each Mac again. |
| `groundcrew-login-store` | Volume | The secret store of the broker (`store/`), encrypted: the sign-ins, the GitHub tokens, the keys of the GitHub Apps, the Mobbin sign-in, the key of the certificate of the GitHub proxy and the certificate for the Macs | Sign in again, and give the token again. Each Mac of the portal must join again. The same when you lose the key of the store and have no recovery code. |
| `groundcrew_connector_data` | Volume | The data of OpenConnector: the connected accounts | Connect the services again. |
| `groundcrew_artifacts_data` | Volume | The list of the artifacts, with their comments and versions | The files stay in `groundcrew-work`, but the tab "Artifacts" is empty. |
| `groundcrew_opensandbox_data` | Volume | The database of OpenSandbox: its list of sandboxes | Not verified. The sandboxes are containers that you can remove. |
| `groundcrew_multica_data` | Volume | Only with Multica: the settings that the page saved. **It has the two Multica tokens.** | Connect Multica again on the page Setup. |
| `groundcrew_multica_agent_home` | Volume | Only with Multica: the home folder of the Multica daemon. **It has a Multica token.** | The daemon signs in again with the token of the settings. |
| `groundcrew-tools-multica` | Volume | Only with Multica: the `multica` CLI copied by `multica-adapter` at its start, mounted read-only in Multica sandboxes (not in those with [`gc-task`](multica.md#agents-use-gc-task)). | `multica-adapter` writes it again at its next start. |
| `groundcrew_github_issues_data` | Volume | Only with GitHub issues: the repositories, the agents and the state of the issues. **It has the GitHub token of the adapter.** | Connect GitHub issues again. |

One way to copy a volume (an example; not tested in this repository):

```sh
mkdir -p backup
docker run --rm -v groundcrew-login-store:/v:ro -v "$PWD/backup":/b alpine:3 \
  tar czf /b/login-store.tgz -C /v .
```

Notes:

- A backup has all secrets. Keep it as safe as the computer. A copy of the
  volume `groundcrew-login-store` does not have its key: that is in the keychain or
  the TPM of the computer. To use the copy on a different computer you need your
  passphrase or your recovery code. Make the code before you need it.
- A user who is not user 1000 cannot read all files of `secrets/`. Copy the
  folder with a container, as in the example for a volume above.
- **An old copy of `groundcrew-login-store` can be of no use for Codex and
  Grok.** A refresh token works one time (`loginservice.go`). After the
  program renewed a sign-in, the refresh token in an older copy is dead.
  Then sign in again.
- Stop the stack before you copy the volumes, so that the files agree.

## 9. Problems

The texts in the first column come from the code.

### Install and start

| What you see | Cause and what to do |
|---|---|
| `Groundcrew needs Docker`, `Docker does not run`, `Your user cannot use Docker` | The text has the step to do. Nothing was installed. |
| `Docker has … GB of free space. Groundcrew needs 10 GB.` | Make free space for Docker, then run the command again. Nothing was installed. |
| `This image did not come: …` and `The download is not complete` | The line has the cause: usually no connection. Run the command again: it continues. |
| `… is not in the sandbox: …` | One agent program did not come from its maker. The others work. `groundcrew update` tries again. |
| One container: `This container has no --privileged …` or `This container has no volume …` | A part of the `docker run` command is missing. The log has the correct command. |
| `docker compose` says that `GC_GATEWAY` has no value: `run scripts/setup.sh first` | `.env` is not there. Run command 1. |
| `setup: no default route; run this on the default bridge` | The setup container was not on the default bridge. Use the command as it is written, with `--network bridge`. |
| `build-execd.sh` fails at `git clone` or `git am` | No connection to GitHub from the container, or a patch does not apply to the commit in `opensandbox/UPSTREAM`. |
| Broker log: a line about a token file in `/run/gc-cli` or `/run/gc-opensandbox` | The service `key-holder` did not make the tokens in memory. Look at `docker compose logs key-holder`, then run `docker compose up -d`. |
| Broker log: `OpenSandbox does not answer (...)`, and then `rebuild key table: list sandboxes: ...` again and again | The broker cannot reach OpenSandbox. At each start it tries again for 60 seconds, and then it ends and starts again. Look at `docker compose logs opensandbox-server`. |
| Broker log: `no /run/secrets/bot_multica_pat: no Multica (...)`, or `... is empty, the same as no file: ...` | Normal. Groundcrew runs with no Multica. |
| Broker log: `macOS jobs off: there is no Mac` | Normal with no Mac. |
| `install` says `Docker cannot open the port for the Macs`, or `docker compose` says that port 8093 is in use | A different program, or a second Groundcrew on this computer, has the port. Set `GC_MACOS_PORT` in `.env`. `install` makes this check before it changes a service, so a broker that runs continues. |
| The portal does not open | Is the port in use? Set `GC_PAGE_PORT` in `.env`. The portal listens on `127.0.0.1` only: open it on the Docker host. |
| The gateway address changed (a different Docker engine, a new network) | Run command 1 again, then `docker compose up -d`. |

See the logs with `docker compose logs -f broker`.

### Portal

| What you see | Cause and what to do |
|---|---|
| `This link was used, or it is too old.` | One-time links work once (5 minutes for a QR code, 30 minutes for a terminal link). Make a new link in **Add a device** or run `groundcrew open`. |
| `Too many incorrect codes. Wait 1 minute, then try again.` (status `429`) | There were 10 wrong 6-character pairing codes in 1 minute. Wait 1 minute, or use a QR code, one-time link, or passkey. |
| `Sign in first.` | The session ended or was signed out. Sign in again with a passkey, a 6-character code, or `groundcrew open`. |
| `The request is not from the broker page.` (a script) | A `POST` or `DELETE` over TCP needs `X-Broker-Page: 1`, and TCP has no Bearer auth. Run host scripts through `sandbox-broker api` (see `docs/api.md`). |
| Sign-in of a program: `the sign-in sandbox did not start: ...` | OpenSandbox could not make the sandbox. A possible cause (not verified): the image `groundcrew-sandbox:dev` is not built (command 4). |
| `the sign-in program did not start: ...` | The control program in the sandbox did not start the command in 30 tries. A possible cause (not verified): the image `opensandbox-execd:stdin-close` is not built (command 2). |
| `the sign-in took more than 15 minutes` | Start the sign-in again. |
| `the program gave no token; the service did not accept the code` | The code was wrong or too old. Start the sign-in again. |
| `the program ended with exit code N: ...` | The sign-in command failed. The text after the code is its last line. |

### Run

| What you see | Cause and what to do |
|---|---|
| `groundcrew: read the broker token: ...` | The service `key-holder` does not run. Run `docker compose up -d`. |
| `groundcrew: broker request: ...` | The broker does not run. `docker compose ps`. |
| `groundcrew: make the folder ...: permission denied` | The command does not run as user 1000, or the `work-init` service did not run. |
| `broker returned 409 ...: claude: no sign-in. Open the portal, page "Sign-ins and keys", and connect claude.` | No sign-in for the program that the text names. Section 4. |
| `broker returned 409 ...: codex: the sign-in ended. Open the portal, page "Sign-ins and keys", and connect codex again.` | The provider refused to renew the sign-in. Sign in to the program again. |
| `... start run: gh token: ...` | A GitHub token file is there, but user 1000 cannot read it. Run command 1 again. |
| `... start run: create sandbox: opensandbox: HTTP ...` | OpenSandbox could not make the sandbox. The text after `HTTP` is the answer of OpenSandbox. Possible causes (not verified): the sandbox image or the execd image is not built (commands 2 and 4). |
| `... start run: upload env file: ...` | The control program in the new sandbox did not accept the file in 10 tries, one second apart. Try again; look at `docker compose logs opensandbox-server`. |
| `run error EXECD_START: ...` | The broker could not start the program in the sandbox. |
| `run error OWNER_STOPPED: ...` | The run was stopped in the portal. |
| `run error CACHE_THRASH: ...` | The broker stopped a Claude run that made its prompt cache again and again. |
| `claude is at its usage limit until ...` | Normal. The command waits and runs again. With `--no-wait` it exits with code 75. |
| `connection closed without exit frame: ...` | The connection to the broker broke, for example because the broker restarted. Run again with the same `--task`. |
| In the sandbox, `gh` or `git` fails with status 407, `proxy token not valid (...)` | The run ended or the broker restarted. The proxy token is good for one run. |
| In the sandbox, a tool says `job token not valid (the session ended or the broker restarted)` | The same cause, for the sandbox API. |
| In the sandbox, a program that is not `gh` or `git` uses `GH_TOKEN`, and GitHub refuses it | With the GitHub proxy on, `GH_TOKEN` is the placeholder `gc-github-proxy`. Only `gh` (through its wrapper) and `git` for `https://github.com/` use the proxy. |

Messages of the broker and of the tools in the sandbox can name things of
an older setup: `GC_MACOS_JOB_AGENTS`, `scripts/host-agent-setup.sh`. For
these, see the table "Multica names" in `docs/api.md`.
