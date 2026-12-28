import { enc } from "../api/client.ts";
import type { Job } from "../api/types.ts";
import { ago, forOS, span } from "../lib/format.ts";
import { PostButton, Question } from "../ui/actions.tsx";
import { Lines, Tag, type TagKind } from "../ui/basics.tsx";
import { TaskTitle, useNow, useWho } from "./labels.tsx";

export const faults: Record<string, string> = {
  "disk-full": "the disk of the build VM was full",
  "process-limit": "the build VM could not start a process",
  "vm-stopped": "the build VM stopped during the job",
  "mac-no-answer": "the Mac did not answer",
};
const states: Record<Job["state"], [TagKind, string]> = {
  running: ["run", "Works"],
  queued: ["wait", "Waits"],
  passed: ["run", "Passed"],
  failed: ["bad", "Failed"],
  cancelled: ["", "Cancelled"],
  lost: ["", "No result"],
};

function timesOf(j: Job, now: string): string[] {
  if (j.state === "running") return [`For ${span(j.started || now, now)}`, `Limit ${Math.round(j.timeout_s / 60)} min`];
  if (j.state === "queued") return [`Number ${j.position} in the queue`, `For ${span(j.queued, now)}`];
  return [
    j.ended ? ago(j.ended, now) : `Sent ${ago(j.queued, now)}`,
    j.error || (j.exit_code ? `Exit code ${j.exit_code}` : ""),
  ];
}

/** secondRun tells why a job runs again. */
export const secondRun = (j: Job) =>
  (j.attempt || 0) > 1 &&
  forOS(j.os, `Second run, after a fault of the Mac${j.fault && faults[j.fault] ? `: ${faults[j.fault]}` : ""}`);

const cancelPath = (j: Job) => `api/jobs/${enc(j.id)}/cancel`;
export const CancelJob = ({ job: j }: { job: Job }) => (
  <PostButton path={cancelPath(j)} done="The job stops." ask>
    Cancel job
  </PostButton>
);
export const CancelQuestion = ({ job: j }: { job: Job }) => (
  <Question
    path={cancelPath(j)}
    text={`Cancel this job? ${
      j.label.kind === "mac_check"
        ? forOS(j.os, "The check of the Mac fails. You can start it again.")
        : "The agent gets the result “cancelled”."
    }`}
    yes="Cancel job"
    done="The job stops."
  />
);

/** JobRow is a job on a Mac or a Linux machine. name goes before the name of the task. inTask: the row is on the page of its task. */
export function JobRow({ job: j, name, inTask }: { job: Job; name?: string; inTask?: boolean }) {
  const now = useNow();
  const who = useWho(j.label, j.os);
  const live = j.state === "running" || j.state === "queued";
  const [kind, word] = states[j.state];
  return (
    <div className="row">
      <div>
        <div className="name">
          {inTask ? (
            j.host ? (
              `On ${j.host}`
            ) : (
              forOS(j.os, "macOS job")
            )
          ) : (
            <>
              {name && `${name}: `}
              <TaskTitle label={j.label} linkID={`job:${j.id}`} />
            </>
          )}
        </div>
        <div className="sub">
          {!inTask && `${who}. `}
          <code>{j.cmd.length > 160 ? `${j.cmd.slice(0, 160)}…` : j.cmd}</code>
        </div>
      </div>
      <Tag kind={kind}>{word}</Tag>
      <div className="sub info">
        <Lines of={[...timesOf(j, now), secondRun(j)]} />
      </div>
      <div className="act">{live && <CancelJob job={j} />}</div>
      {live && <CancelQuestion job={j} />}
    </div>
  );
}
