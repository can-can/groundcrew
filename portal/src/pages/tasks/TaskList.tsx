import { useState } from "react";
import { textOf } from "../../api/client.ts";
import { useBroker, useTaskList } from "../../api/queries.ts";
import { ago, count, programName, short } from "../../lib/format.ts";
import { openNewTask } from "../../lib/new-task.ts";
import { taskHref } from "../../rows/labels.tsx";
import { Empty, Fault, type TagKind } from "../../ui/basics.tsx";
import { Field } from "../../ui/fields.tsx";
import type { Group } from "./groups.ts";
import { taskState } from "./PortalTask.tsx";

function stateOf(g: Group, waits: boolean): [TagKind, string] {
  if (g.view) return taskState(g.view);
  const runs = g.sandboxes.flatMap((x) => x.runs);
  if (runs.some((r) => r.state === "running")) return ["run", "Works"];
  if (runs.length) return ["wait", runs[0].state === "stopping" ? "Stops" : "Starts"];
  if (waits) return ["wait", "At a limit"];
  return g.jobs.some((j) => j.state === "running" || j.state === "queued") ? ["wait", "Job"] : ["", "Idle"];
}
const titleOf = (g: Group) => (g.view ? short(g.view.prompt) : g.label.title || g.label.issue || "Issue");
const whoOf = (g: Group) =>
  g.view
    ? [programName(g.view.program), `Task ${g.view.task}`]
    : [[...g.agents].join(", "), g.label.issue && g.label.issue !== titleOf(g) ? g.label.issue : ""];

/** GroupRow is one task in the list. The dot and the last words tell its state. */
function GroupRow({ group: g, now }: { group: Group; now: boolean }) {
  const s = useBroker();
  const { label: l } = g;
  const waits = !!s.limits?.waits.some((w) => w.key.platform === l.platform && w.key.parent_id === g.key);
  const [kind, word] = stateOf(g, waits);
  const works = g.sandboxes.some((x) => x.runs.length);
  const last = g.at ? ago(new Date(g.at).toISOString(), s.now) : "";
  const requests = g.artifacts.reduce((n, a) => n + a.waiting, 0);
  // "Idle" tells nothing: the time of the last use does.
  const state = word === "Idle" ? last || "Not used now" : works ? word : [word, last].filter(Boolean).join(", ");
  return (
    <a className="line" id={`open:${g.key}`} href={taskHref(l)} aria-current={now ? "page" : undefined}>
      <i className={`dot ${kind !== "run" ? kind : works ? "run works" : ""}`} />
      <span className="grow">
        <span className="name">{titleOf(g)}</span>
        <span className="sub">{[...whoOf(g), state].filter(Boolean).join(", ")}</span>
      </span>
      {requests > 0 && <span className="tag wait">{count(requests, "request", "requests")}</span>}
    </a>
  );
}

/** TaskList has one line for each task. isOpen tells which one is open now. */
export function TaskList({ groups, isOpen }: { groups: Group[]; isOpen: (g: Group) => boolean }) {
  const tasks = useTaskList();
  const [q, setQ] = useState("");
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  const found = groups.filter((g) => {
    const text = [titleOf(g), ...whoOf(g), g.label.workspace, g.label.status].join(" ").toLowerCase();
    return words.every((w) => text.includes(w));
  });
  return (
    <section className="tasklist" aria-label="Tasks">
      <div className="find">
        <Field
          id="task-q"
          type="search"
          placeholder="Search the tasks"
          aria-label="Search the tasks"
          value={q}
          onText={setQ}
        />
      </div>
      <div className="scroll">
        {tasks.error && <Fault className="empty error">The broker cannot read the tasks: {textOf(tasks.error)}</Fault>}
        {found.map((g) => (
          <GroupRow key={g.id} group={g} now={isOpen(g)} />
        ))}
        {!!groups.length && !found.length && <Empty>No task matches “{q.trim()}”.</Empty>}
        {!groups.length && tasks.data && (
          <Empty>
            No task yet.{" "}
            <button type="button" id="tasks-start" className="lite" onClick={openNewTask}>
              Give the first one
            </button>
          </Empty>
        )}
        {!groups.length && !tasks.data && !tasks.error && <Empty>Reads the tasks.</Empty>}
      </div>
    </section>
  );
}
