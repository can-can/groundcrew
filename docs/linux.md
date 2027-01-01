# Linux machines

This module is optional. A sandbox has no Docker, because the Docker socket gives
full control of the Docker host. So an agent cannot build an image or run a test
that starts containers. With this module, the agent sends such work as a **Linux
job** with the program `linux-run`, and a **Linux machine** of yours runs it.

> **Verified on one machine:** see [What is verified](#what-is-verified).

It is the same system as the macOS module (`docs/macos.md`): the same queue, the
same host agent, the same protocol and the same page of the portal. This page has
only what is different.

| | Mac | Linux machine |
|---|---|---|
| The agent uses | `macos-run` | `linux-run` (the same program with a second name) |
| A job runs in | the build VM of the Mac | the machine itself, as the user who joined it |
| Test plans, Simulators, films | yes | no: the job is one command |
| Agents | the agents of the Macs and of `.env` | the agents of the Linux machines |
| The check of a new one | VM image, first job, sample test | one job: `docker version` |

## Which machine

**Use a computer or a virtual machine that has no other work.** The jobs of all
agents run on it as one user, and this user controls Docker. Who controls Docker
controls the machine. Do not use the Docker host of Groundcrew itself.

The machine needs:

- Linux with systemd, on x86_64 or arm64;
- `bash`, `git`, `curl`, `tar`, and Docker with `docker compose`;
- a user (not root) in the group `docker`;
- a network connection to the Docker host, port 8093, to GitHub, and to the
  registries of the images;
- 30 GB of free disk space or more.

A job can reach each network that the machine can reach. Does your LAN have
services with no password? Then stop the machine from reaching the LAN with a
firewall, and permit only the Docker host at port 8093 and the DNS server.

## Add a Linux machine

1. In the portal, open the page Machines and select "Add a Linux machine".
2. Give a name, select the agents that can send Linux jobs, and select "Add the
   Linux machine".
3. Run the command of the page on the machine, as the user who will run the jobs
   (not as root).

The command gets `linux/join.sh` and the host agent `gc-host` from your broker. It
checks the machine first; a check that fails does not use the code. Then it
installs the host agent as a service of the user (`gc-host.service`). It uses
`sudo` for two steps only, and only if it must: `loginctl enable-linger`, so that
the service runs also when the user is not signed in, and the steps for a TPM.

**The token of the machine is not in a file on its disk.** The command looks for a TPM 2,
a chip that keeps keys:

- **With a TPM**, the token is encrypted for this TPM (`/etc/groundcrew`). A system service
  puts it into `/run`, which is memory, at each start. The machine connects by itself.
- **With no TPM**, the token is only in memory. After a restart of the machine, the portal
  says that it waits for your permission. Select **Allow** on the page Now or Machines, and
  the machine gets a new token. Only the first 4 characters of the question are on the page and
  in the log of the host agent: when the page shows more than one question for a machine,
  compare them.

The file `~/.config/gc-host/ask` lets the machine ask. It gives no access. A new start of
the service alone needs no permission: the token is in memory still.

A machine that joined with an older version has its token in `~/.config/gc-host/token` and
works as before. The page Machines says it. Select "New code" and run the new command on the
machine: it takes the file away.

Groundcrew then runs the job `docker version` on the machine. When it passes, the
machine is ready. The selected agents get the skill `linux-run` at their next run.

On the machine:

    bash ~/.config/gc-host/join.sh --status       # the state of the service
    journalctl --user -u gc-host.service          # its log
    bash ~/.config/gc-host/join.sh --uninstall    # stop and remove the host agent

To install a new version of the host agent, select "New code" in the portal and
run the new command on the machine. The jobs continue.

## What a job does

1. It gets the repository at the base commit and applies the changes of the agent,
   as a macOS job does. The folder is `~/gc-jobs/work/<repository>/<task>`; the next
   job of the task uses it again. The branches `origin/*` are those of GitHub at the
   start of the job. If their update fails, the job runs, and its log has a warning.
2. It runs the command with `bash` in this folder. `$GH_TOKEN` has a GitHub token
   for the repository (with a GitHub App it ends after one hour), and `git` uses it for `https://github.com`.
3. It removes the containers and the networks that the command left. It does this
   only when no other job runs on the machine, because a new container can be of
   that job. Images and volumes with a name stay.
4. Files that a container wrote as root into the work folder get the user of the
   job as their owner.
5. The log and the artifacts go back to the work folder of the agent. When all of
   them came, the broker deletes them on the machine, also the files that a container
   wrote as root (`docs/macos.md`, "The results do not stay on the Mac").

With less than 15 GiB of free disk space, and when no other job runs, the next job
first removes the images that no container uses and the build cache.

A machine takes one job at a time. To change this, select "Change" on the page
Machines (at most 4). A job goes only to a computer with its system: a Mac that is
free does not take a Linux job, and a Linux job does not hold up a macOS job.

These parts are the same as for a Mac: a job continues when the connection breaks,
when the broker starts again and when the host agent starts again; a job that ended
because of a fault of the machine runs a second time, but not a job that filled the
disk itself (`docs/macos.md`, "A fault of the Mac is not a result of the job"); the
agent wakes up when all its jobs are done, the macOS jobs and the Linux jobs together,
or some minutes after one failed (`docs/macos.md`, "When the agent wakes up").

## Problems

| Problem | Do this |
|---|---|
| "this user cannot use Docker" | `sudo usermod -aG docker <user>`, sign out, sign in, and run the join command again. |
| "the systemd of the user does not answer" | Sign in as this user with SSH or on the screen, not with `su`. |
| The page says that the machine waits for your permission | It started again and has no TPM. Select "Allow". If you did not start it again, look at the machine first. |
| The page says "Not connected" | Is the machine on? Can it reach the Docker host at port 8093? Read the log of the service. |
| A job fails with "permission denied" for Docker after you changed the groups | Start the service again: `systemctl --user restart gc-host.service`. If it does not help, restart the machine: the systemd of the user keeps the old groups. |

## Known limits

- **Unlock on a Linux host running Groundcrew itself:** when Groundcrew runs on
  Linux with a TPM2 chip (`systemd-creds has-tpm2`), `groundcrew unlock --setup`
  seals the master key with `systemd-creds encrypt --with-key=tpm2` and installs a
  systemd timer to unlock automatically at boot. This is tested with real restarts of a
  virtual machine that has a TPM in software (`scripts/test/tpm_real.sh`); a real TPM
  chip is not yet verified. On Linux
  without TPM2, Groundcrew never falls back to a disk-resident host key — it uses
  a passphrase (>= 12 characters) that you enter after each reboot.
- **Swap on a kernel before 6.4** (for example Debian 12): such a kernel cannot keep a
  memory file out of the swap space, so `scripts/setup.sh` writes `GC_KEYS_NOSWAP=`
  in `.env`. If this computer swaps to a disk, encrypt the swap space.
- **A return to a version from before the Linux machines.** That version does not
  know the system of a machine and uses a Linux machine as a Mac: its macOS jobs
  can then fail. Remove the Linux machines in the portal before you go back.
- The jobs of all agents share one user and one Docker. An agent that can send
  Linux jobs can read the code of the other projects on the machine and stop their
  containers.
- A job that starts a service with systemd or changes the machine leaves this
  change there.

## What is verified

With tests in containers: the queue for each system, the permissions, the join, the
check, the clean-up of Docker, and the join script with fake programs
(`scripts/test/join_linux_test.sh`).

In a virtual machine with Debian 13 and a TPM in software (`scripts/test/tpm_real.sh`):
the join, a restart with the token from the TPM, and the same disk with a different TPM:
the machine asks, and works after Allow. In a container with systemd and no TPM
(`scripts/test/runs_real.sh`): a restart, the question and Allow.

In a virtual machine with Ubuntu (26 December 2026): the join, the check, and the job of
an agent that worked on an issue of Multica. The end of the job woke the agent, and the
agent read the log.
