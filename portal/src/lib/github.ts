import type { GitHubToken } from "../api/types.ts";
import { count, date } from "./format.ts";

// What GitHub told about the shared GitHub token, in words.

/** reposText says how many repositories the token reaches. It is "" when GitHub did not tell it. */
export function reposText(g: GitHubToken | null | undefined): string {
  if (!g?.repos_known) return "";
  if (g.repo_count === 0) return "GitHub lists no repository for this token.";
  const n = g.more_repos ? `${g.repo_count} repositories or more` : count(g.repo_count, "repository", "repositories");
  return `Groundcrew can use ${n}.`;
}

/** endText says when the token ends. It is "" when the token has no end that GitHub tells. */
export const endText = (g: GitHubToken | null | undefined): string =>
  g?.ends ? `The token ends on ${date(g.ends)}.` : "";

/** moreRepos is the number of repositories that have no name in the list. */
export const moreRepos = (g: GitHubToken): number => Math.max(0, g.repo_count - g.repos.length);

/**
 * reposLine names the repositories that the token reaches, for a row of the page Setup. It
 * is "" when GitHub did not tell them, or when there is none (the step tells that).
 */
export function reposLine(g: GitHubToken | null | undefined): string {
  if (!g?.repos_known || g.repo_count === 0) return "";
  const rest = moreRepos(g);
  const names = g.repos.join(", ") + (g.more_repos ? ", and more" : rest > 0 ? `, and ${rest} more` : "");
  return `${reposText(g).slice(0, -1)}${names ? `: ${names}` : ""}.`;
}
