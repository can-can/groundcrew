import type { CSSProperties } from "react";
import { useBroker } from "../../api/queries.ts";
import type { Job, Machine, MachineState } from "../../api/types.ts";
import { forOS, span } from "../../lib/format.ts";
import { CancelJob, CancelQuestion, secondRun } from "../../rows/jobs.tsx";
import { TaskTitle, useWho } from "../../rows/labels.tsx";
import { Tag } from "../../ui/basics.tsx";
import { MachineBlock } from "./MachineBlock.tsx";
import { awayText, machineWaits } from "./machines.ts";

/** Place is one place of the hangar with a job in it. */
function Place({ job: j }: { job: Job }) {
  const { now } = useBroker();
  const from = j.started || now;
  const who = useWho(j.label, j.os);
  const most = Math.round(j.timeout_s / 60);
  const again = secondRun(j);
  return (
    <div className="slot lit" data-job={j.id}>
      <div className="name">
        <TaskTitle label={j.label} linkID={`job:${j.id}`} />
      </div>
      {who && <div className="sub">{who}</div>}
      <code>{j.cmd.length > 160 ? `${j.cmd.slice(0, 160)}…` : j.cmd}</code>
      <progress aria-label="Time of the job" max={j.timeout_s} value={(+new Date(now) - +new Date(from)) / 1000} />
      <div className="sub num">
        {span(from, now)} of {most} min
      </div>
      {again && <div className="sub">{again}</div>}
      <CancelJob job={j} />
      <CancelQuestion job={j} />
    </div>
  );
}

/** Hangar is a machine: its roof, a place for each job, and its settings. */
export function Hangar({ machine: m, settings }: { machine: MachineState; settings?: Machine }) {
  const jobs = m.jobs || [];
  const waits = machineWaits(settings);
  const free = m.online ? Math.max(0, m.places - jobs.length) : 0;
  const text = m.online
    ? m.os
      ? `Linux. ${jobs.length ? "" : "It is free."}`
      : `macOS. The build VM is ${m.vm_on ? "on" : "off"}.`
    : forOS(m.os, "macOS");
  return (
    <section className={`hang${m.online ? "" : " off"}`} aria-label={m.name}>
      <div className="rf">
        <h2>{m.name}</h2>
        {m.online ? (
          <Tag kind="run">Connected</Tag>
        ) : (
          <Tag kind={waits ? "wait" : "bad"}>{waits ? "Waits" : "Not connected"}</Tag>
        )}
        <span className="sub">{text}</span>
      </div>
      <div className="slots" style={{ "--n": Math.max(1, jobs.length + free) } as CSSProperties}>
        {jobs.map((j) => (
          <Place key={j.id} job={j} />
        ))}
        {Array.from({ length: free }, (_, i) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: a free place is only its number
          <div className="slot free" key={i}>
            Free place
          </div>
        ))}
        {!m.online && (
          <div className="slot free">
            <p>
              {awayText(m.os, waits)}
              {!waits &&
                forOS(m.os, " A job that runs there continues, and the broker follows it again when the Mac is back.")}
            </p>
          </div>
        )}
      </div>
      {settings && <MachineBlock machine={settings} />}
    </section>
  );
}
