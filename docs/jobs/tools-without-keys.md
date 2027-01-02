# Give agents your tools and keep the keys out of the sandbox

You want an agent to look up an issue in Linear. It needs the issue text.
You can give it a read action without pasting your API key into a task.

![Linear in Tools with separate choices for agents and actions.](../portal/08-tool-who-can-use-it.png)

*Sample data in the portal. The picture shows a service with write access.
For this task, select Read only.*

## Steps

1. Use a test account with access to a sample issue. Open **Tools** in the
   portal, find **Linear** in **All services** and connect it with the API
   key in the service form. Keep the key out of prompts, files and logs.
2. Under **What agents can do**, select **Read only**. Under **Who can use it**,
   choose **Selected agents** and select just the agent program for this task
   under **This computer**.
3. Open **New task** with that program. Leave the repository empty. Give
   the ID of the sample issue and ask “Use Linear to read this issue and
   list its acceptance criteria. Include the issue ID.”
4. Check the answer in **Tasks**. Open **Tools → Calls** to see which
   action ran or why the broker refused it.

## Result

OpenConnector keeps the service token. The broker checks the agent and
the action. The sandbox gets the result of the call. The call log shows
actions and refusals without the input or output.

## Limits

- The agent can see and share the data it reads. Choose a narrow account.
  The action level applies to the service across the agents you select.
- The GitHub proxy is separate. By default the broker keeps the token,
  but the agent can use all its rights. A sandbox with the proxy off and
  a macOS or Linux job can receive a real GitHub token.
- An agent can read its active model sign-in. See the
  [threat model](../threat-model.md) before you connect an account.

[Other ways to connect a service](../install.md#6-connect-a-service) · [Back to Groundcrew](../../README.md)
