import type { ConnectorLevel, ConnectorSummary, ConnectorWay } from "../../api/types.ts";
import type { TagKind } from "../../ui/basics.tsx";

/** How the person connects a service. */
export const ways: Record<ConnectorWay, string> = {
  ready: "No account",
  key: "API key",
  oauth_app: "Your own OAuth app",
};
export const wayOf = (r: Pick<ConnectorSummary, "way" | "mcp">) => (r.mcp ? "MCP server" : ways[r.way] || r.way);
/** What the agents can do in a service. */
export const levels: Record<ConnectorLevel, string> = {
  read: "Read only",
  write: "Read and write",
  all: "All, also delete",
};
export const operations: Record<string, [TagKind, string]> = {
  read: ["", "Read"],
  write: ["wait", "Write"],
  destructive: ["bad", "Delete"],
};
/** What each tool skill is for. */
export const skillTexts: Record<string, string> = {
  usage: "How much of each limit is used",
  "web-fetch": "Read pages of the internet",
  connector: "One skill for all services",
  artifacts: "Make pages that you can open",
  "macos-run": "Send jobs to a Mac",
  "linux-run": "Send jobs to a Linux machine",
  audio: "Make voices, sounds and music",
  mobbin: "Look at the screens of other products",
};
