import { useBroker } from "../api/queries.ts";
import type { Login, Usage } from "../api/types.ts";
import { ago, cap, clock, count, day, isFar, noTime, programLabel, sentence, span } from "../lib/format.ts";
import { PostButton } from "../ui/actions.tsx";
import { Tag } from "../ui/basics.tsx";

// How much of its usage limits an agent program used, and how much of the time is gone: more
// use than time tells that the limit comes before the reset.

type Window = NonNullable<Usage["windows"]>[0];
const lengths: Record<string, number> = { hour: 3600e3, day: 864e5, week: 7 * 864e5 };

/** timeGone gives the part of the window that is gone, in percent. null: the broker does not tell it. */
export function timeGone(w: Pick<Window, "name" | "resets">, now: string): number | null {
  const [, n, unit] = w.name.match(/^(\d+) (hour|day|week)s?$/) || [];
  if (!n || noTime(w.resets)) return null;
  const left = (+new Date(w.resets) - +new Date(now)) / (Number(n) * lengths[unit]);
  return left > 1 ? null : Math.min(100, Math.round(100 * (1 - Math.max(0, left))));
}
/** isFast: at this speed, the limit comes a good time before the reset. */
const isFast = (w: Window, now: string) => {
  const gone = timeGone(w, now);
  return gone !== null && w.used_percent >= 25 && w.used_percent > gone + 12;
};
/** fullest gives one window for each name: the one with the most use. A program can have a limit for each model. */
function fullest(all: Window[]): Window[] {
  const by = new Map<string, Window>();
  for (const w of all) if (w.used_percent >= (by.get(w.name)?.used_percent ?? 0)) by.set(w.name, w);
  return [...by.values()].map((w) => ({ ...w, group: undefined }));
}

function Gauge({ of: w }: { of: Window }) {
  const { now } = useBroker();
  const used = Math.round(w.used_percent);
  const gone = timeGone(w, now);
  const left = noTime(w.resets) ? "" : +new Date(w.resets) <= +new Date(now) ? "resets now" : span(now, w.resets);
  const label = `${w.group ? `${w.group}, ` : ""}${w.name}: ${used}% used${gone === null ? "" : `, ${gone}% of the time is gone`}`;
  return (
    <div className="gauge">
      <span>{w.name}</span>
      <span className={`track${used >= 95 ? " full" : ""}`} role="img" aria-label={label}>
        <i>
          <i style={{ transform: `translateX(${Math.min(100, used) - 100}%)` }} />
        </i>
        {gone !== null && <u style={{ left: `${gone}%` }} />}
      </span>
      <span>
        <b>{used}%</b> {left}
      </span>
    </div>
  );
}

function stateTag(l: Login, atLimit: boolean, now: string) {
  if (l.state === "ended") return <Tag kind="bad">Ended</Tag>;
  if (atLimit) return <Tag kind="wait">At a limit</Tag>;
  if (l.usage?.windows?.some((w) => isFast(w, now))) return <Tag kind="wait">Fast</Tag>;
  return null;
}

/** ProgramUsage has the gauges of one program. all: also the limits of each model, and the plan; its name is above it then. */
export function ProgramUsage({ login: l, all }: { login: Login; all?: boolean }) {
  const s = useBroker();
  const u = l.usage;
  const block = s.limits?.blocks.find((b) => b.program === l.program);
  const waits = s.limits?.waits.filter((w) => w.program === l.program).length || 0;
  const windows = u?.windows || [];
  const shown = all ? windows : fullest(windows);
  return (
    <div className="fuel" data-program={l.program} id={`usage-${l.program}`}>
      {!all && (
        <div className="nm">
          <i className="fin" />
          <span>{programLabel(l.program)}</span>
          {stateTag(l, !!block || !!u?.limited, s.now)}
        </div>
      )}
      {!u && <p className="sub">Reads the usage.</p>}
      {u?.error && (
        <p className="sub">
          Not read {ago(u.checked, s.now)}. {cap(u.error)}.
        </p>
      )}
      {shown.map((w, i) => (
        <div key={`${w.group}/${w.name}`}>
          {w.group && w.group !== shown[i - 1]?.group && <div className="sub">{w.group}</div>}
          <Gauge of={w} />
        </div>
      ))}
      {all && u && !u.error && (
        <p className="sub">
          {u.plan && `Plan ${u.plan}. `}Read {ago(u.checked, s.now)}.
        </p>
      )}
      {block && (
        <div className="limit">
          <p>
            {block.reason && `${sentence(block.reason)} `}
            {waits
              ? `${count(waits, "task waits", "tasks wait")} and ${waits === 1 ? "runs" : "run"} again`
              : block.guess
                ? "Groundcrew permits runs again"
                : "Resets"}{" "}
            {isFar(block.until, s.now) && `on ${day(block.until)} `}at {clock(block.until)}.
          </p>
          <PostButton
            path={`api/limits/${encodeURIComponent(l.program)}/release`}
            done={`${programLabel(l.program)} can run again.`}
          >
            {waits ? "Run now" : "Permit runs now"}
          </PostButton>
        </div>
      )}
    </div>
  );
}
