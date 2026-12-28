import { useBroker, useTaskList } from "../api/queries.ts";
import type { BrokerState, Label, PageTask, Run } from "../api/types.ts";
import { forOS, kinds, programLabel, short } from "../lib/format.ts";
import { href } from "../lib/route.ts";
import { OutLink } from "../ui/basics.tsx";

// The name of the task of a sandbox, a run or a job. Its texts come from outside.

export const taskHref = (l: Label) =>
  l.issue_id ? href("tasks", l.platform || "", l.workspace_id || "", l.issue_id) : href("tasks", l.task || "");

/** inPlatform names the place of a thing, for example "Issue in Multica". */
export const inPlatform = (s: BrokerState, what: string, platform: string | undefined) =>
  `${what} in ${s.platforms?.[platform || ""] || platform}`;

/** listedTask finds a task of the portal. An old or removed task, and a run with --direct, are not in the list. */
export const listedTask = (l: Label, list: PageTask[] | undefined) =>
  l.task ? list?.find((t) => t.task === l.task) : undefined;

/** TaskTitle is the name of the task, with a link when the portal has a page for it. */
export function TaskTitle({ label: l, linkID }: { label: Label; linkID?: string }) {
  const { data: list } = useTaskList();
  if (l.task)
    return (
      <span>
        Task{" "}
        {listedTask(l, list) ? (
          <a id={linkID} href={taskHref(l)}>
            {l.task}
          </a>
        ) : (
          l.task
        )}
      </span>
    );
  if (l.kind === "probe") return <span>Model check: {programLabel(l.agent || "")}</span>;
  if (!l.issue) return <span>{kinds[l.kind] || l.kind}</span>;
  if (l.issue_id)
    return (
      <a id={linkID} href={taskHref(l)}>
        {l.issue} {l.title}
      </a>
    );
  return (
    <span>
      {l.url ? <OutLink href={l.url}>{l.issue}</OutLink> : l.issue} {l.title}
    </span>
  );
}

/** useWho tells who works on the task. */
export function useWho(l: Label, os?: string): string {
  const { data: list } = useTaskList();
  if (l.kind === "probe") return "The broker asks which models there are";
  if (l.kind === "mac_check") return forOS(os, "Groundcrew checks the Mac ") + l.agent;
  const t = listedTask(l, list);
  // The last instruction of the task.
  return t ? short(t.prompt) : [l.workspace, l.agent].filter(Boolean).join(", ");
}

export const useNow = () => useBroker().now;
export const runStates: Record<Run["state"], ["run" | "wait", string]> = {
  running: ["run", "Works"],
  starting: ["wait", "Starts"],
  stopping: ["wait", "Stops"],
};
