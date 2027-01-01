import assert from "node:assert/strict";
import { test } from "node:test";
import type { Access, AgentGroup } from "../api/types.ts";
import { agentAt, agentsNamed, canUse, forNobody, notAll, whoTexts, withAgent, withGroup } from "./access.ts";

const agent = (id: string, name: string, old?: string) => ({ agent: id, name, ref: id, old, skills: [] });
const app: AgentGroup = {
  platform: "multica",
  title: "Multica",
  scope: "ws-app",
  name: "App",
  whole: true,
  agents: [agent("a1", "Leo", "leo"), agent("a2", "Ivy", "ivy"), agent("a3", "Otto", "otto")],
};
const website: AgentGroup = { ...app, scope: "ws-website", name: "Website", agents: [agent("w1", "Leo", "leo")] };
const here: AgentGroup = {
  platform: "local",
  title: "This computer",
  scope: "local",
  name: "This computer",
  whole: true,
  agents: [agent("claude", "Claude Code")],
};
const groups = [app, website, here];
const nobody: Access = { all: false, scopes: [], agents: [] };

test("a workspace gives a service to all its agents, also to those that come later", () => {
  const a = withGroup(nobody, app, true);
  assert.deepEqual(a.scopes, [{ platform: "multica", scope: "ws-app" }]);
  assert.ok(canUse(a, app, "a1") && canUse(a, app, "an-agent-of-tomorrow"));
  assert.ok(!canUse(a, website, "w1") && !canUse(a, here, "claude"));
  assert.ok(forNobody(withGroup(a, app, false)));
});

test("a workspace that is on takes the place of its single agents", () => {
  const one = withAgent(withAgent(nobody, app, "a1", true), website, "w1", true);
  const a = withGroup(one, app, true);
  assert.deepEqual(a.agents, [{ platform: "multica", scope: "ws-website", agent: "w1" }]);
  assert.deepEqual(withAgent(withAgent(one, app, "a1", true), app, "a1", false).agents, a.agents);
});

test("a rule with no workspace is for all workspaces of its platform", () => {
  const a: Access = { all: false, scopes: [{ platform: "multica" }], agents: [] };
  assert.ok(canUse(a, app, "a1") && canUse(a, website, "w1") && !canUse(a, here, "claude"));
});

test("a change of one workspace does not change a different one", () => {
  // The platform rule becomes a rule for each of the other workspaces.
  const wide: Access = { all: false, scopes: [{ platform: "multica" }], agents: [] };
  const a = withGroup(wide, app, false, groups);
  assert.ok(!canUse(a, app, "a1") && canUse(a, website, "w1") && !canUse(a, here, "claude"));
  // An agent with no workspace in the list stays, when it is not of this workspace.
  const old: Access = {
    all: false,
    scopes: [],
    agents: [
      { platform: "multica", agent: "a1" },
      { platform: "multica", agent: "w1" },
    ],
  };
  const b = withGroup(old, app, true, groups);
  assert.deepEqual(b.agents, [{ platform: "multica", agent: "w1" }]);
});

test("after All agents, the agents of now keep the service until the person takes it away", () => {
  const all = { ...nobody, all: true };
  const a = notAll(all, [app, { ...website, whole: false }, here]);
  assert.ok(!a.all && canUse(a, app, "a2") && canUse(a, website, "w1") && canUse(a, here, "claude"));
  assert.deepEqual(a.scopes.length, 2);
  const one = withAgent(all, app, "a1", true);
  assert.deepEqual(notAll(one, groups), { ...one, all: false }); // the list of before
});

test("the short text tells who can use a service", () => {
  const who = (a: Access) => whoTexts(a, { groups }).join(" | ");
  assert.equal(who({ ...nobody, all: true }), "All agents");
  assert.equal(who(nobody), "Nobody yet");
  assert.equal(who(withGroup(withGroup(nobody, app, true), here, true)), "All of App | All of this computer");
  assert.equal(who(withAgent(withAgent(nobody, app, "a1", true), website, "w1", true)), "Leo in App | Leo in Website");
  assert.equal(who(["a1", "a2", "a3"].reduce((a, id) => withAgent(a, app, id, true), nobody)), "3 in App");
  // The platform does not answer, or the agent is not there now. The rule stays.
  assert.equal(who(withAgent(nobody, app, "gone", true)), "1 not in the list now");
  assert.equal(who(withAgent(withGroup(nobody, app, true), website, "gone", true)), "All of App | 1 more");
});

test("two workspaces can have an agent with the same name", () => {
  const named = (id: string) => agentsNamed(id, { groups }).map((x) => `${x.agent.name}, ${x.group.name}`);
  assert.deepEqual(named("a1"), ["Leo, App"]);
  assert.deepEqual(named("leo"), ["Leo, App", "Leo, Website"]);
  assert.deepEqual(named("nobody"), []);
  assert.equal(agentAt({ groups }, ["multica", "ws-website", "w1"])?.group.name, "Website");
  assert.equal(agentAt({ groups }, ["multica", "ws-website", "a1"]), null);
  // An old adapter gives no scope.
  const old = [
    { ...app, scope: "" },
    { ...website, scope: "" },
  ];
  assert.equal(agentAt({ groups: old }, ["multica", "", "w1"])?.group.name, "Website");
});

// The own agents run on the computer of the owner, with no sandbox.
const own: AgentGroup = {
  platform: "own",
  title: "Your own agents",
  scope: "own",
  name: "Your own agents",
  whole: false,
  agents: [agent("0a1b", "Claude Code"), agent("0c2d", "Codex")],
};

test("all agents has no own agents: the owner selects each one", () => {
  const all: Access = { ...nobody, all: true };
  assert.ok(canUse(all, app, "a1") && !canUse(all, own, "0a1b"));
  const one = withAgent(all, own, "0a1b", true);
  assert.ok(one.all && canUse(one, own, "0a1b") && !canUse(one, own, "0c2d"));
  assert.deepEqual(whoTexts(one, { groups: [...groups, own] }), ["All agents", "Claude Code, own agent"]);
  assert.deepEqual(whoTexts(withAgent(nobody, own, "0a1b", true), { groups: [...groups, own] }), [
    "Claude Code, own agent",
  ]);
});

test("the change from all agents keeps the agents that had the thing, and no others", () => {
  const all = withAgent({ ...nobody, all: true }, own, "0a1b", true);
  const service = notAll(all, [...groups, own]);
  assert.ok(canUse(service, app, "a1") && canUse(service, own, "0a1b") && !canUse(service, own, "0c2d"));
  // All agents of a code account are also the own agents.
  const account = notAll({ ...nobody, all: true }, [...groups, own], true);
  assert.ok(canUse(account, own, "0a1b") && canUse(account, own, "0c2d"));
});
