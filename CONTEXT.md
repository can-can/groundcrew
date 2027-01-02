# CONTEXT.md

The words of Groundcrew. Use them in code, in the portal, in documents and in
your answers. One thing has one name.

| Word | Meaning | Do not say |
|---|---|---|
| **Groundcrew** | The product: a gateway that connects coding agents to sandboxes, tools, skills and artifacts | platform, orchestrator |
| **broker** | The central program. It starts sandboxes, keeps the keys, and passes requests on | server, backend |
| **portal** | The web pages of the broker | dashboard, admin UI |
| **onboarding** | The first screens of the portal on a new installation: one step on each screen. The page Setup has the same steps as a list | wizard, tour |
| **owner** | The person who installed Groundcrew and gives the approvals | user, admin |
| **agent** | A coding agent with a name and a role | bot, worker |
| **own agent** | A coding agent that the owner runs on their own computer, for example Claude Code, and that uses the services, the machines and the artifacts of Groundcrew with the HTTP API. It has no sandbox and no run. At the start it can use nothing: the owner selects each thing | local agent, external agent, client |
| **remote agent** | An agent that runs in the cloud of its maker, for example Claude Duet, and that the owner permitted to call the remote entry. It has a key of its own, no sandbox and no run. At the start it can use nothing | cloud agent, external agent |
| **remote entry** | The one address of the broker that the internet can reach: `/mcp`, for the remote agents only. It is off until the owner opens it | gateway, public API |
| **tunnel** | The two containers that bring the requests from the public address of the owner to the remote entry: `tunnel` (cloudflared, which connects out) and `door` (our relay, the only thing that `tunnel` can reach) | VPN, proxy |
| **agent program** | The official program that an agent runs: Claude, Codex, Grok, Antigravity | model, CLI |
| **sign-in** | The login of an agent program, made with the subscription of the owner | account, API key |
| **secret store** | The part of the broker that keeps what the owner gave: the sign-ins, the tokens and the keys of the code accounts. An installation has one. The built-in store keeps them in encrypted files | vault, keychain, login store |
| **unlock service** | The small host login item (macOS LaunchAgent or Linux systemd timer) that reads the secret store master key from the Mac keychain or Linux TPM and sends it to the broker after a restart | key daemon, agent |
| **recovery code** | An optional 26-character code that wraps the secret store master key with `age`, shown once, so the owner can open the store on a new computer or if the key is lost | backup phrase, seed |
| **move** | The step after an update from an older version that takes the keys and tokens off the disk: new keys go into the secure storage, each secret is read back, and only then the old files go away. Until its end the older version can come back | migration |
| **store service** | The program that connects a different secret store, for example of a cloud, to the broker. It is not built | plugin, provider |
| **task** | What a person asks for. In Multica it is an **issue** | ticket |
| **run** | One start of an agent program for a task. A task can have many runs | session, execution |
| **sandbox** | The Linux container of one task. It pauses when nothing runs in it | VM, workspace |
| **tool** | A connector: an outside service that an agent can use through the broker | plugin, integration |
| **skill** | A text that tells an agent how to do one type of work | prompt |
| **artifact** | A page, a document or slides that an agent made for a person to look at | report, output file |
| **macOS job** | Work that needs a Mac. An agent sends it with `macos-run` | build |
| **test plan** | A macOS job as a file: what to build and which tests to run on which Simulators | script |
| **Mac** | A computer with Apple silicon that takes macOS jobs | host, node |
| **Linux job** | Work that needs Docker. An agent sends it with `linux-run` | build |
| **Linux machine** | A computer or a virtual machine with Docker that takes Linux jobs | runner, node |
| **host agent** | The program `gc-host` on a Mac or on a Linux machine | daemon |
| **build VM** | The one macOS virtual machine on a Mac in which its jobs run | sandbox |
| **code platform** | A program that has repositories: GitHub | git host, forge |
| **code account** | A user or an organization on a code platform that the owner connected, with a GitHub App or with a token. An installation can have many. The broker selects one for each request of an agent, by the repository | GitHub login, integration |
| **task platform** | A program with the tasks of a person: Multica, GitHub Issues. Its tasks start agents in Groundcrew | integration, backend |
| **adapter** | The program that connects one task platform to the broker | plugin, bridge |
| **setup helper** | The container that adds or removes an adapter, opens or closes the portal in the home network, starts or removes the tunnel, and starts fixed update jobs for the broker. It can do only this | installer, updater |
| **`gc-task`** | The program in a sandbox with which an agent reads and changes its task, on each task platform | CLI, platform tool |
| **release** | A signed version of Groundcrew that a person installs without the repository: a version number, a setup image and its Sigstore signature | build, package |
| **setup image** | The image with all files of a release. It installs and updates Groundcrew, and it can have all of Groundcrew in one container | installer, all-in-one image |
| **Multica daemon** | The program that takes issues from Multica and starts runs in Groundcrew | Multica agent |

## How the words fit

- A **task** has one **sandbox** and one or more **runs**. The next run of the
  same task continues in the same sandbox.
- A **run** can send **macOS jobs** and **Linux jobs**. When all jobs of a task are done, the agent
  starts again. When one fails and the others do not end soon, the agent starts before their end.
- A comment of the owner on an **artifact** starts the next run of its task.
- An **own agent** names its **task**, by default with the repository and the branch. Such a task has
  jobs and artifacts, but no sandbox and no run, so no comment starts it. "All agents" in the list of
  a service has no own agents and no remote agents.
- Each **Mac** has one **build VM**. All agents share it. A **Linux machine** has
  none: its jobs run on the machine itself.
