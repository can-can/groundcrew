# Install Groundcrew for a person

This document is for a coding agent. The person asked you to install
Groundcrew. You run the commands in a terminal on the Docker host. The person
does the other steps in a browser, in the portal. On a new installation the portal
opens the onboarding, with one step on each screen. When the person left it, the page
Setup has the same steps as a list. "On the page Setup" in this document means the two.

Run all commands from the root of this repository, on the computer that has
Docker.

## The rules

1. **Install, then read the status.** Run:

   ```sh
   sh scripts/onboard.sh install
   ```

   The first build takes some minutes or more. If your terminal tool has a
   time limit, run it in the background and wait for its end. It ends with a
   one-time link. Give the link to the person. If the output went to a file, do
   not use the link in it: get a new one (rule 3). Then run:

   ```sh
   sh scripts/onboard.sh status
   ```

   Do the step that `next` names (rules 2, 3 and 7). Run `status` again after
   each change, until `next` is `null` or its step has the state `ask`. Rule 8
   tells when the core part is complete. Do not use your memory to decide what
   is done, because only the status has a real check of each step.

   Exit code 3 of `install` means that a new start of the broker would end
   active runs. Then run `sh scripts/onboard.sh update`: with it the runs
   continue. If `update` also ends with exit code 3, tell the person. Add
   `--restart-now` only when the person says yes, because this ends the runs. If
   `update` ends with exit code 1, the old version runs again: tell the person
   the cause that it printed.

2. **A step with `who` = `terminal`:** run the command in `do`. Run a command
   for a Mac only if you can connect to that Mac with SSH. If you cannot, tell
   the person to copy the command from the page. The command for a Mac is
   `sh scripts/onboard.sh mac-join NAME`, on the Docker host: it prints the join
   command with a new code. Run that join command on the Mac.

3. **A step with `who` = `person`:** if its state is `ask`, use rule 8. If its
   state is `running`, only run `wait`: the text in `say` is then for you. If
   not, tell the person the text in `say`. If the browser is not signed in, get a
   new link and give it to the person:

   ```sh
   sh scripts/onboard.sh portal-link
   ```

   A link ends after 30 minutes, and at a new start of the broker. It is for a
   browser on the Docker host. If the browser of the person is on a different
   computer, tell the person to run `ssh -L 3200:127.0.0.1:3200 <Docker host>`
   there first (the port is that of the link).

   Then wait for a change:

   ```sh
   sh scripts/onboard.sh wait
   ```

   `wait` prints the status when a step changes, or after 5 minutes. If your
   terminal tool stops a command earlier, use `wait --minutes 1`. If `wait`
   shows no change three times in sequence, stop and say to the person: "Tell
   me to continue when you are done."

   **A step with `who` = `groundcrew`:** run `wait`. Groundcrew does the step.
   The same limit of three times applies. Then show the step and its `detail`
   to the person.

   The check of a new Mac takes longer. While `mac_image`, `mac_first_job` or
   `mac_first_test` has the state `running`, the limit of three times does not
   apply. Tell the person one time that the build of the VM image can take an hour
   or more and that there is no step for the person. Then use
   `wait --minutes 60`, or a smaller number if your terminal tool stops a command
   earlier. The check does not need you: it continues when you stop. If `detail`
   says that the Mac is not connected, tell the person the text in `detail`.

4. **Keep the secrets out of this conversation.** Never read, print or copy the
   files in `secrets/` or the contents of `.env`. Never ask the person to paste
   a password, a key or a token here. The person enters them only on the page.
   Do not open the sign-in link yourself.

5. **A link works one time.** Give the sign-in link only to the person. Use the
   join code of a Mac only on that Mac. Do not save them in a file. If you open
   the link, the person cannot use it.

6. **Use only the commands in this document.** Do not change `compose.yml`. Do
   not delete volumes or containers, because they have the sign-ins and the
   work of the person.

7. **A step with `state` = `failed`:** read `detail` and the part for that step
   in "When a step fails". Do this before rules 2 and 3. Try the correction one
   time. If the step fails again, stop and show the text of `detail` to the
   person. When a command of this document fails, the last lines of its output
   are the detail. Then run `status` too. If the step that failed is `done` in
   it (for example, Docker answers now), run the command again one time.

