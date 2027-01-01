# Write an adapter for a task platform

A task platform has the tasks of a person: an issue tracker, a chat, a board. An
adapter connects it to Groundcrew. The adapter is a program in a container of its own, and the broker
knows nothing about the platform. `docs/api.md` has each field of the protocol
([`gc-adapter.v1`](api.md#adapters-of-task-platforms-gc-adapterv1)); this page tells how to make one.

The example is `sandbox/cmd/github-issues-adapter`. It is about 900 lines with its cards.

## The parts

| Part | What it is |
|---|---|
| `adapters/<name>/manifest.json` | The name and the title of the platform, and what it can do. The broker reads it at its start |
| `adapters/<name>/compose.yml` | The service `<name>-adapter`, its volume, and a memory volume for its token |
| `adapters/<name>/Dockerfile` | The image |
| The program | In Go, with the package `sandbox/internal/adapter`. In a different language, with the HTTP routes |

`sh scripts/onboard.sh platform add <name>` adds the compose file to
`.env`, builds the image and starts the services of the compose file. It does not start the broker
again, but when the compose file changes the service `broker`: an adapter with a `relay` gives the broker
its variable `GC_...` there. So the manifest must be there when the broker starts.

**The token and the key.** The adapter makes its token for the broker at its start, only in
memory: `adapter.MakeToken` writes it to `/run/gc-adapter/token`, a `tmpfs` volume that the
broker has read-only at `/run/gc-adapters/<name>`. Copy the volume from
`adapters/github-issues/compose.yml`. An adapter that keeps a token of its platform on a volume
encrypts it with the key of [`GET /v1/adapters/{platform}/key`](api.md#the-key-of-an-adapter):
`seal.Box` and `Client.OpenBox` do this. While the secret store is locked, such an adapter
waits.

The portal does the same with one click. A folder with a manifest is sufficient for this: the pages
Setup and Settings show "<title> adapter" with the button "Add adapter". The
**setup helper** (`scripts/lib-helper.sh`) then runs the command above, the page shows its progress, and when the
adapter answers, its cards come in the same place. "Remove adapter" in Settings runs
`platform remove <name>`. The text below the name says what the platform gives and what the owner needs for it. It is in
the broker (`onboarding.go`, `adapterAbout`), not in the manifest: a broker refuses a manifest with a field that
it does not know, so an older version that comes back after an update would not start.

The setup helper is a container of its own, because the broker has no Docker socket. It has no network:
the Docker engine does the downloads and the builds
([Threat model, B4](threat-model.md#b4-broker-to-opensandbox)). With no setup helper, the page shows the command.

An update of Groundcrew (`onboard.sh update`) builds the images of the adapters again, starts the
services with a change, and waits until each adapter that was connected is connected again. If one does
not come back, the old version returns.

**A service with tasks inside.** An adapter usually needs no such service: the program of the agent runs in
the sandbox. The Multica daemon is one: a new container ends its tasks. Such a service has the name
`<name>-agent` and the image `groundcrew-<name>-agent:dev`, and the folder has two more files:

| File | What it does |
|---|---|
| `build.sh` | Builds the image, only when its inputs changed |
| `update.sh` | `update.sh HASH` waits for a moment with no task and gives the service its new container. `update.sh idle CONTAINER` ends with 0 when no task is active. It runs in a container of its own, so it uses only `sh` and `docker`. |

`onboard.sh update` does not touch the service, and starts `update.sh`. An installation can have
one adapter with such a service. `adapters/multica/` is the example.

**Programs for the sandboxes.** The base sandbox image (`sandbox.Dockerfile`) has no program of a task
platform. If the agents of a platform need a command-line tool in their sandboxes:

1. Add `"tools": true` to `adapters/<name>/manifest.json`.
2. Declare a volume with the fixed name `groundcrew-tools-<name>` in `adapters/<name>/compose.yml`
   and mount it at `/tools` in `<name>-adapter`. Put an empty `/tools` folder with owner `1000:1000`
   in the adapter image so a new volume gets that owner.
3. At the start of the adapter, before it connects to the broker, copy its binaries into `/tools/bin/`
   with mode `0755` via a temporary file in `/tools/bin/` and an atomic rename, so a running sandbox
   continues with the old file. Skip a file whose content and mode are unchanged, and fail the start
   if the copy fails.

The broker mounts `groundcrew-tools-<name>` read-only at `/opt/gc-tools` in the sandboxes of this
platform only. Every sandbox puts `/opt/gc-tools/bin` **last** in `PATH` (in `ENV PATH` and in
`/etc/profile.d/gc-tools.sh` for login shells), so a tool of a platform cannot take the place of
`git`, `gh` or `claude`.

## What the program does

```go
c := &adapter.Client{URL: "http://broker:8090", Platform: "acme", Token: readToken, Calls: calls, Event: event}
go readThePlatform(ctx)
err := c.Run(ctx) // it connects again after each fault
```

1. **It finds the work.** It asks the platform, or it gets a message from it. The broker has no
   part in this.
2. **It starts a run** with `POST /v1/runs` (in Go: `c.Runs()`), with a key, a prompt and
   optionally a repository. The broker makes the folder and the sandbox, and starts the program. The output is the
   answer of the agent.
3. **It gives the answer to the person,** on the platform.
4. **It does the work of an event** (`Event`): it starts the agent of the task again with the text of
   the event. Put the event on the disk before you give the ack (in Go: before you return `nil`).
   The broker sends an event again when the ack did not come. So keep the IDs of the events that are
   done, and do not do their work a second time (in Go: `DoneFile`).
5. **It answers the calls** of the broker for the capabilities in its manifest.
6. **It shows cards** (`page.view`, `page.action`), so that the owner connects the platform in the portal.
7. **Tool skills: nothing to do.** The broker puts the skills of the tools into the sandbox at each run. Only when a program looks for skills in a folder of your own, give the folder as `skills_dir` of the run. `c.Skills` (`POST /v1/skills/render`) gives the texts, for a platform that must show them.
8. **Optional: task tool (`task.tool`).** When runs start with `"task_tool": true`, sandboxes have no platform address, no platform token and no tools volume; agents call `gc-task`, and the broker sends `task.tool` calls to the adapter (below).

## Task tool (`task.tool`)

The broker advertises `X-Groundcrew-Features: task-tool` on the adapter stream. In Go,
check `c.HasFeature(adapter.FeatureTaskTool)` before starting runs with `TaskTool: true`
so an older broker continues to run without it.

Register `adapter.TaskToolMethod` in `Client.Calls`. The broker checks the run token and
fills `Key` and `ExternalRunID`; the adapter checks that the task belongs to the workspace
of `Key` and makes duplicate `request_id` tries safe. Use `c.GetFile` to read files the
sandbox uploaded (`GET /v1/adapters/{platform}/files/{id}`), and `c.PutFile` to upload
files before returning them in `ToolResult.Files` (`PUT /v1/adapters/{platform}/files/{id}`).
Return `ToolResult{Refused: "..."}` for a clear refusal (`409` to the agent), `adapter.ErrUnsupported`
for an operation this platform does not have (`409`), or an error for a transient fault (`503`).

```go
calls[adapter.TaskToolMethod] = adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
	switch p.Op {
	case "comment":
		for _, f := range p.Files {
			rc, err := c.GetFile(ctx, f.ID)
			if err != nil {
				return adapter.ToolResult{}, err
			}
			// stream rc to the task platform
			rc.Close()
		}
		return adapter.ToolResult{Result: json.RawMessage(`{"id":"c-1"}`)}, nil
	case "file":
		if err := c.PutFile(ctx, outID, reader); err != nil {
			return adapter.ToolResult{}, err
		}
		return adapter.ToolResult{
			Result: json.RawMessage(`{"name":"report.pdf"}`),
			Files:  []adapter.ToolFile{{ID: outID, Name: "report.pdf", Size: size}},
		}, nil
	default:
		return adapter.ToolResult{}, adapter.ErrUnsupported
	}
})
```

## The key

`{"platform":"acme","scope":"42","agent":"mia","kind":"task","task_id":"7"}`: one key is one sandbox
and one session of the agent. Use the same key for each run of a task, and one run at a time.

- `scope` is where the task is: a workspace, a repository. `scope`, `agent` and `task_id` have only letters,
  digits, `_` and `-`. For a name with a different character, use the ID of the platform.
- `agent` is the name in the lists of the portal, as `acme/mia`.

## Rules that are easy to forget

- **Do not guess the state of a task.** The broker deletes the work after `closed`. When the platform does not
  answer, give an error.
- **Keep the ID of an active run on the disk,** and count the bytes of its output. After a new start, `Resume` continues
  there. An update of the adapter then ends no run.
- **A start can be refused.** `429` with `LIMIT` is a usage limit: keep the prompt, and send it again after the event
  `limit.reset`. The other `4xx` answers need a person, so tell them. After a `5xx` or with no
  connection, try again later.
- **Read only the words of people who can give work to an agent.** On a public platform, each person of the world can
  write.
- **Know your own messages.** If not, the answer of the agent starts the agent again.
- **`SetOff(true)` only when the person disconnects** the platform. The broker then deletes the sandboxes. For a
  fault, do nothing: the broker waits.
- **Do not put an error output on the platform.** It can have paths or data of the owner. `task.steps` shows it in
  the portal.

## Test it

- The package `adapter` has no part of the broker, so a test can use a function in place of the runs
  (`sandbox/cmd/github-issues-adapter/app_test.go`).
- `sandbox/internal/broker/adapters_test.go` tests the protocol with the real client and the real routes.
