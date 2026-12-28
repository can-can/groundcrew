import type { ConnectorSummary } from "../api/types.ts";

// The look of a service, and the services that the onboarding shows first. The texts are for
// a person who does not know the service page of the portal: what an agent does with it,
// where the key is, and a first task. All other services come from the catalog of the connector.

export interface KnownService {
  id: string;
  name: string;
  colour: string;
  /** What an agent does with it. */
  use: string;
  /** Where the person finds the key. */
  key: string;
  /** A first task with this service. */
  task: string;
}

export const known: KnownService[] = [
  {
    id: "linear",
    name: "Linear",
    colour: "#5e6ad2",
    use: "Read and sort issues",
    key: "Create a key in Linear: Settings › Account › Security & Access. Paste it here.",
    task: "Look at the issues in Linear that are assigned to me. Tell me which one to do first, and why.",
  },
  {
    id: "notion",
    name: "Notion",
    colour: "#33312e",
    use: "Look up documents",
    key: "Make an internal integration in Notion and copy its secret. Then share the pages with it.",
    task: "Read the product notes in Notion. Make a list of the decisions that have no date.",
  },
  {
    id: "slack",
    name: "Slack",
    colour: "#7a2f7c",
    use: "Read the channels",
    key: "Make a Slack app, install it to your workspace, and copy the token from OAuth & Permissions.",
    task: "Read the channel #bugs in Slack. Make a list of the problems of this week.",
  },
  {
    id: "figma",
    name: "Figma",
    colour: "#c2410c",
    use: "Look at designs",
    key: "Create an access token in the account settings of Figma. Paste it here.",
    task: "Look at my last design in Figma. Make a list of the colors and the distances that it uses.",
  },
  {
    id: "stripe",
    name: "Stripe",
    colour: "#4b45c6",
    use: "Look up customers",
    key: "Copy a key from the API keys page of the Stripe Dashboard. A restricted key is better.",
    task: "Find the new customers of last week in Stripe. Write them as a table.",
  },
  {
    id: "airtable",
    name: "Airtable",
    colour: "#0f7c8f",
    use: "Read the records",
    key: "Create a token at airtable.com/create/tokens. Paste it here.",
    task: "Sort the open feedback in Airtable into three groups. Give two examples for each.",
  },
];

/** The colours of the other services: white is easy to read on each one. */
const colours = ["#3f6b5c", "#8a5a16", "#4a5b66", "#2f6fb0", "#a4432c", "#0f7c8f", "#7a2f7c", "#4b45c6", "#6b5a2a"];
const sum = (t: string) => [...t].reduce((n, c) => (n * 31 + c.charCodeAt(0)) % 9973, 7);
/** letterOf is what a service has in place of its logo. */
export const letterOf = (name: string) => (name.match(/[\p{L}\p{N}]/u)?.[0] || "?").toUpperCase();
/** serviceLook gives the texts and the colour of a service. */
export const serviceLook = (id: string, name: string): KnownService =>
  known.find((x) => x.id === id) || {
    id,
    name,
    colour: colours[sum(id) % colours.length],
    use: "",
    key: `Create a key in the account settings of ${name}, and paste it here.`,
    task: `Use ${name} to look up something that you look up by hand each week. Write the result as a table.`,
  };

/** added tells if the owner added the service: a service of the catalog that needs no account is always there. */
export const added = (c: Pick<ConnectorSummary, "way" | "mcp">) => c.way !== "ready" || !!c.mcp;
/** withAccount tells if agents can use a service that the owner added. An MCP server can wait for its sign-in. */
export const withAccount = (c: Pick<ConnectorSummary, "way" | "mcp" | "connected">) => c.connected && added(c);
