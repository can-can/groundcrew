import type { ReactNode } from "react";
import { textOf } from "../../api/client.ts";
import { useArtifacts, useBroker } from "../../api/queries.ts";
import type { Artifact } from "../../api/types.ts";
import { isOwn } from "../../lib/access.ts";
import { ago, artifactKind, count } from "../../lib/format.ts";
import { inPlatform, taskHref } from "../../rows/labels.tsx";
import { Empty, OutLink } from "../../ui/basics.tsx";
import { Thumb } from "../../ui/Thumb.tsx";
import { TasksHead } from "../tasks/TasksPage.tsx";

/** ArtifactCard opens an artifact in a new tab. children: the task that made it. */
export function ArtifactCard({ artifact: a, children }: { artifact: Artifact; children?: ReactNode }) {
  const { now } = useBroker();
  return (
    <article className="art" data-artifact={a.id}>
      <OutLink href={a.url}>
        <Thumb type={a.type} />
        <span className="name">{a.title || "No title"}</span>
      </OutLink>
      <span className="sub">
        {artifactKind(a.type)}, changed {ago(a.changed, now)}
      </span>
      {children}
      {a.label?.platform && isOwn({ platform: a.label.platform }) && (
        <span className="sub">Your comments do not start its agent. Tell the agent to look at them.</span>
      )}
      {a.working ? (
        <span className="tag run">The agent works</span>
      ) : (
        a.waiting > 0 && <span className="tag wait">{count(a.waiting, "request waits", "requests wait")}</span>
      )}
    </article>
  );
}

function TaskLink({ artifact: { id, label: l } }: { artifact: Artifact }) {
  const s = useBroker();
  if (!l || !(l.issue_id || l.task)) return null;
  return (
    <a className="sub" id={`task-of:${id}`} href={taskHref(l)}>
      {l.task ? `Task ${l.task}` : l.issue ? `${l.issue} ${l.title || ""}` : inPlatform(s, "An issue", l.platform)}
    </a>
  );
}

export function ArtifactsPage() {
  const { data, error } = useArtifacts();
  const list = data?.artifacts || [];
  const text = error
    ? textOf(error)
    : !data
      ? "Reads the artifacts."
      : data.on
        ? 'There are no artifacts yet. Ask an agent for one: "Make a page that compares the three options."'
        : "Artifacts are off. GC_ARTIFACTS_AGENTS in .env has the agents that can make them.";
  return (
    <>
      <TasksHead now="artifacts" />
      {list.length ? (
        <>
          <p className="sub lead">
            Open one, then write a comment or ask for a change: the agent that made it goes on.
          </p>
          <div className="arts">
            {list.map((a) => (
              <ArtifactCard key={a.id} artifact={a}>
                <TaskLink artifact={a} />
              </ArtifactCard>
            ))}
          </div>
        </>
      ) : (
        <section>
          <Empty>{text}</Empty>
        </section>
      )}
    </>
  );
}
