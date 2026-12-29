# Security Policy

## Reporting a vulnerability

**Do not open a public GitHub issue for a security vulnerability.**

Use GitHub's private security advisory reporting on this repository
(**Security** -> **Advisories** -> **Report a vulnerability**). Include:

- A description of the issue and the affected component (broker, portal,
  sandbox, host agent, adapter, or install scripts)
- Clear steps or a minimal proof of concept to reproduce the problem
- Your assessment of the impact

We will acknowledge reports and coordinate a fix before public disclosure.

## Security model and known limits

Groundcrew runs coding agents without interactive permission prompts inside
task sandboxes, so the sandbox and broker proxies form the security boundary.
Before reporting an issue, review [`docs/threat-model.md`](docs/threat-model.md)
for what is protected and what is explicitly outside the boundary:

- **Sandboxes are Docker containers, not virtual machines.** Kernel isolation
  depends on the underlying Docker engine.
- **Model sign-ins inside task sandboxes:** a running agent can read the active
  sign-in credentials mounted for its own program (Claude OAuth token, Codex or
  Grok access token without refresh token, or Antigravity sign-in). These work
  outside the sandbox too: a Claude token until it ends or you cancel it at
  Claude, a Codex access token for about 10 days.
  Codex and Grok refresh tokens stay in the broker's encrypted secret store and
  are only mounted into isolated, short-lived renewal sandboxes.
- **Protected from task sandboxes:** the owner portal key, the Docker socket,
  and connected tool credentials (OpenConnector).
- **GitHub accounts:** with the GitHub proxy (on by default), an agent can use the
  accounts that the owner permits it during its run, but cannot read a token. A macOS
  or Linux job gets the token itself, and the agent selects the command of the job.
  With a GitHub App this token is good for one hour and for one repository.
- **All-in-one setup container (`--privileged`):** required only for the
  all-in-one Docker-in-Docker mode because OpenSandbox manages task containers
  inside that engine.
- **Local-only HTTP:** the portal and broker APIs listen on localhost without
  TLS by default (host-agent connections from Macs and Linux machines use TLS).
