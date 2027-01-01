import type { LimitName, Machine, MachineAsk, Machines, Platform, Step } from "../../api/types.ts";
import { count, forOS, programName } from "../../lib/format.ts";
import { firstPrograms } from "../../lib/programs.ts";

// The Macs and the Linux machines (GET api/macs). An entry with os "linux" is a Linux
// machine, and forOS makes its texts. The names of agents and machines come from outside.

/** What a Mac is good for, and what it needs. */
export const macText =
  "An agent sends a test plan and gets a report with films. You need an Apple silicon Mac with Tart and 150 GB of free disk space. The first build takes an hour or more.";
export const linuxText =
  "An agent sends work that needs Docker, for example tests that start containers. Use a computer or a virtual machine that has no other work: the jobs of all agents run on it, and they control its Docker.";

export interface NumberField {
  name: LimitName;
  id: string;
  label: string;
  min: number;
  max: number;
  /** The field has a different unit than the broker: 1024 MB are 1 GB. */
  unit?: number;
}
export const numberFields: NumberField[] = [
  { name: "cpu", id: "mac-cpu", label: "Processors of the build VM", min: 1, max: 99 },
  { name: "memory_mb", id: "mac-memory", label: "Memory of the build VM, in GB", min: 1, max: 976, unit: 1024 },
  { name: "disk_gb", id: "mac-disk", label: "Disk of the build VM, in GB", min: 20, max: 4000 },
  { name: "jobs", id: "mac-jobs", label: "Jobs at the same time", min: 1, max: 4 },
  { name: "plans", id: "mac-plans", label: "Test plans at the same time", min: 1, max: 4 },
  { name: "lanes", id: "mac-lanes", label: "Devices for each test plan", min: 1, max: 2 },
];
/** A Linux machine has no build VM and no test plans. */
export const numbersOf = (m: Machine) => numberFields.filter((x) => !m.os || x.name === "jobs");

type List = Machines | false | undefined;
export const machineNamed = (all: List, name: string) => (all || undefined)?.macs?.find((m) => m.name === name);
export const stepState = (m: Machine | undefined, id: string) => m?.steps?.find((st) => st.id === id)?.state || "";
/** askPath is the request that lets a machine connect again. */
export const askPath = (name: string, a: MachineAsk) =>
  `api/macs/${encodeURIComponent(name)}/allow/${encodeURIComponent(a.id)}`;
export const askDone = "Allowed. The machine connects in a few seconds.";
/** machineWaits: the machine did not connect for the first time yet. */
export const machineWaits = (m: Machine | undefined) => ["todo", "running"].includes(stepState(m, "mac_agent"));
export const awayText = (os: string | undefined, waits: boolean) =>
  forOS(
    os,
    waits
      ? "It did not connect for the first time yet. Run its join command on the Mac."
      : "The broker has no connection to this Mac. Is the Mac on?",
  );

/** The steps of the check, and the name that the broker has for each one. */
export const checkSteps: Record<string, string> = { mac_image: "image", mac_first_job: "job", mac_first_test: "test" };
export const failedCheck = (m: Machine): Step | undefined =>
  m.steps?.find((st) => checkSteps[st.id] && st.state === "failed");
export const stepNames: Record<string, string> = {
  mac_added: "Name and agents",
  mac_agent: "Join command",
  mac_online: "Mac online",
  mac_image: "VM image",
  mac_first_job: "First job",
  mac_first_test: "First test with a film",
};

// ---- Agents ----

const slug = (t: string) =>
  t
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "");
/** agentRef gives the value of an agent as the broker compares it: "bot", or "acme/bot" for an agent with the name of its platform. */
export function agentRef(t: string): string {
  const [, place, name] = t.match(/^([a-z][a-z0-9-]*\/)(.*)$/s) || ["", "", t];
  return place + slug(name);
}

export interface AgentChoice {
  id: string;
  name: string;
  /** Where the agent is: its workspace, and its platform when more than one has agents. */
  places: string[];
}
/**
 * agentChoices gives the agents that the person can select: those of the task platforms,
 * and the two programs when no agent has a short name (then the tasks of this computer
 * use them). Agents with the same value are one choice with all their names. The selected
 * agents are always there.
 */
