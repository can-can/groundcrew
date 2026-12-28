---
name: usage
description: Read the usage limits of the provider accounts (claude, codex, antigravity, grok) with the shell command usage. Use it before a decision that depends on a usage limit, for example which provider gets the next piece of work.
---

# Read the usage limits (`usage`)

`usage` shows how much of the usage limit of each provider account is used. It is read-only. The values come from the broker, the service that started your sandbox.

```sh
usage          # one line for each provider
usage --json   # the same data as JSON
```

Example:

```
claude       ok       5 hours 26% (resets in 3h 5m); 7 days 21% (resets in 2d 22h);
codex        LIMITED  5 hours 100% (resets in 1h 12m); 7 days 64% (resets in 4d 2h);
antigravity  ok       last check failed: there is no Antigravity login to ask with
grok         unknown
oldest value: 12m ago
```

## How to read a line
- **ok**: the provider accepted work at the last check.
- **LIMITED**: the provider refuses work now. Do not give work to this provider before the reset.
- **unknown**: the broker has no value. The limit is not known; this is not a refusal.
- **last check failed**: the limit is not known, also when the line says `ok`. The text gives the cause. If there is no login, the provider cannot do work.
- A provider can have more than one window (for example `5 hours` and `7 days`). The **highest percent** of the provider is the one that matters.
- `resets in` is the time until the window starts again.
- `oldest value` is the age of the oldest number. The broker reads new values only when somebody asks: `usage` gives the saved values at once, and starts a new check of the old ones.

## Rules
1. Run `usage` one time before each decision that depends on a limit. If a value that you need is `unknown` or more than 15 minutes old, wait 2 minutes and run it one more time. Do not run it in a loop.
2. If `usage` fails (exit code 3), continue as if each provider is `unknown`, and write in your report that the usage was not available.
3. Do not write the full output in your report. Write only the numbers that explain your decision.

Exit codes: `0` OK. `2` wrong arguments. `3` the broker refused or did not answer.
