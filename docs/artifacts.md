# Artifacts

An artifact is a page, a document, slides, a spreadsheet or a board that an agent
makes and the owner opens in a browser. Groundcrew uses
[Open Artifacts](https://github.com/openartifactsai/open-artifacts) (Apache-2.0)
for the pages, the editors and the comments. The agent that changes an artifact
is the agent of Groundcrew: the same task, in the same sandbox.

There is nothing to set up. `sh scripts/onboard.sh install` or `update` starts
the service, and each agent has the skill `artifacts`.

## Use it

1. Ask an agent for something to look at: "Make a page that compares the three
   options." It gives you a link. The page Tasks of the portal, tab "Artifacts", has the list.
2. Open it. You can type in a document directly.
3. Want a change? Write in "Ask Groundcrew", or select the comment button, click a
   place on the page and select "Send to Groundcrew".
4. The task continues. The page shows "Groundcrew is working", then the change and
   the answer of the agent. You do not reload it.

A request that you send while the agent works waits until its run ends. Then the
broker starts one more run with it.

## The way of a change

```mermaid
sequenceDiagram
  actor O as Owner
  participant P as Page (Open Artifacts)
  participant B as Broker
  participant S as Sandbox of the task
  O->>P: "Make the header green"
  P->>B: wake.deliver (the session is the key)
  alt the key has no run
    B->>S: starts one more run of the same task or issue
  else a run is active
    B-->>P: held: it waits in the daemon
    Note over B,S: at the end of the run, the broker starts the next one
  end
  S->>P: writes the files in the shared folder
  P-->>O: shows the change
  S->>B: ArtifactComments reply
  B->>P: the answer
```

- **A task** of the portal or the command `groundcrew` continues with its session.
- **An issue** of Multica or GitHub Issues gets a wake-up, as after a macOS job.
- Other runs of Multica (chat, autopilot) can make artifacts, but a comment cannot
  continue them. The message stays on the page.
- An **own agent** (Claude Code on your computer) can make artifacts too, when you permit it on the
  page Tools. A comment does not start it, because it has no sandbox. The comment stays on the page.
  Tell the agent to look at it.

## How the parts fit

| Part | What |
|---|---|
| Service `artifacts` | The daemon of Open Artifacts and a small relay. It has no open port and no internet. |
| `/work/artifacts/<key ID>` | The files of the artifacts of one key. The daemon and the sandbox of the key have the same folder. It stays when the sandbox goes. |
| `artifacts.go` | The broker is an app ("harness") of the daemon, by WebSocket. It passes tool calls on, tells if the agent works, and gets the words of the owner. |
| `own_api.go`, `own_files.go` | The same for the own agents, with a second connection to the daemon that wakes nobody. They send the files with HTTP. |
| `artifacts_gate.go` | Lets only the signed-in owner to the pages |

What the broker changes in the calls:

- It names the caller. An agent cannot name a different one.
- It refuses `share`, `import` and `wait`.
- It keeps waiting messages out of the answers of the tools. Open Artifacts adds
  them there and counts them as handled; an agent that cuts the answer would lose
  the words of the owner.

## Limits

- The address is `http://localhost:3200` and works only on this computer. From a
  different computer, forward the port 3200 with `ssh -L`. The name
  must be `localhost`, because each artifact has its own name below it.
- "Share" on a page can export the files. The service has no internet, so it
  cannot publish to a site.
- Snapshots of a page need Chrome near the daemon. The image does not have it.
- When a task is deleted, its artifacts stay. Delete them in the menu of the title.

## Setting

`GC_ARTIFACTS_AGENTS` (default `all`; `none` turns it off), in `.env`. See `docs/install.md`.
