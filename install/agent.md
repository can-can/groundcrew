# Install Groundcrew for a person

This document is for a coding agent. The person asked you to install
Groundcrew on this computer. You run the commands in a terminal. The person
does the other steps in a browser, in the portal. On a new installation the portal
opens the onboarding, with one step on each screen. When the person left it, the page
Setup has the same steps as a list. "On the page Setup" in this document means the two.

The computer needs Docker, and nothing else. No copy of the repository is
necessary. If Docker is not there, tell the person what the command prints. Do not
install Docker yourself.

## The rules

1. **Install, then read the status.** Run:

   ```sh
   curl -fsSL https://ez2.dev/groundcrew/install.sh | sh
   ```

   It writes the folder `~/.groundcrew` and the command `~/.local/bin/groundcrew`,
   and it starts containers. It prints a one-time link after some minutes, and then
   it downloads the sandbox. Give the link to the person at once: the person can start
   while the download continues. If your terminal tool stops the command, the
   install continues. Run `groundcrew install` to see it again. If the output went to
   a file, do not use the link in it: get a new one (rule 3). Then run:

   ```sh
   groundcrew info --json
   ```

   If the shell does not find `groundcrew`, use `sh ~/.groundcrew/scripts/groundcrew`.

   Do the step that `next` names (rules 2, 3 and 7). Run `groundcrew info --json` again after
   each change, until `next` is `null` or its step has the state `ask`. Rule 8
   tells when the core part is complete. Do not use your memory to decide what
   is done, because only the status has a real check of each step.

   Exit code 3 of `install` means that a new start of the broker would end
   active runs. Then run `groundcrew update`: with it the runs
   continue. If `update` also ends with exit code 3, tell the person. Add
   `--restart-now` only when the person says yes, because this ends the runs. If
   `update` ends with exit code 1, the old version runs again: tell the person
   the cause that it printed.

2. **A step with `who` = `terminal`:** run the command in `do`. Run a command
   for a Mac only if you can connect to that Mac with SSH. If you cannot, tell
   the person to copy the command from the page. The command for a Mac is
   `groundcrew mac-join NAME`, on this computer: it prints the join
   command with a new code. Run that join command on the Mac.

3. **A step with `who` = `person`:** if its state is `ask`, use rule 8. If its
   state is `running`, only run `wait`: the text in `say` is then for you. If
   not, tell the person the text in `say`. If the browser is not signed in, get a
   new link and give it to the person:

   ```sh
   groundcrew open
   ```

   A link ends after 30 minutes, and at a new start of the broker. It is for a
   browser on this computer. If the browser of the person is on a different
   computer, tell the person to run `ssh -L 3200:127.0.0.1:3200 <Docker host>`
   there first (the port is that of the link).

   Then wait for a change:

   ```sh
   groundcrew wait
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
   files in `~/.groundcrew/secrets/` or the contents of `~/.groundcrew/.env`. Never ask the person to paste
   a password, a key or a token here. The person enters them only on the page.
   Do not open the sign-in link yourself.

5. **A link works one time.** Give the sign-in link only to the person. Use the
   join code of a Mac only on that Mac. Do not save them in a file. If you open
   the link, the person cannot use it.

6. **Use only the commands in this document.** Do not change the files in
   `~/.groundcrew`. Do not delete volumes or containers, because they have the
   sign-ins and the work of the person. Do not run `groundcrew uninstall` if the
   person does not ask for it.

7. **A step with `state` = `failed`:** read `detail` and the part for that step
   in "When a step fails". Do this before rules 2 and 3. Try the correction one
   time. If the step fails again, stop and show the text of `detail` to the
   person. When a command of this document fails, the last lines of its output
   are the detail. Then run `groundcrew info --json` too. If the step that failed is `done` in
   it (for example, Docker answers now), run the command again one time.

8. **When no step with `part` = `core` is open, the core part is complete.** A
   step is open when its state is not `done` and not `skipped`. `next` can then
   name a step of an optional part. Do this rule one time, before that step.
   Install the skill:

   ```sh
   groundcrew skill install
   ```

   If the install said to add a folder to the `PATH`, tell the person.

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

   The command and the skill are for this user on this computer. On a
   different computer, the person gives a task with "New task" in the portal.

   A step with the state `ask` is the question of an optional part: a task platform
   (GitHub Issues), or a Mac for iOS tests. The person
   chooses on the page Setup. Do not choose for the person, and do not run
   `wait` for the answer: these parts can wait. When the person tells you that
   they started a part, run `groundcrew info --json` again.

   The step `<platform>_add` comes after the person chose a task platform whose
   adapter is not installed. It is a step for you: run the command in `do`. Then the
   person connects the platform on the page, not in this conversation. Never ask for a token of the
   platform.

   While a step of a part that the person started is open, `next` names that
   step, not a question. Do it with rules 2, 3 and 7. When `next` is `null` or
   names a question, you are done.

## What the status means

`groundcrew info --json` and `groundcrew wait` print JSON on stdout.

| Field | Meaning |
|---|---|
| `next` | The ID of the first open step. The steps of the core part are first. It names a question (`ask`) only when no other step is open. `null`: all steps are done or skipped. |
| `steps` | All steps, in sequence. Each step has the fields below. |
| `part` | `core`, or the optional part of the step: `macos`, or the name of a task platform. |
| `state` | `done`, `todo`, `running`, `failed`, `skipped`, `old`, or `ask`. `old`: the step was done, but the version changed after that. Do the step again. `ask`: the question of an optional part. It is there only when the core part is complete, and it can wait. |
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

- Usual cause: Docker does not run, or this user cannot use Docker.
- Correction: tell the person the text of `detail`, and ask the person to start
  Docker or to correct the access. Then run `groundcrew install`.

### `images`

- Usual cause: the download had no connection to the internet, or the disk is
  full.
- Correction: tell the person the last lines of the output. Ask the person to
  correct the connection or to make free disk space. Then run
  `groundcrew install`. The download continues with the parts that are there. Do not
  delete images or volumes yourself.

### `services`

- Usual cause: a different program uses a port that Groundcrew has, or the broker
  did not start. `install` prints the end of the broker log.
- Correction: if the output says that the port of the portal is in use, run
  `groundcrew install --port N` with a free port. For a different port, ask the
  person to stop the other program. Then run `groundcrew install`.
- If `detail` says that the broker does not give the status: run
  `groundcrew logs`, and tell the person the cause that
  the log shows. Then use rule 7.

### `sandbox_check`

- Usual cause: an image is missing or old, or the address of the Docker network
  changed. Then no sandbox can start.
- Correction: run `groundcrew install`. Then ask the person to open
  the page Settings of the portal and to select "Check now". Then run
  `groundcrew wait`.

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

### `github-issues_add`

- Usual cause: the image did not come, or the adapter did not start.
- Correction: the output of the command has the cause. Run the command again after
  the correction. If the container starts again and again, run
  `groundcrew logs github-issues-adapter`. The log has no token.

### `mac_online`

This step is `running`, not `failed`, while the Mac is not connected.

- Usual cause: the Mac is off or sleeps, it has no network connection, or macOS
  did not permit "Groundcrew Host" to find devices on the local network.
- Correction: tell the person the text of `say`. The check continues when the Mac is online.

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
  run `groundcrew update`.
