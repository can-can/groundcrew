import type { Artifact, BrokerState, Job, Label, PageTask, Sandbox } from "../../api/types.ts";
import { noTime } from "../../lib/format.ts";

export interface Group {
  /** The task platform and the task, or the task of the portal. */
  id: string;
  /** The ID of the task alone. */
  key: string;
  label: Label;
  /** The task of the portal. */
  view?: PageTask;
  sandboxes: Sandbox[];
  artifacts: Artifact[];
  jobs: Job[];
  agents: Set<string>;
  /** The time of the last use, or 0. */
  at: number;
}

/**
 * taskGroups puts the things of the broker together by task: the tasks with a run first,
 * then the last used one first. other: the sandboxes of runs with no task in the list (a
 * chat, an autopilot, a model check).
 */
export function taskGroups(
  s: Pick<BrokerState, "sandboxes" | "macs" | "queue" | "last_jobs">,
  tasks: PageTask[],
  artifacts: Artifact[],
) {
  const by = new Map<string, Group>();
  const other: Sandbox[] = [];
  const groupOf = (l: Label | undefined): Group | null => {
    const view = l?.task ? tasks.find((t) => t.task === l.task) : undefined;
    if (!l || !(l.issue_id || view)) return null;
    const key = l.issue_id || l.task || "";
    const id = l.issue_id ? `${l.platform}/${l.issue_id}` : key;
    let g = by.get(id);
    if (!g) {
      g = { id, key, label: l, view, sandboxes: [], artifacts: [], jobs: [], agents: new Set(), at: 0 };
      by.set(id, g);
    }
    if (l.agent) g.agents.add(l.agent);
    if (l.issue) g.label = l;
    return g;
  };
  const used = (g: Group, t: string | undefined) => {
    if (!noTime(t)) g.at = Math.max(g.at, +new Date(t));
  };
  for (const v of tasks) {
    const g = groupOf({ kind: "task", task: v.task });
    if (g) used(g, v.ended || v.started);
  }
  for (const x of s.sandboxes) {
    const g = groupOf(x.label);
    if (!g) {
      other.push(x);
      continue;
    }
    g.sandboxes.push(x);
    used(g, x.last);
    for (const r of x.runs) used(g, r.since);
  }
  for (const j of [...s.macs.flatMap((m) => m.jobs || []), ...s.queue, ...s.last_jobs]) {
    const g = groupOf(j.label);
    if (!g) continue;
    g.jobs.push(j);
    used(g, j.ended || j.started || j.queued);
  }
  for (const a of artifacts) {
    const g = groupOf(a.label);
    if (!g) continue;
    g.artifacts.push(a);
    used(g, a.changed);
  }
  const works = (g: Group) => (g.sandboxes.some((x) => x.runs.length) ? 1 : 0);
  return {
    groups: [...by.values()].sort((a, b) => works(b) - works(a) || b.at - a.at || a.id.localeCompare(b.id)),
    other,
  };
}
