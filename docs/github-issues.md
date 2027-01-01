# GitHub Issues

This part is optional. With it, an agent works on the issues of your GitHub
repositories. You need no other program: the label of an issue starts the agent, and
its answer is a comment on the issue.

> **Verified with a fake GitHub only**, in a virtual machine (26 December 2026), also at the
> same time as the adapter for Multica: comments, the end of a Linux job, a usage limit and a
> request on the page of an artifact continue the issue. A test with a real repository is still to do.

## Set it up

1. In the portal, open Settings, Setup. At "GitHub Issues adapter", select **Add adapter**.
   Groundcrew gets the adapter and starts it. The other services do not start again.
   In a terminal, the same is `groundcrew platform add github-issues` (from the repository:
   `sh scripts/onboard.sh platform add github-issues`).
2. The form of GitHub Issues comes in the same place.
3. On GitHub, make a fine-grained token for your repositories with the permission
   **Issues: Read and write**. Copy it into the form, and write the names of the
   repositories, 25 at most. Groundcrew makes the labels `agent:claude` and `agent:codex` there.

The agent does not get this token. It works on the code with the code accounts
of the broker (portal, page Sign-ins and keys), or with a token file of its own
(`secrets/gh_pat_github-issues.claude` and `secrets/gh_pat_github-issues.codex`). To
push a branch and to open a pull request, a token needs Contents and Pull requests,
read and write. A GitHub App of Groundcrew has these permissions.

## Use it

| You do | What occurs |
|---|---|
| Put the label `agent:claude` (or `agent:codex`) on an open issue | The agent starts in one minute, in a clone of the repository. It gets the text of the issue and its comments. Your issue gets the reaction 👀. |
| Write a comment | The agent continues with your comment. During a run, the comment waits for the end of the run. |
| Close the issue, or remove the label | The run stops. After some time, the broker deletes the sandbox and the files. |
| Open the issue again, or put the label back | The agent starts with the full text of the issue. |

At a usage limit, the adapter writes a comment with the time when the agent continues.
It continues by itself. The portal shows each issue on the page Tasks, with its runs.

With the two labels on one issue, the two agents work on it, each in its own sandbox. Each
comment goes to both.

## Who can give work to an agent

- Only a person who can write to the repository can put a label on an issue.
- The agent gets the comments of the owner, of members and of collaborators only. It does not
  get the comments of other people, also on a public repository.
- The agent gets the text of the issue also when a different person wrote it. So read the
  issue before you put the label on it.
- A person who cannot write to the repository can change the text of their own issue, and
  can open the closed issue again. The agent does not start then. Read the issue, take the
  label away, wait one minute, and put the label back.
- An issue form, a template or a bot can also set a label. On the issue of a person who
  cannot write to the repository, such a label starts no agent.
- On one issue, an agent has 20 runs in 24 hours at most.

The adapter knows its own comments by the invisible line `<!-- groundcrew -->`. So the token can be one
of yours, and your own comments start the agent.

## Take it away

The volume of the adapter has the token of GitHub encrypted. The key is in the secret store of
the broker.

"Disconnect" in the portal deletes the token and stops the runs. To remove the adapter too:

    sh scripts/onboard.sh platform remove github-issues

Its volume `groundcrew_github_issues_data` stays, with the settings. To delete it:
`docker volume rm groundcrew_github_issues_data`.

## Limits

- It asks GitHub for changes each 30 seconds. It does not use webhooks, because the
  portal has no public address.
- It works on issues, not on pull requests. Write on the issue to continue.
- It has four runs at the same time at most. More issues wait.
- The program is Claude Code or Codex, with its default model.
- github.com only, not GitHub Enterprise Server.