8. **When no step with `part` = `core` is open, the core part is complete.** A
   step is open when its state is not `done` and not `skipped`. `next` can then
   name a step of an optional part. Do this rule one time, before that step.
   Install the command and the skill:

   ```sh
   sh scripts/onboard.sh cli
   groundcrew skill install
   ```

   If the shell does not find `groundcrew`, use the full path that the first
   command printed. If that command said to add a folder to the `PATH`, tell
   the person.

   Then tell the person the three methods to give a task:

   - From the page: select "New task" in the portal, write what the agent
     must do, and select "Run".
   - From a terminal: run `groundcrew run "PROMPT"` in the folder of a GitHub
     repository.
   - From a coding agent: say "Give this task to Groundcrew." You can do this
     now, with the skill `groundcrew`.

   Also tell the person the limit: the sandbox gets the pushed code from
   GitHub, not the files on this computer. Then tell the person which steps
   have the state `skipped`. If `github` is one of them: an agent can only use
   public repositories, and cannot push or open a pull request. Then tell the
   person the text in `say` of each step with the state `ask`.

   The command and the skill are for this user on the Docker host. On a
   different computer, the person gives a task with "New task" in the portal.

   A step with the state `ask` is the question of an optional part: Multica
   (`docs/multica.md`), GitHub Issues (`docs/github-issues.md`), or a Mac for iOS
   tests (`docs/macos.md`). The person
   chooses on the page Setup. Do not choose for the person, and do not run
   `wait` for the answer: these parts can wait. When the person tells you that
   they started a part, run `status` again. If the part shows no more steps, tell
   the person the name of its document. The person does the steps of that
   document. Do not do them for the person.

   A task platform needs its adapter first: the step `<platform>_add`. With `who` =
   `person`, the person selects "Add adapter" on the page, and the setup helper does
   the rest. With `who` = `terminal` there is no setup helper: run its command (`do`).
   Then the steps of the platform come.

   The person connects Multica on the page Setup, not in this conversation. The
   page has fields for the address and the two tokens. Never ask for these
   tokens, and do not write them into a file. If the person gives you a token
   here, do not use it. Tell the person to delete it in Multica and to enter a
   new one on the page.

   When the state of `<platform>_add` is `failed`, `detail` has the cause and `output`
   the last lines. Tell the person the cause, and that "Try again" is on the page. Then
   the person connects the platform on the page, with the same rule for the tokens.

   While a step of a part that the person started is open, `next` names that
   step, not a question. Do it with rules 2, 3 and 7. When `next` is `null` or
   names a question, you are done.

## What the status means

`status` and `wait` print JSON on stdout.

| Field | Meaning |
|---|---|
| `next` | The ID of the first open step. The steps of the core part are first. It names a question (`ask`) only when no other step is open. `null`: all steps are done or skipped. |
| `steps` | All steps, in sequence. Each step has the fields below. |
| `part` | `core`, or the optional part of the step: `macos`, or the name of a task platform, for example `multica`. |
| `state` | `done`, `todo`, `running`, `failed`, `skipped`, `old`, or `ask`. `old`: the step was done, but the repository changed after that. Do the step again. `ask`: the question of an optional part. It is there only when the core part is complete, and it can wait. |
| `who` | Who does the step. `terminal`: you, with a command. `person`: the person, on the page. `groundcrew`: Groundcrew does it, and you wait. |
| `say` | The text for the person. For a step that is `running`, it is for you. |
| `do` | The command for you. |
| `detail` | What the check found. For a failed step, this is the cause. |
| `output` | The last lines of a check job on a Mac that failed. |

Some fields are there only when the step needs them.

## When a step fails

A step of the terminal can also show `todo` after `install` failed. Then use
the part for that step too.

### `engine`

- Usual cause: Docker does not run, Docker Compose is not installed, or this
  user cannot use Docker.
- Correction: tell the person the text of `detail`, and ask the person to start
  Docker or to correct the access. Then run `sh scripts/onboard.sh install`.

### `images`

- Usual cause: the build had no connection to the internet, or the disk is
  full.
- Correction: tell the person the last lines of the build. Ask the person to
  correct the connection or to make free disk space. Then run
  `sh scripts/onboard.sh install`. The build continues from its cache. Do not
  delete images or volumes yourself.

### `services`

- Usual cause: a different program uses the port of the portal (3200), the port
  for the Macs (8093), the port 18080 or the port 18081, or the broker did not
  start. `install` prints the end of the broker log.
