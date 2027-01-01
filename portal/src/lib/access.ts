import type { Access, Agent, AgentGroup, Agents } from "../api/types.ts";

// Who can use a service. The broker has the same rules (connector_access.go): all agents, or
// the agents of some workspaces, also those that come later, or single agents.

type Group = Pick<AgentGroup, "platform" | "scope">;
const isOf = (x: { platform: string; scope?: string }, g: Group) =>
  x.platform === g.platform && (!x.scope || x.scope === g.scope);
const place = (g: Group) => ({ platform: g.platform, scope: g.scope });

export const wholeGroup = (a: Access, g: Group) => a.scopes.some((s) => isOf(s, g));
export const singleAgent = (a: Access, g: Group, agent: string) =>
  a.agents.some((x) => isOf(x, g) && x.agent === agent);
/** The coding agents that the owner runs on their own computer. */
export const isOwn = (g: { platform: string }) => g.platform === "own";
/** canUse tells if an agent can use a service. "All agents" has no own agents: the owner selects each one. */
export const canUse = (a: Access, g: Group, agent: string) =>
  (a.all && !isOwn(g)) || wholeGroup(a, g) || singleAgent(a, g, agent);
export const forNobody = (a: Access) => !a.all && !a.scopes.length && !a.agents.length;

/**
 * withGroup selects all agents of a group, or none of them. A rule for a full platform
 * becomes a rule for each of the other groups.
 */
export function withGroup(a: Access, g: AgentGroup, on: boolean, groups: AgentGroup[] = []): Access {
  const scopes = a.scopes.filter((s) => !isOf(s, g));
  if (g.scope && a.scopes.some((s) => s.platform === g.platform && !s.scope))
    for (const x of groups)
      if (x.platform === g.platform && x.scope !== g.scope && !scopes.some((s) => isOf(s, x))) scopes.push(place(x));
  // An agent with no workspace in the list can be of a different group.
  const here = (x: Access["agents"][number]) => isOf(x, g) && (x.scope || g.agents.some((y) => y.agent === x.agent));
  return { all: a.all, scopes: on ? [...scopes, place(g)] : scopes, agents: a.agents.filter((x) => !here(x)) };
}
/** withAgent selects one agent, or not. */
export const withAgent = (a: Access, g: Group, agent: string, on: boolean): Access => ({
  ...a,
  agents: [...a.agents.filter((x) => !(isOf(x, g) && x.agent === agent)), ...(on ? [{ ...place(g), agent }] : [])],
});

/**
 * notAll is the list after "All agents". With no list of before, all agents that are there
 * keep the service: the person takes it away from those that must not have it. ownToo: "All
 * agents" had the own agents too (a code account).
 */
export function notAll(a: Access, groups: AgentGroup[], ownToo = false): Access {
  const list = { ...a, all: false };
  if (!forNobody({ ...list, agents: list.agents.filter((x) => !isOwn(x)) })) return list;
  return groups
    .filter((g) => ownToo || !isOwn(g))
    .reduce(
      (l, g) => (g.whole ? withGroup(l, g, true) : g.agents.reduce((m, x) => withAgent(m, g, x.agent, true), l)),
      list,
    );
}

export const isHere = (g: Group) => g.platform === "local";

/** whoTexts tells in short words who can use a service. */
export function whoTexts(a: Access, { groups }: Pick<Agents, "groups">): string[] {
  const own = groups.filter(isOwn).flatMap((g) => g.agents.filter((x) => singleAgent(a, g, x.agent)));
  const ownTexts = own.length > 2 ? [`${own.length} own agents`] : own.map((x) => `${x.name}, own agent`);
  if (a.all) return ["All agents", ...ownTexts];
  if (forNobody(a)) return ["Nobody yet"];
  const out: string[] = [];
  const at = (g: AgentGroup) => (isHere(g) ? "on this computer" : `in ${g.name}`);
  for (const g of groups) {
    if (isOwn(g)) continue;
    if (wholeGroup(a, g)) {
      out.push(isHere(g) ? "All of this computer" : `All of ${g.name}`);
      continue;
    }
    const some = g.agents.filter((x) => singleAgent(a, g, x.agent));
    if (some.length > 2) out.push(`${some.length} ${at(g)}`);
    else out.push(...some.map((x) => `${x.name} ${at(g)}`));
  }
  out.push(...ownTexts);
  // An agent that the platform does not have now, or a platform that does not answer.
  const others =
    a.scopes.filter((s) => !groups.some((g) => isOf(s, g))).length +
    a.agents.filter((x) => !groups.some((g) => isOf(x, g) && g.agents.some((y) => y.agent === x.agent))).length;
  if (others) out.push(out.length ? `${others} more` : `${others} not in the list now`);
  return out;
}

/** agentsNamed gives the agents with an ID or a name: two workspaces can have an agent with the same name. */
export const agentsNamed = (id: string, { groups }: Pick<Agents, "groups">) =>
  groups.flatMap((g) =>
    g.agents.filter((a) => a.agent === id || a.ref === id || a.old === id).map((a) => ({ group: g, agent: a })),
  );

/** agentAt finds the agent of an address: its platform, its group and its ID. */
export function agentAt(
  { groups }: Pick<Agents, "groups">,
  [platform, scope, id]: string[],
): { group: AgentGroup; agent: Agent } | null {
  // An old adapter gives no scope: then two groups have the same address.
  for (const group of groups) {
    const agent = group.platform === platform && group.scope === scope && group.agents.find((x) => x.agent === id);
    if (agent) return { group, agent };
  }
  return null;
}
