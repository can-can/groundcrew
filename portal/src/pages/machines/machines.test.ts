import assert from "node:assert/strict";
import { test } from "node:test";
import type { Machine, Platform } from "../../api/types.ts";
import { BadField, noForm, readForm } from "./form.ts";
import { checkCodes } from "./join.ts";
import { agentChoices, agentRef, chosenAgents, hostAddresses, limitsText, machineAgents } from "./machines.ts";

const bots: Platform[] = [
  {
    name: "acme",
    title: "Acme",
    connected: true,
    runs: 0,
    agents: [
      { ref: "bot", name: "Bot", scope: "Demo" },
      { ref: "bot", name: "Bot", scope: "Shop" },
      { ref: "bot", name: "bot!", scope: "Shop" },
      { ref: "acme/claude", name: "Claude", scope: "Demo" },
    ],
  },
];
// The agents of this platform have IDs. Two of them have the same name.
const teams: Platform[] = [
  {
    name: "multica",
    title: "Multica",
    connected: true,
    runs: 0,
    agents: [
      { ref: "a1", old: "leo", name: "Leo", scope: "App" },
      { ref: "a2", old: "ivy", name: "Ivy", scope: "App" },
      { ref: "w1", old: "leo", name: "Leo", scope: "Website" },
    ],
  },
];

test("the form proposes the address that the person uses", () => {
  const known = ["docker.example.com", "10.0.0.5"];
  // On the Docker host itself, and with an IPv6 address, that address is of no use.
  for (const here of ["localhost", "127.0.0.1", "[::1]", "[2001:db8::1]"])
    assert.deepEqual(hostAddresses(here, known), { first: known[0], others: ["10.0.0.5"] }, here);
  assert.deepEqual(hostAddresses("docker-host.local", known), { first: "docker-host.local", others: known });
  assert.deepEqual(hostAddresses("10.0.0.5", known), { first: "10.0.0.5", others: [known[0]] });
  assert.deepEqual(hostAddresses("localhost"), { first: "", others: [] });
});

test("agents with the same value are one choice", () => {
  assert.equal(agentRef("Acme Bot!"), "acme-bot");
  assert.equal(agentRef("acme/My Bot"), "acme/my-bot");
  const all = agentChoices(bots, ["old one"]);
  assert.deepEqual(
    all.map((a) => [a.id, a.name, a.places.join()]),
    [
      ["bot", "Bot and bot!", "Demo,Shop"],
      ["acme/claude", "Claude", "Demo"],
      ["old-one", "old one", ""],
    ],
  );
  assert.deepEqual(
    agentChoices([], []).map((a) => a.name),
    ["Claude Code", "Codex"],
  );
});

const names = (platforms: Platform[], agents: string[]) =>
  machineAgents(platforms, { name: "mini", agents }).map(([place, list]) => [place, ...list.map((a) => a.name)]);

test("the agents of a machine are in groups by their workspace", () => {
  assert.deepEqual(names(teams, ["a1", "w1"]), [
    ["App", "Leo"],
    ["Website", "Leo"],
  ]);
  assert.deepEqual(names(bots, ["bot", "acme/claude"]), [
    ["Demo, Shop", "Bot and bot!"],
    ["Demo", "Claude"],
  ]);
  // Two platforms with agents: the place has the name of the platform too.
  assert.deepEqual(names([...teams, ...bots], ["a2", "acme/claude"]), [
    ["Multica: App", "Ivy"],
    ["Acme: Demo", "Claude"],
  ]);
  // An agent that no platform has now, and all agents, have no place.
  assert.deepEqual(names(teams, ["gone", "a1", "all"]), [
    ["", "gone", "All agents"],
    ["App", "Leo"],
  ]);
});

test("a name from before stands for each agent that has it", () => {
  assert.deepEqual(chosenAgents(teams, ["Leo"]), ["a1", "w1"]);
  assert.deepEqual(chosenAgents(teams, ["leo", "a1", "ivy"]), ["a1", "w1", "a2"]);
  assert.deepEqual(chosenAgents(undefined, ["leo"]), ["leo"]);
  assert.deepEqual(chosenAgents(teams, ["zoe"]), ["zoe"]);
});

test("the form tells which field has a bad value", () => {
  const read = (values: Record<string, string>, agents: string[] | null = ["bot"], m: Machine | null = null) =>
    readForm({ ...noForm, open: "", values }, m, false, agents || m?.agents || [], "docker.example.com");
  const bad = (field: string, f: () => unknown) =>
    assert.throws(f, (e) => e instanceof BadField && e.field === field, field);
  bad("mac-name", () => read({ "mac-name": "Mini 1" }));
  bad("mac-agents", () => read({ "mac-name": "mini-1" }, []));
  bad("mac-address", () => read({ "mac-name": "mini-1", "mac-address": "http://x:1" }));
  assert.deepEqual(read({ "mac-name": " mini-1 " }), {
    name: "mini-1",
    agents: ["bot"],
    address: "docker.example.com",
  });
  const mini: Machine = { name: "mini-1", agents: ["bot"], limits: { memory_mb: 16384, jobs: 2 } };
  assert.deepEqual(read({ "mac-cpu": "8" }, null, mini), { agents: ["bot"], cpu: 8, memory_mb: 16384, jobs: 2 });
  bad("mac-jobs", () => read({ "mac-jobs": "1.5" }, null, mini));
  bad("mac-disk", () => read({ "mac-disk": "5" }, null, mini));
  assert.equal(
    limitsText(mini),
    "Build VM: 16 GB of memory. At the same time: 2 jobs or 1 test plan, 1 device for each plan.",
  );
});

test("a join code ends at its time, at a new start of the broker, and when the machine used it", () => {
  const until = "2026-12-09T08:30:00Z";
  const s = { started: "2026-12-09T07:00:00Z", now: "2026-12-09T08:00:00Z" };
  const machine = (state: "todo" | "done", code_until: string | null) => ({
    macs: [{ name: "mini", code_until, steps: [{ id: "mac_agent", part: "macos", who: "person" as const, state }] }],
  });
  const code = { mini: { command: "curl", until, started: "", seen: false } };
  // A list that is older than the code does not have it.
  const first = checkCodes(code, s, machine("todo", null));
  assert.equal(first.mini.command, "curl");
  const seen = checkCodes(first, s, machine("todo", until));
  assert.equal(seen.mini.seen, true);
  assert.deepEqual(checkCodes(seen, s, machine("done", null)), {});
  assert.deepEqual(checkCodes(seen, s, { macs: [] }), {});
  assert.equal(checkCodes(seen, { ...s, now: until }, machine("todo", null)).mini.command, "");
  assert.equal(checkCodes(seen, { ...s, started: s.now }, machine("todo", null)).mini.command, "");
});
