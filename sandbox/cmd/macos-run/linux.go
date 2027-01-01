package main

import "errors"

// linux: the program has the name linux-run, and its jobs go to a Linux machine.
var linux bool

var errNoPlans = errors.New("linux-run has no test plans: send the test command with linux-run submit")

// prog is the name of the program in its messages, and kind is its type of jobs.
func prog() string {
	if linux {
		return "linux-run"
	}
	return "macos-run"
}

func kind() string {
	if linux {
		return "Linux jobs"
	}
	return "macOS jobs"
}

const linuxUsage = `linux-run: run a command on a Linux machine with Docker. Your sandbox has
no Docker; use this for work that needs it (images, docker compose, tests that
start containers). Do all other work in your sandbox. Jobs wait in a queue.

Async flow: send the job(s) you need, then do what the "next:" line says:
- A wake-up comes: end your turn immediately. Do NOT call wait, do NOT sleep,
  and do NOT poll status/list. The broker wakes you automatically when all
  queued jobs for this issue finish, or soon after one fails.
- "this run gets no wake-up": wait for the result with linux-run wait ID.
Do NOT invoke linux-run from subagents.

  linux-run submit [-C REPO_DIR] [--artifact PATH]... [--timeout 60m]
                   [--test-account SERVICE] -- COMMAND...
      Send the repo (GitHub origin; your local commits and changes go as a
      patch on top of the newest commit that is on GitHub) and run COMMAND
      with bash in the repo root on the Linux machine. Prints the job ID.
      --artifact PATH   file or folder (in the repo) to copy back; repeat.
      Files written to $GC_ARTIFACTS in the job are also copied back.
      --timeout         the time limit of the job (at most 4h)
      --test-account SERVICE   give the job the token of the owner's test
      account at SERVICE (for example cloudflare) as $TEST_ACCOUNT_TOKEN. Only
      for agents that the admin allows. Never write the token to a file.
      After the command, the runner removes the containers and networks that
      it left. Images and volumes with a name stay for the next job.

  linux-run wait ID       only when submit says "this run gets no wake-up":
                          wait for the end of the job and show the result
  linux-run status ID     show the job state (do not poll while jobs run)
  linux-run list          jobs of this issue (do not poll while jobs run)
  linux-run cancel ID     stop the job

Results: <workdir>/.macos-jobs/<ID>/log.txt (written while the job runs),
result.json, artifacts/files/<PATH>, artifacts/extra/.
Example:
  linux-run submit -C my-app -- docker compose run --rm test
  # Then do what the "next:" line says.
`
