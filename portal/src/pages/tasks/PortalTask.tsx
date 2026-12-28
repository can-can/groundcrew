import { useState } from "react";
import { enc, post, textOf } from "../../api/client.ts";
import { type TaskData, useBroker, useTask } from "../../api/queries.ts";
import { load } from "../../api/query.ts";
import type { PageTask } from "../../api/types.ts";
import { act } from "../../lib/actions.ts";
import { ago, programName, seconds, short } from "../../lib/format.ts";
import { ActButton, byID, ErrorLine, PostButton, Question } from "../../ui/actions.tsx";
import { Empty, Fault, OutLink, Section, type TagKind } from "../../ui/basics.tsx";
import { Area } from "../../ui/fields.tsx";
import { RunLog, ScrollText } from "../../ui/output.tsx";
import { BackLink } from "../../ui/Page.tsx";
import { Boxes } from "./Boxes.tsx";
import { outputLines, pullRequest } from "./output.ts";
import { TaskHead } from "./TaskHead.tsx";

const states: Record<string, [TagKind, string]> = {
  running: ["run", "Runs"],
  done: ["run", "Done"],
  failed: ["bad", "Failed"],
};
export const taskState = (v: PageTask): [TagKind, string] =>
  v.stopping ? ["wait", "Stops"] : states[v.state] || ["", v.state];

/** PortalTask is the page of a task of the portal. */
export function PortalTask({ id }: { id: string }) {
  const s = useBroker();
  const { task, gone, error, jobs } = useTask(id);
  const name = `Task ${id}`;
  const view = gone ? undefined : task?.view;
  // Only for a screen reader, which says each change of the state one time.
  const heard = (
    <div role="status" className="heard">
      {view ? `${name}: ${taskState(view)[1]}` : ""}
    </div>
  );
  const fault = !!error && <Fault className="empty error">The broker cannot read this task: {textOf(error)}</Fault>;
  if (!task || gone)
    return (
      <>
        {heard}
        <BackLink to="#tasks" id="task-back">
          All tasks
        </BackLink>
        <Section title={name} className="task">
          {gone ? <Empty>This task is not in the list.</Empty> : fault || <Empty>Reads the task.</Empty>}
        </Section>
      </>
    );
  const v = task.view;
  const [, word] = taskState(v);
  const running = v.state === "running";
  const run = s.sandboxes.find((x) => x.label.task === id)?.runs[0];
  const stop = `api/tasks/${enc(id)}/stop`;
  return (
    <>
      {heard}
      <TaskHead
        title={short(v.prompt)}
        sub={`${programName(v.program)}. ${name}. ${v.repo ? `Repository ${v.repo}` : "No repository"}. ${seconds(v.seconds)}.`}
        program={v.program}
        says={running ? (!v.stopping && run?.step) || word : `${word}${v.ended ? ` ${ago(v.ended, s.now)}` : ""}`}
        since={running ? v.started : undefined}
        acts={
          running &&
          !v.stopping && (
            <PostButton path={stop} done="The task stops." ask>
              Stop
            </PostButton>
          )
        }
        question={
          running &&
          !v.stopping && (
            <Question path={stop} text="Do you want to stop this task?" yes="Stop the task" done="The task stops." />
          )
        }
      />
      <div className="cols">
        <Section title="Output" sub={v.runs > 1 ? "Of the last instruction" : ""} className="task">
          <div>
            {fault}
            <LastRun task={task} />
            {!running && <NextRun id={id} />}
          </div>
        </Section>
        <Boxes of={{ task: id }} jobs={jobs} program={programName(v.program)} noStop />
      </div>
    </>
  );
}

function LastRun({ task: { view: v, rows } }: { task: TaskData }) {
  const running = v.state === "running";
  const lines = outputLines(rows);
  const pr = pullRequest(rows);
  const cause = v.state === "failed" && (v.error || (v.exit_code === null ? "" : `Exit code ${v.exit_code}.`));
  return (
    <div className="block">
      <ScrollText as="p" className="prompt" id="task-text" label="Instruction">
        {v.prompt}
      </ScrollText>
      {lines.length ? (
        <RunLog id="task-log" label="Output of the task" lines={lines} />
      ) : (
        <p className="sub">{running ? "The sandbox starts. The output comes here." : "The run gave no output."}</p>
      )}
      {running && !v.stopping && v.program === "claude" && (
        <p className="sub">Claude Code gives its answer at the end.</p>
      )}
      {cause && <p className="error">{cause}</p>}
      {pr && (
        <div className="bar">
          <OutLink className="btn" id="task-pr" href={pr.href}>
            Open pull request #{pr.number}
          </OutLink>
        </div>
      )}
    </div>
  );
}

function NextRun({ id }: { id: string }) {
  const [text, setText] = useState("");
  const button = `task-again:${id}`;
  const label = "The next instruction for the same sandbox and work folder";
  const send = () => {
    const sent = text.trim();
    void act(button, () => post("api/tasks", { task: id, continue: true, prompt: sent }), {
      done: "The task continues.",
      after: () => {
        setText((now) => (now.trim() === sent ? "" : now)); // a new text stays
        return load();
      },
      focus: () => byID(button) || byID("task-log"),
    });
  };
  return (
    <div className="block">
      <h3>Continue this task</h3>
      <Area id={`task-next:${id}`} rows={3} placeholder={label} aria-label={label} value={text} onText={setText} />
      <div className="bar">
        <ActButton id={button} className="main" onClick={send}>
          Run
        </ActButton>
      </div>
      <ErrorLine id={button} />
    </div>
  );
}
