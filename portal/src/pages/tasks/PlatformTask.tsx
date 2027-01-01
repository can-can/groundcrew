import { Fragment, type ReactNode, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { textOf } from "../../api/client.ts";
import { type IssueRef, runEnded, useBroker, useIssue, useTranscript } from "../../api/queries.ts";
import type { BrokerState, PlatformTask as Data, Label, Run, TaskRun, TranscriptStep } from "../../api/types.ts";
import { isOwn } from "../../lib/access.ts";
import { ago, clock, clockSeconds, count, day, moment, programLabel, seconds, took } from "../../lib/format.ts";
import { runStates as brokerRuns, inPlatform } from "../../rows/labels.tsx";
import { StopQuestion, StopRun } from "../../rows/sandboxes.tsx";
import { byID } from "../../ui/actions.tsx";
import { Empty, Fault, LongList, Section, Tag, type TagKind } from "../../ui/basics.tsx";
import { BackLink } from "../../ui/Page.tsx";
import { still } from "../now/field.ts";
import { Boxes, isOf } from "./Boxes.tsx";
import { Rich } from "./rich.tsx";
import { TaskHead } from "./TaskHead.tsx";

const runStates: Record<string, [TagKind, string]> = {
  queued: ["wait", "Waits"],
  dispatched: ["wait", "Starts"],
  running: ["run", "Works"],
  completed: ["run", "Done"],
  failed: ["bad", "Failed"],
  cancelled: ["", "Cancelled"],
};
const causes: Record<string, string> = {
  artifact: "From an artifact",
  comment: "Comment",
  macos: "Jobs ended",
  limit: "After the usage limit",
  wakeup: "Wake-up",
  issue: "Issue",
};

/** saysOf tells what happens now, or how the last run ended. */
function saysOf(s: BrokerState, works: Run[], last: TaskRun | undefined, waits: boolean): string {
  if (works.length > 1) return `${works.length} agents work`;
  if (works.length) return works[0].step || brokerRuns[works[0].state][1];
  if (waits) return "Waits at a usage limit";
  if (!last) return "";
  if (!last.ended) return runStates[last.status]?.[1] || last.status;
  return `${last.status === "completed" ? "Done" : runStates[last.status]?.[1]} ${ago(last.ended, s.now)}`;
}

/** PlatformTask is the page of a task of a task platform. */
export function PlatformTask({ of }: { of: IssueRef }) {
  const s = useBroker();
  const { data, gone, error } = useIssue(of);
  if (gone)
    return (
      <>
        <BackLink to="#tasks" id="task-back">
          All tasks
        </BackLink>
        <Section title="Task">
          <Empty>There is no task with this address.</Empty>
        </Section>
      </>
    );
  const task = { platform: of.platform, issue_id: of.id };
  const boxes = s.sandboxes.filter((x) => isOf(x.label, task));
  // The head is there at once: the broker knows the name of a task that it had a run for.
  const known = boxes.map((x) => x.label).find((x) => x.issue);
  const l: Partial<Label> = data?.label.issue ? data.label : known || { title: inPlatform(s, "Issue", of.platform) };
  const runs = data?.runs || [];
  const worked = runs.reduce(
    (n, r) => n + (r.started ? Math.max(0, +new Date(r.ended || s.now) - +new Date(r.started)) : 0),
    0,
  );
  const works = boxes.flatMap((x) => x.runs);
  const one = works.length === 1 ? works[0] : undefined;
  const wait = s.limits?.waits.find((w) => w.key.platform === of.platform && w.key.parent_id === of.id);
  const own = isOwn(of);
  const agents = new Set(
    [...runs.map((r) => r.agent), ...boxes.map((x) => x.label.agent), own && l.agent].filter(Boolean),
  );
  const about = [
    [[...agents].join(", "), one && programLabel(one.program)].filter(Boolean).join(", "),
    l.title && l.issue,
    runs.length && `${count(runs.length, "run", "runs")}, ${seconds(Math.round(worked / 1000))} in total`,
    l.status && `Issue: ${l.status}`,
  ];
  return (
    <>
      <TaskHead
        title={l.title || l.issue || "Issue"}
        sub={about.filter(Boolean).join(". ")}
        program={one?.program || wait?.program || works[0]?.program}
        says={saysOf(s, works, runs[0], !!wait)}
        since={one?.since}
        acts={
          <>
            {l.url && (
              <a className="btn" href={l.url} target="_blank" rel="noreferrer">
                {inPlatform(s, "Open", of.platform)}
              </a>
            )}
            {one?.can_stop && <StopRun run={one} />}
          </>
        }
        question={one && <StopQuestion run={one} />}
      />
      <div className="cols">
        {own ? (
          <Section title="Conversation">
            <Empty>{error ? textOf(error) : "The conversation stays in the program on your computer."}</Empty>
          </Section>
        ) : (
          <Transcript of={of} data={data} error={error} program={one?.program} />
        )}
        <Boxes of={task} jobs={data ? data.jobs : error ? null : undefined} noStop={!!one} />
      </div>
    </>
  );
}

const legsMost = 8;
/** Legs shows the last runs on a line of time: the length of a run, and the time between two of them. */
function Legs({ runs, program, onOpen }: { runs: TaskRun[]; program?: string; onOpen: (id: string) => void }) {
  const { now } = useBroker();
  const last = runs.slice(0, legsMost).toReversed();
  const first = runs.length - last.length;
  // The root keeps a short run visible next to a long one.
  const long = (from: string, to: string) => Math.sqrt(Math.max(0, +new Date(to) - +new Date(from)) / 60e3) + 1;
  return (
    <div className="runline" data-program={program}>
      {last.map((r, i) => {
        const word = runStates[r.status]?.[1] || r.status;
        const start = r.started || r.queued;
        const before = last[i - 1];
        const n = first + i + 1;
        return (
          <Fragment key={r.id}>
            {before && <i style={{ flexGrow: Math.min(6, long(before.ended || start, start) / 2) }} />}
            <button
              type="button"
              className={runEnded(r) ? r.status : "now"}
              style={{ flexGrow: long(start, r.ended || now) }}
              title={`${moment(start, now)}. ${word}`}
              aria-label={`Run ${n}, ${moment(start, now)}: ${word}`}
              onClick={() => onOpen(r.id)}
            >
              {last.length > 4 ? n : `Run ${n}`}
            </button>
          </Fragment>
        );
      })}
    </div>
  );
}

interface TranscriptProps {
  of: IssueRef;
  data: Data | undefined;
  error: unknown;
  program?: string;
}
function Transcript({ of, data: d, error, program }: TranscriptProps) {
  // The newest run opens by itself. After that, the person opens and closes the runs.
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const newest = d?.runs[0]?.id;
  const seen = useRef<string>(undefined);
  useEffect(() => {
    if (!newest || newest === seen.current) return;
    seen.current = newest;
    setOpen((o) => (newest in o ? o : { ...o, [newest]: true }));
  }, [newest]);
  const bad = error ? textOf(error) : d?.error;
  return (
    <Section title="Transcript" sub={d?.runs.length ? "Newest run first" : ""}>
      <div>
        {!!d?.runs.length && (
          <Legs
            runs={d.runs}
            program={program}
            onOpen={(id) => {
              flushSync(() => setOpen((o) => ({ ...o, [id]: true })));
              const run = byID(`run:${id}`);
              run?.focus({ preventScroll: true });
              run?.scrollIntoView({ block: "start", behavior: still() ? "auto" : "smooth" });
            }}
          />
        )}
        {bad && <Fault className="empty error">{bad}</Fault>}
        {!d && !bad && <Empty>Reads the transcript.</Empty>}
        {d?.runs.map((r) => (
          <RunItem
            key={r.id}
            of={of}
            run={r}
            open={!!open[r.id]}
            onOpen={(is) => setOpen((o) => ({ ...o, [r.id]: is }))}
          />
        ))}
        {d && !d.runs.length && !bad && <Empty>No agent worked on this issue yet.</Empty>}
      </div>
    </Section>
  );
}

const Message = ({ at, children }: { at?: string; children: ReactNode }) => (
  <div className="msg">
    <time>{at ? clockSeconds(at) : ""}</time>
    {children}
  </div>
);

function RunItem({
  of,
  run: r,
  open,
  onOpen,
}: {
  of: IssueRef;
  run: TaskRun;
  open: boolean;
  onOpen: (open: boolean) => void;
}) {
  const s = useBroker();
  const { data, error } = useTranscript(of, r, open);
  const ended = runEnded(r);
  const when = (day(r.queued) === day(s.now) ? "" : `${day(r.queued)}, `) + clock(r.queued);
  const cause = causes[r.from] || causes.wakeup;
  let did = ended ? "did not start" : "did not start yet";
  if (r.started)
    did = ended && r.ended ? `worked for ${took(r.started, r.ended)}` : `works for ${took(r.started, s.now)}`;
  const [kind, word] = runStates[r.status] || ["", r.status];
  const person = r.from === "artifact" || r.from === "comment";
  return (
    <details className={ended ? "turn" : "turn live-turn"} open={open} onToggle={(ev) => onOpen(ev.currentTarget.open)}>
      <summary id={`run:${r.id}`}>
        <span className="name">
          {when}. {["comment", "issue"].includes(r.from) ? inPlatform(s, cause, of.platform) : cause}
        </span>
        <Tag kind={kind}>{word}</Tag>
        <span className="sub">
          {r.agent || "The agent"} {did}
        </span>
      </summary>
      {open && (
        <div className="talk">
          {r.text && (
            <Message at={r.queued}>
              <div className={person ? "you" : "cause"}>
                <Rich text={r.text} />
              </div>
            </Message>
          )}
          {!!data?.steps.length && <Steps runID={r.id} steps={data.steps} />}
          {error ? (
            <p className="error">{textOf(error)}</p>
          ) : !data ? (
            <p className="sub">Reads the transcript.</p>
          ) : (
            !data.steps.length && <p className="sub">{ended ? "This run has no messages." : "No message yet."}</p>
          )}
          {r.error && <p className="error">{r.error}</p>}
          {!ended && r.started && (
            <Message>
              <span className="typing" role="img" aria-label="The agent works">
                <i />
                <i />
                <i />
              </span>
            </Message>
          )}
        </div>
      )}
    </details>
  );
}

/** Steps shows the messages of a run. The tool calls between two messages are one closed list. */
function Steps({ runID, steps }: { runID: string; steps: TranscriptStep[] }) {
  const rows: (TranscriptStep | TranscriptStep[])[] = [];
  for (const st of steps) {
    const last = rows.at(-1);
    if (st.kind !== "tool") rows.push(st);
    else if (Array.isArray(last)) last.push(st);
    else rows.push([st]);
  }
  return (
    <div className="talk">
      {rows.map((x) =>
        Array.isArray(x) ? (
          <Message key={x[0].n}>
            <LongList id={`calls:${runID}:${x[0].n}`} summary={count(x.length, "command", "commands")}>
              <ul>
                {x.map((c) => (
                  <li key={c.n}>
                    {c.tool} {c.text && <code>{c.text}</code>}
                  </li>
                ))}
              </ul>
            </LongList>
          </Message>
        ) : (
          <Message key={x.n} at={x.at}>
            <div className={`say${x.kind === "error" ? " error" : ""}`}>
              <Rich text={x.text} />
            </div>
          </Message>
        ),
      )}
    </div>
  );
}
