import { type MouseEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { useBroker } from "../../api/queries.ts";
import type { ConnectorCall, ConnectorSummary, Job, MachineState, PageTask } from "../../api/types.ts";
import { count, span } from "../../lib/format.ts";
import { openNewTask } from "../../lib/new-task.ts";
import { href } from "../../lib/route.ts";
import { letterOf, serviceLook } from "../../lib/services.ts";
import { taskHref } from "../../rows/labels.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { Carts, FuelTruck, Plane, PlaneShadow, Tower, Van } from "../../ui/planes.tsx";
import { Live, Since } from "../../ui/time.tsx";
import { openTask } from "../tasks/open.ts";
import { Field } from "./field.ts";
import { isTask, movesOf, placed, type Seen, type Stand, standsOf } from "./scene.ts";

const baysMost = 6;

interface ApronProps {
  /** The broker does not answer now. */
  lost: boolean;
  tasks: PageTask[];
  /** The services with an account, and the calls of the agents. */
  services: ConnectorSummary[] | undefined;
  calls: ConnectorCall[] | undefined;
}
/**
 * Apron shows what runs now as the apron of an airport: a stand is a sandbox, a plane is an
 * agent, a van is a service, and the hangar has the jobs of the machines. The signs tell
 * the same in words.
 */
export function Apron({ lost, tasks, services, calls }: ApronProps) {
  const s = useBroker();
  const stands = standsOf(s, tasks);
  const ids = stands.map((x) => x.id);
  const [places, setPlaces] = useState(() => placed([], ids));
  const next = placed(places, ids);
  if (next.join() !== places.join()) setPlaces(next);

  const box = useRef<HTMLElement>(null);
  const field = useRef<Field>(null);
  const seen = useRef<Seen>(undefined);
  useEffect(() => {
    if (!box.current) return;
    const f = new Field(box.current);
    field.current = f;
    return () => {
      f.close();
      field.current = null;
    };
  }, []);
  // After each new state: the stands are there now, so the planes can go to them.
  useEffect(() => {
    field.current?.show(stands);
    const now: Seen = { stands, calls, jobs: [...s.macs.flatMap((m) => m.jobs || []), ...s.queue] };
    field.current?.play(movesOf(seen.current, now));
    seen.current = now;
  });

  const dense = places.length > 6;
  const wide = dense ? Math.min(7, Math.ceil(places.length / 2)) : Math.max(4, places.length);
  const rest = dense ? wide * Math.ceil(places.length / wide) - places.length : 0; // free places at the end of the last row
  const look = dense ? "dense" : wide > 4 ? "tight" : "";
  const bays = (services || []).slice(0, baysMost);
  return (
    <section
      className={`apron planes ${look}`}
      ref={box}
      aria-label="What runs now"
      style={{ "--cols": wide } as Record<string, number>}
    >
      <div className="ground">
        <div className="yard">
          <div className="tower">
            <TowerIcon />
            <span>
              <b>Broker</b>
              {lost ? "Does not answer" : `Works, ${span(s.started, s.now)}`}
            </span>
          </div>
          <div className="bays">
            {bays.map((c) => (
              <Bay key={c.service} service={c} />
            ))}
            {(services?.length || 0) > baysMost && (
              <a className="vanbay more" href={href("tools")}>
                <b>+{(services?.length || 0) - baysMost}</b>
                <span>More</span>
              </a>
            )}
            {services && !services.length && (
              <a className="vanbay more" href={href("services")}>
                <Icon name="plus" />
                <span>Add a tool</span>
              </a>
            )}
          </div>
        </div>
        <div className="road" />
        <div className="stands">
          {[...next, ...Array<string>(rest).fill("")].map((id, i) => {
            const x = stands.find((st) => st.id === id);
            // biome-ignore lint/suspicious/noArrayIndexKey: a free place is only its number
            return x ? <StandBox key={x.id} stand={x} field={field} /> : <FreeStand key={`free${i}`} n={i + 1} />;
          })}
        </div>
      </div>
      <Hangar macs={s.macs} queue={s.queue} />
      <div className="movers" aria-hidden="true" />
      <Drawings />
    </section>
  );
}

function StandBox({ stand: x, field }: { stand: Stand; field: { current: Field | null } }) {
  const sign = useRef<HTMLSpanElement>(null);
  const inside = (
    <>
      <span className="board" ref={sign}>
        <span className="who">
          <span className="call">{x.who}</span>
          {x.code && <i>{x.code}</i>}
          <Since from={x.since} />
        </span>
        <span className="title">{x.title}</span>
        <Live text={x.says} />
      </span>
      <span className="pad">
        <i className="lamp" />
        <i className="lamp" />
        <i className="lamp" />
        <i className="lamp" />
      </span>
    </>
  );
  // A chat and a model check have no page.
  if (!isTask(x.label))
    return (
      <div className="stand" data-stand={x.id} data-state={x.state}>
        {inside}
      </div>
    );
  const to = taskHref(x.label);
  const open = (ev: MouseEvent) => openTask(ev, to, sign.current, field.current?.plane(x.id));
  return (
    <a
      className="stand"
      data-stand={x.id}
      data-state={x.state}
      href={to}
      title={[x.code, x.title].filter(Boolean).join(": ")}
      onClick={open}
    >
      {inside}
    </a>
  );
}
const FreeStand = ({ n }: { n: number }) => (
  <button type="button" className="stand free" onClick={openNewTask}>
    <span className="board">
      <b>Stand {n} is free</b>
      <span>Give a task to an agent</span>
    </span>
    <span className="pad">
      <span className="plus">
        <Icon name="plus" />
      </span>
    </span>
  </button>
);

/** Bay is the place of a service. The van drives when an agent calls the service. */
const Bay = ({ service: c }: { service: ConnectorSummary }) => (
  <a className="vanbay" data-bay={c.service} href={href("tools", c.service)}>
    <span className="parked" aria-hidden="true">
      <svg width="26" height="62" viewBox="-13 -31 26 62" aria-hidden="true">
        <Van
          roof={<rect x="-10" y="-12" width="20" height="38" rx="3" fill={serviceLook(c.service, c.name).colour} />}
          letter={
            <text y="13" textAnchor="middle" className="letter">
              {letterOf(c.name)}
            </text>
          }
        />
      </svg>
    </span>
    <span>{c.name}</span>
  </a>
);

const linesMost = 5; // of jobs, in the hangar
/** Hangar has the machines, their jobs, and the jobs that wait. */
function Hangar({ macs, queue }: { macs: MachineState[]; queue: Job[] }) {
  const s = useBroker();
  const jobs = macs.flatMap((m) => m.jobs || []);
  const more = jobs.length - linesMost;
  let left = linesMost;
  const lineOf = (j: Job): ReactNode => {
    if (left-- <= 0) return null;
    const from = j.started || s.now;
    const part = (+new Date(s.now) - +new Date(from)) / 1000 / j.timeout_s;
    return (
      <span className="job" key={j.id}>
        <span>
          {j.label.issue || (j.label.task ? `Task ${j.label.task}` : "Check")}, {span(from, s.now)} of{" "}
          {Math.round(j.timeout_s / 60)} min
        </span>
        <span className="track">
          <i style={{ transform: `scaleX(${Math.min(1, Math.max(0.02, part))})` }} />
        </span>
      </span>
    );
  };
  return (
    <a className="macs" href={href("machines")}>
      <span className="roof">
        {macs.map((m) => (
          <span className={`machine${m.online ? "" : " off"}`} key={m.name}>
            <b>{m.name}</b>
            {m.online
              ? m.jobs?.length
                ? `${m.jobs.length} of ${m.places} places in use`
                : `${count(m.places, "place is", "places are")} free`
              : "Not connected"}
            {m.jobs?.map(lineOf)}
          </span>
        ))}
        {!macs.length && (
          <span className="machine">
            <b>No Mac</b>
            Add one for the tests of Apple apps
          </span>
        )}
        {more > 0 && <span className="job">And {count(more, "more job", "more jobs")}</span>}
        {queue.length > 0 && <span className="job queue">{count(queue.length, "job waits", "jobs wait")}</span>}
      </span>
      <span className="door" style={{ "--open": jobs.length ? 1 : 0 } as Record<string, number>} />
      <span className="apron-end" />
    </a>
  );
}

const TowerIcon = () => (
  <svg viewBox="-60 -60 124 124" aria-hidden="true">
    <Tower />
  </svg>
);

/** Drawings has one of each thing that drives. field.ts copies them. */
const Drawings = () => (
  <div hidden>
    <span data-drawing="plane">
      <svg width="192" height="204" viewBox="-96 -100 192 204" aria-hidden="true">
        <g transform="translate(11 14)">
          <PlaneShadow />
        </g>
        <Plane />
        <circle r="6" cy="20" className="beacon" />
      </svg>
    </span>
    <span data-drawing="carts">
      <svg width="20" height="62" viewBox="-10 -31 20 62" aria-hidden="true">
        <Carts />
      </svg>
    </span>
    <span data-drawing="fuel">
      <svg width="26" height="68" viewBox="-13 -34 26 68" aria-hidden="true">
        <FuelTruck />
      </svg>
    </span>
  </div>
);
