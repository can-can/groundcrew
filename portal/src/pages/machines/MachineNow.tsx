import { useBroker } from "../../api/queries.ts";
import type { Machine, MachineState } from "../../api/types.ts";
import { ago, forOS, noTime } from "../../lib/format.ts";
import { isOpen } from "../../lib/steps.ts";
import { faults } from "../../rows/jobs.tsx";
import { Section } from "../../ui/basics.tsx";
import { MachineFilm } from "./MachineCheck.tsx";
import { checkSteps } from "./machines.ts";

/** Fact is one value of the machine. used and of make its bar. */
function Fact({ name, text, used, of, low }: { name: string; text: string; used?: number; of?: number; low: string }) {
  return (
    <div className={`fact${low ? " low" : ""}`}>
      <div>
        <b>{name}</b>
        <span className="sub num">
          {text}
          {low}
        </span>
      </div>
      {used !== undefined && !!of && <progress aria-label={name} max={of} value={used} />}
    </div>
  );
}

/** MachineNow tells what the last job found out about the machine, its last fault, and the film of its last check. */
export function MachineNow({ machine: m, settings }: { machine: MachineState; settings?: Machine }) {
  const { now } = useBroker();
  const { health: h, fault, fault_at, no_image } = m.note || {};
  const known = h && !noTime(h.at);
  const free = known ? Math.floor(h.free_kb / 1048576) : 0;
  const disk = settings?.limits?.disk_gb || settings?.base?.disk_gb || 0;
  const failed = fault && !noTime(fault_at);
  const checks = settings?.steps?.some((st) => checkSteps[st.id] && isOpen(st));
  return (
    <>
      <Section title={`${m.name} now`} end={known && <span className="sub at">Read {ago(h.at, now)}</span>}>
        {known && (
          <div className="facts">
            <Fact
              name={forOS(m.os, "Disk of the build VM")}
              text={`${free} GB free`}
              used={Math.max(0, disk - free)}
              of={disk}
              low={free < 15 ? " (low)" : ""}
            />
            {h.proc_limit > 0 && (
              <Fact
                name="Processes"
                text={`${h.procs} of ${h.proc_limit}`}
                used={h.procs}
                of={h.proc_limit}
                low={h.procs > 0.8 * h.proc_limit ? " (high)" : ""}
              />
            )}
          </div>
        )}
        {failed && (
          <p className="empty warn">
            Last fault: {m.fault_text || forOS(m.os, faults[fault] || fault)}, {ago(fault_at || "", now)}
          </p>
        )}
        {no_image && <p className="empty warn">The VM image is not on this Mac</p>}
        {m.cool && <p className="empty">No new job for a short time after the fault</p>}
        {!known && !failed && !no_image && <p className="empty">The first job tells how the machine is.</p>}
      </Section>
      {settings?.film && !checks && (
        <Section title="Film of the last check">
          <div className="block">
            <MachineFilm machine={settings} />
          </div>
        </Section>
      )}
    </>
  );
}
