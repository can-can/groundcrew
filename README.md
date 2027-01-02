# Groundcrew

Run Claude Code and Codex side by side on your computer, with a Linux sandbox for each task and one portal to control access to tools.

![Separate task sandboxes connect through the Groundcrew broker to GitHub, tools and an optional Mac.](docs/images/overview.svg)

**Before you install** — Local Docker (amd64 or arm64), 10 GB free for images plus room for tasks, internet access, curl and a shell. For your first task, you need a Claude Code or Codex subscription.

```sh
curl -fsSL https://ez2.dev/groundcrew/install.sh | sh
```

The installer creates `~/.groundcrew`, installs the `groundcrew` command and starts containers. Open the one-time portal link within 30 minutes. You can skip GitHub for your first task. [Install guide](docs/install.md) · [Tested engines](scripts/tested-engines.txt)

**Choose Groundcrew** if you want separate tasks and shared tools on a computer you manage. **Choose a terminal** for unpushed edits, or a [hosted agent](docs/comparison.md) if you want to close your laptop while it works.

## Try a task

- [Use the coding subscriptions you already have side by side](docs/jobs/subscriptions-side-by-side.md)
- [Give agents your tools and keep the keys out of the sandbox](docs/jobs/tools-without-keys.md)
- [Let an agent test an iPhone app on your own Mac](docs/jobs/iphone-tests-on-your-mac.md)

**Early version.** No independent security review yet. Agents run without permission prompts and can read their active sign-in. Read the [threat model](docs/threat-model.md) before you connect an account. Docker Desktop has not been tested on a real computer.

[How it works](docs/overview.md) · [Portal pictures](docs/portal/README.md) · [Compare options](docs/comparison.md) · [Contribute](CONTRIBUTING.md) · [Report a vulnerability](SECURITY.md)

## License

Groundcrew uses [Apache-2.0](LICENSE). [Connected projects](docs/licenses.md) have their own terms. Each provider sets its subscription terms and usage limits. The companies named here do not endorse Groundcrew.
