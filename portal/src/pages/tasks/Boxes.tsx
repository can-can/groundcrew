import type { ReactNode } from "react";
import { textOf } from "../../api/client.ts";
import { useArtifacts, useBroker } from "../../api/queries.ts";
import type { Job, Label } from "../../api/types.ts";
import { isOwn } from "../../lib/access.ts";
import { JobRow } from "../../rows/jobs.tsx";
import { SandboxRows } from "../../rows/sandboxes.tsx";
import { Empty, Section } from "../../ui/basics.tsx";
import { ArtifactCard } from "../artifacts/ArtifactsPage.tsx";

/** The task of a page: a task of a platform, or a task of the portal. */
export type TaskOf = { platform: string; issue_id: string } | { task: string };
export const isOf = (l: Label | undefined, o: TaskOf) =>
  !!l && ("issue_id" in o ? l.issue_id === o.issue_id && l.platform === o.platform : !!l.task && l.task === o.task);

/** rows is undefined before the first answer. */
function Box({
  title,
  rows,
  empty,
  error,
}: {
  title: string;
  rows: ReactNode[] | undefined;
  empty: string;
  error?: unknown;
}) {
  return (
    <Section title={title} sub={rows ? String(rows.length) : ""}>
      <div>{rows?.length ? rows : <Empty>{rows ? empty : error ? textOf(error) : "Reads the data."}</Empty>}</div>
    </Section>
  );
}

interface BoxesProps {
  of: TaskOf;
  /** undefined: the page did not read them. null: it cannot read them. */
  jobs: Job[] | undefined | null;
  program?: string;
  /** The head of the page has the stop button. */
  noStop?: boolean;
}
/** Boxes are the things that a task has. */
export function Boxes({ of, jobs, program, noStop }: BoxesProps) {
  const s = useBroker();
  const { data, error } = useArtifacts();
  const sandboxes = s.sandboxes
    .filter((x) => isOf(x.label, of))
    .flatMap((x) =>
      (x.runs.length ? x.runs : [null]).map((r) => (
        <SandboxRows
          key={r ? r.id : x.key_id}
          sandbox={r ? { ...x, runs: [r] } : x}
          head={x.label.agent || program || "Sandbox"}
          noStop={noStop}
        />
      )),
    );
  const made = data && (data.artifacts || []).filter((a) => isOf(a.label, of));
  return (
    <div className="side stack">
      {data?.on !== false && (
        <Box
          title="Artifacts"
          rows={made?.map((a) => <ArtifactCard key={a.id} artifact={a} />)}
          empty="No artifact of this task."
          error={error}
        />
      )}
      {!("platform" in of && isOwn(of)) && (
        <Box title="Sandboxes" rows={sandboxes} empty="No sandbox now. The next run makes one." />
      )}
      {jobs !== null && (
        <Box
          title="Jobs"
          rows={jobs?.map((j) => <JobRow key={j.id} job={j} inTask />)}
          empty="No job of this task on a Mac or a Linux machine."
        />
      )}
    </div>
  );
}
