# How Groundcrew works

Groundcrew is a gateway on a computer you manage. The **broker** starts a
sandbox for each task and connects the agent to the tools you allow. The
**portal** is where you give tasks, manage sign-ins and review calls.

## From request to result

1. [Install Groundcrew](install.md) and sign in to Claude Code or Codex.
   In **New task**, describe the work and select the agent program. You can
   also start from a [terminal](cli.md). The broker can run Grok and
   Antigravity through a compatible [adapter](adapters.md).
2. For a repository task, push your changes first. The sandbox clones from
   GitHub. It does not mount the folder on your computer. Public repositories
   can be read without a code account. Connect one for private code or a push.
3. OpenSandbox starts a Linux container in Docker. The official agent program
   talks to its provider with your sign-in. Hosting the broker yourself still
   sends data to the provider. The sandbox can reach only allowed hosts.
4. Open **Tasks** to read the answer. Ask for a branch or a pull request to
   review changes. A run can also produce a page, document or slides with
   [Open Artifacts](artifacts.md). A comment there starts another run of the
   task. The sandbox pauses when idle and resumes for the next run.

## What you can connect

- **Tools and skills.** OpenConnector keeps service tokens. In **Tools**,
  select the agents, set the permitted actions and review calls.
  [Try a read-only service](jobs/tools-without-keys.md).
- **Machines.** Send a test plan to a [Mac](macos.md) for Xcode and
  Simulators, or send work that needs Docker to a [Linux machine](linux.md).
- **Task platforms.** [GitHub Issues](github-issues.md) and
  [Multica](multica.md) each have an adapter. You can use the portal without one.
- **Your own agent.** Your agent with the [Groundcrew skill](cli.md#the-skill-for-your-coding-agent)
  can use the services you select directly on your
  computer. This way has no task sandbox. It can also delegate a task to Groundcrew.

## Before you grant access

A task sandbox is a Docker container. Agents run without interactive permission
prompts and can read their active model sign-in. By default, the broker adds
the GitHub token to requests. An agent can use all rights of the code accounts
you allow. Turning off the proxy can put a token in the sandbox. A macOS or
Linux job can receive a real token too. Use the fewest repositories and rights
possible. See the [threat model](threat-model.md) for the limits.

## Further reading

- [Install from the repository](install.md#from-the-repository) · [Updates](updates.md)
- [Portal pictures](portal/README.md) · [Broker API](api.md) · [Product terms](../CONTEXT.md)
- [Repository guide](../AGENTS.md) · [Development and tests](../CONTRIBUTING.md)
