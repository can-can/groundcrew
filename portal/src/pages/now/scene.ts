import type { BrokerState, ConnectorCall, Job, Label, PageTask } from "../../api/types.ts";
import { kinds, moment, programLabel, programName, short } from "../../lib/format.ts";

// What the picture of the page Now shows: one stand for each sandbox with a run, and for
// each task that waits at a usage limit. These functions read the state of the broker; the
// picture itself is in Apron.tsx, and field.ts moves what is in it.

export interface Stand {
  /** The ID of the sandbox. */
  id: string;
  label: Label;
  program: string;
  state: "works" | "starts" | "stops" | "limit";
  who: string;
  /** The issue or the task. */
  code: string;
  title: string;
  since: string;
  /** What the agent does now, in words. */
  says: string;
}

const states = { running: "works", starting: "starts", stopping: "stops" } as const;
const says = { works: "Works", starts: "Starts", stops: "Stops" };

export const isTask = (l: Label) => !!(l.issue_id || l.task);
/** sameWork tells if a job comes from the agent of a stand. */
export const sameWork = (a: Label, b: Label) =>
  a.issue_id
    ? a.issue_id === b.issue_id && a.platform === b.platform && a.agent === b.agent
    : !!a.task && a.task === b.task;

function signOf(l: Label, program: string, tasks: PageTask[]): Pick<Stand, "who" | "code" | "title"> {
  if (l.task) {
    const t = tasks.find((x) => x.task === l.task);
    return { who: programName(program), code: `Task ${l.task}`, title: t ? short(t.prompt) : "" };
  }
  if (l.kind === "probe") return { who: "Groundcrew", code: "", title: `Model check: ${programLabel(program)}` };
  const who = l.agent || programLabel(program);
  if (l.issue) return { who, code: l.issue, title: l.title || "" };
  return { who, code: kinds[l.kind] || l.kind, title: l.title || l.workspace || "" };
}

/** standsOf gives the stands, the oldest run first. */
export function standsOf(s: Pick<BrokerState, "sandboxes" | "limits" | "now">, tasks: PageTask[]): Stand[] {
  const out: Stand[] = [];
  for (const x of s.sandboxes) {
    const r = x.runs[0];
    if (!r) continue;
    const state = states[r.state];
    out.push({
      id: x.key_id,
      label: x.label,
      program: r.program,
      state,
      ...signOf(x.label, r.program, tasks),
      since: r.since,
      says: (state === "works" && r.step) || says[state],
    });
  }
  for (const w of s.limits?.waits || []) {
    if (out.some((x) => x.id === w.key_id)) continue;
    const label = s.sandboxes.find((x) => x.key_id === w.key_id)?.label || {
      kind: w.key.kind,
      platform: w.key.platform,
    };
    const until = s.limits?.blocks.find((b) => b.program === w.program)?.until;
    out.push({
      id: w.key_id,
      label,
      program: w.program,
      state: "limit",
      ...signOf(label, w.program, tasks),
      since: w.since,
      says: until ? `At a limit until ${moment(until, s.now)}` : "At a usage limit",
    });
  }
  return out.sort((a, b) => +new Date(a.since) - +new Date(b.since) || a.id.localeCompare(b.id));
}

const least = 4;
/**
 * placed puts the stands on their places. A stand stays where it is; a new one takes the
 * first free place. There are four places at least.
 */
export function placed(old: (string | null)[], ids: string[]): (string | null)[] {
  const out = old.map((id) => (id && ids.includes(id) ? id : null));
  for (const id of ids) {
    if (out.includes(id)) continue;
    const free = out.indexOf(null);
    if (free < 0) out.push(id);
    else out[free] = id;
  }
  while (out.length > least && out.at(-1) === null) out.pop();
  while (out.length < least) out.push(null);
  return out;
}

export interface Move {
  kind: "call" | "job" | "resume";
  /** The stand. */
  id: string;
  service?: string;
}
export interface Seen {
  stands: Stand[];
  jobs: Pick<Job, "id" | "label">[];
  /** undefined: the page did not read them yet. */
  calls?: Pick<ConnectorCall, "at" | "key_id" | "action">[];
}
/**
 * movesOf compares two states and gives what a vehicle shows: a call of a service, a job
 * for a machine, a run that goes on after a usage limit. The first state gives nothing.
 */
export function movesOf(old: Seen | undefined, now: Seen): Move[] {
  if (!old) return [];
  const out: Move[] = [];
  const last = old.calls?.reduce((t, c) => Math.max(t, +new Date(c.at)), 0);
  for (const c of now.calls || [])
    if (last !== undefined && +new Date(c.at) > last && now.stands.some((x) => x.id === c.key_id))
      out.push({ kind: "call", id: c.key_id, service: c.action.split(".")[0] });
  for (const j of now.jobs) {
    if (old.jobs.some((x) => x.id === j.id)) continue;
    const from = now.stands.find((x) => sameWork(j.label, x.label));
    if (from) out.push({ kind: "job", id: from.id });
  }
  for (const x of now.stands)
    if (x.state !== "limit" && old.stands.some((o) => o.id === x.id && o.state === "limit"))
      out.push({ kind: "resume", id: x.id });
  return out;
}
