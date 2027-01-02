# Where should the agent run?

Choose by the work you have today. For a concrete comparison, the same
agent program, Claude Code, appears in all three columns. The terminal
column uses the standard local setup. The cloud column uses Anthropic's
managed environment. Other programs and self-hosted cloud environments
can have different rules. Each date links to the source checked that day.

| Decision | Groundcrew | Agent directly on your computer | Hosted cloud agent |
|---|---|---|---|
| Where does it work? | Each portal task has a Linux container in your Docker. [2027-01-02](install.md) | Start Claude Code in the project folder on your computer. [2027-01-02](https://code.claude.com/docs/en/quickstart) | An isolated VM runs on Anthropic infrastructure. [2027-01-02](https://code.claude.com/docs/en/claude-code-on-the-web) |
| Which code does it see? | For a repository task, push first. The sandbox clones from GitHub. [2027-01-02](../portal/src/pages/new/NewTask.tsx) | It can work with local files before you commit them. [2027-01-02](https://code.claude.com/docs/en/quickstart) | Connect GitHub or send a local repository from the terminal. [2027-01-02](https://code.claude.com/docs/en/claude-code-on-the-web) |
| What limits shell access? | The sandbox restricts network access. Runs have no interactive permission prompts. [2027-01-02](threat-model.md) | Permissions govern commands. Optional Bash sandboxing can limit files and network access. [2027-01-02](https://code.claude.com/docs/en/sandboxing) | The VM has limited network access by default. Git credentials stay outside it. [2027-01-02](https://code.claude.com/docs/en/claude-code-on-the-web) |
| What must I provide? | Local Docker, space for images and tasks, and a supported subscription for the portal. [2027-01-02](install.md) | Install the program and sign in with a supported plan or provider. [2027-01-02](https://code.claude.com/docs/en/quickstart) | Use an eligible plan with cloud access. Sessions count toward plan usage. [2027-01-02](https://code.claude.com/docs/en/claude-code-on-the-web) |

## When each is a good fit

- **Terminal** — You are fixing one failing test, have the dependencies
  installed and want to see the diff before you push.
- **Hosted cloud agent** — You want work to continue when you close your
  laptop and prefer a managed environment. Check your policy before
  sending code to the cloud.
- **Groundcrew** — You can keep Docker running and want to choose between
  [subscriptions](jobs/subscriptions-side-by-side.md), control
  [service access](jobs/tools-without-keys.md) or send a test plan to
  [your Mac](jobs/iphone-tests-on-your-mac.md).

Running a program on your computer still involves its provider. Review the
data and billing terms for the account you use.

[Back to Groundcrew](../README.md)
