# Use the coding subscriptions you already have side by side

You want two views of a change before you merge it. One agent can check
the behavior while another looks for missing tests. Give both the same
commit so that neither sees edits from the other.

![New task with Claude Code and Codex available and a field for the commit.](../portal/06-new-task.png)

*The portal with sample data. Select one agent program for each new task.*

## Steps

1. [Install Groundcrew](../install.md). Sign in to one program during
   onboarding. Open **Sign-ins and keys** and connect the other. This
   example needs access to both Claude Code and Codex.
2. On GitHub, copy the commit ID of a sample project. For a private
   repository, [connect a code account](../install.md#5-connect-github)
   with read access.
3. Select **New task**, choose **Claude Code**, enter the repository and the
   commit, and ask “Read the last change. Which behavior changed? Cite the
   files. Leave the code as it is.” Select **Run**.
4. Start a second **New task** with **Codex** and the same repository and
   commit. Ask “Which test would catch a regression in the last change?
   Check the existing tests first. Leave the code as it is.” Select **Run**.
5. Go to **Now** for usage and **Tasks** for the two answers.

## Result

You can compare the behavior that one agent found with the tests the other
agent found. Each task has its own Linux sandbox. Continue the task whose
answer you want to explore.

## Limits

You choose the program. Each provider sets its own terms and usage limits.
There is no shared pool of usage. The programs send requests to their providers.
The portal offers Claude Code and Codex for new tasks. Grok and Antigravity
need a compatible [adapter](../adapters.md). For changes that you have not
pushed, [work in your terminal](../comparison.md).

[Back to Groundcrew](../../README.md)
