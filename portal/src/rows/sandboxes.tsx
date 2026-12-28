import type { ReactNode } from "react";
import { enc } from "../api/client.ts";
import type { Run, Sandbox } from "../api/types.ts";
import { ago, programLabel, span } from "../lib/format.ts";
import { PostButton, Question } from "../ui/actions.tsx";
import { Lines, Tag, type TagKind } from "../ui/basics.tsx";
import { runStates, TaskTitle, useNow, useWho } from "./labels.tsx";

const stopPath = (r: Run) => `api/runs/${enc(r.id)}/stop`;
export const StopRun = ({ run: r }: { run: Run }) => (
  <PostButton path={stopPath(r)} done="The run stops." ask>
    Stop run
  </PostButton>
);
/** StopQuestion is the question of StopRun. It has its place below the button. */
export const StopQuestion = ({ run: r }: { run: Run }) => (
  <Question
    path={stopPath(r)}
    text="Stop this run? The agent loses the step in progress, and the caller sees the run as failed. The files stay."
    yes="Stop run"
    done="The run stops."
  />
);

/** noStop: the page has a different stop button for this run. */
function RunRow({ run: r, head, sub, noStop }: { run: Run; head: ReactNode; sub: string; noStop?: boolean }) {
  const now = useNow();
  const [kind, word] = runStates[r.state];
  return (
    <div className="row">
      <div>
        <div className="name">{head}</div>
        <div className="sub">{sub}</div>
      </div>
      <Tag kind={kind}>{word}</Tag>
      <div className="sub info">
        <Lines of={[`For ${span(r.since, now)}`, programLabel(r.program)]} />
      </div>
      <div className="act">{r.can_stop && !noStop && <StopRun run={r} />}</div>
      {!noStop && <StopQuestion run={r} />}
    </div>
  );
}

const states: Record<string, [TagKind, string]> = {
  paused: ["", "Paused"],
  idle: ["", "Idle"],
  busy: ["wait", "Changes"],
  running: ["run", "Works"],
};

/**
 * SandboxRows has one row for each run in the sandbox, or one for the sandbox. head is
 * the name of the row on the page of the task; with none, the row has the name of the task.
 */
export function SandboxRows({ sandbox: s, head, noStop }: { sandbox: Sandbox; head?: string; noStop?: boolean }) {
  const now = useNow();
  const who = useWho(s.label);
  const sub = head ? "" : who;
  if (s.runs.length)
    return s.runs.map((r) => (
      <RunRow
        key={r.id}
        run={r}
        head={head || <TaskTitle label={s.label} linkID={`task:${r.id}`} />}
        sub={sub}
        noStop={noStop}
      />
    ));
  const [kind, word] = states[s.state] || ["", s.state];
  const path = `api/sandboxes/${enc(s.key_id)}/delete`;
  return (
    <div className="row">
      <div>
        <div className="name">{head || <TaskTitle label={s.label} linkID={`task:${s.key_id}`} />}</div>
        <div className="sub">{sub}</div>
      </div>
      <Tag kind={kind}>{word}</Tag>
      <div className="sub info">
        <Lines
          of={[
            s.last ? `Last used ${ago(s.last, now)}` : "Not used since the broker started",
            !head && s.label.status && `Issue: ${s.label.status}`,
            s.old && "Old image. The next run replaces it.",
          ]}
        />
      </div>
      <div className="act">
        {s.can_delete && (
          <PostButton path={path} done="The sandbox is deleted." ask>
            Delete
          </PostButton>
        )}
      </div>
      <Question
        path={path}
        text="Delete this sandbox? The next run makes a new one. The files and the agent session stay."
        yes="Delete sandbox"
        done="The sandbox is deleted."
      />
    </div>
  );
}