- Correction: if the output says that the port is in use, ask the person to
  stop the other program, or to write a line `GC_PAGE_PORT=<free port>` (for
  8093: `GC_MACOS_PORT=<free port>`, for 18080, which only the adapter for Multica
  uses: `GC_MULTICA_RELAY_PORT=<free port>`, for 18081: `GC_RELAY_PORT=<free port>`)
  into `.env`. Then run
  `sh scripts/onboard.sh install`.
- If `detail` says that the broker does not give the status: run
  `docker compose logs --tail 50 broker`, and tell the person the cause that
  the log shows. Then use rule 7.

### `sandbox_check`

- Usual cause: an image is missing or old, or the address of the Docker network
  changed. Then no sandbox can start.
- Correction: run `sh scripts/onboard.sh install`. Then ask the person to open
  the page Settings of the portal and to select "Check now". Then run
  `sh scripts/onboard.sh wait`.

### `sign_in`

- Usual cause: the code of the sign-in was wrong or too old (a sign-in stays
  open for 15 minutes), or the account has no subscription for the program.
- Correction: ask the person to select "Connect" again on the page Setup, and
  to complete the sign-in immediately. One program is sufficient.

### `github`

- Usual cause: GitHub refused the token (it is wrong, or its time ended), or
  the broker could not connect to GitHub.
- Correction: ask the person to make a new fine-grained token on GitHub, for
  only the repositories that the agents work on, with the rights Contents and
  Pull requests (read and write). The person enters it on the page Setup, not
  in this conversation.

### `first_run`

- Usual cause: the subscription is at its usage limit, or the sign-in of the
  program ended.
- Correction: if `detail` or the output on the page names the sign-in, ask the
  person to connect the program again on the page "Sign-ins and keys". Then
  ask the person to select "Run it again" on the page Setup.

### `multica_add`, `github-issues_add`

- Usual cause: the image did not build, or the adapter did not start.
- Correction: the output of the command has the cause. Run the command again after
  the correction. If the container starts again and again, run
  `docker compose logs --tail 50 multica-adapter` (or `github-issues-adapter`). The log
  has no token.

### `multica_tokens`

- Usual cause: Multica refused a token (it is wrong, or its time ended), or the
  saved settings cannot be used.
- Correction: ask the person to make a new token in the settings of Multica, and
  to enter it on the page Setup. The person does not give it to you.

### `multica_runtime`

- Usual cause: Multica does not answer, the user of the daemon token is in no
  workspace, or the runtime belongs to another Multica user.
- Correction: `say` tells the person what to do. If it names the log, run
  `docker compose logs --tail 50 multica-agent`. The log has no token. Tell the
  person the cause that the log shows. A different address or a new token goes
  on the page Setup: "Change" in the row "Address and tokens".

### `multica_first_issue`

- Usual cause: the program of the agent has no sign-in or is at its usage limit,
  or the agent could not do the issue.
- Correction: ask the person to read the issue in Multica, to correct the cause,
  and to let the agent try the issue again.

### `mac_online`

This step is `running`, not `failed`, while the Mac is not connected.

- Usual cause: the Mac is off or sleeps, it has no network connection, or macOS
  did not permit "Groundcrew Host" to find devices on the local network.
- Correction: tell the person the text of `say`. The other causes are in
  `docs/macos.md`, "Problems". The check continues when the Mac is online.

### `mac_image`

- Usual cause: the disk of the Mac is full, the download stopped, the host agent
  cannot start the build, or the host agent on the Mac is too old (`detail` says
  this).
- Correction: tell the person the cause in `detail`. When the host agent is too
  old, do the command in `do` as in rule 2; then the check continues. For a
  different cause, ask the person to correct it and to select "Try again" on the
  page Setup. The full log is on the Mac, in
  `~/Library/Logs/groundcrew/image-build.log`.

### `mac_first_job` and `mac_first_test`

- Usual cause of `mac_first_job`: the build VM did not start (for example, two
  other macOS VMs are on). Usual cause of `mac_first_test`: a
  Simulator did not start.
- Correction: tell the person `detail` and the last lines in `output`. When
  the cause is away, ask the person to select "Try again" on the page Setup.
- If `detail` says that Groundcrew does not have the files of the sample test:
  run `sh scripts/onboard.sh update`.
