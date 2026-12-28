import { useArtifacts, useBroker, useTaskList } from "../../api/queries.ts";
import { FaultBox } from "../../app/FaultBox.tsx";
import { href } from "../../lib/route.ts";
import { NewTaskButton, PageHead, Seg } from "../../ui/Page.tsx";
import { type Group, taskGroups } from "./groups.ts";
import { PlatformTask } from "./PlatformTask.tsx";
import { PortalTask } from "./PortalTask.tsx";
import { TaskList } from "./TaskList.tsx";

export const TasksHead = ({ now }: { now: "tasks" | "artifacts" }) => (
  <PageHead title="Tasks">
    <Seg
      label="Tasks"
      now={now}
      of={[
        ["tasks", href("tasks"), "Tasks"],
        ["artifacts", href("artifacts"), "Artifacts"],
      ]}
    />
    <NewTaskButton />
  </PageHead>
);

/**
 * The page Tasks has the list of the tasks of the portal and of the task platforms at the
 * left, and one task at the right: #tasks/<task>, #tasks/<platform>/<scope>/<task>. Old
 * links have no platform: #tasks/<workspace>/<issue> of Multica. A small window has the
 * list or the task.
 */
export function TasksPage({ parts: [a, b, c] }: { parts: string[] }) {
  const s = useBroker();
  const tasks = useTaskList();
  const artifacts = useArtifacts();
  const { groups } = taskGroups(s, tasks.data || [], artifacts.data?.artifacts || []);
  const issue = c ? { platform: a, scope: b, id: c } : b ? { platform: "multica", scope: a, id: b } : null;
  const isOpen = (g: Group) => (issue ? g.id === `${issue.platform}/${issue.id}` : !!a && g.id === a);
  return (
    <>
      <TasksHead now="tasks" />
      <div className={a ? "tasks open" : "tasks"}>
        <TaskList groups={groups} isOpen={isOpen} />
        {/* The key: the state of a task (an open run, a typed text) goes with it. */}
        <FaultBox key={[a, b, c].join("/")}>
          <div className="detail">
            {issue ? <PlatformTask of={issue} /> : a ? <PortalTask id={a} /> : <NoTask some={!!groups.length} />}
          </div>
        </FaultBox>
      </div>
    </>
  );
}

const NoTask = ({ some }: { some: boolean }) =>
  some && (
    <section className="select">
      <b>Select a task</b>
      <p className="sub">You see its transcript, its artifacts, its sandbox and its jobs.</p>
    </section>
  );
