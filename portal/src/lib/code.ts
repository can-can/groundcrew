import type { CodeAccount, CodeRepo } from "../api/types.ts";
import { count, date } from "./format.ts";

// A code account, in words: an account of GitHub with the repositories that it reaches.

/** accountName is the user or the organization. GitHub did not tell it for each token. */
export const accountName = (a: CodeAccount) => a.owner || a.login || "GitHub";
export const wayText = (a: CodeAccount) =>
  a.way === "app" ? "GitHub App" : a.source === "page" ? "Token" : "Token in a file";

export const canPush = (a: CodeAccount) => a.repos.some((r) => r.push === "yes");

/** stateOf gives the one word for the state of an account, and the kind of its tag. */
export function stateOf(a: CodeAccount): ["run" | "wait" | "bad" | "", string] {
  if (a.state === "ended") return ["bad", "Does not work"];
  if (a.state === "fault") return ["bad", "Fault"];
  if (a.state === "pending") return ["wait", "Not finished"];
  if (a.state === "checking") return ["", "Checks"];
  if (a.ends_soon) return ["wait", "Ends soon"];
  if (canPush(a)) return ["run", "Can push"];
  if (a.repos.some((r) => r.push === "unknown")) return ["", "Checks"];
  // GitHub gave the first names only: one of the others can be different.
  if (a.repos_known && a.repo_count === 0) return ["wait", "No repository"];
  return a.repos.length && !a.more_repos ? ["wait", "Read only"] : ["", "Connected"];
}

/** countText says how many repositories the account reaches. It is "" when GitHub did not tell it. */
export function countText(a: CodeAccount): string {
  if (!a.repos_known) return "";
  // GitHub gives the full number for an app, and the first 100 for a token.
  if (a.way === "token" && a.more_repos && a.repo_count >= 100) return `${a.repo_count} repositories or more`;
  return count(a.repo_count, "repository", "repositories");
}
export const endText = (a: CodeAccount): string =>
  a.way === "app"
    ? "No end date. The broker makes a new token each hour."
    : a.ends
      ? `The token ends on ${date(a.ends)}.`
      : a.repos_known
        ? "GitHub tells no end date for the token."
        : "";

/** pushText says what the account can do in a repository. */
export const pushText = (r: CodeRepo): ["run" | "wait" | "", string] =>
  r.push === "yes" ? ["run", "Clone and push"] : r.push === "no" ? ["wait", "Clone only"] : ["", "Checks"];

const same = (x: string, y: string) => x.toLowerCase() === y.toLowerCase();
/** othersFor gives the other accounts that can push to a repository too. */
export const othersFor = (list: CodeAccount[], a: CodeAccount, repo: string): CodeAccount[] =>
  list.filter(
    (o) => o.id !== a.id && o.source !== "agents" && o.repos.some((r) => r.push === "yes" && same(r.name, repo)),
  );

/** isOwnerName tells if a text is a name that GitHub accepts for an organization or a user. */
export const isOwnerName = (t: string) => /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/.test(t);

/** tokenPage is the page of GitHub for a new token, with the two permissions. The person selects the repositories. */
export const tokenPage = (owner = "") =>
  `https://github.com/settings/personal-access-tokens/new?${new URLSearchParams({
    name: "Groundcrew",
    description: "Coding agents in Groundcrew sandboxes",
    expires_in: "90",
    contents: "write",
    pull_requests: "write",
    ...(owner && { target_name: owner }),
  })}`;

/** checksText is the difference between the two ways that an agent notices. GitHub has no permission "Checks" for a token. */
export const checksText =
  "In private repositories, a GitHub App lets an agent read all checks of a pull request; a token shows only GitHub Actions and commit statuses.";
