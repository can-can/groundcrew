---
name: groundcrew
description: Use this skill when the person asks you to give a task to Groundcrew, to continue a Groundcrew task, or to see the state or the result of one.
version: 1
---
# Groundcrew

Groundcrew runs one task in one sandbox: Claude Code or Codex does the work
there, and the result comes back as a branch or a pull request on GitHub.

## The limit: only pushed code

The sandbox clones the repository from GitHub. It does not get the files on
this computer. Before you give a task that needs local work:

1. Commit the work on a branch.
2. Ask the person if you can push the branch. A push shows the work to others.
3. Push the branch. Then give the task.

When the last commit is not on GitHub, the command stops with exit code 2.
Do not use `--no-repo` to go around this: the sandbox then has no code.

## Give a task

Run this in the folder of the repository:

    groundcrew run "PROMPT"

- The sandbox starts at the last commit of the folder. For Codex, add
  `--program codex` before the prompt.
- The agent in the sandbox does not know this conversation. Write a prompt
  that is complete by itself: the goal, how to check the result, the branch to
  start from, and "open a pull request when done".
- The command prints `task <id>` on stderr. Keep this ID. Then it prints the
  output and ends with the task. This can take a long time. If your terminal
  tool has a time limit, add `--no-follow` before the prompt: then the command
  does not wait for the task.
- Claude Code gives its answer at the end. A task with no new output is not a
  fault: wait, or look with `groundcrew status <id>`.
- If the command is stopped before its end, the task continues. Do not give the
  task again. Use `groundcrew follow <id>` (it shows the output until the end)
  or `groundcrew status <id>`.
- When the person wants to stop the task: `groundcrew stop <id>`.
- Exit code 3: the broker did not answer. The task can still run. Use
  `groundcrew follow <id>`.
- `Note: Groundcrew started again. The task continues.` is not an error. The
  command continues too.
- If stderr has a note that the task runs without a repository, the sandbox has
  no code. Tell the person.
- The exit code of the command is the exit code of the task. 0 is good. With
  `--no-follow`, 0 says only that the task started.
- An error with no `task <id>`: tell the person the error. When the error says
  `The task can have started`, run `groundcrew status` first. Do not give the
  task again before you looked: it can run already.

## See the state and the result

    groundcrew status <id>

It prints the state (`running`, `done` or `failed`) and the last output lines.
The page `#runs/<id>` of the portal shows the same. Tell the person the state
and the link of the pull request, if there is one.

Groundcrew keeps only the last 50 tasks. For an older ID the command says
`there is no task with this ID`. Then look for the branch or the pull request on
GitHub.

## Continue a task

    groundcrew run --task <id> "next instruction"

The sandbox and the work folder stay the same. Wait until the last run ends.

## Do not

- Do not put a password, a key or a token in a prompt.
- Do not read `secrets/` or `.env` in the Groundcrew folder. They have keys.
- Do not put two pieces of work in one task.