export function agentChoices(platforms: Platform[] | undefined, selected: string[]): AgentChoice[] {
  const out = new Map<string, AgentChoice & { names: string[] }>();
  const from = (platforms || []).filter((p) => p.agents?.length);
  for (const p of from)
    for (const a of p.agents || []) {
      const x = out.get(a.ref) || { id: a.ref, name: "", names: [], places: [] };
      const place = [(from.length > 1 || !a.scope) && p.title, a.scope].filter(Boolean).join(": ");
      const names = x.names.includes(a.name) ? x.names : [...x.names, a.name];
      out.set(a.ref, {
        id: a.ref,
        names,
        name: names.join(" and "),
        places: x.places.includes(place) ? x.places : [...x.places, place],
      });
    }
  const plain = (id: string, name: string) => out.set(id, { id, name, names: [name], places: [] });
  if (![...out.keys()].some((id) => !id.includes("/"))) for (const id of firstPrograms) plain(id, programName(id));
  for (const a of selected) if (!out.has(agentRef(a))) plain(agentRef(a), a === "all" ? "All agents" : a);
  return [...out.values()].map(({ names, ...x }) => x);
}
/**
 * chosenAgents gives the values of the selected agents. A list from before has the short name
 * of an agent: it stands for each agent with this name.
 */
export function chosenAgents(platforms: Platform[] | undefined, selected: string[]): string[] {
  const all = (platforms || []).flatMap((p) => p.agents || []);
  const out = selected.map(agentRef).flatMap((ref) => {
    const same = all.some((a) => a.ref === ref) ? [] : all.filter((a) => a.old === ref);
    return same.length ? same.map((a) => a.ref) : [ref];
  });
  return [...new Set(out)];
}
/** byPlace puts the agents of one workspace together. Those with no place ("") are first. */
export function byPlace(list: AgentChoice[]): [place: string, agents: AgentChoice[]][] {
  const out = new Map<string, AgentChoice[]>();
  for (const a of list) {
    const place = a.places.join(", ");
    out.set(place, [...(out.get(place) || []), a]);
  }
  return [...out].sort(([a], [b]) => (a && b ? 0 : a ? 1 : b ? -1 : 0));
}
/** machineAgents gives the agents that can send jobs to a machine, by their workspace. */
export function machineAgents(platforms: Platform[] | undefined, m: Machine) {
  const chosen = chosenAgents(platforms, m.agents || []);
  return byPlace(agentChoices(platforms, m.agents || []).filter((a) => chosen.includes(a.id)));
}
/** envAgents gives the agents of .env that can send jobs. They are only for the Macs. */
export const envAgents = (all: List, os: string | undefined) => (os ? [] : (all || undefined)?.env_agents || []);

// ---- Addresses and limits ----

/**
 * hostAddresses gives the address of the Docker host that the form proposes, and the others
 * that the broker knows. The host of the address bar is first: the person reached this
 * computer with it. It is of no use when the browser runs on the Docker host itself, and
 * the join command takes no IPv6 address.
 */
export function hostAddresses(host: string, known: string[] = []): { first: string; others: string[] } {
  const here = /^(localhost$|127\.|\[)/.test(host) ? "" : host;
  const first = here || known[0] || "";
  return { first, others: known.filter((a) => a !== first) };
}

const gigabytes = (mb: number) => String(Number((mb / 1024).toFixed(1)));
/** baseText is the value of a limit that is not set. */
export function baseText(m: Machine, x: NumberField): string {
  const n = m.base?.[x.name];
  if (n) return x.unit ? gigabytes(n) : String(n);
  return ["jobs", "plans", "lanes"].includes(x.name) ? "1" : "As the base image";
}
/** limitsText gives the size of the build VM and the limits, as they are now. */
export function limitsText(m: Machine): string {
  const v = (x: LimitName) => m.limits?.[x] || m.base?.[x] || 0;
  const jobs = count(v("jobs") || 1, "job", "jobs");
  if (m.os) return `At the same time: ${jobs}.`;
  const vm = [
    v("cpu") && count(v("cpu"), "processor", "processors"),
    v("memory_mb") && `${gigabytes(v("memory_mb"))} GB of memory`,
    v("disk_gb") && `${v("disk_gb")} GB of disk`,
  ].filter(Boolean);
  const plans = count(v("plans") || 1, "test plan", "test plans");
  const devices = count(v("lanes") || 1, "device", "devices");
  return `Build VM: ${vm.join(", ") || "as the base image"}. At the same time: ${jobs} or ${plans}, ${devices} for each plan.`;
}
export function sourceText(m: Machine): string {
  if (m.env)
    return m.saved ? "The values of this page are used first, then those of .env." : "The values come from .env.";
  return Object.values(m.limits || {}).some(Boolean)
    ? "The values of this page are used first, then the defaults."
    : forOS(m.os, "The defaults are used, because this page has no limits for the Mac.");
}
