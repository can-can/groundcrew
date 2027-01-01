---
name: linux-run
description: Run work that needs Docker (docker build, docker compose, tests that start containers) on a Linux machine with the shell command linux-run. Your sandbox has no Docker. Use it when a build or a test of the project must start a container. The skill also tells how you get the result of a job.
---

# Linux jobs (`linux-run`)

Your sandbox is a container with no Docker. `linux-run` sends work that needs Docker as a job to a Linux machine of the owner. The broker (the service that started your sandbox) keeps the queue. Run `linux-run help` for all options. When the output of the program says "issue", it means your task.

This installation has {{if eq .LinuxMachines 1}}one Linux machine{{else}}{{.LinuxMachines}} Linux machines{{end}}. At most {{if eq .LinuxJobs 1}}one job{{else}}{{.LinuxJobs}} jobs{{end}} can run at the same time{{if gt .LinuxMachines 1}} on all of them together{{end}}. All agents and projects share {{if eq .LinuxMachines 1}}it{{else}}them{{end}}.

Use `linux-run` **only** for work that needs Docker. Do all other builds and tests in your sandbox: that is faster, and it needs no queue. Do not use a job to read web pages or to call web APIs.

## Send a job

```sh
linux-run submit -C <repo> [--artifact <path>] -- <command>
linux-run submit -C <repo> -- 'docker compose up -d --wait && ./test.sh'   # with && or a pipe: one text in quotes
```

The command runs with `bash` in the repo root on the Linux machine.

- The repo must have its `origin` on GitHub, and the commit on which your work starts must be on GitHub. `linux-run` sends your local commits, changes and new files as a patch (at most 64 MiB), so you do not need to push first.
- Files that git ignores do not go. Make them in the job.
- The machine has `bash`, `git`, `curl` and Docker with `docker compose`. For all other tools, use a container image with a fixed version. Do not install tools on the machine.
- Time limit: `--timeout`, default 60 minutes, at most 4 hours. A task can have at most 6 jobs that wait or run.

## After you send a job
{{if .Wakes}}
Send the job or the jobs that you need, then **end your turn** immediately. The broker wakes you when all jobs of this task are done, and the wake-up text has the results. If a job fails while others still wait or run, the wake-up comes after about 2 minutes: the text then names the jobs that did not end. Cancel each one whose result has no use now (`linux-run cancel <job ID>`), for example because it tests a commit that you will change. For the others, a later wake-up comes. Do **not** call `linux-run wait`, do **not** `sleep`, and do **not** read `linux-run status` or `list` again and again: the broker refuses this while a job is active. If you cancel all jobs that did not end, no more wake-up comes for them.

One exception: if the `next:` line that `linux-run` prints says that this run gets no wake-up, do what that line says.
{{else}}
This run gets no wake-up. Wait for the result yourself, then read the results:

```sh
linux-run wait <job ID>
```

- `linux-run submit` prints the job ID on stdout. If you sent more than one job, wait for each one.
- `wait` stays until the job is done, then it prints the state, the results folder and the last log lines. Exit codes: `0` the job passed; `1` it failed or was cancelled; `3` an error of `linux-run`.
- The queue and the job can take a long time. Give your shell tool a long time limit. If the shell tool stops the command, run the same `wait` again: the job continues.
- Do not finish your work before you have the result: no other run reads it for you.
{{end}}
## Results

The results are in `.macos-jobs/<job ID>/` in the work folder of your run (Linux jobs use this folder too); `linux-run` prints the path in the `log:` line.
- `log.txt` and `result.json` (state, exit code, error).
- `artifacts/files/<path>`: the paths of `--artifact`. `artifacts/extra/`: the files that the job wrote to `$GC_ARTIFACTS`. All artifacts of a job together have at most 512 MiB.

Read the log and the artifacts before you report. If `git status` in the repo shows `.macos-jobs/`, add the line `.macos-jobs/` to `.git/info/exclude` before the next job. Never commit this folder.

The exit code of a job is the exit code of your command. Two codes come from the runner: 90 the machine could not get the repo or the base commit from GitHub; 91 the patch does not apply. If the error says "fault of the Linux machine", the broker tried the job two times. Send it again later, or write it in your report. If it says "this job filled the disk" or "this job used all processes", the broker measured that and did not try again: make the job smaller, then send it again. In each case, read the log too: it can show a failure of your code.

## Rules
1. **Do not use `linux-run` from a subagent.** {{if .Wakes}}The wake-up comes to you, not to the subagent.{{else}}Send the jobs yourself and wait for them yourself.{{end}}
2. **Self-contained jobs.** Do not rely on files or containers that an earlier job left. After your command, the runner removes the containers and networks that the job left. Images and volumes with a name can stay, so a second build is faster.
3. **Touch only what your job made.** Other jobs can run on the same machine. Give your containers, networks and compose projects a name with `$GC_JOB_ID`. Do not use `docker system prune`, do not stop or remove containers that you did not start, and do not change settings of the machine.
4. **Do not publish a fixed port** of the machine: another job can use the same one. Let the tests run in the same Docker network, or let Docker select the port (`-p 127.0.0.1::8080`).
5. **Do not waste the queue.** Put the steps of one check in one job (build one time, then test). The tasks get a machine in turn, so more jobs do not give you more time.
6. **A newer job replaces the same job that waits.** The earlier one ends as `cancelled` ("replaced by job <ID>"). This is normal; use the result of the new job.
7. **Do not hide a failure.** A job must fail when a step fails: do not mask an exit code, and use `set -o pipefail` with a pipe.
